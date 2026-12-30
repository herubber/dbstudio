package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

func ctxWithPolicy(p auth.Principal) context.Context {
	return auth.WithPrincipal(context.Background(), p)
}

func TestPATV2_CredentialExfiltrationBlocked(t *testing.T) {
	h := newOpsTestHarness(t, true)

	// 保存带密码的 Postgres 连接（模拟线上生产凭据）
	pgConn, err := h.store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "secret-pg",
		Driver:   core.DialectPostgres,
		Host:     "10.0.0.10",
		Port:     5432,
		Username: "pgadmin",
		Password: "super-secret-password-999",
		Database: "prod_db",
		EnvTag:   "prod",
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}

	// 即便是管理员签发的策略令牌，也不允许借 conn_id + 篡改 host/port/username 外带已加密密码
	adminPolicyCtx := ctxWithPolicy(auth.Principal{
		UserID:    "builtin-admin",
		Username:  "admin",
		Role:      storage.RoleAdmin,
		TokenID:   "tok-admin-pat",
		TokenName: "Admin PAT",
		TokenPolicy: &storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead, storage.ScopeAdminConnections},
			DefaultAccess: "read_only",
		},
	})

	// 1. 篡改 host 企图把加密密码发送到攻击者监听端口 -> 必须被硬拦截
	res := h.srv.callTool(adminPolicyCtx, "test_connection", map[string]any{
		"conn_id": pgConn.ConnID,
		"host":    "attacker.evil.example",
		"port":    5432,
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "FORBIDDEN") {
		t.Fatalf("期望策略令牌篡改 host 外带凭据被 FORBIDDEN 拦截，实际: isError=%v text=%s", res.IsError, res.Content[0].Text)
	}

	// 2. 篡改 username -> 同样必须拦截
	res2 := h.srv.callTool(adminPolicyCtx, "test_connection", map[string]any{
		"conn_id":  pgConn.ConnID,
		"username": "evil_user",
	})
	if !res2.IsError || !strings.Contains(res2.Content[0].Text, "FORBIDDEN") {
		t.Fatalf("期望篡改 username 被 FORBIDDEN 拦截，实际: %s", res2.Content[0].Text)
	}

	// 3. 合法仅传 conn_id 检测本地 SQLite 连接应通过
	okRes := h.srv.callTool(adminPolicyCtx, "test_connection", map[string]any{
		"conn_id": h.devConn.ConnID,
	})
	if okRes.IsError {
		t.Fatalf("合法按 conn_id 测活不应失败: %s", okRes.Content[0].Text)
	}
}

func seedSQLiteForPATTest(t *testing.T, h *opsTestHarness, connID, sqlText string) {
	t.Helper()
	res := h.srv.callTool(context.Background(), "execute_sql", map[string]any{
		"conn_id": connID,
		"sql":     sqlText,
	})
	if res.IsError {
		t.Fatalf("初始化测试表失败: %s", res.Content[0].Text)
	}
}

