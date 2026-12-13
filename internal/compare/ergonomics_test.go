package compare

import (
	"strings"
	"testing"
	"time"

	"dbstudio/internal/core"
	"dbstudio/internal/storage"
)

// TestTemporalTZModes_AssumeTZAndWallClock 验证跨库无时区 vs 有时区时间比对策略（utc_instant / assume_tz / wall_clock）
func TestTemporalTZModes_AssumeTZAndWallClock(t *testing.T) {
	// 场景：源库 MSSQL datetime2 无时区字面量 "2026-12-03 10:00:00"，目标库 Kingbase timestamptz 带 +08:00
	srcVal := core.TemporalValueOf("2026-12-03 10:00:00.1234567", "datetime", 0)
	dstVal := core.TemporalValueOf("2026-12-03 10:00:00.123457+08:00", "timestamptz", 0)

	// 1. 默认 utc_instant：无时区按 UTC 解析，必然暴露 8 小时时区差，且诊断器应识别为 tz_offset
	if valuesEqualWithOptions(srcVal, dstVal, CompareOptions{}) {
		t.Fatalf("默认 utc_instant 模式下，无时区与 +08:00 不应直接判等")
	}
	if reason := diagnoseCellDiffReason(srcVal, dstVal, CompareOptions{}); reason != "tz_offset" {
		t.Fatalf("预期诊断原因为 tz_offset，实际为 %q", reason)
	}

	// 2. assume_tz (+08:00)：无时区按 +08:00 解释，微秒四舍五入后完全等价
	assumeOpts := CompareOptions{
		TemporalTZMode: "assume_tz",
		NaiveTimezone:  "+08:00",
	}
	if !valuesEqualWithOptions(srcVal, dstVal, assumeOpts) {
		t.Fatalf("assume_tz(+08:00) 应消除无时区与 +08:00 的 8 小时假差异")
	}
	// 同时验证 IANA 别名（Asia/Shanghai）与目标端转为 UTC 表达 "2026-12-03T02:00:00.123457Z"
	dstUTC := core.TemporalValueOf("2026-12-03T02:00:00.123457Z", "timestamptz", 0)
	if !valuesEqualWithOptions(srcVal, dstUTC, CompareOptions{
		TemporalTZMode: "assume_tz",
		NaiveTimezone:  "Asia/Shanghai",
	}) {
		t.Fatalf("assume_tz(Asia/Shanghai) 应将无时区 10:00 与 UTC 02:00Z 判为等价")
	}

	// 3. wall_clock：忽略双方时区偏移，仅比对本地墙钟日历时间
	srcZ := core.TemporalValueOf("2026-12-03T10:00:00Z", "timestamptz", 0)
	dstPlus8 := core.TemporalValueOf("2026-12-03 10:00:00+08:00", "timestamptz", 0)
	if !valuesEqualWithOptions(srcZ, dstPlus8, CompareOptions{TemporalTZMode: "wall_clock"}) {
		t.Fatalf("wall_clock 模式下相同墙钟字面时间应判为等价")
	}
}

