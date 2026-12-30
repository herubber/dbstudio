package schemaops

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERTableGuardrail 单张表自动提炼出的大白话「防呆红线」条目（源自真实 CHECK、部分唯一索引与列安全语义标签）
type ERTableGuardrail struct {
	Kind       string `json:"kind"` // check | partial_unique | unique | immutable | encrypted
	RuleName   string `json:"rule_name"`
	PlainText  string `json:"plain_text"`
	Expression string `json:"expression,omitempty"`
}

// ERDiagramGuardrailEntry 整张 ER 图汇总的防呆红线清单（用于架构宣讲 Deck 与汇总面板）
type ERDiagramGuardrailEntry struct {
	NodeID     string `json:"node_id"`
	Table      string `json:"table"`
	TableTitle string `json:"table_title"`
	ERTableGuardrail
}

// ERTableHeatBadge 表卡片的真实数据体量与冷热分层角标（纯矢量渲染，零 Emoji 豆腐块）
type ERTableHeatBadge struct {
	Tier     string `json:"tier"`      // large | warm | medium | config | audit | empty
	RowsText string `json:"rows_text"` // 如 66.5万行 / 1行 / 只追加
	Tag      string `json:"tag"`       // 如 大表 / 热点 / 配置 / 审计 / 空表
	Label    string `json:"label"`     // 组合完整角标文案（如 66.5万行·大表）
	Color    string `json:"color"`     // 主色值
}

var (
	reCheckNotEq  = regexp.MustCompile(`(?i)([a-z_][a-z0-9_]*)\s*(?:<>|!=)\s*([a-z_][a-z0-9_]*)`)
	reCheckRange  = regexp.MustCompile(`(?i)([a-z_][a-z0-9_]*(?:end|until|expire|to|max|close)[a-z0-9_]*)\s*(?:>=|>)\s*([a-z_][a-z0-9_]*(?:start|from|begin|min|open)[a-z0-9_]*)`)
	reCheckNonNeg = regexp.MustCompile(`(?i)([a-z_][a-z0-9_]*)\s*(?:>=|>)\s*0\b`)
	reCheckInList = regexp.MustCompile(`(?i)([a-z_][a-z0-9_]*)\s+(?:IN\s*\(|=\s*ANY\s*\()`)
	reCheckLen    = regexp.MustCompile(`(?i)(?:char_length|character_length|length|octet_length)\s*\(\s*([a-z_][a-z0-9_]*)`)
)

// ExtractTableGuardrails 从物理 CHECK 约束、部分唯一索引、联合唯一索引及安全语义列标签提炼大白话「防呆红线」
func ExtractTableGuardrails(ent ERNode) []ERTableGuardrail {
	colLabel := func(col string) string {
		for _, c := range ent.Columns {
			if strings.EqualFold(c.Name, col) && strings.TrimSpace(c.Comment) != "" {
				return BusinessDisplayLabel(c.Comment, c.Name)
			}
		}
		return col
	}

	var out []ERTableGuardrail

	// 1. CHECK 物理检查约束
	for _, ck := range ent.Checks {
		expr := strings.TrimSpace(ck.Expression)
		if expr == "" {
			continue
		}
		plain := translateCheckExpressionPlain(ck.Name, expr, colLabel)
		out = append(out, ERTableGuardrail{
			Kind:       "check",
			RuleName:   defaultIfEmpty(strings.TrimSpace(ck.Name), "CHECK"),
			PlainText:  plain,
			Expression: expr,
		})
	}

	// 2. 部分唯一索引（WHERE 存活防重）与多列业务唯一约束
	for _, idx := range ent.Indexes {
		if !idx.Unique || idx.Primary || len(idx.Columns) == 0 {
			continue
		}
		colsFriendly := make([]string, 0, len(idx.Columns))
		for _, cn := range idx.Columns {
			colsFriendly = append(colsFriendly, ClipDisplayText(colLabel(cn), 12))
		}
		colExpr := strings.Join(colsFriendly, "+")
		if strings.TrimSpace(idx.Where) != "" {
			whereHint := "条件唯一防重"
			wLow := strings.ToLower(idx.Where)
			if strings.Contains(wLow, "is_del") || strings.Contains(wLow, "deleted_at") || strings.Contains(wLow, "del_flag") {
				whereHint = "存活数据防重"
			} else if strings.Contains(wLow, "status") || strings.Contains(wLow, "active") {
				whereHint = "有效态唯一防重"
			}
			out = append(out, ERTableGuardrail{
				Kind:       "partial_unique",
				RuleName:   idx.Name,
				PlainText:  fmt.Sprintf("%s：%s", whereHint, colExpr),
				Expression: fmt.Sprintf("UNIQUE (%s) WHERE %s", strings.Join(idx.Columns, ", "), strings.TrimSpace(idx.Where)),
			})
		} else if len(idx.Columns) >= 2 {
			out = append(out, ERTableGuardrail{
				Kind:       "unique",
				RuleName:   idx.Name,
				PlainText:  fmt.Sprintf("联合唯一防重：%s", colExpr),
				Expression: fmt.Sprintf("UNIQUE (%s)", strings.Join(idx.Columns, ", ")),
			})
		}
	}

	// 3. 安全语义标签提炼（immutable / encrypted 聚合为精炼单条，避免重复刷屏）
	var immCols, encCols []string
	for _, c := range ent.Columns {
		for _, tag := range NormalizeColumnSemanticTags(c.SemanticTags) {
			switch tag {
			case "immutable":
				immCols = append(immCols, ClipDisplayText(colLabel(c.Name), 10))
			case "encrypted":
				encCols = append(encCols, ClipDisplayText(colLabel(c.Name), 10))
			}
		}
	}
	if len(immCols) > 0 {
		shown := immCols
		suffix := ""
		if len(shown) > 2 {
			shown = shown[:2]
			suffix = fmt.Sprintf("等%d列", len(immCols))
		}
		out = append(out, ERTableGuardrail{
			Kind:      "immutable",
			RuleName:  "immutable_guard",
			PlainText: fmt.Sprintf("历史不可篡改：%s%s", strings.Join(shown, "/"), suffix),
		})
	}
	if len(encCols) > 0 {
		shown := encCols
		suffix := ""
		if len(shown) > 2 {
			shown = shown[:2]
			suffix = fmt.Sprintf("等%d列", len(encCols))
		}
		out = append(out, ERTableGuardrail{
			Kind:      "encrypted",
			RuleName:  "cipher_guard",
			PlainText: fmt.Sprintf("敏感密文落盘：%s%s", strings.Join(shown, "/"), suffix),
		})
	}
	return out
}

