package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

// LLMMessage 统一跨供应商对话消息模型
type LLMMessage struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
}

// ToolCall 模型触发的函数调用请求
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON 字符串
}

// ToolDef 提供给 LLM 的 Function Calling 工具 JSON Schema 声明
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// LLMResponse 归一化单轮模型回复
type LLMResponse struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	PromptTokens int
	OutputTokens int
}

// ProviderTestResult 模型供应商连通测试结果
type ProviderTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Model     string `json:"model"`
	Reply     string `json:"reply,omitempty"`
	Error     string `json:"error,omitempty"`
}

// completeOnce 按供应商协议（OpenAI 兼容 / Anthropic / Gemini / Ollama）执行单轮对话调用
func completeOnce(
	ctx context.Context,
	prof storage.AIProviderProfile,
	messages []LLMMessage,
	tools []ToolDef,
) (*LLMResponse, error) {
	timeout := time.Duration(prof.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	client := &http.Client{Timeout: timeout}

	switch prof.Vendor {
	case "antigravity_cli":
		return callAntigravityCLI(ctx, prof, messages, tools)
	case "anthropic":
		return callAnthropic(ctx, client, prof, messages, tools)
	case "gemini":
		return callGemini(ctx, client, prof, messages, tools)
	default:
		// openai_compatible & ollama 均原生支持 OpenAI /v1/chat/completions
		return callOpenAICompat(ctx, client, prof, messages, tools)
	}
}

func callOpenAICompat(
	ctx context.Context,
	client *http.Client,
	prof storage.AIProviderProfile,
	messages []LLMMessage,
	tools []ToolDef,
) (*LLMResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(prof.BaseURL), "/")
	endpoint := base + "/chat/completions"
	if strings.HasSuffix(base, "/chat/completions") {
		endpoint = base
	}

	wireMsgs := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		obj := map[string]any{
			"role":    m.Role,
			"content": m.Content,
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]map[string]any, len(m.ToolCalls))
			for i, tc := range m.ToolCalls {
				tcs[i] = map[string]any{
					"id":   tc.ID,
					"type": "function",
					"function": map[string]any{
						"name":      tc.Name,
						"arguments": tc.Arguments,
					},
				}
			}
			obj["tool_calls"] = tcs
		}
		if m.Role == "tool" && m.ToolCallID != "" {
			obj["tool_call_id"] = m.ToolCallID
		}
		wireMsgs = append(wireMsgs, obj)
	}

	bodyMap := map[string]any{
		"model":       prof.Model,
		"messages":    wireMsgs,
		"temperature": prof.Temperature,
	}
	if prof.MaxTokens > 0 {
		bodyMap["max_tokens"] = prof.MaxTokens
	}
	if len(tools) > 0 {
		wireTools := make([]map[string]any, len(tools))
		for i, t := range tools {
			wireTools[i] = map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.Parameters,
				},
			}
		}
		bodyMap["tools"] = wireTools
		bodyMap["tool_choice"] = "auto"
	}

	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if prof.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prof.APIKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "请求 AI 模型服务失败: "+err.Error(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, core.NewError(core.CodeDBServer, fmt.Sprintf("AI 模型接口返回 HTTP %d: %s", resp.StatusCode, truncateStr(string(respBytes), 400)), nil)
	}

	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, core.NewError(core.CodeInternal, "解析 AI 响应 JSON 失败: "+err.Error(), err)
	}
	if len(parsed.Choices) == 0 {
		return nil, core.NewError(core.CodeInternal, "AI 响应未包含 choices", nil)
	}
	ch := parsed.Choices[0]
	out := &LLMResponse{
		Content:      ch.Message.Content,
		FinishReason: ch.FinishReason,
		PromptTokens: parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
	}
	for _, tc := range ch.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}
	return out, nil
}

