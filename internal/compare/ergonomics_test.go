package compare

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/storage"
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

// TestTemporalOffsetToleranceAndOverrides 验证固定偏移、误差范围、单表/单列精细覆盖、tz_shifted 归因与 time_shift 列变换
func TestTemporalOffsetToleranceAndOverrides(t *testing.T) {
	// 1. 复现用户真实样本：双端均为 +08 时区但真实相差 -8 小时（历史双重时区扣减）
	srcVal := core.TemporalValueOf("2021-11-19T15:51:09.0454242+08:00", "datetimeoffset", 0)
	dstVal := core.TemporalValueOf("2021-11-19 07:51:09.045424+08", "timestamptz", 0)

	diag := diagnoseCellDiffDetail(srcVal, dstVal, CompareOptions{})
	if diag.reason != "tz_shifted" || diag.suggestedOffsetMin != -480 {
		t.Fatalf("预期归因为 tz_shifted 且建议偏移 -480 分钟，实际: %+v", diag)
	}

	// 2. 精确固定偏移 -480m：差整 8h 判等，差 7h59m 或 10s 仍精准判不等
	if !valuesEqualWithOptions(srcVal, dstVal, CompareOptions{TemporalOffsetMinutes: -480}) {
		t.Fatalf("固定偏移 -480 分钟应使 15:51+08 与 07:51+08 判等")
	}
	dstOff10s := core.TemporalValueOf("2021-11-19 07:51:19.045424+08", "timestamptz", 0)
	if valuesEqualWithOptions(srcVal, dstOff10s, CompareOptions{TemporalOffsetMinutes: -480}) {
		t.Fatalf("固定偏移 -480 分钟不应掩盖额外 10 秒的真实修改")
	}

	// 3. 误差范围 ±5s 与偏移叠加：差 3s 判等，差 10s 判不等
	dstDrift3s := core.TemporalValueOf("2021-11-19 07:51:12.045424+08", "timestamptz", 0)
	if !valuesEqualWithOptions(srcVal, dstDrift3s, CompareOptions{
		TemporalOffsetMinutes:    -480,
		TemporalToleranceSeconds: 5,
	}) {
		t.Fatalf("-8h 偏移叠加 ±5s 误差范围应允许 3 秒抖动")
	}
	if valuesEqualWithOptions(srcVal, dstOff10s, CompareOptions{
		TemporalOffsetMinutes:    -480,
		TemporalToleranceSeconds: 5,
	}) {
		t.Fatalf("±5s 误差范围不应允许 10 秒偏差")
	}

	// 4. 单表/单列精细覆盖优先级：表 A 的 CreateTime 按 -480m，同表 SyncTime 按 ±5s，互不干扰
	offNeg8h := -480
	tol5s := 5
	globalOpts := CompareOptions{
		TemporalOverrides: []TemporalColumnRule{
			{Table: "orders", Column: "CreateTime", OffsetMinutes: &offNeg8h},
			{Table: "*", Column: "SyncTime", ToleranceSeconds: &tol5s},
		},
	}
	colOpts := resolveColumnCompareOptions(globalOpts, "Orders", []string{"Id", "CreateTime", "SyncTime", "OtherTime"})
	if colOpts[1].TemporalOffsetMinutes != -480 || colOpts[1].TemporalToleranceSeconds != 0 {
		t.Fatalf("CreateTime 覆盖解析异常: %+v", colOpts[1])
	}
	if colOpts[2].TemporalToleranceSeconds != 5 || colOpts[2].TemporalOffsetMinutes != 0 {
		t.Fatalf("SyncTime 覆盖解析异常: %+v", colOpts[2])
	}
	if colOpts[3].TemporalOffsetMinutes != 0 || colOpts[3].TemporalToleranceSeconds != 0 {
		t.Fatalf("未匹配列应继承全局零值: %+v", colOpts[3])
	}

	// 5. 显式写入变换原语 time_shift（与比对消噪解耦）
	tx, err := pipeline.CompileRowTransforms("orders", []string{"CreateTime"}, []pipeline.ColumnTransformRule{
		{Table: "orders", Column: "CreateTime", Op: "time_shift", To: "-8h"},
	})
	if err != nil {
		t.Fatalf("编译 time_shift 规则失败: %v", err)
	}
	shiftedRow := tx.ApplyRow([]core.Value{srcVal})
	if !valuesEqualWithOptions(shiftedRow[0], dstVal, CompareOptions{}) {
		t.Fatalf("time_shift(-8h) 输出应与目标 07:51+08 一致，实际: %+v", shiftedRow[0])
	}
}