func TestPATV2_V1CompatEnvRulesAndReadOnlyReplicaBackup(t *testing.T) {
	h := newOpsTestHarness(t, true)
	// 初始化 devConn 业务表
	seedSQLiteForPATTest(t, h, h.devConn.ConnID, "CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items VALUES (1, 'alpha'), (2, 'beta');")

	// 1. V1 存量策略令牌（PolicyVersion=0）无损兼容映射验证
	v1 := (&storage.APITokenPolicy{
		ScopeMode:       "mcp_only",
		AllowERWrite:    true,
		AllowConnManage: false,
		DefaultAccess:   "read_only",
		DefaultMask:     true,
		ConnPolicies: map[string]storage.ConnAccessPolicy{
			h.devConn.ConnID: {Level: "read_write", MaskSensitive: false},
		},
	}).Normalize()
	if !v1.HasScope(storage.ScopeDBRead) || !v1.HasScope(storage.ScopeWorkspaceWrite) || !v1.HasScope(storage.ScopeDBWrite) || !v1.HasScope(storage.ScopeOpsBackup) {
		t.Fatalf("V1 兼容映射遗漏 Scope: %+v", v1.Scopes)
	}
	if v1.HasScope(storage.ScopeAdminConnections) {
		t.Fatalf("V1 AllowConnManage=false 不应映射出 admin:connections")
	}

	// 2. 纯只读分析师令牌：双重动态裁剪大幅压缩工具数，且越权调写工具必被拒
	analystCtx := ctxWithPolicy(auth.Principal{
		UserID:    "u-analyst",
		Username:  "analyst",
		Role:      storage.RoleMember,
		TokenID:   "tok-analyst",
		TokenName: "只读分析师",
		TokenPolicy: &storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
			DefaultMask:   true,
			EnvRules: map[string]storage.ConnAccessPolicy{
				"prod": {Level: "denied", MaskSensitive: true},
			},
		},
	})
	analystTools := h.srv.listToolsForContext(analystCtx)
	fullTools := h.srv.listTools()
	if len(analystTools) >= len(fullTools)-15 {
		t.Fatalf("期望纯只读分析师工具集被显著裁剪（全量 %d 应裁掉全部写/建模/运维/管理类工具），实际暴露 %d", len(fullTools), len(analystTools))
	}
	for _, tl := range analystTools {
		if meta, ok := mcpToolAuditMeta[tl.Name]; ok && meta.Scope != storage.ScopeDBRead {
			t.Fatalf("纯只读分析师不应看到非 db:read 工具: %s (scope=%s)", tl.Name, meta.Scope)
		}
	}
	// EnvRules 将 prod 连接置 denied 后，list_connections 不应返回 prodConn
	listRes := h.srv.callTool(analystCtx, "list_connections", map[string]any{})
	if listRes.IsError || strings.Contains(listRes.Content[0].Text, h.prodConn.ConnID) {
		t.Fatalf("EnvRules prod=denied 生效后不应返回 prodConn: %s", listRes.Content[0].Text)
	}
	// 越权直调 execute_sql 必拒
	denyExec := h.srv.callTool(analystCtx, "execute_sql", map[string]any{
		"conn_id": h.devConn.ConnID,
		"sql":     "INSERT INTO items VALUES (99, 'x')",
	})
	if !denyExec.IsError {
		t.Fatalf("只读分析师越权调用 execute_sql 必须被拒绝")
	}

	// 3. 纯只读从库巡检备份令牌（db:read + ops:backup，全部连接均为 read_only + 不脱敏）：
	// 无需任何业务库写权限即可看到并成功执行 backup_database！
	backupCtx := ctxWithPolicy(auth.Principal{
		UserID:    "builtin-admin",
		Username:  "admin",
		Role:      storage.RoleAdmin,
		TokenID:   "tok-backup-ro",
		TokenName: "只读备份巡检",
		TokenPolicy: &storage.APITokenPolicy{
			PolicyVersion:    2,
			ScopeMode:        "mcp_only",
			Scopes:           []string{storage.ScopeDBRead, storage.ScopeOpsBackup},
			AllowDestructive: false,
			DefaultAccess:    "read_only",
			DefaultMask:      false,
		},
	})
	backupTools := h.srv.listToolsForContext(backupCtx)
	hasBackup, hasRestore, hasExec := false, false, false
	for _, tl := range backupTools {
		switch tl.Name {
		case "backup_database":
			hasBackup = true
		case "restore_database":
			hasRestore = true
		case "execute_sql":
			hasExec = true
		}
	}
	if !hasBackup || hasRestore || hasExec {
		t.Fatalf("只读备份巡检令牌工具裁剪不符合预期: backup=%v restore=%v exec=%v", hasBackup, hasRestore, hasExec)
	}

	bakRes := h.srv.callTool(backupCtx, "backup_database", map[string]any{
		"conn_id":      h.devConn.ConnID,
		"wait_seconds": 10,
	})
	if bakRes.IsError || !strings.Contains(bakRes.Content[0].Text, "bak-") {
		t.Fatalf("纯只读连接授予 ops:backup 应能成功备份，实际: %s", bakRes.Content[0].Text)
	}
}

