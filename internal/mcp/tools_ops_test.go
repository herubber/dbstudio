package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

type opsTestHarness struct {
	dataDir  string
	store    *storage.Store
	sessions *session.Manager
	jobs     *job.Manager
	pipe     *pipeline.Service
	cmp      *compare.Service
	srv      *Server
	devConn  core.ConnectionProfile
	dstConn  core.ConnectionProfile
	prodConn core.ConnectionProfile
}

func newOpsTestHarness(t *testing.T, allowWrite bool) *opsTestHarness {
	t.Helper()
	dataDir := t.TempDir()
	bizDir := t.TempDir()

	store, err := storage.Open(dataDir, nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	t.Cleanup(func() { sessions.CloseAll(context.Background()) })

	catSvc := catalog.NewService(sessions)
	compSvc := query.NewCompleter(sessions, catSvc)
	jobMgr := job.NewManager(dataDir)
	t.Cleanup(jobMgr.Shutdown)
	pipeSvc := pipeline.NewService(sessions, catSvc, jobMgr, dataDir)
	pipeSvc.SetStore(store)
	cmpSvc := compare.NewService(sessions, catSvc, jobMgr)
	cmpSvc.SetPipeline(pipeSvc)
	cmpSvc.SetStore(store)
	dbaSvc := dba.NewService(store, sessions, jobMgr, pipeSvc, dataDir)
	dbaSvc.SetCompare(cmpSvc)
	rtSvc := routine.NewService(sessions, catSvc, compSvc)

	devConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "dev-src",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "dev.db"),
		EnvTag:   "dev",
	})
	if err != nil {
		t.Fatalf("保存 dev 连接失败: %v", err)
	}
	dstConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "dev-dst",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "dst.db"),
		EnvTag:   "dev",
	})
	if err != nil {
		t.Fatalf("保存 dst 连接失败: %v", err)
	}
	prodConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "prod-main",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "prod.db"),
		EnvTag:   "prod",
	})
	if err != nil {
		t.Fatalf("保存 prod 连接失败: %v", err)
	}

	// 初始化三套业务测试表与数据
	seedSQL := func(connID, sqlText string) {
		sess, oErr := sessions.Open(t.Context(), session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
		if oErr != nil {
			t.Fatalf("打开测试会话失败: %v", oErr)
		}
		defer sessions.Close(t.Context(), sess.SessionID)
		_ = sessions.WithConn(t.Context(), sess.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
			for _, sp := range query.SplitSQL(core.DialectSQLite, sqlText) {
				if _, eErr := c.ExecPlain(t.Context(), sp.SQL); eErr != nil {
					t.Fatalf("初始化测试数据失败 (%s): %v", sp.SQL, eErr)
				}
			}
			return nil
		})
	}

	seedSQL(devConn.ConnID, `
		CREATE TABLE sys_dict (id INTEGER PRIMARY KEY, code TEXT NOT NULL, label TEXT NOT NULL);
		INSERT INTO sys_dict VALUES (1, 'A', '甲'), (2, 'B', '乙');
	`)
	seedSQL(dstConn.ConnID, `
		CREATE TABLE sys_dict (id INTEGER PRIMARY KEY, code TEXT NOT NULL, label TEXT NOT NULL);
		INSERT INTO sys_dict VALUES (1, 'A', '旧甲'), (99, 'OLD', '待保留旧行');
		CREATE TABLE legacy_extra (id INTEGER PRIMARY KEY, note TEXT);
	`)
	seedSQL(prodConn.ConnID, `
		CREATE TABLE sys_user (id INTEGER PRIMARY KEY, phone TEXT, secret TEXT);
		INSERT INTO sys_user VALUES (1, '13812345678', 'top-secret-val');
	`)

	srv := NewServer(store, sessions, catSvc, dbaSvc, rtSvc, Options{
		AllowWrite:      allowWrite,
		AllowLocalPaths: true,
		Drivers:         drivers,
		Jobs:            jobMgr,
		Pipeline:        pipeSvc,
		Compare:         cmpSvc,
		EnforceMultiUser: func(context.Context) bool {
			return true
		},
	})

	return &opsTestHarness{
		dataDir:  dataDir,
		store:    store,
		sessions: sessions,
		jobs:     jobMgr,
		pipe:     pipeSvc,
		cmp:      cmpSvc,
		srv:      srv,
		devConn:  devConn,
		dstConn:  dstConn,
		prodConn: prodConn,
	}
}