// TestDBBak_MultiCompressionModes 验证 .dbbak 四档压缩（zstd / zstd_best / gzip / none）往返无损与预检统计
func TestDBBak_MultiCompressionModes(t *testing.T) {
	h := newTestCompareHarness(t)
	dbID := h.addSQLiteDB(t, "comp_src",
		`CREATE TABLE docs (id INTEGER PRIMARY KEY, body TEXT)`,
		`INSERT INTO docs VALUES (1, '`+strings.Repeat("DBStudio zstd compression test payload ", 40)+`')`,
		`INSERT INTO docs VALUES (2, '`+strings.Repeat("Cross-platform domestic database backup ", 40)+`')`,
	)

	for _, mode := range []string{"zstd", "zstd_best", "gzip", "none"} {
		rec, err := h.pipe.StartBackup(pipeline.BackupRequest{
			ConnID:      dbID,
			Compression: mode,
		})
		if err != nil {
			t.Fatalf("备份模式 %s 提交失败: %v", mode, err)
		}
		artPath := h.waitJobArtifact(t, rec.ID)
		man, err := pipeline.ReadDBBakManifest(artPath)
		if err != nil {
			t.Fatalf("读取 %s 清单失败: %v", mode, err)
		}
		if man.Compression != mode {
			t.Errorf("预期清单压缩模式 %q，实际 %q", mode, man.Compression)
		}
		if man.RawBytes <= 0 || man.CompressedBytes <= 0 {
			t.Errorf("模式 %s 字节统计异常: raw=%d comp=%d", mode, man.RawBytes, man.CompressedBytes)
		}
		if mode != "none" && man.CompressedBytes >= man.RawBytes {
			t.Errorf("模式 %s 应显著压缩重复文本: raw=%d comp=%d", mode, man.RawBytes, man.CompressedBytes)
		}
		var rows int
		if err := pipeline.StreamDBBakTable(artPath, man.Tables[0], func(vals []core.Value) error {
			rows++
			return nil
		}); err != nil {
			t.Fatalf("解码 %s 数据块失败: %v", mode, err)
		}
		if rows != 2 {
			t.Errorf("模式 %s 还原行数应为 2，实际 %d", mode, rows)
		}
	}
}

// TestTemporalAllowZeroOffset_AndOverShiftDiagnosis 验证真实跨库混合新老行场景：
// 同一列同时存在 -8h 历史偏移行、0001-01-01 LMT 秒偏移正常行与 2023-03-25+08 正常行
func TestTemporalAllowZeroOffset_AndOverShiftDiagnosis(t *testing.T) {
	// 样本 1：历史双重扣减 -8h 老行
	s1 := core.TemporalValueOf("2021-11-19T15:51:09.0454242+08:00", "timestamptz", 0)
	d1 := core.TemporalValueOf("2021-11-19 07:51:09.045424+08", "timestamptz", 0)
	// 样本 2：公元 1 年上海 LMT 秒偏移（08:05:43+08:05:43 == 00:00:00Z）
	s2 := core.TemporalValueOf("0001-01-01T00:00:00Z", "timestamptz", 0)
	d2 := core.TemporalValueOf("0001-01-01 08:05:43+08:05:43", "timestamptz", 0)
	// 样本 3：正常 UTC vs +08 同一瞬间（16:00Z == 次日 00:00+08）
	s3 := core.TemporalValueOf("2023-03-24T16:00:00Z", "timestamptz", 0)
	d3 := core.TemporalValueOf("2023-03-25 00:00:00+08", "timestamptz", 0)
	// 样本 4：真实业务修改（相差 5 分钟）
	s4 := core.TemporalValueOf("2023-03-24T16:05:00Z", "timestamptz", 0)
	d4 := core.TemporalValueOf("2023-03-25 00:00:00+08", "timestamptz", 0)

	// 1. 仅配 -480 且不开启 AllowZeroOffset：样本 1 相等，但样本 2/3 被反推成不等且精准归因为 offset_over_shifted
	onlyShift := CompareOptions{TemporalOffsetMinutes: -480}
	if !valuesEqualWithOptions(s1, d1, onlyShift) {
		t.Fatalf("样本 1 在 -480m 下应判等")
	}
	if valuesEqualWithOptions(s2, d2, onlyShift) {
		t.Fatalf("未开 AllowZeroOffset 时样本 2 应被 -480m 推成不等")
	}
	if diag := diagnoseCellDiffDetail(s2, d2, onlyShift); diag.reason != "offset_over_shifted" {
		t.Fatalf("样本 2 预期诊断 offset_over_shifted，实际: %+v", diag)
	}
	if diag := diagnoseCellDiffDetail(s3, d3, onlyShift); diag.reason != "offset_over_shifted" {
		t.Fatalf("样本 3 预期诊断 offset_over_shifted，实际: %+v", diag)
	}

	// 2. 开启 TemporalAllowZeroOffset：样本 1/2/3 全部判等，而真实修改（样本 4）绝不被误吞
	mixedOpts := CompareOptions{TemporalOffsetMinutes: -480, TemporalAllowZeroOffset: true}
	if !valuesEqualWithOptions(s1, d1, mixedOpts) {
		t.Fatalf("混合模式应兼容 -8h 老行")
	}
	if !valuesEqualWithOptions(s2, d2, mixedOpts) {
		t.Fatalf("混合模式应兼容 0001-01-01 +08:05:43 正常行")
	}
	if !valuesEqualWithOptions(s3, d3, mixedOpts) {
		t.Fatalf("混合模式应兼容 2023-03-24T16:00:00Z vs 2023-03-25 00:00:00+08 正常行")
	}
	if valuesEqualWithOptions(s4, d4, mixedOpts) {
		t.Fatalf("混合模式绝不可误吞相差 5 分钟的真实业务修改")
	}
}

