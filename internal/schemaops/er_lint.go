package schemaops

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// ERLintOptions 表设计规范体检参数
type ERLintOptions struct {
	Driver          core.DialectId // 目标数据库方言（用于保留字与 MySQL UNSIGNED 规则判定）
	FoldLongColumns bool           // true 时对超 6 列的聚合告警（如 MISSING_COLUMN_COMMENTS）仅保留前 6 列样例，总列数写入 total_column_count
}

// ERLintIssue 单条表设计规范体检告警
type ERLintIssue struct {
	RuleID           string   `json:"rule_id"`
	Severity         string   `json:"severity" enum:"error,warning,info"`
	NodeID           string   `json:"node_id"`
	Table            string   `json:"table"`
	Column           string   `json:"column,omitempty"`
	Columns          []string `json:"columns,omitempty"`            // 按表聚合类告警（如缺失列注释）附带的受影响列名清单
	TotalColumnCount int      `json:"total_column_count,omitempty"` // 折叠展示时的原始受影响总列数
	Message          string   `json:"message"`
	Suggestion       string   `json:"suggestion,omitempty"`
	IsExternal       bool     `json:"is_external,omitempty"`
}

// ERLintSummary 体检维度汇总
type ERLintSummary struct {
	CheckedTables      int `json:"checked_tables"`
	ExternalTableCount int `json:"external_table_count"`
	TotalColumns       int `json:"total_columns"`
	CommentedTables    int `json:"commented_tables"`
	CommentedColumns   int `json:"commented_columns"`
}

// ERLintReport 表设计规范体检完整报告（Model Check，后端单一事实源）
type ERLintReport struct {
	Score          int           `json:"score"`           // 0~100 综合健康分（外部只读引用表免扣分）
	IntegrityScore int           `json:"integrity_score"` // 0~100 结构健壮子分（主键、外键类型、空表/命名）
	DocScore       int           `json:"doc_score"`       // 0~100 文档注释子分（表注释、列注释）
	IndexScore     int           `json:"index_score"`     // 0~100 索引性能子分（外键索引、部分索引覆盖、冗余前缀索引）
	ErrorCount     int           `json:"error_count"`
	WarningCount   int           `json:"warning_count"`
	InfoCount      int           `json:"info_count"`
	Summary        ERLintSummary `json:"summary"`
	Issues         []ERLintIssue `json:"issues" nullable:"false"`
}

var (
	reLenParen = regexp.MustCompile(`\(\s*(\d+)`)
)