func callOpsTool(t *testing.T, srv *Server, ctx context.Context, name string, args map[string]any) (map[string]any, bool, string) {
	t.Helper()
	rawArgs, _ := json.Marshal(args)
	reqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + jsonQuote(name) + `,"arguments":` + string(rawArgs) + `}}`
	respBytes, hasResp := srv.HandleMessage(ctx, []byte(reqBody))
	if !hasResp {
		t.Fatalf("HandleMessage(%s) 未返回响应体", name)
	}
	var rpc struct {
		Result CallToolResult `json:"result"`
	}
	if err := json.Unmarshal(respBytes, &rpc); err != nil {
		t.Fatalf("解析工具响应失败: %v | raw=%s", err, string(respBytes))
	}
	txt := ""
	if len(rpc.Result.Content) > 0 {
		txt = rpc.Result.Content[0].Text
	}
	var parsed map[string]any
	_ = json.Unmarshal([]byte(txt), &parsed)
	return parsed, rpc.Result.IsError, txt
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestOpsBackupInspectRestoreAndTransferClosedLoop(t *testing.T) {
	h := newOpsTestHarness(t, true)
	adminCtx := auth.WithPrincipal(t.Context(), auth.LocalAdminPrincipal("admin"))

	// 1. 备份 dev 库（智能短等待默认 10s，1 次调用闭环）
	bakResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "backup_database", map[string]any{
		"conn_id": h.devConn.ConnID,
		"tables":  []string{"sys_dict"},
	})
	if isErr || bakResp["completed"] != true || bakResp["status"] != "completed" {
		t.Fatalf("backup_database 失败: isErr=%v raw=%s", isErr, raw)
	}
	backupID, _ := bakResp["backup_id"].(string)
	if !storage.IsValidManagedBackupID(backupID) {
		t.Fatalf("backup_id 格式非法: %q", backupID)
	}

	// 校验文件持久化落盘在 <dataDir>/backups/<backup_id>.dbbak
	bakFilePath, err := h.pipe.ResolveManagedBackupPath(backupID)
	if err != nil {
		t.Fatalf("ResolveManagedBackupPath 失败: %v", err)
	}
	if !strings.HasPrefix(bakFilePath, filepath.Join(h.dataDir, "backups")) {
		t.Fatalf("受管备份未落盘在受控目录: %s", bakFilePath)
	}

	// 校验路径穿越与软链接硬拦截
	if _, err := h.pipe.ResolveManagedBackupPath("../../etc/passwd"); err == nil {
		t.Fatalf("非法路径穿越 backup_id 必须被拒绝")
	}
	symlinkID := "bak-1234567890abcdef"
	symlinkPath := filepath.Join(h.dataDir, "backups", symlinkID+".dbbak")
	if err := os.Symlink(bakFilePath, symlinkPath); err == nil {
		if _, err := h.pipe.ResolveManagedBackupPath(symlinkID); err == nil {
			t.Fatalf("目录内符号链接 .dbbak 必须被 os.Lstat 硬拒绝")
		}
		_ = os.Remove(symlinkPath)
	}

	// 2. manage_backups list & inspect
	listResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "manage_backups", map[string]any{
		"action":  "list",
		"conn_id": h.devConn.ConnID,
	})
	if isErr || listResp["count"].(float64) < 1 {
		t.Fatalf("manage_backups(list) 失败: %s", raw)
	}
	inspResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "manage_backups", map[string]any{
		"action":    "inspect",
		"backup_id": backupID,
	})
	if isErr || inspResp["inspect"] == nil {
		t.Fatalf("manage_backups(inspect) 失败: %s", raw)
	}

	// 3. restore_database dry_run 预览零写入；drop_if_exists 无 allow_destructive 拒绝；传 allow_destructive 后成功覆盖恢复
	dryResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "restore_database", map[string]any{
		"backup_id":      backupID,
		"target_conn_id": h.dstConn.ConnID,
		"dry_run":        true,
	})
	if isErr || dryResp["dry_run"] != true {
		t.Fatalf("restore_database(dry_run) 失败: %s", raw)
	}

	_, isErr, raw = callOpsTool(t, h.srv, adminCtx, "restore_database", map[string]any{
		"backup_id":      backupID,
		"target_conn_id": h.dstConn.ConnID,
		"drop_if_exists": true,
	})
	if !isErr || !strings.Contains(raw, "allow_destructive") {
		t.Fatalf("drop_if_exists=true 未传 allow_destructive 必须被拒绝，实际: %s", raw)
	}

	resResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "restore_database", map[string]any{
		"backup_id":         backupID,
		"target_conn_id":    h.dstConn.ConnID,
		"drop_if_exists":    true,
		"allow_destructive": true,
	})
	if isErr || resResp["status"] != "completed" {
		t.Fatalf("restore_database 恢复失败: %s", raw)
	}

	// 验证目标库数据已被精确恢复为 dev 的 2 行
	qResp, isErr, qRaw := callOpsTool(t, h.srv, adminCtx, "run_readonly_sql", map[string]any{
		"conn_id": h.dstConn.ConnID,
		"sql":     "SELECT COUNT(*) AS cnt FROM sys_dict",
	})
	if isErr || !strings.Contains(qRaw, "2") || qResp == nil {
		t.Fatalf("恢复后目标库数据行数校验失败: %s", qRaw)
	}

	// 4. transfer_data 单表改名克隆 + wait_seconds=0 转异步再用 manage_jobs 跟踪到终态
	txResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "transfer_data", map[string]any{
		"source_conn_id": h.devConn.ConnID,
		"target_conn_id": h.dstConn.ConnID,
		"tables":         []string{"sys_dict"},
		"target_table":   "sys_dict_cloned",
		"include_data":   true,
		"wait_seconds":   0,
	})
	if isErr {
		t.Fatalf("transfer_data(wait_seconds=0) 失败: %s", raw)
	}
	txJobID, _ := txResp["job_id"].(string)
	if txJobID == "" {
		t.Fatalf("transfer_data 未返回 job_id: %s", raw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jResp, jErr, jRaw := callOpsTool(t, h.srv, adminCtx, "manage_jobs", map[string]any{
			"action": "get",
			"job_id": txJobID,
		})
		if jErr {
			t.Fatalf("manage_jobs(get) 失败: %s", jRaw)
		}
		if jResp["status"] == "completed" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	_, isErr, qRaw = callOpsTool(t, h.srv, adminCtx, "run_readonly_sql", map[string]any{
		"conn_id": h.dstConn.ConnID,
		"sql":     "SELECT COUNT(*) AS cnt FROM sys_dict_cloned",
	})
	if isErr || !strings.Contains(qRaw, "2") {
		t.Fatalf("transfer_data 单表改名克隆数据异常: %s", qRaw)
	}

	// 5. manage_backups delete 物理文件与元数据同步清除
	delResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "manage_backups", map[string]any{
		"action":    "delete",
		"backup_id": backupID,
	})
	if isErr || delResp["deleted"] != true {
		t.Fatalf("manage_backups(delete) 失败: %s", raw)
	}
	if _, statErr := os.Stat(bakFilePath); !os.IsNotExist(statErr) {
		t.Fatalf("delete 后受管备份物理文件未被清理: %v", statErr)
	}
}

