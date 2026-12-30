package storage

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

const (
	maxMCPAuditRows         = 10000
	mcpAuditPruneEveryCalls = 100
	maxAuditFingerprintLen  = 512
)

var (
	auditSecretClauseRe = regexp.MustCompile(`(?i)\b(IDENTIFIED\s+BY|PASSWORD)\s+(?:VALUES\s+)?(?:'[^']*'|"[^"]*"|\S+)`)
	auditHexLiteralRe   = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
)

// MCPAuditRecord 单条 MCP 工具调用安全审计记录（与 500 条上限的 auth_audit_logs 彻底物理隔离）
type MCPAuditRecord struct {
	ID             string `json:"id"`
	TokenID        string `json:"token_id,omitempty"`
	TokenName      string `json:"token_name,omitempty"`
	ActorUserID    string `json:"actor_user_id,omitempty"`
	ActorUsername  string `json:"actor_username,omitempty"`
	Transport      string `json:"transport"` // http | stdio
	ClientIP       string `json:"client_ip,omitempty"`
	ToolName       string `json:"tool_name"`
	ScopeRequired  string `json:"scope_required,omitempty"`
	ConnID         string `json:"conn_id,omitempty"`
	DatabaseName   string `json:"database_name,omitempty"`
	TargetObject   string `json:"target_object,omitempty"`
	SQLFingerprint string `json:"sql_fingerprint,omitempty"`
	RiskLevel      string `json:"risk_level"` // read | workspace | write | destructive | denied
	Status         string `json:"status"`     // ok | error | denied
	ErrorCode      string `json:"error_code,omitempty"`
	DurationMs     int64  `json:"duration_ms"`
	CreatedAtMs    int64  `json:"created_at_ms"`
}

// MCPAuditFilter MCP 审计查询条件
type MCPAuditFilter struct {
	ActorUserID string // 非管理员强制限定查询本人名下令牌记录
	IncludeAll  bool   // 管理员看全量
	TokenID     string
	ToolName    string
	ConnID      string
	Status      string
	RiskLevel   string
	Query       string
	Limit       int
}

// FingerprintSQL 将 SQL 文本脱敏为安全审计指纹：
// 1. 抹除 PASSWORD / IDENTIFIED BY 后明文凭据；
// 2. 词法级将所有单引号字符串字面量、十六进制常量与独立数字替换为 ?；
// 3. 折叠空白并截断至 512 字节，严禁业务隐私值或密码落入审计表。
func FingerprintSQL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = auditSecretClauseRe.ReplaceAllString(s, "$1 ?")

	var b strings.Builder
	b.Grow(min(len(s), maxAuditFingerprintLen))
	n := len(s)
	inSingle := false
	inLineComment := false
	inBlockComment := false
	prevSpace := false

	writeSpace := func() {
		if !prevSpace && b.Len() > 0 {
			b.WriteByte(' ')
			prevSpace = true
		}
	}

	for i := 0; i < n && b.Len() < maxAuditFingerprintLen+32; i++ {
		ch := s[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				writeSpace()
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < n && s[i+1] == '/' {
				inBlockComment = false
				i++
				writeSpace()
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < n && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			} else if ch == '\\' && i+1 < n {
				i++
			}
			continue
		}

		// 跳过行注释与块注释，防注释中藏匿业务隐私
		if ch == '-' && i+1 < n && s[i+1] == '-' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < n && s[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		// 单引号字面量整体归一化为 ?
		if ch == '\'' {
			inSingle = true
			b.WriteByte('?')
			prevSpace = false
			continue
		}
		// 折叠空白符
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			writeSpace()
			continue
		}
		// 独立数字字面量（非标识符中的数字，如 col1 保持 col1）归一化为 ?
		if ch >= '0' && ch <= '9' {
			prevIsIdent := i > 0 && isIdentRune(rune(s[i-1]))
			if !prevIsIdent {
				j := i + 1
				for j < n && ((s[j] >= '0' && s[j] <= '9') || s[j] == '.' || s[j] == 'x' || s[j] == 'X' ||
					(s[j] >= 'a' && s[j] <= 'f') || (s[j] >= 'A' && s[j] <= 'F')) {
					j++
				}
				if j >= n || !isIdentRune(rune(s[j])) {
					b.WriteByte('?')
					prevSpace = false
					i = j - 1
					continue
				}
			}
		}
		b.WriteByte(ch)
		prevSpace = false
	}

	out := strings.TrimSpace(auditHexLiteralRe.ReplaceAllString(b.String(), "?"))
	if len(out) > maxAuditFingerprintLen {
		out = out[:maxAuditFingerprintLen-3] + "..."
	}
	return out
}