// LintERPayload 对 ER 画布快照执行 9 条工业级表设计规范体检（纯函数，无副作用，REST/MCP/CLI 共用）
func LintERPayload(payload SavedERPayload, opts ERLintOptions) ERLintReport {
	driver := opts.Driver
	if driver == "" {
		driver = core.DialectPostgres
	}
	isMySQLFamily := isMySQLFamilyDialect(driver)

	nodeByID := make(map[string]SavedERNode, len(payload.Nodes))
	colMapByNode := make(map[string]map[string]ERColumn, len(payload.Nodes))
	tableDegree := make(map[string]int, len(payload.Nodes))

	report := ERLintReport{
		Score:          100,
		IntegrityScore: 100,
		DocScore:       100,
		IndexScore:     100,
		Issues:         make([]ERLintIssue, 0),
	}

	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n
		cm := make(map[string]ERColumn, len(n.Entity.Columns))
		for _, c := range n.Entity.Columns {
			cm[strings.ToLower(c.Name)] = c
		}
		colMapByNode[n.ID] = cm
	}

	// 统计表间连线度数（严格排除 annotation 批注线，避免挂枚举卡掩盖孤立表）
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		if _, ok := nodeByID[e.Source]; ok {
			tableDegree[e.Source]++
		}
		if _, ok := nodeByID[e.Target]; ok {
			tableDegree[e.Target]++
		}
	}

	addIssue := func(iss ERLintIssue) {
		report.Issues = append(report.Issues, iss)
		var penalty int
		switch iss.Severity {
		case "error":
			report.ErrorCount++
			penalty = 12
		case "warning":
			report.WarningCount++
			penalty = 4
		default:
			report.InfoCount++
			penalty = 1
		}
		if !iss.IsExternal {
			report.Score -= penalty
			switch iss.RuleID {
			case "MISSING_TABLE_COMMENT", "MISSING_COLUMN_COMMENTS":
				report.DocScore -= penalty * 2
			case "UNINDEXED_FOREIGN_KEY", "UNINDEXED_FK_PARTIAL_ONLY", "REDUNDANT_PREFIX_INDEX":
				report.IndexScore -= penalty * 2
			default:
				report.IntegrityScore -= penalty
			}
		}
	}

	// 逐表执行结构级规则（1, 2, 3, 6, 7, 8, 9）
	for _, n := range payload.Nodes {
		ent := n.Entity
		isExt := IsExternalRefNode(ent)
		tblLabel := ent.Table
		if ent.Schema != "" {
			tblLabel = ent.Schema + "." + ent.Table
		}

		if isExt {
			report.Summary.ExternalTableCount++
		} else {
			report.Summary.CheckedTables++
			report.Summary.TotalColumns += len(ent.Columns)
			if strings.TrimSpace(ent.Comment) != "" {
				report.Summary.CommentedTables++
			}
			for _, c := range ent.Columns {
				if strings.TrimSpace(c.Comment) != "" {
					report.Summary.CommentedColumns++
				}
			}
		}

		// 规则 9a：空列草稿表（无法生成合法 DDL，直接 error）
		if len(ent.Columns) == 0 {
			addIssue(ERLintIssue{
				RuleID:     "ISOLATED_OR_EMPTY_TABLE",
				Severity:   "error",
				NodeID:     n.ID,
				Table:      tblLabel,
				Message:    fmt.Sprintf("表 %s 未定义任何字段列，无法生成合法建表 DDL", tblLabel),
				Suggestion: "双击草稿表至少补充主键与业务列，或从画布移除该空表",
				IsExternal: isExt,
			})
			continue
		}

		// 外部只读引用表：上游库表当前项目无权改造其内部结构，跳过内部注释/索引/命名扣分，仅检查外键兼容
		if isExt {
			continue
		}

		// 收集主键列、大字段主键与缺注释列
		pkCols := make([]ERColumn, 0, 2)
		missingColComments := make([]string, 0)
		for _, c := range ent.Columns {
			if c.IsPrimaryKey {
				pkCols = append(pkCols, c)
			}
			if strings.TrimSpace(c.Comment) == "" {
				missingColComments = append(missingColComments, c.Name)
			}
		}

		// 规则 1：NO_PRIMARY_KEY
		if len(pkCols) == 0 {
			addIssue(ERLintIssue{
				RuleID:     "NO_PRIMARY_KEY",
				Severity:   "error",
				NodeID:     n.ID,
				Table:      tblLabel,
				Message:    fmt.Sprintf("表 %s 缺少主键 (PRIMARY KEY)", tblLabel),
				Suggestion: "建议增加明确主键（如 bigint 雪花 ID 或业务复合主键），保障行级唯一性、乐观锁编辑与主从复制性能",
			})
		}

		// 规则 7：LOB_PRIMARY_KEY
		for _, pk := range pkCols {
			if isLOBDataType(pk.DataType) {
				addIssue(ERLintIssue{
					RuleID:     "LOB_PRIMARY_KEY",
					Severity:   "warning",
					NodeID:     n.ID,
					Table:      tblLabel,
					Column:     pk.Name,
					Message:    fmt.Sprintf("表 %s 主键列 %s 使用了大对象/非定长复杂类型 (%s)", tblLabel, pk.Name, pk.DataType),
					Suggestion: "避免使用 TEXT/CLOB/BLOB/BYTEA/JSON 作为主键，建议改用 BIGINT、UUID 或定长 VARCHAR 业务键",
				})
			}
		}

		// 规则 2：MISSING_TABLE_COMMENT
		if strings.TrimSpace(ent.Comment) == "" {
			addIssue(ERLintIssue{
				RuleID:     "MISSING_TABLE_COMMENT",
				Severity:   "warning",
				NodeID:     n.ID,
				Table:      tblLabel,
				Message:    fmt.Sprintf("表 %s 缺少表级业务中文注释", tblLabel),
				Suggestion: "通过 COMMENT ON TABLE 补充表职责说明，便于 ER 图、数据字典导出与团队交接",
			})
		}

		// 规则 3：MISSING_COLUMN_COMMENTS（按表聚合防 400 列刷屏；FoldLongColumns 时仅保留前 6 列样例防超 64KB）
		if len(missingColComments) > 0 {
			preview := missingColComments
			suffix := ""
			if len(preview) > 6 {
				preview = preview[:6]
				suffix = fmt.Sprintf(" 等共 %d/%d 列", len(missingColComments), len(ent.Columns))
			} else {
				suffix = fmt.Sprintf("（共 %d/%d 列）", len(missingColComments), len(ent.Columns))
			}
			colsOut := missingColComments
			totalMissing := 0
			if opts.FoldLongColumns && len(missingColComments) > 6 {
				colsOut = append([]string(nil), preview...)
				totalMissing = len(missingColComments)
			}
			addIssue(ERLintIssue{
				RuleID:           "MISSING_COLUMN_COMMENTS",
				Severity:         "warning",
				NodeID:           n.ID,
				Table:            tblLabel,
				Column:           missingColComments[0],
				Columns:          colsOut,
				TotalColumnCount: totalMissing,
				Message:          fmt.Sprintf("表 %s 存在缺失注释的字段：%s%s", tblLabel, strings.Join(preview, ", "), suffix),
				Suggestion:       "通过 COMMENT ON COLUMN 补齐字段业务含义、枚举说明或密评规则，补完后点击「从库刷新」同步画布",
			})
		}

		// 规则 6：NAMING_CONVENTION（复用 dialect.IsReservedKeyword + 混合命名/空白校验）
		checkIdent := func(ident string, colName string, kindLabel string) {
			if strings.ContainsAny(ident, " \t\r\n-") {
				addIssue(ERLintIssue{
					RuleID:     "NAMING_CONVENTION",
					Severity:   "info",
					NodeID:     n.ID,
					Table:      tblLabel,
					Column:     colName,
					Message:    fmt.Sprintf("%s %q 包含空白或连字符，查询时必须强制加引号", kindLabel, ident),
					Suggestion: "建议使用全小写 snake_case 命名（仅字母、数字与下划线）",
				})
				return
			}
			if hasMixedCamelAndSnake(ident) {
				addIssue(ERLintIssue{
					RuleID:     "NAMING_CONVENTION",
					Severity:   "info",
					NodeID:     n.ID,
					Table:      tblLabel,
					Column:     colName,
					Message:    fmt.Sprintf("%s %q 同时混用了驼峰大小写与下划线命名风格", kindLabel, ident),
					Suggestion: "建议统一采用小写 snake_case，减少跨 PG/Kingbase/MySQL 大小写折叠坑",
				})
			}
			if dialect.IsReservedKeyword(driver, ident) {
				addIssue(ERLintIssue{
					RuleID:     "NAMING_CONVENTION",
					Severity:   "info",
					NodeID:     n.ID,
					Table:      tblLabel,
					Column:     colName,
					Message:    fmt.Sprintf("%s %q 命中目标方言 (%s) SQL 保留字", kindLabel, ident, driver),
					Suggestion: "建议避开 SQL 保留字（如加业务前缀），防止手写 SQL 漏引号报错",
				})
			}
		}
		checkIdent(ent.Table, "", "表名")
		for _, c := range ent.Columns {
			checkIdent(c.Name, c.Name, fmt.Sprintf("表 %s 列名", tblLabel))
		}

		// 构造全量有效索引集合（合并 PK + 单列 Unique + node.Indexes）
		effIndexes := collectEffectiveTableIndexes(ent)

		// 规则 8：REDUNDANT_PREFIX_INDEX（严格排除 WHERE 部分索引、非 B-Tree、以及短索引为 Unique 但长索引不唯一的情形）
		reportedRedundant := make(map[string]bool)
		for i, shortIdx := range effIndexes {
			if shortIdx.isPK || shortIdx.unique || len(shortIdx.cols) == 0 || shortIdx.hasWhere || !shortIdx.isBTree {
				continue
			}
			for j, longIdx := range effIndexes {
				if i == j || len(longIdx.cols) <= len(shortIdx.cols) || longIdx.hasWhere || !longIdx.isBTree {
					continue
				}
				if shortIdx.opClass != longIdx.opClass {
					continue
				}
				if isStrictColumnPrefix(shortIdx.cols, longIdx.cols) {
					if reportedRedundant[shortIdx.name] {
						break
					}
					reportedRedundant[shortIdx.name] = true
					addIssue(ERLintIssue{
						RuleID:     "REDUNDANT_PREFIX_INDEX",
						Severity:   "info",
						NodeID:     n.ID,
						Table:      tblLabel,
						Column:     shortIdx.cols[0],
						Columns:    shortIdx.cols,
						Message:    fmt.Sprintf("表 %s 的索引 %s (%s) 被更宽索引 %s (%s) 最左前缀完全覆盖", tblLabel, shortIdx.name, strings.Join(shortIdx.cols, ", "), longIdx.name, strings.Join(longIdx.cols, ", ")),
						Suggestion: "确认无特殊用途后可删除冗余前缀索引，降低写入放大与磁盘占用",
					})
					break
				}
			}
		}

		// 规则 9b：ISOLATED_OR_EMPTY_TABLE（总表数 >= 2 且无非批注表间连线）
		if len(payload.Nodes) >= 2 && tableDegree[n.ID] == 0 {
			addIssue(ERLintIssue{
				RuleID:     "ISOLATED_OR_EMPTY_TABLE",
				Severity:   "info",
				NodeID:     n.ID,
				Table:      tblLabel,
				Message:    fmt.Sprintf("表 %s 在当前画布中未与任何其他表建立外键或业务关联", tblLabel),
				Suggestion: "若存在隐含业务关联建议补齐弱关联线，或确认其为独立字典/配置表",
			})
		}
	}

	// 逐边执行关系级规则（4: FK_TYPE_MISMATCH, 5: UNINDEXED_FOREIGN_KEY）
	checkedUnindexedFK := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		srcNode, okSrc := nodeByID[e.Source]
		tgtNode, okTgt := nodeByID[e.Target]
		if !okSrc || !okTgt {
			continue
		}
		isHardFK := e.Data.Origin == "fk" || e.Data.RelationKind == "planned_fk"
		pairs := EdgeColumnPairs(e.Data)
		if len(pairs) == 0 {
			continue
		}
		srcTbl := srcNode.Entity.Table
		if srcNode.Entity.Schema != "" {
			srcTbl = srcNode.Entity.Schema + "." + srcNode.Entity.Table
		}
		tgtTbl := tgtNode.Entity.Table
		if tgtNode.Entity.Schema != "" {
			tgtTbl = tgtNode.Entity.Schema + "." + tgtNode.Entity.Table
		}
		srcColMap := colMapByNode[e.Source]
		tgtColMap := colMapByNode[e.Target]

		// 规则 4：FK_TYPE_MISMATCH（物理/规划外键跨类型族或 MySQL UNSIGNED 冲突报 error；窄位宽报 warning；logical 最多 info）
		srcColsOrdered := make([]string, 0, len(pairs))
		for _, p := range pairs {
			scName := strings.TrimSpace(p.SourceColumn)
			tcName := strings.TrimSpace(p.TargetColumn)
			if scName == "" || tcName == "" {
				continue
			}
			srcColsOrdered = append(srcColsOrdered, scName)
			sc, ok1 := srcColMap[strings.ToLower(scName)]
			tc, ok2 := tgtColMap[strings.ToLower(tcName)]
			if !ok1 || !ok2 {
				continue
			}
			sf := normalizeTypeFamily(sc.DataType)
			tf := normalizeTypeFamily(tc.DataType)
			if sf != tf {
				sev := "info"
				if isHardFK {
					sev = "error"
				}
				addIssue(ERLintIssue{
					RuleID:     "FK_TYPE_MISMATCH",
					Severity:   sev,
					NodeID:     srcNode.ID,
					Table:      srcTbl,
					Column:     sc.Name,
					Message:    fmt.Sprintf("关联 %s.%s (%s) → %s.%s (%s) 类型族不兼容（%s vs %s）", srcTbl, sc.Name, sc.DataType, tgtTbl, tc.Name, tc.DataType, sf, tf),
					Suggestion: "外键源列与父表目标列应使用一致的数据类型，避免建外键失败或查询隐式转换导致索引失效",
					IsExternal: IsExternalRefNode(srcNode.Entity),
				})
				continue
			}
			// MySQL 族下 UNSIGNED 符号属性不一致会导致 InnoDB errno 150
			if isHardFK && isMySQLFamily && sf == "int" && isUnsignedType(sc.DataType) != isUnsignedType(tc.DataType) {
				addIssue(ERLintIssue{
					RuleID:     "FK_TYPE_MISMATCH",
					Severity:   "error",
					NodeID:     srcNode.ID,
					Table:      srcTbl,
					Column:     sc.Name,
					Message:    fmt.Sprintf("外键 %s.%s (%s) → %s.%s (%s) 有符号/无符号 (UNSIGNED) 修饰不一致，MySQL 建外键将报错", srcTbl, sc.Name, sc.DataType, tgtTbl, tc.Name, tc.DataType),
					Suggestion: "统一两侧整型列的 SIGNED / UNSIGNED 定义",
					IsExternal: IsExternalRefNode(srcNode.Entity),
				})
				continue
			}
			// 同族但子表外键位宽/长度明显窄于父表目标列（如父 BIGINT -> 子 INT，或父 VARCHAR(64) -> 子 VARCHAR(32)）
			if isHardFK && isNarrowerSameFamily(sf, sc.DataType, tc.DataType) {
				addIssue(ERLintIssue{
					RuleID:     "FK_TYPE_MISMATCH",
					Severity:   "warning",
					NodeID:     srcNode.ID,
					Table:      srcTbl,
					Column:     sc.Name,
					Message:    fmt.Sprintf("外键 %s.%s (%s) 位宽/长度窄于父表 %s.%s (%s)，高值写入存在溢出/截断风险", srcTbl, sc.Name, sc.DataType, tgtTbl, tc.Name, tc.DataType),
					Suggestion: "将子表外键列拓宽至与父表主键完全一致的位宽/长度",
					IsExternal: IsExternalRefNode(srcNode.Entity),
				})
			}
		}

		// 规则 5：UNINDEXED_FOREIGN_KEY（仅针对物理/规划外键且源表非外部只读引用表）
		// 区分：1) 完整普通 B-Tree 前缀覆盖（通过）；2) 仅被带 WHERE 的部分 B-Tree 索引覆盖（降级为 UNINDEXED_FK_PARTIAL_ONLY / info，适配软删架构）；3) 完全无索引（warning）
		if isHardFK && len(srcColsOrdered) > 0 && !IsExternalRefNode(srcNode.Entity) {
			dedupeKey := srcNode.ID + "::" + strings.ToLower(strings.Join(srcColsOrdered, ","))
			if !checkedUnindexedFK[dedupeKey] {
				checkedUnindexedFK[dedupeKey] = true
				effIndexes := collectEffectiveTableIndexes(srcNode.Entity)
				coveredFull := false
				partialMatchName := ""
				for _, idx := range effIndexes {
					if !idx.isBTree {
						continue
					}
					if !isColumnPrefixOrEqual(srcColsOrdered, idx.cols) {
						continue
					}
					if !idx.hasWhere {
						coveredFull = true
						break
					}
					if partialMatchName == "" {
						partialMatchName = idx.name
					}
				}
				if !coveredFull && partialMatchName != "" {
					addIssue(ERLintIssue{
						RuleID:     "UNINDEXED_FK_PARTIAL_ONLY",
						Severity:   "info",
						NodeID:     srcNode.ID,
						Table:      srcTbl,
						Column:     srcColsOrdered[0],
						Columns:    srcColsOrdered,
						Message:    fmt.Sprintf("表 %s 的外键列 (%s) 已有部分索引 %s (WHERE ...) 覆盖存活行查询，但若物理 DELETE/UPDATE 父表记录时数据库无法利用部分索引检查已软删子行", srcTbl, strings.Join(srcColsOrdered, ", "), partialMatchName),
						Suggestion: fmt.Sprintf("若业务永不物理删除父表行可忽略；若存在物理删改父表场景，建议补充无 WHERE 的 %s(%s) 普通 B-Tree 索引", srcTbl, strings.Join(srcColsOrdered, ", ")),
					})
				} else if !coveredFull {
					addIssue(ERLintIssue{
						RuleID:     "UNINDEXED_FOREIGN_KEY",
						Severity:   "warning",
						NodeID:     srcNode.ID,
						Table:      srcTbl,
						Column:     srcColsOrdered[0],
						Columns:    srcColsOrdered,
						Message:    fmt.Sprintf("表 %s 的外键列 (%s) 缺少前置普通索引（父表更新/删除时可能触发子表全表扫描或锁放大）", srcTbl, strings.Join(srcColsOrdered, ", ")),
						Suggestion: fmt.Sprintf("建议为 %s(%s) 创建 B-Tree 索引", srcTbl, strings.Join(srcColsOrdered, ", ")),
					})
				}
			}
		}
	}

	if report.Score < 0 {
		report.Score = 0
	}
	if report.IntegrityScore < 0 {
		report.IntegrityScore = 0
	}
	if report.DocScore < 0 {
		report.DocScore = 0
	}
	if report.IndexScore < 0 {
		report.IndexScore = 0
	}

	// 按严重度（error > warning > info）→ 表名 → 规则 ID 确定性排序
	sevRank := map[string]int{"error": 0, "warning": 1, "info": 2}
	sort.SliceStable(report.Issues, func(i, j int) bool {
		ri, rj := sevRank[report.Issues[i].Severity], sevRank[report.Issues[j].Severity]
		if ri != rj {
			return ri < rj
		}
		if report.Issues[i].Table != report.Issues[j].Table {
			return report.Issues[i].Table < report.Issues[j].Table
		}
		return report.Issues[i].RuleID < report.Issues[j].RuleID
	})

	return report
}