// TestCellRuleEval_TemporalAndSeparatorTransform 验证单元格实时规则试算引擎与正式引擎完全一致
func TestCellRuleEval_TemporalAndSeparatorTransform(t *testing.T) {
	svc := &Service{}

	// 1. 路径分隔符差异：先识别 separator_diff，再叠加 replace(\ -> /) 后判等通过
	res1, err := svc.TestCellRule(CellRuleTestRequest{
		Table:       "AttachFile",
		Column:      "FilePath",
		SourceValue: `uploads\20230317\demo.pdf`,
		TargetValue: `uploads/20230317/demo.pdf`,
		Options:     CompareOptions{ApplyTransformsBeforeCompare: true},
	})
	if err != nil {
		t.Fatalf("TestCellRule 失败: %v", err)
	}
	if res1.Equal || !res1.DetectedSeparatorDiff || res1.Reason != "separator_diff" {
		t.Fatalf("预期未加变换时识别 separator_diff，实际: %+v", res1)
	}

	res2, err := svc.TestCellRule(CellRuleTestRequest{
		Table:       "AttachFile",
		Column:      "FilePath",
		SourceValue: `uploads\20230317\demo.pdf`,
		TargetValue: `uploads/20230317/demo.pdf`,
		Options:     CompareOptions{ApplyTransformsBeforeCompare: true},
		Transforms: []pipeline.ColumnTransformRule{
			{Table: "AttachFile", Column: "FilePath", Op: "replace", From: `\`, To: `/`},
		},
	})
	if err != nil {
		t.Fatalf("TestCellRule 带变换失败: %v", err)
	}
	if !res2.Equal || !res2.TransformApplied || res2.TransformedSource != "uploads/20230317/demo.pdf" {
		t.Fatalf("预期叠加 replace 后判等通过，实际: %+v", res2)
	}

	// 2. 时间单元格在全局 -480 下触发 offset_over_shifted，勾选 AllowZeroOffset 后立刻通过
	res3, err := svc.TestCellRule(CellRuleTestRequest{
		Table:       "Department",
		Column:      "UpdateTime",
		SourceValue: "0001-01-01T00:00:00Z",
		TargetValue: "0001-01-01 08:05:43+08:05:43",
		Options:     CompareOptions{TemporalOffsetMinutes: -480},
	})
	if err != nil {
		t.Fatalf("时间试算失败: %v", err)
	}
	if res3.Equal || res3.Reason != "offset_over_shifted" || !res3.DetectedTemporal {
		t.Fatalf("预期识别 offset_over_shifted，实际: %+v", res3)
	}

	allowTrue := true
	offNeg8 := -480
	res4, err := svc.TestCellRule(CellRuleTestRequest{
		Table:       "Department",
		Column:      "UpdateTime",
		SourceValue: "0001-01-01T00:00:00Z",
		TargetValue: "0001-01-01 08:05:43+08:05:43",
		Options: CompareOptions{
			TemporalOverrides: []TemporalColumnRule{
				{Table: "Department", Column: "UpdateTime", OffsetMinutes: &offNeg8, AllowZeroOffset: &allowTrue},
			},
		},
	})
	if err != nil {
		t.Fatalf("单列覆盖试算失败: %v", err)
	}
	if !res4.Equal {
		t.Fatalf("开启 AllowZeroOffset 单列覆盖后应判等通过，实际: %+v", res4)
	}
}

// TestStartDataCompareJob_AsyncAndArtifact 验证异步数据比对任务进度、产物落盘与结构化报告还原
func TestStartDataCompareJob_AsyncAndArtifact(t *testing.T) {
	h := newTestCompareHarness(t)
	srcID := h.addSQLiteDB(t, "async_src",
		`CREATE TABLE t1 (id INTEGER PRIMARY KEY, val TEXT)`,
		`INSERT INTO t1 VALUES (1, 'a'), (2, 'b_new')`,
		`CREATE TABLE t2 (id INTEGER PRIMARY KEY, val TEXT)`,
		`INSERT INTO t2 VALUES (10, 'only_src')`,
	)
	dstID := h.addSQLiteDB(t, "async_dst",
		`CREATE TABLE t1 (id INTEGER PRIMARY KEY, val TEXT)`,
		`INSERT INTO t1 VALUES (1, 'a'), (2, 'b_old')`,
		`CREATE TABLE t2 (id INTEGER PRIMARY KEY, val TEXT)`,
	)

	rec, err := h.cmp.StartDataCompareJob(DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
	})
	if err != nil {
		t.Fatalf("提交异步数据比对任务失败: %v", err)
	}
	if rec.Kind != job.KindDataCompare {
		t.Fatalf("预期任务类型为 data_compare，实际: %s", rec.Kind)
	}
	artPath := h.waitJobArtifact(t, rec.ID)
	raw, err := os.ReadFile(artPath)
	if err != nil {
		t.Fatalf("读取异步比对产物失败: %v", err)
	}
	var report DataCompareReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("反序列化 DataCompareReport 失败: %v", err)
	}
	if report.TotalInsert != 1 || report.TotalUpdate != 1 || len(report.Tables) != 2 {
		t.Fatalf("异步比对汇总不符预期: %+v", report)
	}
}

// TestTemporalNullSentinels_GlobalAndPerColumn 验证哨兵空时间（如 0001-01-01 / 1900-01-01）与 NULL 互判等价及归因
func TestTemporalNullSentinels_GlobalAndPerColumn(t *testing.T) {
	svc := &Service{}
	zeroDotNet := core.TemporalValueOf("0001-01-01T00:00:00Z", "timestamptz", 0)
	normalDate := core.TemporalValueOf("2026-12-13T10:00:00Z", "timestamptz", 0)
	nullVal := core.NullValue()

	// 未配置哨兵时：不相等，且归因为 temporal_sentinel_null
	if valuesEqualWithOptions(zeroDotNet, nullVal, CompareOptions{}) {
		t.Fatalf("未配哨兵规则时 0001-01-01 不应等于 NULL")
	}
	if diag := diagnoseCellDiffDetail(zeroDotNet, nullVal, CompareOptions{}); diag.reason != "temporal_sentinel_null" {
		t.Fatalf("预期诊断 temporal_sentinel_null，实际: %+v", diag)
	}

	// 单表/单列配置哨兵 0001-01-01：精准判等，普通日期绝不误判为 NULL
	perColOpts := CompareOptions{
		TemporalOverrides: []TemporalColumnRule{
			{Table: "orders", Column: "AuditTime", NullSentinels: []string{"0001-01-01"}},
		},
	}
	res1, err := svc.TestCellRule(CellRuleTestRequest{
		Table:       "orders",
		Column:      "AuditTime",
		SourceValue: "0001-01-01T00:00:00Z",
		TargetValue: nil,
		Options:     perColOpts,
	})
	if err != nil || !res1.Equal {
		t.Fatalf("配置单列哨兵 0001-01-01 后应判等 NULL，实际 err=%v res=%+v", err, res1)
	}
	if valuesEqualWithOptions(normalDate, nullVal, CompareOptions{TemporalNullSentinels: []string{"0001-01-01"}}) {
		t.Fatalf("普通日期绝不可误判为 NULL")
	}
}

// TestStartDataRowPatchJob_FKOrderSelfRefAndPersistentUndo 验证外键拓扑序、自引用多轮收敛、持久 Undo 产物与 DisableFKChecks 空安全
func TestStartDataRowPatchJob_FKOrderSelfRefAndPersistentUndo(t *testing.T) {
	h := newTestCompareHarness(t)
	dstID := h.addSQLiteDB(t, "fk_patch_dst",
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE dept (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES dept(id), name TEXT)`,
		`CREATE TABLE emp (id INTEGER PRIMARY KEY, dept_id INTEGER NOT NULL REFERENCES dept(id), name TEXT)`,
	)

	// 1. 验证 InspectCompareTables 返回 fk_parents
	insp, err := h.cmp.InspectCompareTables(h.ctx, InspectCompareTablesRequest{
		Source: EndpointRef{Kind: "database", ConnID: dstID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
	})
	if err != nil {
		t.Fatalf("InspectCompareTables 失败: %v", err)
	}
	var foundEmpFK bool
	for _, tb := range insp.Tables {
		if strings.EqualFold(tb.Table, "emp") {
			for _, p := range tb.FKParents {
				if strings.EqualFold(p, "dept") {
					foundEmpFK = true
				}
			}
		}
	}
	if !foundEmpFK {
		t.Fatalf("预期 emp.fk_parents 包含 dept，实际: %+v", insp.Tables)
	}

	// 2. 故意逆序传入子表 emp 在父表 dept 之前，且 dept 子节点在父节点之前；测试异步执行 + 持久 Undo SQL
	rec, err := h.cmp.StartDataRowPatchJob(DataRowPatchRequest{
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []DataTablePatch{
			{
				Table:      "emp",
				PrimaryKey: []string{"id"},
				Columns:    []string{"id", "dept_id", "name"},
				Rows: []DataRowPatchItem{
					{Kind: "insert", KeyValues: []any{100}, RowValues: []any{100, 2, "张三"}},
				},
			},
			{
				Table:      "dept",
				PrimaryKey: []string{"id"},
				Columns:    []string{"id", "parent_id", "name"},
				Rows: []DataRowPatchItem{
					// 子部门故意排在总部门前，检验自引用多轮收敛
					{Kind: "insert", KeyValues: []any{2}, RowValues: []any{2, 1, "研发部"}},
					{Kind: "insert", KeyValues: []any{1}, RowValues: []any{1, nil, "总部"}},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("提交异步精确行任务失败: %v", err)
	}
	undoArtPath := h.waitJobArtifact(t, rec.ID)
	undoBytes, err := os.ReadFile(undoArtPath)
	if err != nil {
		t.Fatalf("读取持久化 Undo 脚本失败: %v", err)
	}
	undoText := string(undoBytes)
	// Undo 顺序应先删子表 emp，再删父表 dept（执行与回滚脚本统一采用强制引号保护）
	lowUndo := strings.ToLower(undoText)
	empIdx := strings.Index(lowUndo, `delete from "emp"`)
	deptIdx := strings.Index(lowUndo, `delete from "dept"`)
	if empIdx < 0 || deptIdx < 0 || empIdx > deptIdx {
		t.Fatalf("持久化 Undo SQL 应先删子表 emp 再删父表 dept，实际:\n%s", undoText)
	}

	// 3. 验证同步 ApplyDataRowPatch 开启 DisableFKChecks: true 不发生 rep==nil panic
	res, err := h.cmp.ApplyDataRowPatch(h.ctx, DataRowPatchRequest{
		Target:          EndpointRef{Kind: "database", ConnID: dstID},
		DisableFKChecks: true,
		Tables: []DataTablePatch{
			{
				Table:      "dept",
				PrimaryKey: []string{"id"},
				Columns:    []string{"id", "parent_id", "name"},
				Rows: []DataRowPatchItem{
					{Kind: "delete", KeyValues: []any{1}, TargetRow: []any{1, nil, "总部"}},
					{Kind: "delete", KeyValues: []any{2}, TargetRow: []any{2, 1, "研发部"}},
				},
			},
		},
	})
	if err != nil || res.AppliedDelete != 2 {
		t.Fatalf("开启 DisableFKChecks 的同步精确删除应成功且无 panic: err=%v res=%+v", err, res)
	}
}