func translateCheckExpressionPlain(name, expr string, colLabel func(string) string) string {
	lowExpr := strings.ToLower(expr)
	lowName := strings.ToLower(name)

	// 自申自批 / 两列禁止相等防呆
	if m := reCheckNotEq.FindStringSubmatch(expr); len(m) == 3 {
		a, b := m[1], m[2]
		abLow := strings.ToLower(a + "_" + b + "_" + name)
		if (strings.Contains(abLow, "approv") || strings.Contains(abLow, "audit") || strings.Contains(abLow, "review")) &&
			(strings.Contains(abLow, "applic") || strings.Contains(abLow, "submit") || strings.Contains(abLow, "creat") || strings.Contains(abLow, "request")) {
			return fmt.Sprintf("禁止自申自批（%s ≠ %s）", ClipDisplayText(colLabel(a), 10), ClipDisplayText(colLabel(b), 10))
		}
		if strings.Contains(abLow, "parent") || strings.Contains(abLow, "source") || strings.Contains(abLow, "target") {
			return fmt.Sprintf("禁止自引用循环（%s ≠ %s）", ClipDisplayText(colLabel(a), 10), ClipDisplayText(colLabel(b), 10))
		}
		return fmt.Sprintf("防同值冲突（%s ≠ %s）", ClipDisplayText(colLabel(a), 10), ClipDisplayText(colLabel(b), 10))
	}

	// 时间窗 / 区间防倒挂
	if m := reCheckRange.FindStringSubmatch(expr); len(m) == 3 {
		return fmt.Sprintf("时间窗防倒挂（%s ≥ %s）", ClipDisplayText(colLabel(m[1]), 10), ClipDisplayText(colLabel(m[2]), 10))
	}

	// 白名单枚举约束
	if m := reCheckInList.FindStringSubmatch(expr); len(m) == 2 {
		return fmt.Sprintf("取值白名单强校验：%s", ClipDisplayText(colLabel(m[1]), 14))
	}

	// 长度/格式约束
	if m := reCheckLen.FindStringSubmatch(expr); len(m) == 2 {
		return fmt.Sprintf("编码/长度格式校验：%s", ClipDisplayText(colLabel(m[1]), 14))
	}
	if strings.Contains(lowExpr, "~") || strings.Contains(lowExpr, "similar to") {
		return fmt.Sprintf("正则格式硬校验（%s）", ClipDisplayText(defaultIfEmpty(name, expr), 18))
	}

	// 数值防负
	if m := reCheckNonNeg.FindStringSubmatch(expr); len(m) == 2 {
		return fmt.Sprintf("防非法负数：%s ≥ 0", ClipDisplayText(colLabel(m[1]), 14))
	}

	// 常见语义约束名兜底
	if strings.Contains(lowName, "self") {
		return "禁止自操作防呆：" + ClipDisplayText(expr, 24)
	}
	if strings.Contains(lowName, "window") || strings.Contains(lowName, "time") || strings.Contains(lowName, "date") {
		return "有效期区间校验：" + ClipDisplayText(expr, 24)
	}
	return "业务规则硬约束：" + ClipDisplayText(strings.Trim(expr, "() "), 26)
}