type lintEffectiveIndex struct {
	name     string
	cols     []string
	unique   bool
	isPK     bool
	hasWhere bool
	isBTree  bool
	opClass  string
}

func collectEffectiveTableIndexes(ent ERNode) []lintEffectiveIndex {
	out := make([]lintEffectiveIndex, 0, len(ent.Indexes)+4)
	pkCols := make([]string, 0, 2)
	singleUniq := make(map[string]bool)
	for _, c := range ent.Columns {
		if c.IsPrimaryKey {
			pkCols = append(pkCols, c.Name)
		}
		if c.Unique && !c.IsPrimaryKey {
			singleUniq[strings.ToLower(c.Name)] = true
		}
	}
	if len(pkCols) > 0 {
		out = append(out, lintEffectiveIndex{
			name:    "PRIMARY KEY",
			cols:    pkCols,
			unique:  true,
			isPK:    true,
			isBTree: true,
		})
	}
	seenSingleIdx := make(map[string]bool)
	for _, ix := range ent.Indexes {
		if len(ix.Columns) == 0 {
			continue
		}
		ixType := strings.ToLower(strings.TrimSpace(ix.IndexType))
		isBTree := ixType == "" || ixType == "btree" || ixType == "b-tree" || ixType == "clustered" || ixType == "nonclustered"
		if len(ix.Columns) == 1 && ix.Unique && strings.TrimSpace(ix.Where) == "" {
			seenSingleIdx[strings.ToLower(ix.Columns[0])] = true
		}
		out = append(out, lintEffectiveIndex{
			name:     ix.Name,
			cols:     ix.Columns,
			unique:   ix.Unique || ix.Primary,
			isPK:     ix.Primary,
			hasWhere: strings.TrimSpace(ix.Where) != "",
			isBTree:  isBTree,
			opClass:  strings.ToLower(strings.TrimSpace(ix.OpClass)),
		})
	}
	// 草稿表列级 Unique 标记（未显式写进 node.Indexes 时）补入索引集
	for _, c := range ent.Columns {
		low := strings.ToLower(c.Name)
		if singleUniq[low] && !seenSingleIdx[low] {
			out = append(out, lintEffectiveIndex{
				name:    "uk_" + c.Name,
				cols:    []string{c.Name},
				unique:  true,
				isBTree: true,
			})
		}
	}
	return out
}

