package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

// AgyCLIStatus 本机 Antigravity CLI (agy) 可用性与版本探测结果
type AgyCLIStatus struct {
	Installed    bool   `json:"installed" doc:"本机是否检测到可执行 agy 二进制"`
	ResolvedPath string `json:"resolved_path,omitempty" doc:"解析到的可执行文件绝对路径"`
	Version      string `json:"version,omitempty" doc:"agy --version 输出"`
	Hint         string `json:"hint,omitempty" doc:"安装或登录状态提示"`
}

// CheckAgyCLI 探测本机 Antigravity CLI 是否已安装及可执行（支持自定义路径覆盖）
func CheckAgyCLI(ctx context.Context, customBinPath string) AgyCLIStatus {
	resolved, err := resolveAgyBinary(customBinPath)
	if err != nil {
		return AgyCLIStatus{
			Installed: false,
			Hint:      "未在当前宿主机 PATH 中找到 `agy` 命令。请先在运行 DBStudio 服务端的机器上安装 Antigravity CLI 并登录订阅账号，或在上方填写 `agy` 可执行文件绝对路径。",
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, resolved, "--version")
	out, vErr := cmd.CombinedOutput()
	ver := strings.TrimSpace(string(out))
	if len(ver) > 160 {
		ver = ver[:160]
	}
	if vErr != nil {
		return AgyCLIStatus{
			Installed:    true,
			ResolvedPath: resolved,
			Version:      ver,
			Hint:         "已找到可执行文件，但获取版本号返回异常，请确认已在终端完成 `agy` 登录初始化。",
		}
	}
	return AgyCLIStatus{
		Installed:    true,
		ResolvedPath: resolved,
		Version:      ver,
		Hint:         "已检测到本机 Antigravity CLI，可直接复用当前订阅额度（无需 API Key）。",
	}
}

func resolveAgyBinary(customBinPath string) (string, error) {
	cand := strings.TrimSpace(customBinPath)
	if cand == "" {
		if envBin := strings.TrimSpace(os.Getenv("DBSTUDIO_AGY_BIN")); envBin != "" {
			cand = envBin
		} else {
			cand = "agy"
		}
	}
	// 防止误把 HTTP URL 当成本地二进制路径
	if strings.HasPrefix(cand, "http://") || strings.HasPrefix(cand, "https://") {
		cand = "agy"
	}
	// 安全白名单校验：仅允许执行名为 agy / agy.exe 的可执行文件，杜绝任意系统命令调用
	base := strings.ToLower(filepath.Base(cand))
	if base != "agy" && base != "agy.exe" {
		return "", core.NewError(core.CodeForbidden, "出于安全限制，Antigravity CLI 可执行文件名仅允许为 agy 或 agy.exe", nil)
	}
	return exec.LookPath(cand)
}

// callAntigravityCLI 通过本机已登录订阅的 `agy -p --output-format json` 执行无头单轮推理
func callAntigravityCLI(
	ctx context.Context,
	prof storage.AIProviderProfile,
	messages []LLMMessage,
	_ []ToolDef,
) (*LLMResponse, error) {
	bin, err := resolveAgyBinary(prof.BaseURL)
	if err != nil {
		return nil, core.NewError(
			core.CodeConnFailed,
			"未在本机找到 Antigravity CLI (`agy`)，请确认已在服务端宿主机安装并加入 PATH，或在供应商配置中填写绝对路径",
			err,
		)
	}

	timeoutSec := prof.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 90
	}
	if timeoutSec > 300 {
		timeoutSec = 300
	}

	prompt := buildAgyPrompt(messages, strings.TrimSpace(prof.Model))
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec+5)*time.Second)
	defer cancel()

	// 在空临时目录执行，避免 agy 扫描或改动宿主机工作区任何文件
	workDir, tmpErr := os.MkdirTemp("", "dbstudio-agy-*")
	if tmpErr == nil {
		defer func() { _ = os.RemoveAll(workDir) }()
	}

	args := []string{
		"-p", prompt,
		"--output-format", "json",
		"--disable-slash-commands",
		"--print-timeout", strconv.Itoa(timeoutSec),
	}
	if m := strings.TrimSpace(prof.Model); m != "" && !strings.EqualFold(m, "default") {
		// 仅当用户显式指定模型时尝试附加 --model（留空则直接沿用订阅默认模型）
		args = append(args, "--model", m)
	}

	cmd := exec.CommandContext(runCtx, bin, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	outStr := strings.TrimSpace(stdout.String())
	errStr := strings.TrimSpace(stderr.String())

	if runErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, core.NewError(core.CodeTimeout, fmt.Sprintf("Antigravity CLI 执行超时（>%ds）", timeoutSec), runErr)
		}
		combined := strings.TrimSpace(errStr + "\n" + outStr)
		lower := strings.ToLower(combined)
		switch {
		case strings.Contains(lower, "not logged in") || strings.Contains(lower, "sign in") || strings.Contains(lower, "unauthenticated") || strings.Contains(lower, "login"):
			return nil, core.NewError(core.CodeUnauthorized, "本机 Antigravity CLI 尚未登录，请先在服务端终端运行 `agy` 完成订阅登录后重试", runErr)
		case strings.Contains(lower, "quota") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "resource_exhausted"):
			return nil, core.NewError(core.CodeTooManyReqs, "Antigravity 订阅额度已达上限或触发限流："+truncateStr(combined, 260), runErr)
		default:
			return nil, core.NewError(core.CodeDBServer, "调用 Antigravity CLI 失败："+truncateStr(combined, 360), runErr)
		}
	}

	content, inTok, outTok := parseAgyJSONOutput(outStr)
	if content == "" {
		return nil, core.NewError(core.CodeInternal, "Antigravity CLI 返回内容为空", nil)
	}
	return &LLMResponse{
		Content:      content,
		FinishReason: "stop",
		PromptTokens: inTok,
		OutputTokens: outTok,
	}, nil
}