// CollectDiagramGuardrails 汇总整张 ER 图的全部防呆红线清单（按 CHECK > 部分唯一 > 联合唯一 > 不可变 > 密文排序）
func CollectDiagramGuardrails(payload SavedERPayload) []ERDiagramGuardrailEntry {
	priority := map[string]int{
		"check":          1,
		"partial_unique": 2,
		"unique":         3,
		"immutable":      4,
		"encrypted":      5,
	}
	var all []ERDiagramGuardrailEntry
	for _, n := range payload.Nodes {
		gs := ExtractTableGuardrails(n.Entity)
		for _, g := range gs {
			all = append(all, ERDiagramGuardrailEntry{
				NodeID:           n.ID,
				Table:            n.Entity.Table,
				TableTitle:       BusinessDisplayLabel(n.Entity.Comment, n.Entity.Table),
				ERTableGuardrail: g,
			})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		pi, pj := priority[all[i].Kind], priority[all[j].Kind]
		if pi != pj {
			return pi < pj
		}
		if all[i].Table != all[j].Table {
			return all[i].Table < all[j].Table
		}
		return all[i].RuleName < all[j].RuleName
	})
	return all
}

// FormatRowCountChinese 将行数格式化为易读中文体量文本（如 66.5万行、1.2亿行、328行）
func FormatRowCountChinese(n int64) string {
	if n < 0 {
		n = 0
	}
	if n >= 100000000 {
		return fmt.Sprintf("%.1f亿行", float64(n)/100000000.0)
	}
	if n >= 10000 {
		v := float64(n) / 10000.0
		if v >= 100 {
			return fmt.Sprintf("%.0f万行", v)
		}
		return fmt.Sprintf("%.1f万行", v)
	}
	return fmt.Sprintf("%d行", n)
}

func isAuditAppendOnlyTable(ent ERNode) bool {
	nameLow := strings.ToLower(strings.TrimSpace(ent.Table))
	cmt := strings.TrimSpace(ent.Comment)
	if strings.Contains(nameLow, "audit") ||
		strings.Contains(nameLow, "_log") ||
		strings.HasPrefix(nameLow, "log_") ||
		strings.Contains(nameLow, "oper_log") ||
		strings.Contains(nameLow, "login_log") ||
		strings.Contains(nameLow, "event_log") ||
		strings.Contains(nameLow, "_history") ||
		strings.Contains(nameLow, "_trace") {
		return true
	}
	if strings.Contains(cmt, "审计") || strings.Contains(cmt, "只追加") || strings.Contains(cmt, "日志表") {
		return true
	}
	return false
}

// ComputeTableHeatBadge 根据表目录估算行数与表特征计算冷热体量角标（零 Emoji，纯矢量文本配色）
func ComputeTableHeatBadge(ent ERNode) *ERTableHeatBadge {
	isAudit := isAuditAppendOnlyTable(ent)
	if ent.EstimatedRows == nil {
		if isAudit {
			return &ERTableHeatBadge{
				Tier:     "audit",
				RowsText: "只追加",
				Tag:      "审计",
				Label:    "只追加·审计",
				Color:    "#a855f7",
			}
		}
		return nil
	}
	rows := *ent.EstimatedRows
	if rows < 0 {
		rows = 0
	}
	rowsTxt := FormatRowCountChinese(rows)
	if isAudit {
		lbl := rowsTxt + "·审计"
		if rows == 0 {
			lbl = "只追加·审计"
		}
		return &ERTableHeatBadge{
			Tier:     "audit",
			RowsText: rowsTxt,
			Tag:      "审计",
			Label:    lbl,
			Color:    "#a855f7",
		}
	}
	switch {
	case rows >= 100000:
		return &ERTableHeatBadge{
			Tier:     "large",
			RowsText: rowsTxt,
			Tag:      "大表",
			Label:    rowsTxt + "·大表",
			Color:    "#ef4444",
		}
	case rows >= 10000:
		return &ERTableHeatBadge{
			Tier:     "warm",
			RowsText: rowsTxt,
			Tag:      "热点",
			Label:    rowsTxt + "·热点",
			Color:    "#f59e0b",
		}
	case rows > 0 && rows <= 50:
		return &ERTableHeatBadge{
			Tier:     "config",
			RowsText: rowsTxt,
			Tag:      "配置",
			Label:    rowsTxt + "·配置",
			Color:    "#06b6d4",
		}
	case rows == 0:
		return &ERTableHeatBadge{
			Tier:     "empty",
			RowsText: "0行",
			Tag:      "空表",
			Label:    "0行·空表",
			Color:    "#64748b",
		}
	default:
		return &ERTableHeatBadge{
			Tier:     "medium",
			RowsText: rowsTxt,
			Tag:      "",
			Label:    rowsTxt,
			Color:    "#3b82f6",
		}
	}
}