func TestOpsSourceMaskGateAndCrossTokenIsolationAndProdGuard(t *testing.T) {
	h := newOpsTestHarness(t, false) // 全局只读，完全靠分级令牌授权测试

	// 管理员先在后台为 prod 创建一份明文受管备份（模拟管理员历史遗留备份）与任务
	adminCtx := auth.WithPrincipal(t.Context(), auth.LocalAdminPrincipal("admin"))
	h.srv.allowWrite = true
	prodBakResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "backup_database", map[string]any{
		"conn_id": h.prodConn.ConnID,
	})
	if isErr {
		t.Fatalf("管理员创建 prod 历史备份失败: %s", raw)
	}
	prodBackupID, _ := prodBakResp["backup_id"].(string)
	prodJobID, _ := prodBakResp["job_id"].(string)
	h.srv.allowWrite = false

	// 构造管理员签发的受限策略令牌 1：prod=read_only+mask_sensitive:true，dev/dst=read_write+mask:false
	// 注意：即使签发者是 Admin（IsAdmin() == true），进入策略令牌沙盒后仍须严格拦截两跳洗白！
	maskedTokenCtx := auth.WithPrincipal(t.Context(), auth.Principal{
		UserID:   auth.BuiltinAdminID,
		Username: "admin",
		Role:     storage.RoleAdmin,
		TokenID:  "tok-masked-1",
		TokenPolicy: &storage.APITokenPolicy{
			ScopeMode:     "mcp_only",
			DefaultAccess: "denied",
			ConnPolicies: map[string]storage.ConnAccessPolicy{
				h.prodConn.ConnID: {Level: "read_only", MaskSensitive: true},
				h.devConn.ConnID:  {Level: "read_write", MaskSensitive: false},
				h.dstConn.ConnID:  {Level: "read_write", MaskSensitive: false},
			},
		},
	})

	// 1. 源端脱敏防「两跳洗白」四连拦截：backup / transfer(含数据) / apply_compare_sync(data) / 历史 prod 备份预检与恢复
	_, isErr, raw = callOpsTool(t, h.srv, maskedTokenCtx, "backup_database", map[string]any{
		"conn_id": h.prodConn.ConnID,
	})
	if !isErr || !strings.Contains(raw, "mask_sensitive") {
		t.Fatalf("mask_sensitive 源连接 backup_database 必须被拒绝，实际: %s", raw)
	}

	_, isErr, raw = callOpsTool(t, h.srv, maskedTokenCtx, "transfer_data", map[string]any{
		"source_conn_id": h.prodConn.ConnID,
		"target_conn_id": h.dstConn.ConnID,
		"include_data":   true,
	})
	if !isErr || !strings.Contains(raw, "mask_sensitive") {
		t.Fatalf("mask_sensitive 源连接含数据 transfer_data 必须被拒绝，实际: %s", raw)
	}

	_, isErr, raw = callOpsTool(t, h.srv, maskedTokenCtx, "apply_compare_sync", map[string]any{
		"kind":   "data",
		"source": map[string]any{"conn_id": h.prodConn.ConnID},
		"target": map[string]any{"conn_id": h.dstConn.ConnID},
	})
	if !isErr || !strings.Contains(raw, "mask_sensitive") {
		t.Fatalf("mask_sensitive 源连接 data 同步必须被拒绝，实际: %s", raw)
	}

	_, isErr, raw = callOpsTool(t, h.srv, maskedTokenCtx, "restore_database", map[string]any{
		"backup_id":      prodBackupID,
		"target_conn_id": h.dstConn.ConnID,
	})
	if !isErr || !strings.Contains(raw, "mask_sensitive") {
		t.Fatalf("脱敏令牌恢复管理员历史 prod 明文备份必须被拒绝，实际: %s", raw)
	}

	// 纯结构迁移（include_data=false）与结构比对（kind=schema dry_run）必须允许
	_, isErr, raw = callOpsTool(t, h.srv, maskedTokenCtx, "transfer_data", map[string]any{
		"source_conn_id": h.prodConn.ConnID,
		"target_conn_id": h.dstConn.ConnID,
		"tables":         []string{"sys_user"},
		"target_table":   "sys_user_schema_only",
		"include_data":   false,
	})
	if isErr {
		t.Fatalf("mask_sensitive 源连接纯结构 transfer_data(include_data=false) 应放行，实际: %s", raw)
	}

	// 2. 跨令牌任务与备份隔离：令牌 2 仅授权 dev/dst，prod=denied，绝不可窥探或取消 prod 任务与备份
	deniedProdTokenCtx := auth.WithPrincipal(t.Context(), auth.Principal{
		UserID:   auth.BuiltinAdminID,
		Username: "admin",
		Role:     storage.RoleAdmin,
		TokenID:  "tok-dev-only",
		TokenPolicy: &storage.APITokenPolicy{
			ScopeMode:     "mcp_only",
			DefaultAccess: "denied",
			ConnPolicies: map[string]storage.ConnAccessPolicy{
				h.devConn.ConnID: {Level: "read_write", MaskSensitive: false},
				h.dstConn.ConnID: {Level: "read_write", MaskSensitive: false},
			},
		},
	})
	listJobsResp, isErr, raw := callOpsTool(t, h.srv, deniedProdTokenCtx, "manage_jobs", map[string]any{"action": "list"})
	if isErr || strings.Contains(raw, prodJobID) {
		t.Fatalf("prod=denied 策略令牌（即使由 Admin 签发）绝不可列出 prod 任务 %s: %s", prodJobID, raw)
	}
	_ = listJobsResp
	_, isErr, raw = callOpsTool(t, h.srv, deniedProdTokenCtx, "manage_jobs", map[string]any{
		"action": "get",
		"job_id": prodJobID,
	})
	if !isErr {
		t.Fatalf("prod=denied 策略令牌获取 prod 任务必须被拒绝: %s", raw)
	}
	_, isErr, raw = callOpsTool(t, h.srv, deniedProdTokenCtx, "manage_backups", map[string]any{
		"action":    "inspect",
		"backup_id": prodBackupID,
	})
	if !isErr {
		t.Fatalf("prod=denied 策略令牌预检 prod 备份必须被拒绝: %s", raw)
	}

	// 3. 目标 env_tag=prod 防源/目填反二次确认护栏
	prodWriteTokenCtx := auth.WithPrincipal(t.Context(), auth.Principal{
		UserID:   auth.BuiltinAdminID,
		Username: "admin",
		Role:     storage.RoleAdmin,
		TokenID:  "tok-prod-write",
		TokenPolicy: &storage.APITokenPolicy{
			ScopeMode:     "mcp_only",
			DefaultAccess: "read_write",
			DefaultMask:   false,
		},
	})
	_, isErr, raw = callOpsTool(t, h.srv, prodWriteTokenCtx, "transfer_data", map[string]any{
		"source_conn_id": h.devConn.ConnID,
		"target_conn_id": h.prodConn.ConnID,
		"tables":         []string{"sys_dict"},
		"target_table":   "sys_dict_prod_copy",
		"include_data":   true,
	})
	if !isErr || !strings.Contains(raw, "confirm_prod_write") {
		t.Fatalf("写 prod 目标未传 confirm_prod_write=true 必须被拦截，实际: %s", raw)
	}

	okProdResp, isErr, raw := callOpsTool(t, h.srv, prodWriteTokenCtx, "transfer_data", map[string]any{
		"source_conn_id":     h.devConn.ConnID,
		"target_conn_id":     h.prodConn.ConnID,
		"tables":             []string{"sys_dict"},
		"target_table":       "sys_dict_prod_copy",
		"include_data":       true,
		"confirm_prod_write": true,
	})
	if isErr || okProdResp["status"] != "completed" {
		t.Fatalf("传 confirm_prod_write=true 后应放行成功，实际: %s", raw)
	}

	// 4. 纯只读令牌 tools/list 零新增暴露且 tools/call 直接拒绝
	readOnlyTokenCtx := auth.WithPrincipal(t.Context(), auth.Principal{
		UserID:   auth.BuiltinAdminID,
		Username: "admin",
		Role:     storage.RoleAdmin,
		TokenID:  "tok-ro-only",
		TokenPolicy: &storage.APITokenPolicy{
			ScopeMode:     "mcp_only",
			DefaultAccess: "read_only",
			DefaultMask:   false,
		},
	})
	for _, tool := range h.srv.listToolsForContext(readOnlyTokenCtx) {
		if tool.Name == "backup_database" || tool.Name == "restore_database" || tool.Name == "apply_compare_sync" {
			t.Fatalf("纯只读令牌 tools/list 不应暴露运维写工具 %s", tool.Name)
		}
	}
	_, isErr, _ = callOpsTool(t, h.srv, readOnlyTokenCtx, "backup_database", map[string]any{"conn_id": h.devConn.ConnID})
	if !isErr {
		t.Fatalf("纯只读令牌直接调用 backup_database 必须被拒绝")
	}
}