func callAnthropic(
	ctx context.Context,
	client *http.Client,
	prof storage.AIProviderProfile,
	messages []LLMMessage,
	tools []ToolDef,
) (*LLMResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(prof.BaseURL), "/")
	endpoint := base + "/v1/messages"
	if strings.HasSuffix(base, "/v1") {
		endpoint = base + "/messages"
	} else if strings.HasSuffix(base, "/messages") {
		endpoint = base
	}

	var systemParts []string
	wireMsgs := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		if m.Role == "system" {
			systemParts = append(systemParts, m.Content)
			continue
		}
		if m.Role == "tool" {
			wireMsgs = append(wireMsgs, map[string]any{
				"role": "user",
				"content": []map[string]any{{
					"type":        "tool_result",
					"tool_use_id": m.ToolCallID,
					"content":     m.Content,
				}},
			})
			continue
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var inp map[string]any
				_ = json.Unmarshal([]byte(tc.Arguments), &inp)
				if inp == nil {
					inp = map[string]any{}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inp,
				})
			}
			wireMsgs = append(wireMsgs, map[string]any{"role": "assistant", "content": blocks})
			continue
		}
		wireMsgs = append(wireMsgs, map[string]any{"role": m.Role, "content": m.Content})
	}

	maxTok := prof.MaxTokens
	if maxTok <= 0 {
		maxTok = 2048
	}
	bodyMap := map[string]any{
		"model":       prof.Model,
		"max_tokens":  maxTok,
		"temperature": prof.Temperature,
		"messages":    wireMsgs,
	}
	if len(systemParts) > 0 {
		bodyMap["system"] = strings.Join(systemParts, "\n\n")
	}
	if len(tools) > 0 {
		wireTools := make([]map[string]any, len(tools))
		for i, t := range tools {
			wireTools[i] = map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": t.Parameters,
			}
		}
		bodyMap["tools"] = wireTools
	}

	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if prof.APIKey != "" {
		req.Header.Set("x-api-key", prof.APIKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "请求 Anthropic 接口失败: "+err.Error(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, core.NewError(core.CodeDBServer, fmt.Sprintf("Anthropic 返回 HTTP %d: %s", resp.StatusCode, truncateStr(string(respBytes), 400)), nil)
	}

	var parsed struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			ID    string         `json:"id"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, core.NewError(core.CodeInternal, "解析 Anthropic 响应失败: "+err.Error(), err)
	}
	out := &LLMResponse{
		FinishReason: parsed.StopReason,
		PromptTokens: parsed.Usage.InputTokens,
		OutputTokens: parsed.Usage.OutputTokens,
	}
	var textParts []string
	for _, blk := range parsed.Content {
		switch blk.Type {
		case "text":
			textParts = append(textParts, blk.Text)
		case "tool_use":
			argBytes, _ := json.Marshal(blk.Input)
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:        blk.ID,
				Name:      blk.Name,
				Arguments: string(argBytes),
			})
		}
	}
	out.Content = strings.Join(textParts, "\n")
	return out, nil
}

func callGemini(
	ctx context.Context,
	client *http.Client,
	prof storage.AIProviderProfile,
	messages []LLMMessage,
	tools []ToolDef,
) (*LLMResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(prof.BaseURL), "/")
	endpoint := fmt.Sprintf("%s/models/%s:generateContent", base, prof.Model)
	if prof.APIKey != "" {
		endpoint += "?key=" + prof.APIKey
	}

	var sysTexts []string
	contents := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		if m.Role == "system" {
			sysTexts = append(sysTexts, m.Content)
			continue
		}
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]any{{"text": m.Content}},
		})
	}

	bodyMap := map[string]any{
		"contents": contents,
		"generationConfig": map[string]any{
			"temperature":     prof.Temperature,
			"maxOutputTokens": max(256, prof.MaxTokens),
		},
	}
	if len(sysTexts) > 0 {
		bodyMap["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": strings.Join(sysTexts, "\n\n")}},
		}
	}
	if len(tools) > 0 {
		decls := make([]map[string]any, len(tools))
		for i, t := range tools {
			decls[i] = map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.Parameters,
			}
		}
		bodyMap["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}

	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "请求 Gemini 接口失败: "+err.Error(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, core.NewError(core.CodeDBServer, fmt.Sprintf("Gemini 返回 HTTP %d: %s", resp.StatusCode, truncateStr(string(respBytes), 400)), nil)
	}

	var parsed struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text         string `json:"text"`
					FunctionCall *struct {
						Name string         `json:"name"`
						Args map[string]any `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, core.NewError(core.CodeInternal, "解析 Gemini 响应失败: "+err.Error(), err)
	}
	if len(parsed.Candidates) == 0 {
		return nil, core.NewError(core.CodeInternal, "Gemini 响应未包含候选回复", nil)
	}
	cand := parsed.Candidates[0]
	out := &LLMResponse{FinishReason: cand.FinishReason}
	var texts []string
	for idx, pt := range cand.Content.Parts {
		if pt.Text != "" {
			texts = append(texts, pt.Text)
		}
		if pt.FunctionCall != nil {
			argBytes, _ := json.Marshal(pt.FunctionCall.Args)
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:        fmt.Sprintf("gem-tc-%d", idx+1),
				Name:      pt.FunctionCall.Name,
				Arguments: string(argBytes),
			})
		}
	}
	out.Content = strings.Join(texts, "\n")
	return out, nil
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