// EnrichPayloadRowCounts 按需从真库系统目录批量回填画布实表的估算行数（仅读 pg_class.reltuples / TABLE_ROWS 等目录元数据，零全表 COUNT(*) 风险）
func (s *Service) EnrichPayloadRowCounts(
	ctx context.Context,
	rec storage.SavedERDiagram,
	payload *SavedERPayload,
	access storage.ERDiagramAccessContext,
) int {
	if s == nil || s.sessions == nil || s.catalog == nil || payload == nil || len(payload.Nodes) == 0 {
		return 0
	}
	type scopeKey struct {
		connID   string
		database string
		schema   string
	}
	byScope := make(map[scopeKey][]int)
	for i, n := range payload.Nodes {
		if n.Entity.IsDraft {
			continue
		}
		cid, db, _ := EffectiveNodeScope(n.Entity, rec.ConnID, rec.Database, rec.Driver)
		if cid == "" {
			continue
		}
		if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
			if _, ok := access.AllowedConnIDs[cid]; !ok {
				continue
			}
		}
		if s.store != nil {
			if okAcc, err := s.store.CanUserAccessConnection(ctx, cid, access.UserID, access.IncludeAll); err != nil || !okAcc {
				continue
			}
		}
		sch := strings.TrimSpace(n.Entity.Schema)
		if sch == "" {
			sch = strings.TrimSpace(rec.Schema)
		}
		k := scopeKey{connID: cid, database: db, schema: sch}
		byScope[k] = append(byScope[k], i)
	}
	if len(byScope) == 0 {
		return 0
	}

	tCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	updated := 0
	for sk, idxs := range byScope {
		openRes, err := s.sessions.Open(tCtx, session.OpenOptions{
			ConnID:   sk.connID,
			Database: sk.database,
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			continue
		}
		summaries, listErr := s.catalog.ListTables(tCtx, openRes.SessionID, sk.schema)
		estByLower := make(map[string]int64, len(summaries))
		if listErr == nil {
			for _, ts := range summaries {
				if ts.EstimatedRows != nil {
					estByLower[strings.ToLower(ts.Name)] = *ts.EstimatedRows
				}
			}
		}

		// SQLite 的 sqlite_master 不保存 reltuples，在表数不多时用有界 LIMIT 100001 子查询快速估算
		if openRes.Dialect.Family() == core.FamilySQLite && len(estByLower) == 0 {
			_ = s.sessions.WithConn(tCtx, openRes.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
				for _, idx := range idxs {
					tbl := payload.Nodes[idx].Entity.Table
					q := fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 FROM %s LIMIT 100001)", dialect.QuoteIdent(tbl, meta.Dialect, core.QuoteAuto))
					cur, qErr := conn.Query(tCtx, q)
					if qErr != nil {
						continue
					}
					rows, _, nErr := cur.NextChunk(tCtx, 1)
					_ = cur.Close()
					if nErr == nil && len(rows) > 0 && len(rows[0]) > 0 {
						if cnt, pErr := strconv.ParseInt(strings.TrimSpace(rows[0][0].DisplayString()), 10, 64); pErr == nil {
							estByLower[strings.ToLower(tbl)] = cnt
						}
					}
				}
				return nil
			})
		}

		s.sessions.Close(context.Background(), openRes.SessionID)

		for _, idx := range idxs {
			tblLow := strings.ToLower(strings.TrimSpace(payload.Nodes[idx].Entity.Table))
			if v, ok := estByLower[tblLow]; ok {
				cp := v
				payload.Nodes[idx].Entity.EstimatedRows = &cp
				updated++
			}
		}
	}
	return updated
}