func isStrictColumnPrefix(shortCols, longCols []string) bool {
	if len(shortCols) == 0 || len(shortCols) >= len(longCols) {
		return false
	}
	for i := range shortCols {
		if !strings.EqualFold(shortCols[i], longCols[i]) {
			return false
		}
	}
	return true
}

func isColumnPrefixOrEqual(prefixCols, idxCols []string) bool {
	if len(prefixCols) == 0 || len(prefixCols) > len(idxCols) {
		return false
	}
	for i := range prefixCols {
		if !strings.EqualFold(prefixCols[i], idxCols[i]) {
			return false
		}
	}
	return true
}

func isLOBDataType(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.IndexByte(s, '('); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	for _, kw := range []string{"text", "clob", "blob", "bytea", "json", "xml", "image", "ntext", "longblob", "mediumblob", "mediumtext", "longtext"} {
		if s == kw || strings.HasSuffix(s, kw) {
			return true
		}
	}
	return false
}

func hasMixedCamelAndSnake(ident string) bool {
	if !strings.ContainsRune(ident, '_') {
		return false
	}
	hasUpper := false
	hasLower := false
	for _, r := range ident {
		if unicode.IsUpper(r) {
			hasUpper = true
		} else if unicode.IsLower(r) {
			hasLower = true
		}
		if hasUpper && hasLower {
			return true
		}
	}
	return false
}

