package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/storage"
)

// effectiveCapabilities 描述当前请求上下文经过 8 大原子 Scope × 可见连接能力快照共同求值后的最终 MCP 能力边界
type effectiveCapabilities struct {
	DBRead           bool
	WorkspaceWrite   bool
	SchemaMigrate    bool
	DBWrite          bool
	OpsBackup        bool
	OpsSync          bool
	DBAControl       bool
	AdminConnections bool
	AllowDestructive bool

	HasReadableConn         bool
	HasUnmaskedReadableConn bool
	HasWritableConn         bool
}

type toolAuditMeta struct {
	Scope string
	Risk  string // read | workspace | write | destructive
}

// 声明式工具安全元表：用于统一审计打标与 Scope 追踪
var mcpToolAuditMeta = map[string]toolAuditMeta{
	// db:read
	"list_connections":           {Scope: storage.ScopeDBRead, Risk: "read"},
	"test_connection":            {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_databases":             {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_schemas":               {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_tables":                {Scope: storage.ScopeDBRead, Risk: "read"},
	"describe_table":             {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_routines":              {Scope: storage.ScopeDBRead, Risk: "read"},
	"get_routine_source":         {Scope: storage.ScopeDBRead, Risk: "read"},
	"run_readonly_sql":           {Scope: storage.ScopeDBRead, Risk: "read"},
	"run_readonly_batch":         {Scope: storage.ScopeDBRead, Risk: "read"},
	"explain_sql":                {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_sync_profiles":         {Scope: storage.ScopeDBRead, Risk: "read"},
	"profile_table":              {Scope: storage.ScopeDBRead, Risk: "read"},
	"sample_entity_graph":        {Scope: storage.ScopeDBRead, Risk: "read"},
	"analyze_column_impact":      {Scope: storage.ScopeDBRead, Risk: "read"},
	"diagnose_sql":               {Scope: storage.ScopeDBRead, Risk: "read"},
	"dba_inspect":                {Scope: storage.ScopeDBRead, Risk: "read"},
	"compare_endpoints":          {Scope: storage.ScopeDBRead, Risk: "read"},
	"search_sql_history":         {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_er_diagrams":           {Scope: storage.ScopeDBRead, Risk: "read"},
	"get_er_diagram":             {Scope: storage.ScopeDBRead, Risk: "read"},
	"export_er_diagram":          {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_er_scenarios":          {Scope: storage.ScopeDBRead, Risk: "read"},
	"infer_er_relations":         {Scope: storage.ScopeDBRead, Risk: "read"},
	"diff_er_with_db":            {Scope: storage.ScopeDBRead, Risk: "read"},
	"diff_er_diagrams":           {Scope: storage.ScopeDBRead, Risk: "read"},
	"audit_er_data_integrity":    {Scope: storage.ScopeDBRead, Risk: "read"},
	"visualize_sql_on_er":        {Scope: storage.ScopeDBRead, Risk: "read"},
	"list_er_revisions":          {Scope: storage.ScopeDBRead, Risk: "read"},
	"export_data_dictionary":     {Scope: storage.ScopeDBRead, Risk: "read"},
	"manage_snippets":            {Scope: storage.ScopeDBRead, Risk: "workspace"},
	"manage_er_column_templates": {Scope: storage.ScopeDBRead, Risk: "workspace"},

	// workspace:write
	"create_er_diagram":    {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"update_er_diagram":    {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"delete_er_diagram":    {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"rollback_er_diagram":  {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"upsert_er_scenarios":  {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"delete_er_scenarios":  {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},
	"record_scenario_diff": {Scope: storage.ScopeWorkspaceWrite, Risk: "workspace"},

	// schema:migrate
	"create_database_or_schema": {Scope: storage.ScopeSchemaMigrate, Risk: "write"},
	"apply_er_ddl":              {Scope: storage.ScopeSchemaMigrate, Risk: "write"},
	"alter_table_schema":        {Scope: storage.ScopeSchemaMigrate, Risk: "write"},
	"compile_routine":           {Scope: storage.ScopeSchemaMigrate, Risk: "write"},

	// db:write
	"execute_sql":             {Scope: storage.ScopeDBWrite, Risk: "write"},
	"test_sql_in_rollback_tx": {Scope: storage.ScopeDBWrite, Risk: "write"},
	"precheck_migration_sql":  {Scope: storage.ScopeDBWrite, Risk: "write"},
	"test_routine":            {Scope: storage.ScopeDBWrite, Risk: "write"},

	// ops:backup
	"backup_database": {Scope: storage.ScopeOpsBackup, Risk: "write"},
	"manage_backups":  {Scope: storage.ScopeOpsBackup, Risk: "write"},
	"manage_jobs":     {Scope: storage.ScopeOpsBackup, Risk: "read"},

	// ops:sync
	"restore_database":   {Scope: storage.ScopeOpsSync, Risk: "destructive"},
	"transfer_data":      {Scope: storage.ScopeOpsSync, Risk: "write"},
	"apply_compare_sync": {Scope: storage.ScopeOpsSync, Risk: "write"},

	// dba:control
	"dba_terminate_session": {Scope: storage.ScopeDBAControl, Risk: "destructive"},

	// admin:connections
	"save_connection": {Scope: storage.ScopeAdminConnections, Risk: "write"},
}

// resolveCapabilities 计算当前上下文的细粒度 8 Scope 权限与可见连接能力快照
func (s *Server) resolveCapabilities(ctx context.Context) effectiveCapabilities {
	if p, ok := auth.PrincipalFromContext(ctx); ok && p.TokenPolicy != nil {
		pol := p.TokenPolicy.Normalize()
		caps := effectiveCapabilities{
			DBRead:           pol.HasScope(storage.ScopeDBRead),
			WorkspaceWrite:   pol.HasScope(storage.ScopeWorkspaceWrite),
			SchemaMigrate:    pol.HasScope(storage.ScopeSchemaMigrate),
			DBWrite:          pol.HasScope(storage.ScopeDBWrite),
			OpsBackup:        pol.HasScope(storage.ScopeOpsBackup),
			OpsSync:          pol.HasScope(storage.ScopeOpsSync),
			DBAControl:       pol.HasScope(storage.ScopeDBAControl),
			AdminConnections: p.IsAdmin() && pol.HasScope(storage.ScopeAdminConnections),
			AllowDestructive: pol.AllowDestructive,
		}
		if s.store != nil {
			if conns, err := s.filteredConnections(ctx); err == nil {
				caps.HasReadableConn = pol.HasAnyReadableConn(conns)
				caps.HasUnmaskedReadableConn = pol.HasAnyUnmaskedReadableConn(conns)
				caps.HasWritableConn = pol.HasAnyConnWriteAccess(conns)
			}
		} else {
			caps.HasReadableConn = pol.DefaultAccess != "denied"
			caps.HasUnmaskedReadableConn = pol.DefaultAccess != "denied" && !pol.DefaultMask
			caps.HasWritableConn = pol.DefaultAccess == "read_write"
		}
		return caps
	}

	// 本地 stdio 或无策略令牌会话：沿用全局 allowWrite / allowERWrite 策略
	w := s.baseAllowWrite(ctx)
	erW := s.baseAllowERWrite(ctx)
	caps := effectiveCapabilities{
		DBRead:                  true,
		WorkspaceWrite:          erW,
		SchemaMigrate:           w,
		DBWrite:                 w,
		OpsBackup:               w,
		OpsSync:                 w,
		DBAControl:              w,
		AdminConnections:        w,
		AllowDestructive:        w,
		HasReadableConn:         true,
		HasUnmaskedReadableConn: true,
		HasWritableConn:         w,
	}
	return caps
}

func (c effectiveCapabilities) hasScope(scope string) bool {
	switch scope {
	case storage.ScopeDBRead:
		return c.DBRead
	case storage.ScopeWorkspaceWrite:
		return c.WorkspaceWrite
	case storage.ScopeSchemaMigrate:
		return c.SchemaMigrate
	case storage.ScopeDBWrite:
		return c.DBWrite
	case storage.ScopeOpsBackup:
		return c.OpsBackup
	case storage.ScopeOpsSync:
		return c.OpsSync
	case storage.ScopeDBAControl:
		return c.DBAControl
	case storage.ScopeAdminConnections:
		return c.AdminConnections
	default:
		return false
	}
}

// requireScope 校验当前请求是否拥有指定原子 Scope（任一满足即可）
func (s *Server) requireScope(ctx context.Context, toolName string, anyOf ...string) error {
	caps := s.resolveCapabilities(ctx)
	for _, sc := range anyOf {
		if caps.hasScope(sc) {
			return nil
		}
	}
	e := core.NewError(core.CodeForbidden, fmt.Sprintf("当前上下文缺少调用 %s 所需的原子权限 Scope (%s)", toolName, strings.Join(anyOf, " 或 ")), nil)
	e.Hint = "可调用 POST <DBSTUDIO_URL>/api/v1/mcp/grant-requests 提交包含该 Scope 的最小权限 JSON 申请单，将返回的极短 approve_url 发给用户在 Web 登录一键确认签发新令牌（或本地 stdio 启动加 --allow-write）"
	return e
}

// checkDestructiveAllowed 检查令牌级硬件破坏锁 AllowDestructive；
// 当策略令牌关闭了 allow_destructive 时，即使 AI 显式传入 allow_destructive=true 亦在服务端一票否决。
func (s *Server) checkDestructiveAllowed(ctx context.Context, actionDesc string) error {
	caps := s.resolveCapabilities(ctx)
	if !caps.AllowDestructive {
		e := core.NewError(core.CodeForbidden, fmt.Sprintf("当前 API 令牌已锁定禁止破坏性操作 (allow_destructive=false)，服务端硬件级拒绝：%s", actionDesc), nil)
		e.Hint = "该限制为令牌级硬锁，无法通过请求参数绕过；确需执行删除/覆盖时，请向用户说明原因并调用 POST <DBSTUDIO_URL>/api/v1/mcp/grant-requests 发起显式审批申请，由管理员在 Web 高危二次确认后签发专用令牌"
		return e
	}
	return nil
}

var (
	deleteStmtPrefixRe = regexp.MustCompile(`(?i)^\s*DELETE\b`)
	whereClauseTokenRe = regexp.MustCompile(`(?i)\bWHERE\b`)
)

// detectDestructiveSQL 识别自由 SQL 中明确的破坏性语句（DROP / TRUNCATE / 无 WHERE 全表 DELETE）
func detectDestructiveSQL(dial core.DialectId, sqlText string) (bool, string) {
	spans := query.SplitSQL(dial, sqlText)
	for _, sp := range spans {
		meta := query.ClassifyStatement(dial, sp.SQL)
		kw := strings.ToUpper(strings.TrimSpace(meta.FirstKeyword))
		switch kw {
		case "DROP":
			return true, "包含高危 DROP 语句"
		case "TRUNCATE":
			return true, "包含高危 TRUNCATE 清表语句"
		case "DELETE":
			if deleteStmtPrefixRe.MatchString(sp.SQL) && !whereClauseTokenRe.MatchString(sp.SQL) {
				return true, "包含无 WHERE 条件的全表 DELETE 语句"
			}
		}
	}
	return false, ""
}

// recordMCPToolAudit 在每次 tools/call 出口记录一条脱敏后的操作审计日志（落盘独立 mcp_audit_logs 表，绝不污染 auth_audit_logs）
func (s *Server) recordMCPToolAudit(ctx context.Context, toolName string, args map[string]any, res CallToolResult, durationMs int64) {
	if s.store == nil {
		return
	}
	meta := mcpToolAuditMeta[toolName]
	if meta.Scope == "" {
		meta.Scope = storage.ScopeDBRead
	}
	if meta.Risk == "" {
		meta.Risk = "read"
	}

	transport := "http"
	if IsStdioContext(ctx) {
		transport = "stdio"
	}

	var tokenID, tokenName, actorUserID, actorUsername, clientIP string
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		tokenID = p.TokenID
		tokenName = p.TokenName
		actorUserID = p.UserID
		actorUsername = p.Username
		clientIP = p.ClientIP
	} else {
		local := auth.LocalAdminPrincipal("mcp-local")
		actorUserID = local.UserID
		actorUsername = local.Username
	}

	connID := extractAuditConnID(args)
	dbName := firstNonEmptyStr(argStr(args, "database"), argStr(args, "target_database"), argStr(args, "source_database"))
	targetObj := extractAuditTargetObject(toolName, args)
	sqlFP := ""
	if rawSQL := firstNonEmptyStr(argStr(args, "sql"), argStr(args, "source")); rawSQL != "" {
		sqlFP = storage.FingerprintSQL(rawSQL)
	}

	status := "ok"
	risk := meta.Risk
	errCode := ""
	if res.IsError {
		status = "error"
		if len(res.Content) > 0 {
			errCode = extractAuditErrorCode(res.Content[0].Text)
			if errCode == string(core.CodeForbidden) || errCode == string(core.CodeUnauthorized) {
				status = "denied"
				if strings.Contains(res.Content[0].Text, "allow_destructive") || strings.Contains(res.Content[0].Text, "破坏性") {
					risk = "destructive"
				} else {
					risk = "denied"
				}
			}
		}
	} else if argBool(args, "allow_destructive") || argBool(args, "drop_if_exists") || argBool(args, "include_delete") {
		risk = "destructive"
	}

	_ = s.store.RecordMCPAudit(context.Background(), storage.MCPAuditRecord{
		TokenID:        tokenID,
		TokenName:      tokenName,
		ActorUserID:    actorUserID,
		ActorUsername:  actorUsername,
		Transport:      transport,
		ClientIP:       clientIP,
		ToolName:       toolName,
		ScopeRequired:  meta.Scope,
		ConnID:         connID,
		DatabaseName:   dbName,
		TargetObject:   targetObj,
		SQLFingerprint: sqlFP,
		RiskLevel:      risk,
		Status:         status,
		ErrorCode:      errCode,
		DurationMs:     durationMs,
		CreatedAtMs:    time.Now().UnixMilli(),
	})
}

func extractAuditConnID(args map[string]any) string {
	if args == nil {
		return ""
	}
	if c := argStr(args, "conn_id"); c != "" {
		return c
	}
	src := argStr(args, "source_conn_id")
	dst := argStr(args, "target_conn_id")
	if src == "" {
		if m, ok := args["source"].(map[string]any); ok {
			src = argStr(m, "conn_id")
		}
	}
	if dst == "" {
		if m, ok := args["target"].(map[string]any); ok {
			dst = argStr(m, "conn_id")
		}
	}
	switch {
	case src != "" && dst != "":
		return src + " -> " + dst
	case dst != "":
		return dst
	default:
		return src
	}
}

func extractAuditTargetObject(toolName string, args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, k := range []string{"table", "name", "diagram_id", "backup_id", "job_id", "pid", "target_table", "title"} {
		if v := argStr(args, k); v != "" {
			return v
		}
	}
	if tbls := argStrSlice(args, "tables"); len(tbls) > 0 {
		if len(tbls) <= 3 {
			return strings.Join(tbls, ",")
		}
		return fmt.Sprintf("%s (+%d)", strings.Join(tbls[:3], ","), len(tbls)-3)
	}
	if act := argStr(args, "action"); act != "" {
		return toolName + ":" + act
	}
	return ""
}

func extractAuditErrorCode(txt string) string {
	var payload struct {
		Error   *core.DbError `json:"error"`
		DBError *core.DbError `json:"db_error"`
		Code    string        `json:"code"`
	}
	if err := json.Unmarshal([]byte(txt), &payload); err == nil {
		if payload.Error != nil && payload.Error.Code != "" {
			return string(payload.Error.Code)
		}
		if payload.DBError != nil && payload.DBError.Code != "" {
			return string(payload.DBError.Code)
		}
		if payload.Code != "" {
			return payload.Code
		}
	}
	return "ERROR"
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