func TestOpsApplyCompareSyncSchemaAndDataWithPreBackupAndUndo(t *testing.T) {
	h := newOpsTestHarness(t, true)
	adminCtx := auth.WithPrincipal(t.Context(), auth.LocalAdminPrincipal("admin"))

	// 1. schema 同步：dry_run 预览，验证目标多余表 legacy_extra 不会在未传 allow_destructive 时被 DROP
	schResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "apply_compare_sync", map[string]any{
		"kind":    "schema",
		"source":  map[string]any{"conn_id": h.devConn.ConnID},
		"target":  map[string]any{"conn_id": h.dstConn.ConnID},
		"dry_run": true,
	})
	if isErr || schResp["dry_run"] != true {
		t.Fatalf("apply_compare_sync(schema, dry_run) 失败: %s", raw)
	}
	if schResp["planned_count"].(float64) != 0 {
		t.Fatalf("默认未开 allow_destructive 时 planned_count 应为 0，实际: %s", raw)
	}
	skipped, _ := schResp["skipped_destructive"].([]any)
	if len(skipped) != 1 || !strings.Contains(raw, "legacy_extra") {
		t.Fatalf("应把多余表 legacy_extra 放入 skipped_destructive 提示跳过，实际: %s", raw)
	}

	// 2. data 同步开启 include_delete 但未传 allow_destructive 必须被拦截
	_, isErr, raw = callOpsTool(t, h.srv, adminCtx, "apply_compare_sync", map[string]any{
		"kind":           "data",
		"source":         map[string]any{"conn_id": h.devConn.ConnID},
		"target":         map[string]any{"conn_id": h.dstConn.ConnID},
		"tables":         []string{"sys_dict"},
		"include_delete": true,
	})
	if !isErr || !strings.Contains(raw, "allow_destructive") {
		t.Fatalf("data 同步 include_delete=true 未传 allow_destructive 必须被拒绝: %s", raw)
	}

	// 3. data 同步默认模式（INSERT+UPDATE，不删 99 号行，自动前置受管备份 pre_backup_id 并带回 undo_preview_sql）
	dataResp, isErr, raw := callOpsTool(t, h.srv, adminCtx, "apply_compare_sync", map[string]any{
		"kind":   "data",
		"source": map[string]any{"conn_id": h.devConn.ConnID},
		"target": map[string]any{"conn_id": h.dstConn.ConnID},
		"tables": []string{"sys_dict"},
	})
	if isErr || dataResp["status"] != "completed" {
		t.Fatalf("apply_compare_sync(data) 失败: %s", raw)
	}
	preBakID, _ := dataResp["pre_backup_id"].(string)
	if !storage.IsValidManagedBackupID(preBakID) {
		t.Fatalf("data 同步默认应自动生成受管 pre_backup_id，实际: %s", raw)
	}
	undoSQL, _ := dataResp["undo_preview_sql"].(string)
	if strings.TrimSpace(undoSQL) == "" {
		t.Fatalf("data 同步完成后应返回 undo_preview_sql 摘要，实际: %s", raw)
	}

	// 验证目标库：id=1 已更新为“甲”，id=2 已插入“乙”，id=99 因为 include_delete=false 被安全保留！
	_, isErr, qRaw := callOpsTool(t, h.srv, adminCtx, "run_readonly_sql", map[string]any{
		"conn_id": h.dstConn.ConnID,
		"sql":     "SELECT id, label FROM sys_dict ORDER BY id",
	})
	if isErr || !strings.Contains(qRaw, "甲") || !strings.Contains(qRaw, "乙") || !strings.Contains(qRaw, "待保留旧行") {
		t.Fatalf("data 同步结果不符合预期: %s", qRaw)
	}
}