func isMySQLFamilyDialect(id core.DialectId) bool {
	switch id {
	case core.DialectMySQL, core.DialectMariaDB, core.DialectTiDB, core.DialectOceanBaseMySQL, core.DialectStarRocks, core.DialectDoris, core.DialectPolarDBMySQL, core.DialectTDSQLMySQL:
		return true
	default:
		return false
	}
}

func isUnsignedType(raw string) bool {
	return strings.Contains(strings.ToLower(raw), "unsigned")
}

func intTypeBitWidth(raw string) int {
	s := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.IndexByte(s, '('); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	switch {
	case strings.Contains(s, "tinyint"):
		return 8
	case strings.Contains(s, "smallint") || strings.Contains(s, "smallserial") || s == "int2":
		return 16
	case strings.Contains(s, "mediumint"):
		return 24
	case strings.Contains(s, "bigint") || strings.Contains(s, "bigserial") || s == "int8":
		return 64
	case strings.Contains(s, "int") || strings.Contains(s, "serial"):
		return 32
	default:
		return 0
	}
}

func strTypeMaxLen(raw string) int {
	m := reLenParen.FindStringSubmatch(raw)
	if len(m) < 2 {
		return 0
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func isNarrowerSameFamily(family, childType, parentType string) bool {
	switch family {
	case "int":
		cw, pw := intTypeBitWidth(childType), intTypeBitWidth(parentType)
		return cw > 0 && pw > 0 && cw < pw
	case "str":
		cl, pl := strTypeMaxLen(childType), strTypeMaxLen(parentType)
		return cl > 0 && pl > 0 && cl < pl
	default:
		return false
	}
}