// TestCompareData_ColumnDiffStatsAndRuleWarnings 验证全量差异列聚合归因与后端防呆告警（无效忽略列近似建议 + 主键不可忽略）
func TestCompareData_ColumnDiffStatsAndRuleWarnings(t *testing.T) {
	h := newTestCompareHarness(t)
	srcID := h.addSQLiteDB(t, "erg_src",
		`CREATE TABLE items (
			id INTEGER PRIMARY KEY,
			code TEXT,
			note TEXT,
			filepath TEXT,
			body TEXT,
			src_only_col TEXT
		)`,
		`INSERT INTO items VALUES (1, 'A01   ', '', 'a\b\c.txt', 'line1' || char(13) || char(10) || 'line2', 'x')`,
		`INSERT INTO items VALUES (2, 'A02   ', '', 'd\e.txt', 'hello', 'y')`,
	)
	dstID := h.addSQLiteDB(t, "erg_dst",
		`CREATE TABLE items (
			id INTEGER PRIMARY KEY,
			code TEXT,
			note TEXT,
			filepath TEXT,
			body TEXT,
			dst_only_col TEXT
		)`,
		`INSERT INTO items VALUES (1, 'A01', NULL, 'a/b/c.txt', 'line1' || char(10) || 'line2', 'z')`,
		`INSERT INTO items VALUES (2, 'A02', NULL, 'd/e.txt', 'hello', 'w')`,
	)

	rep, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []string{"items"},
		TableRules: []TableSyncRule{
			{
				Table: "items",
				// 故意填：主键 id（应告警不可忽略）、拼错的 cod（应建议 code）、单端列 src_only_col
				IgnoreColumns: []string{"id", "cod", "src_only_col"},
			},
		},
	})
	if err != nil {
		t.Fatalf("CompareData 失败: %v", err)
	}
	if len(rep.Tables) != 1 {
		t.Fatalf("预期 1 张表，实际 %d", len(rep.Tables))
	}
	tb := rep.Tables[0]

	// 1. 校验 RuleWarnings 完整捕捉三类配置失误
	warnJoined := strings.Join(tb.RuleWarnings, " | ")
	if !strings.Contains(warnJoined, `忽略列 "id" 为当前匹配键`) {
		t.Errorf("缺少主键不可忽略告警，实际: %v", tb.RuleWarnings)
	}
	if !strings.Contains(warnJoined, `是否指 "code"`) {
		t.Errorf("缺少拼写近似列名建议，实际: %v", tb.RuleWarnings)
	}
	if !strings.Contains(warnJoined, `仅源端存在`) {
		t.Errorf("缺少单端列告警，实际: %v", tb.RuleWarnings)
	}

	// 2. 校验 ColumnDiffStats 聚合归因精准识别 trailing_spaces / empty_vs_null / separator_diff / line_endings
	statMap := make(map[string]ColumnDiffStat, len(tb.ColumnDiffStats))
	for _, st := range tb.ColumnDiffStats {
		statMap[st.Column] = st
	}
	expect := map[string]struct {
		count  int64
		reason string
	}{
		"code":     {2, "trailing_spaces"},
		"note":     {2, "empty_vs_null"},
		"filepath": {2, "separator_diff"},
		"body":     {1, "line_endings"},
	}
	for col, want := range expect {
		got, ok := statMap[col]
		if !ok {
			t.Errorf("ColumnDiffStats 缺少列 %s", col)
			continue
		}
		if got.DiffCount != want.count || got.TopReason != want.reason {
			t.Errorf("列 %s 归因不符: got=(count=%d, reason=%q), want=(count=%d, reason=%q)",
				col, got.DiffCount, got.TopReason, want.count, want.reason)
		}
	}
}

// TestInspectCompareTables_UnifiedDB 验证批量自省双端列元数据、单端列差异、时间列、外键层级与缓存
func TestInspectCompareTables_UnifiedDB(t *testing.T) {
	h := newTestCompareHarness(t)
	srcID := h.addSQLiteDB(t, "insp_src",
		`CREATE TABLE parent_org (
			Id INTEGER PRIMARY KEY,
			ParentId INTEGER REFERENCES parent_org(Id),
			CreatedTime DATETIME,
			SrcExtra TEXT
		)`,
		`CREATE TABLE child_emp (
			EmpId INTEGER PRIMARY KEY,
			OrgId INTEGER REFERENCES parent_org(Id),
			UpdatedAt TIMESTAMP
		)`,
	)
	dstID := h.addSQLiteDB(t, "insp_dst",
		`CREATE TABLE parent_org (
			Id INTEGER PRIMARY KEY,
			ParentId INTEGER REFERENCES parent_org(Id),
			CreatedTime DATETIME,
			DstExtra TEXT
		)`,
		`CREATE TABLE child_emp (
			EmpId INTEGER PRIMARY KEY,
			OrgId INTEGER REFERENCES parent_org(Id),
			UpdatedAt TIMESTAMP
		)`,
	)

	res, err := h.cmp.InspectCompareTables(h.ctx, InspectCompareTablesRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
	})
	if err != nil {
		t.Fatalf("InspectCompareTables 失败: %v", err)
	}
	if res.SourceDialect.QuoteStyle == "" || res.TargetDialect.QuoteStyle == "" {
		t.Fatalf("应返回双端方言引号规格: %+v / %+v", res.SourceDialect, res.TargetDialect)
	}
	byName := make(map[string]CompareTableMeta, len(res.Tables))
	for _, tb := range res.Tables {
		byName[strings.ToLower(tb.Table)] = tb
	}
	org, ok := byName["parent_org"]
	if !ok {
		t.Fatalf("未返回 parent_org 元数据")
	}
	if !org.HasSelfFK || org.FKLevel != 0 {
		t.Errorf("parent_org 应识别自引用且层级为 0，实际 hasSelfFK=%v fkLevel=%d", org.HasSelfFK, org.FKLevel)
	}
	if org.CommonCount != 3 || org.SourceOnlyCount != 1 || org.TargetOnlyCount != 1 {
		t.Errorf("parent_org 列分布不符: common=%d srcOnly=%d dstOnly=%d", org.CommonCount, org.SourceOnlyCount, org.TargetOnlyCount)
	}
	if len(org.TemporalColumns) != 1 || org.TemporalColumns[0] != "CreatedTime" {
		t.Errorf("parent_org 应识别时间列 CreatedTime，实际 %v", org.TemporalColumns)
	}

	emp, ok := byName["child_emp"]
	if !ok {
		t.Fatalf("未返回 child_emp 元数据")
	}
	if emp.FKLevel != 1 {
		t.Errorf("child_emp 依赖 parent_org，外键层级应为 1，实际 %d", emp.FKLevel)
	}
}