func TestPATV2_HardwareDestructiveLockP0ToolsAndAuditLogs(t *testing.T) {
	h := newOpsTestHarness(t, true)
	seedSQLiteForPATTest(t, h, h.devConn.ConnID, "CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT, phone TEXT); INSERT INTO users VALUES (1, 'alice', '13800138000');")

	// 签发研发令牌：有 db:read + schema:migrate + db:write，但 AllowDestructive=false（硬件破坏锁锁定）
	devCtx := ctxWithPolicy(auth.Principal{
		UserID:    "builtin-admin",
		Username:  "admin",
		Role:      storage.RoleAdmin,
		TokenID:   "tok-dev-safe",
		TokenName: "研发安全令牌",
		ClientIP:  "127.0.0.1",
		TokenPolicy: &storage.APITokenPolicy{
			PolicyVersion:    2,
			ScopeMode:        "mcp_only",
			Scopes:           []string{storage.ScopeDBRead, storage.ScopeSchemaMigrate, storage.ScopeDBWrite},
			AllowDestructive: false,
			DefaultAccess:    "read_write",
			DefaultMask:      false,
			EnvRules: map[string]storage.ConnAccessPolicy{
				"prod": {Level: "read_only", MaskSensitive: true},
			},
		},
	})

	callViaJSONRPC := func(toolName string, args map[string]any) CallToolResult {
		reqObj := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": args,
			},
		}
		raw, _ := json.Marshal(reqObj)
		respBytes, hasResp := h.srv.HandleMessage(devCtx, raw)
		if !hasResp {
			t.Fatalf("tools/call %s 未返回响应", toolName)
		}
		var env struct {
			Result CallToolResult `json:"result"`
		}
		if err := json.Unmarshal(respBytes, &env); err != nil {
			t.Fatalf("解析响应失败: %v (%s)", err, string(respBytes))
		}
		return env.Result
	}

	// 1. 正常 INSERT 放行成功
	insRes := callViaJSONRPC("execute_sql", map[string]any{
		"conn_id": h.devConn.ConnID,
		"sql":     "INSERT INTO users (id, username, phone) VALUES (2, 'bob', '13999998888')",
	})
	if insRes.IsError {
		t.Fatalf("安全 INSERT 应放行，实际: %s", insRes.Content[0].Text)
	}

	// 2. DROP TABLE 与无 WHERE DELETE 被硬件破坏锁拒绝
	dropRes := callViaJSONRPC("execute_sql", map[string]any{
		"conn_id": h.devConn.ConnID,
		"sql":     "DROP TABLE users",
	})
	if !dropRes.IsError || !strings.Contains(dropRes.Content[0].Text, "allow_destructive=false") {
		t.Fatalf("期望 DROP TABLE 被硬件破坏锁拦截，实际: %s", dropRes.Content[0].Text)
	}

	delAllRes := callViaJSONRPC("execute_sql", map[string]any{
		"conn_id": h.devConn.ConnID,
		"sql":     "DELETE FROM users",
	})
	if !delAllRes.IsError || !strings.Contains(delAllRes.Content[0].Text, "allow_destructive=false") {
		t.Fatalf("期望无 WHERE DELETE 被硬件破坏锁拦截，实际: %s", delAllRes.Content[0].Text)
	}

	// 3. alter_table_schema：dry_run 预览加列 + 真实加列成功；删列即便传 allow_destructive=true 仍被硬件锁拦截
	alterAddRes := callViaJSONRPC("alter_table_schema", map[string]any{
		"conn_id": h.devConn.ConnID,
		"table":   "users",
		"add_columns": []map[string]any{
			{"name": "email", "raw_type": "TEXT", "nullable": true},
		},
	})
	if alterAddRes.IsError {
		t.Fatalf("alter_table_schema 加列失败: %s", alterAddRes.Content[0].Text)
	}

	alterDropRes := callViaJSONRPC("alter_table_schema", map[string]any{
		"conn_id":           h.devConn.ConnID,
		"table":             "users",
		"drop_columns":      []string{"email"},
		"allow_destructive": true,
	})
	if !alterDropRes.IsError || !strings.Contains(alterDropRes.Content[0].Text, "allow_destructive=false") {
		t.Fatalf("期望 alter_table_schema 删列被令牌级硬件破坏锁拦截，实际: %s", alterDropRes.Content[0].Text)
	}

	// 4. 无 dba:control Scope 时调用 dba_terminate_session 被拒
	termRes := callViaJSONRPC("dba_terminate_session", map[string]any{
		"conn_id": h.devConn.ConnID,
		"pid":     "12345",
		"mode":    "cancel",
	})
	if !termRes.IsError || !strings.Contains(termRes.Content[0].Text, "dba:control") {
		t.Fatalf("期望缺少 dba:control Scope 时拦截 dba_terminate_session，实际: %s", termRes.Content[0].Text)
	}

	// 5. search_sql_history 对启用脱敏的 prodConn 自动脱敏 SQL 指纹
	_ = h.store.AppendSQLHistory(t.Context(), storage.SQLHistoryEntry{
		ConnID:      h.prodConn.ConnID,
		ConnName:    h.prodConn.Name,
		Dialect:     string(h.prodConn.Driver),
		SQL:         "SELECT * FROM users WHERE phone = '13800138000' AND id = 42",
		Status:      "ok",
		OwnerUserID: "builtin-admin",
	})
	histRes := callViaJSONRPC("search_sql_history", map[string]any{
		"conn_id": h.prodConn.ConnID,
	})
	if histRes.IsError {
		t.Fatalf("search_sql_history 调用失败: %s", histRes.Content[0].Text)
	}
	if strings.Contains(histRes.Content[0].Text, "13800138000") || !strings.Contains(histRes.Content[0].Text, `"masked": true`) {
		t.Fatalf("期望敏感连接历史 SQL 被自动指纹脱敏，实际: %s", histRes.Content[0].Text)
	}

	// 6. 检查独立 mcp_audit_logs 审计表：记录完整且 SQL 指纹绝不泄露明文字面量
	audits, err := h.store.ListMCPAudits(t.Context(), storage.MCPAuditFilter{Limit: 50})
	if err != nil {
		t.Fatalf("读取 mcp_audit_logs 失败: %v", err)
	}
	if len(audits) < 5 {
		t.Fatalf("期望至少 5 条独立 MCP 审计日志，实际 %d", len(audits))
	}
	foundInsertFP := false
	foundDeniedDrop := false
	for _, a := range audits {
		if strings.Contains(a.SQLFingerprint, "13999998888") {
			t.Fatalf("MCP 审计 SQL 指纹泄露了明文手机号字面量: %s", a.SQLFingerprint)
		}
		if a.ToolName == "execute_sql" && a.Status == "ok" && strings.Contains(a.SQLFingerprint, "?") {
			foundInsertFP = true
		}
		if a.ToolName == "execute_sql" && a.Status == "denied" && a.RiskLevel == "destructive" {
			foundDeniedDrop = true
		}
	}
	if !foundInsertFP || !foundDeniedDrop {
		t.Fatalf("审计记录未命中预期脱敏指纹或破坏拦截项: insertFP=%v deniedDrop=%v audits=%+v", foundInsertFP, foundDeniedDrop, audits)
	}
}
