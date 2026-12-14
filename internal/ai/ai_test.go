package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupAIEnv(t *testing.T) (*Service, *storage.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := driver.NewDefaultRegistry()
	sessMgr := session.NewManager(reg, st, 5*time.Minute)
	t.Cleanup(func() { sessMgr.CloseAll(context.Background()) })

	cat := catalog.NewService(sessMgr)
	jobMgr := job.NewManager(dir)
	t.Cleanup(func() { jobMgr.Shutdown() })
	pipe := pipeline.NewService(sessMgr, cat, jobMgr, dir)
	dbaSvc := dba.NewService(st, sessMgr, jobMgr, pipe, dir)

	ctx := context.Background()
	dbFile := filepath.Join(dir, "ai_demo.db")
	prof, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "AI-SQLite",
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}

	res, err := sessMgr.Open(ctx, session.OpenOptions{ConnID: prof.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("建连失败: %v", err)
	}
	defer sessMgr.Close(ctx, res.SessionID)
	_ = sessMgr.WithConn(ctx, res.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		_, _ = conn.ExecPlain(ctx, `CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT, phone TEXT, password TEXT)`)
		_, _ = conn.ExecPlain(ctx, `INSERT INTO customers VALUES (1, '陈总', '13812345678', 'supersecret123')`)
		return nil
	})

	return NewService(st, sessMgr, cat, dbaSvc), st, prof.ConnID
}

func TestReadOnlyGuardAndPrivacyMasking(t *testing.T) {
	if ok, _ := isReadOnlySQL("SELECT * FROM users WHERE id = 1"); !ok {
		t.Fatalf("正常 SELECT 应放行")
	}
	for _, bad := range []string{
		"DELETE FROM customers",
		"DROP TABLE customers",
		"SELECT 1; DROP TABLE customers",
		"WITH x AS (DELETE FROM customers RETURNING *) SELECT * FROM x",
	} {
		if ok, _ := isReadOnlySQL(bad); ok {
			t.Fatalf("危险写语句未被只读安全闸门拦截: %s", bad)
		}
	}

	if got := SanitizeCell("masked_sample", "password", "abc123456"); got != "[REDACTED]" {
		t.Fatalf("password 列必须彻底红抹，实际 %q", got)
	}
	if got := SanitizeCell("masked_sample", "note", "联系手机 13812345678 邮箱 alice@example.com"); strings.Contains(got, "13812345678") || strings.Contains(got, "alice@example.com") {
		t.Fatalf("PII 手机/邮箱未被脱敏: %q", got)
	}
	if got := SanitizeCell("schema_only", "name", "陈总"); got != "[MASKED:schema_only]" {
		t.Fatalf("schema_only 模式不得泄露业务文本: %q", got)
	}
}

func TestOpenAIFunctionCallingEndToEndWithMaskingAndApproval(t *testing.T) {
	svc, st, connID := setupAIEnv(t)
	ctx := context.Background()

	var callCount atomic.Int32
	var seenToolOutput string

	// 本地 httptest 模拟 OpenAI 兼容端点：第 1 轮发起 2 个工具调用（1 个合法只读脱敏查询 + 1 个被安全闸门拦截的 DELETE），第 2 轮返回最终带 SQL 的答复
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := callCount.Add(1)
		w.Header().Set("Content-Type", "application/json")

		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]any{
							{
								"id":   "tc-1",
								"type": "function",
								"function": map[string]any{
									"name":      "run_readonly_sql",
									"arguments": `{"sql":"SELECT id, name, phone, password FROM customers"}`,
								},
							},
							{
								"id":   "tc-2",
								"type": "function",
								"function": map[string]any{
									"name":      "run_readonly_sql",
									"arguments": `{"sql":"DELETE FROM customers WHERE id = 1"}`,
								},
							},
						},
					},
				}},
			})
			return
		}

		// 检查回喂给模型的脱敏结果，确保明文密码和完整手机号绝不出境
		rawMsgs, _ := json.Marshal(body["messages"])
		seenToolOutput = string(rawMsgs)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "已核查客户表结构，建议人工确认后执行更新：\n```sql\nUPDATE customers SET name = '陈先生' WHERE id = 1;\n```",
				},
			}},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 35},
		})
	}))
	defer mockServer.Close()

	// 验证 AES-256-GCM 加密保存且列表脱敏
	saved, err := svc.SaveProvider(ctx, storage.AIProviderProfile{
		Name:        "Mock-OpenAI",
		Vendor:      "openai_compatible",
		BaseURL:     mockServer.URL + "/v1",
		Model:       "gpt-4o-mini",
		APIKey:      "sk-test-secret-998877",
		PrivacyMode: "masked_sample",
		IsDefault:   true,
	})
	if err != nil {
		t.Fatalf("保存 AI 供应商失败: %v", err)
	}
	if saved.APIKey != "" || !saved.HasAPIKey || !strings.Contains(saved.APIKeyMasked, "****") {
		t.Fatalf("保存返回值不得含明文 Key 且应展示脱敏掩码: %+v", saved)
	}
	list, _ := st.ListAIProviders(ctx)
	if len(list) != 1 || list[0].APIKey != "" {
		t.Fatalf("列表查询不得泄漏明文 Key")
	}

	// 运行多轮 Function Calling 对话闭环
	resp, err := svc.Chat(ctx, ChatAgentRequest{
		ProviderID:  saved.ID,
		ConnID:      connID,
		EnableTools: true,
		Messages:    []ChatMessageInput{{Role: "user", Content: "查一下客户数据并把 1 号客户改名为陈先生"}},
	})
	if err != nil {
		t.Fatalf("AI 对话失败: %v", err)
	}
	if len(resp.ToolTraces) != 2 {
		t.Fatalf("期望记录 2 条工具调用轨迹，实际: %+v", resp.ToolTraces)
	}
	if resp.ToolTraces[0].Blocked || !resp.ToolTraces[1].Blocked {
		t.Fatalf("第 1 条只读查询应放行，第 2 条 DELETE 应被安全拦截: %+v", resp.ToolTraces)
	}
	if strings.Contains(seenToolOutput, "supersecret123") || strings.Contains(seenToolOutput, "13812345678") {
		t.Fatalf("隐私脱敏失效！明文密码或手机号外泄给了模型: %s", seenToolOutput)
	}
	if !strings.Contains(resp.ExtractedSQL, "UPDATE customers") || !resp.RequiresApproval {
		t.Fatalf("应提取出 UPDATE 语句并标记需要人工审批: %+v", resp)
	}
}