func buildAgyPrompt(messages []LLMMessage, _ string) string {
	var sb strings.Builder
	sb.WriteString("你正在作为 DBStudio 的嵌入式数据库 AI 引擎被无头调用。请直接输出最终回答，不要执行任何本机文件读写或终端命令。\n\n")
	for _, m := range messages {
		roleLabel := m.Role
		switch m.Role {
		case "system":
			roleLabel = "系统约束"
		case "user":
			roleLabel = "用户"
		case "assistant":
			roleLabel = "助手"
		case "tool":
			roleLabel = "工具结果"
		}
		sb.WriteString("[" + roleLabel + "]\n")
		sb.WriteString(strings.TrimSpace(m.Content))
		sb.WriteString("\n\n")
	}
	res := strings.TrimSpace(sb.String())
	// 防止超长命令行参数触碰操作系统 ARG_MAX
	if len(res) > 32000 {
		res = res[len(res)-32000:]
	}
	return res
}

// parseAgyJSONOutput 兼容解析 agy --output-format json 的多种字段布局，非 JSON 时平滑退回纯文本
func parseAgyJSONOutput(raw string) (content string, inTok int, outTok int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, 0
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		// 某些版本可能在 JSON 前输出告警行，尝试截取最后一段 JSON 对象
		if idx := strings.LastIndex(trimmed, "\n{"); idx >= 0 {
			if err2 := json.Unmarshal([]byte(trimmed[idx+1:]), &obj); err2 != nil {
				return trimmed, 0, 0
			}
		} else {
			return trimmed, 0, 0
		}
	}

	for _, k := range []string{"result", "response", "text", "content", "output", "reply"} {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			content = strings.TrimSpace(s)
			break
		}
	}
	if content == "" {
		if msg, ok := obj["message"].(map[string]any); ok {
			if s, ok := msg["content"].(string); ok {
				content = strings.TrimSpace(s)
			}
		}
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		inTok = anyToInt(usage["input_tokens"])
		if inTok == 0 {
			inTok = anyToInt(usage["prompt_tokens"])
		}
		outTok = anyToInt(usage["output_tokens"])
		if outTok == 0 {
			outTok = anyToInt(usage["completion_tokens"])
		}
	}
	if content == "" {
		return trimmed, inTok, outTok
	}
	return content, inTok, outTok
}

func anyToInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}