func isIdentRune(r rune) bool {
	return unicode.IsLetter(r) || r == '_' || r == '$'
}

// RecordMCPAudit 写入单条 MCP 工具审计记录，并按 100 次节流执行 10,000 条环形上限清理
func (s *Store) RecordMCPAudit(ctx context.Context, rec MCPAuditRecord) error {
	if s == nil || s.db == nil {
		return nil
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = "maud-" + uuid.NewString()[:12]
	}
	if strings.TrimSpace(rec.Transport) == "" {
		rec.Transport = "http"
	}
	if strings.TrimSpace(rec.RiskLevel) == "" {
		rec.RiskLevel = "read"
	}
	if strings.TrimSpace(rec.Status) == "" {
		rec.Status = "ok"
	}
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = time.Now().UnixMilli()
	}
	if len(rec.SQLFingerprint) > maxAuditFingerprintLen {
		rec.SQLFingerprint = rec.SQLFingerprint[:maxAuditFingerprintLen-3] + "..."
	}
	if len(rec.TargetObject) > 256 {
		rec.TargetObject = rec.TargetObject[:256]
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO mcp_audit_logs (
			id, token_id, token_name, actor_user_id, actor_username, transport, client_ip,
			tool_name, scope_required, conn_id, database_name, target_object, sql_fingerprint,
			risk_level, status, error_code, duration_ms, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		rec.ID, rec.TokenID, rec.TokenName, rec.ActorUserID, rec.ActorUsername, rec.Transport, rec.ClientIP,
		rec.ToolName, rec.ScopeRequired, rec.ConnID, rec.DatabaseName, rec.TargetObject, rec.SQLFingerprint,
		rec.RiskLevel, rec.Status, rec.ErrorCode, rec.DurationMs, rec.CreatedAtMs,
	); err != nil {
		return core.NewError(core.CodeInternal, "记录 MCP 操作审计日志失败", err)
	}

	if s.mcpAuditWrites.Add(1)%mcpAuditPruneEveryCalls == 0 {
		_, _ = s.db.ExecContext(ctx, `
			DELETE FROM mcp_audit_logs
			WHERE id IN (
				SELECT id FROM mcp_audit_logs ORDER BY created_at DESC LIMIT -1 OFFSET ?
			)
		`, maxMCPAuditRows)
	}
	return nil
}

// ListMCPAudits 按多维条件倒序检索 MCP 操作审计日志
func (s *Store) ListMCPAudits(ctx context.Context, filter MCPAuditFilter) ([]MCPAuditRecord, error) {
	if s == nil || s.db == nil {
		return []MCPAuditRecord{}, nil
	}
	limit := filter.Limit
	if limit <= 0 || limit > 300 {
		limit = 100
	}

	var (
		conds []string
		args  []any
	)
	if !filter.IncludeAll && strings.TrimSpace(filter.ActorUserID) != "" {
		conds = append(conds, "actor_user_id = ?")
		args = append(args, strings.TrimSpace(filter.ActorUserID))
	}
	if v := strings.TrimSpace(filter.TokenID); v != "" {
		conds = append(conds, "token_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.ToolName); v != "" {
		conds = append(conds, "tool_name = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.ConnID); v != "" {
		conds = append(conds, "conn_id LIKE ?")
		args = append(args, "%"+v+"%")
	}
	if v := strings.TrimSpace(filter.Status); v != "" {
		conds = append(conds, "status = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.RiskLevel); v != "" {
		conds = append(conds, "risk_level = ?")
		args = append(args, v)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(tool_name LIKE ? OR token_name LIKE ? OR target_object LIKE ? OR sql_fingerprint LIKE ? OR error_code LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	query := `
		SELECT id, token_id, token_name, actor_user_id, actor_username, transport, client_ip,
		       tool_name, scope_required, conn_id, database_name, target_object, sql_fingerprint,
		       risk_level, status, error_code, duration_ms, created_at
		FROM mcp_audit_logs
	`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 MCP 审计日志失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]MCPAuditRecord, 0)
	for rows.Next() {
		var r MCPAuditRecord
		if err := rows.Scan(
			&r.ID, &r.TokenID, &r.TokenName, &r.ActorUserID, &r.ActorUsername, &r.Transport, &r.ClientIP,
			&r.ToolName, &r.ScopeRequired, &r.ConnID, &r.DatabaseName, &r.TargetObject, &r.SQLFingerprint,
			&r.RiskLevel, &r.Status, &r.ErrorCode, &r.DurationMs, &r.CreatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描 MCP 审计记录失败", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