// TestValidateWhere_ZeroRowAndCountAndSafety 验证 WHERE 预检（0 行扫描、可选 COUNT、占位符替换、防注入与多方言探针）
func TestValidateWhere_ZeroRowAndCountAndSafety(t *testing.T) {
	h := newTestCompareHarness(t)
	srcID := h.addSQLiteDB(t, "vw_src",
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, updated_at TEXT, status TEXT)`,
		`INSERT INTO orders VALUES (1, '2026-12-01 08:00:00', 'paid')`,
		`INSERT INTO orders VALUES (2, '2026-12-10 12:00:00', 'paid')`,
		`INSERT INTO orders VALUES (3, '2026-12-12 09:00:00', 'pending')`,
	)

	// 1. 多方言 0 行探针 SQL 断言（含 MSSQL TOP 0、PG LIMIT 0、Oracle/DM8 ROWNUM = 0）
	if sql := buildZeroRowWhereProbeSQL(core.DialectSQLServer, "dbo", "Orders", "UpdateTime >= '2026-01-01'"); !strings.Contains(sql, "SELECT TOP 0 1") {
		t.Errorf("MSSQL 0 行探针应使用 TOP 0: %s", sql)
	}
	if sql := buildZeroRowWhereProbeSQL(core.DialectKingbase, "public", "Orders", `"UpdateTime" >= '2026-01-01'`); !strings.HasSuffix(sql, "LIMIT 0") {
		t.Errorf("Kingbase 0 行探针应使用 LIMIT 0: %s", sql)
	}
	if sql := buildZeroRowWhereProbeSQL(core.DialectDM, "SYSDBA", "ORDERS", "UPDATED_AT >= '2026-01-01'"); !strings.Contains(sql, "AND ROWNUM = 0") {
		t.Errorf("DM8 0 行探针应使用 AND ROWNUM = 0: %s", sql)
	}

	// 2. 真库 0 行扫描 + 占位符替换 + 错误列名 + 注入拦截
	res, err := h.cmp.ValidateWhere(h.ctx, ValidateWhereRequest{
		Source:    EndpointRef{Kind: "database", ConnID: srcID},
		SinceExpr: "2026-12-05 00:00:00",
		Items: []ValidateWhereItem{
			{Table: "orders", SourceWhere: "updated_at >= '{{since}}' AND status = 'paid'"},
			{Table: "orders", SourceWhere: "non_existent_col = 1"},
			{Table: "orders", SourceWhere: "1=1; DROP TABLE orders"},
		},
		CountMatches: true,
	})
	if err != nil {
		t.Fatalf("ValidateWhere 调用失败: %v", err)
	}
	if len(res.Results) != 3 {
		t.Fatalf("预期 3 条结果，实际 %d", len(res.Results))
	}
	if !res.Results[0].Source.Valid {
		t.Fatalf("合法条件应验证通过: %+v", res.Results[0].Source)
	}
	if res.Results[0].Source.MatchedRows == nil || *res.Results[0].Source.MatchedRows != 1 {
		t.Fatalf("预期命中 1 行，实际 %v", res.Results[0].Source.MatchedRows)
	}
	if res.Results[1].Source.Valid || res.Results[1].Source.Error == "" {
		t.Fatalf("不存在的列应预检失败: %+v", res.Results[1].Source)
	}
	if res.Results[2].Source.Valid || res.Results[2].Source.Error == "" {
		t.Fatalf("含分号的 SQL 注入应被安全拦截: %+v", res.Results[2].Source)
	}
}

// TestSyncProfileWatermark_PlaceholderAndAutoUpdate 验证高水位线存储、{{last_sync_at}} 解析与同步成功自动回写闭环
func TestSyncProfileWatermark_PlaceholderAndAutoUpdate(t *testing.T) {
	h := newTestCompareHarness(t)
	srcID := h.addSQLiteDB(t, "wm_src",
		`CREATE TABLE logs (id INTEGER PRIMARY KEY, created_at TEXT, msg TEXT)`,
		`INSERT INTO logs VALUES (1, '2026-12-01 00:00:00', 'old')`,
		`INSERT INTO logs VALUES (2, '2026-12-10 10:00:00', 'new')`,
	)
	dstID := h.addSQLiteDB(t, "wm_dst",
		`CREATE TABLE logs (id INTEGER PRIMARY KEY, created_at TEXT, msg TEXT)`,
		`INSERT INTO logs VALUES (1, '2026-12-01 00:00:00', 'old')`,
	)

	// 1. 新建方案并验证无水位线且无 --since 时应给出清晰报错
	prof, err := h.store.SaveSyncProfile(h.ctx, storage.SyncProfileRecord{
		Name:       "水位线方案",
		ConfigJSON: `{"source":{"kind":"database","conn_id":"` + srcID + `"},"target":{"kind":"database","conn_id":"` + dstID + `"},"table_rules":[{"table":"logs","sync_mode":"upsert","source_where":"created_at >= '{{last_sync_at}}'"}]}`,
	})
	if err != nil {
		t.Fatalf("保存方案失败: %v", err)
	}
	if _, _, err := ParseSyncProfileConfigWithWatermark(prof.ConfigJSON, nil, "", 0, time.Now()); err == nil {
		t.Fatalf("首次无水位线且无 --since 时，{{last_sync_at}} 应明确报错提醒")
	}

	// 2. 设置初始水位线，验证普通更新方案配置时自动保留原水位线不被误清零
	initWM := time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local).UnixMilli()
	if err := h.store.UpdateSyncProfileWatermark(h.ctx, prof.ID, initWM); err != nil {
		t.Fatalf("更新水位线失败: %v", err)
	}
	savedAgain, err := h.store.SaveSyncProfile(h.ctx, storage.SyncProfileRecord{
		ID:         prof.ID,
		Name:       "水位线方案-改名",
		ConfigJSON: prof.ConfigJSON,
	})
	if err != nil || savedAgain.LastSyncAtMs != initWM {
		t.Fatalf("更新方案配置不应清零原水位线: got=%d want=%d err=%v", savedAgain.LastSyncAtMs, initWM, err)
	}

	// 3. 运行带 ProfileID 的流式同步，验证成功完成后自动推进水位线至当前启动时刻
	req, _, err := ParseSyncProfileConfigWithWatermark(savedAgain.ConfigJSON, nil, "", savedAgain.LastSyncAtMs, time.Now())
	if err != nil {
		t.Fatalf("解析带水位线方案失败: %v", err)
	}
	req.ProfileID = savedAgain.ID
	jobRec, err := h.cmp.RunDataSyncBlocking(h.ctx, req)
	if err != nil {
		t.Fatalf("执行增量同步失败: %v", err)
	}
	if jobRec.AuditSummary == nil || jobRec.AuditSummary.TotalInserted != 1 {
		t.Fatalf("预期增量新增 1 行，实际 %+v", jobRec.AuditSummary)
	}
	after, err := h.store.GetSyncProfile(h.ctx, savedAgain.ID)
	if err != nil {
		t.Fatalf("回读方案失败: %v", err)
	}
	if after.LastSyncAtMs <= initWM {
		t.Fatalf("同步成功后应自动推进水位线: before=%d after=%d", initWM, after.LastSyncAtMs)
	}
}
