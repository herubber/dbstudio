package dialect

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// QuoteStyle 标识符引号字符风格
type QuoteStyle string

const (
	QuoteBacktick    QuoteStyle = "backtick"
	QuoteDoubleQuote QuoteStyle = "double_quote"
	QuoteBracket     QuoteStyle = "bracket"
)

// CaseFold 未加引号标识符的大小写折叠规则
type CaseFold string

const (
	FoldUpper    CaseFold = "upper"
	FoldLower    CaseFold = "lower"
	FoldPreserve CaseFold = "preserve"
)

// PaginationSyntax 分页 SQL 渲染语法
type PaginationSyntax string

const (
	PageLimitOffset PaginationSyntax = "limit_offset"
	PageOffsetFetch PaginationSyntax = "offset_fetch"
	PageTop         PaginationSyntax = "top"
	PageFirstSkip   PaginationSyntax = "first_skip"
	PageFetchFirst  PaginationSyntax = "fetch_first"
	PageRownum      PaginationSyntax = "rownum"
)

// FormKind 连接向导表单形态
type FormKind string

const (
	FormHost   FormKind = "host"
	FormSQLite FormKind = "sqlite"
	FormDSN    FormKind = "dsn"
	FormOracle FormKind = "oracle"
)

// Spec 单个数据库方言的完整静态规格（前后端共用，消灭双处硬编码）
type Spec struct {
	ID                   core.DialectId     `json:"id"`
	Label                string             `json:"label"`
	Category             string             `json:"category"` // 主流 | 国产信创 | 分布式/分析 | 传统商业/ODBC
	Family               core.DialectFamily `json:"family"`
	Form                 FormKind           `json:"form"`
	DefaultPort          int                `json:"default_port"`
	QuoteStyle           QuoteStyle         `json:"quote_style"`
	QuotedCaseSensitive  bool               `json:"quoted_case_sensitive"`
	UnquotedFold         CaseFold           `json:"unquoted_fold"`
	Pagination           PaginationSyntax   `json:"pagination"`
	ConcatOp             string             `json:"concat_op"`
	AnalysisOnly         bool               `json:"analysis_only"`
	SupportsSchema       bool               `json:"supports_schema"`
	MaintenanceDatabases []string           `json:"maintenance_databases" nullable:"false"`
	NativeDriver         bool               `json:"native_driver"` // true=纯Go原生驱动，false=ODBC桥
}

// SwitchDatabaseSQL 返回该方言在单连接内切换数据库的 SQL（PG 系返回空串，需以新连接切库）
func (s Spec) SwitchDatabaseSQL(db string) string {
	if db == "" {
		return ""
	}
	switch s.Family {
	case core.FamilyMySQLLike:
		return "USE " + QuoteIdent(db, s.ID, core.QuoteAlways)
	case core.FamilyTSQL:
		return "USE " + QuoteIdent(db, s.ID, core.QuoteAlways)
	default:
		return ""
	}
}

// SwitchSchemaSQL 返回该方言在当前会话切换默认模式（search_path / CURRENT_SCHEMA）的 SQL。
// 不支持独立会话级模式切换的方言（如 MySQL/SQLite/SQL Server）返回空串。
func (s Spec) SwitchSchemaSQL(schema string) string {
	schema = strings.TrimSpace(schema)
	if schema == "" || !s.SupportsSchema {
		return ""
	}
	switch s.Family {
	case core.FamilyPGLike:
		quoted := QuoteIdent(schema, s.ID, core.QuoteAlways)
		if strings.EqualFold(schema, "public") {
			return "SET search_path TO " + quoted
		}
		// 保留 public 在搜索路径末尾，避免切换业务模式后丢失公共扩展函数（如 PostGIS/uuid）
		return "SET search_path TO " + quoted + ", public"
	case core.FamilyOracleLike:
		return "ALTER SESSION SET CURRENT_SCHEMA = " + QuoteIdent(schema, s.ID, core.QuoteAuto)
	default:
		if s.ID == core.DialectSnowflake {
			return "USE SCHEMA " + QuoteIdent(schema, s.ID, core.QuoteAlways)
		}
		return ""
	}
}

// Paginate 为简单 SELECT 追加目标方言的分页子句；无法安全改写（如无 FROM 标量查询、已自带 LIMIT/TOP/OFFSET 等）时返回 ("", false)
func (s Spec) Paginate(sql string, offset, limit int) (string, bool) {
	cleaned := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(sql), ";"))
	if cleaned == "" {
		return "", false
	}
	info := analyzeTopLevelSelect(cleaned)
	// 无 FROM 的标量查询（如 SELECT 1, 2;）或已自带分页子句的查询不做二次改写，由执行器安全游标切片处理
	if !info.hasFrom || info.hasExistingLimit {
		return "", false
	}
	switch s.Pagination {
	case PageLimitOffset:
		return fmt.Sprintf("%s LIMIT %d OFFSET %d", cleaned, limit, offset), true
	case PageOffsetFetch:
		// SQL Server 要求 OFFSET ... FETCH 必须紧跟 ORDER BY，缺少顶层 ORDER BY 时自动补无序占位
		if !info.hasOrderBy {
			return fmt.Sprintf("%s ORDER BY (SELECT NULL) OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", cleaned, offset, limit), true
		}
		return fmt.Sprintf("%s OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", cleaned, offset, limit), true
	case PageTop:
		if offset != 0 || info.hasSetOp {
			return "", false
		}
		rest, ok := stripLeadingSelect(cleaned)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("SELECT TOP %d %s", limit, rest), true
	case PageFirstSkip:
		if info.hasSetOp {
			return "", false
		}
		rest, ok := stripLeadingSelect(cleaned)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("SELECT SKIP %d FIRST %d %s", offset, limit, rest), true
	case PageFetchFirst:
		if offset != 0 {
			return "", false
		}
		return fmt.Sprintf("%s FETCH FIRST %d ROWS ONLY", cleaned, limit), true
	case PageRownum:
		return fmt.Sprintf(
			"SELECT * FROM (SELECT t.*, ROWNUM __dbstudio_rn FROM (%s) t WHERE ROWNUM <= %d) WHERE __dbstudio_rn > %d",
			cleaned, offset+limit, offset,
		), true
	default:
		return "", false
	}
}

type topLevelSelectInfo struct {
	hasFrom          bool
	hasOrderBy       bool
	hasExistingLimit bool
	hasSetOp         bool
}

// analyzeTopLevelSelect 词法安全扫描顶层（括号深度 0）SELECT 结构，避免被字符串/注释/子查询误导
func analyzeTopLevelSelect(sql string) topLevelSelectInfo {
	var info topLevelSelectInfo
	var words []string
	n := len(sql)
	depth := 0
	for i := 0; i < n; {
		ch := sql[i]
		// 跳过空白
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		// 跳过单行注释 --
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		// 跳过块注释 /* ... */
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			}
			continue
		}
		// 跳过字符串与引号标识符
		if ch == '\'' || ch == '"' || ch == '`' {
			quote := ch
			i++
			for i < n {
				if sql[i] == quote {
					if i+1 < n && sql[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '[' {
			i++
			for i < n && sql[i] != ']' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		// 收集顶层关键字词元
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			start := i
			i++
			for i < n && ((sql[i] >= 'a' && sql[i] <= 'z') || (sql[i] >= 'A' && sql[i] <= 'Z') || (sql[i] >= '0' && sql[i] <= '9') || sql[i] == '_') {
				i++
			}
			if depth == 0 {
				words = append(words, strings.ToUpper(sql[start:i]))
			}
			continue
		}
		i++
	}

	for idx, w := range words {
		switch w {
		case "FROM":
			info.hasFrom = true
		case "ORDER":
			if idx+1 < len(words) && words[idx+1] == "BY" {
				info.hasOrderBy = true
			}
		case "LIMIT", "OFFSET", "FETCH":
			info.hasExistingLimit = true
		case "TOP":
			// 仅在 SELECT [DISTINCT|ALL] TOP 位置识别为 MSSQL/Sybase TOP 限制
			if idx > 0 && (words[idx-1] == "SELECT" || words[idx-1] == "DISTINCT" || words[idx-1] == "ALL") {
				info.hasExistingLimit = true
			}
		case "UNION", "INTERSECT", "EXCEPT":
			info.hasSetOp = true
		}
	}
	return info
}

func stripLeadingSelect(sql string) (string, bool) {
	trimmed := strings.TrimSpace(sql)
	if len(trimmed) < 6 || !strings.EqualFold(trimmed[:6], "SELECT") {
		return "", false
	}
	rest := trimmed[6:]
	if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r' {
		return strings.TrimSpace(rest), true
	}
	return "", false
}

// 基础族模板，子方言继承后仅覆写差异字段
func mysqlBase(id core.DialectId, label, category string, port int, analysisOnly bool) Spec {
	return Spec{
		ID:                   id,
		Label:                label,
		Category:             category,
		Family:               core.FamilyMySQLLike,
		Form:                 FormHost,
		DefaultPort:          port,
		QuoteStyle:           QuoteBacktick,
		QuotedCaseSensitive:  false,
		UnquotedFold:         FoldPreserve,
		Pagination:           PageLimitOffset,
		ConcatOp:             "||",
		AnalysisOnly:         analysisOnly,
		SupportsSchema:       false,
		MaintenanceDatabases: []string{""},
		NativeDriver:         true,
	}
}

func pgBase(id core.DialectId, label, category string, port int, maint []string) Spec {
	if maint == nil {
		maint = []string{"postgres", "template1"}
	}
	return Spec{
		ID:                   id,
		Label:                label,
		Category:             category,
		Family:               core.FamilyPGLike,
		Form:                 FormHost,
		DefaultPort:          port,
		QuoteStyle:           QuoteDoubleQuote,
		QuotedCaseSensitive:  true,
		UnquotedFold:         FoldLower,
		Pagination:           PageLimitOffset,
		ConcatOp:             "||",
		AnalysisOnly:         false,
		SupportsSchema:       true,
		MaintenanceDatabases: maint,
		NativeDriver:         true,
	}
}

func oracleBase(id core.DialectId, label, category string, form FormKind, port int, native bool) Spec {
	return Spec{
		ID:                   id,
		Label:                label,
		Category:             category,
		Family:               core.FamilyOracleLike,
		Form:                 form,
		DefaultPort:          port,
		QuoteStyle:           QuoteDoubleQuote,
		QuotedCaseSensitive:  true,
		UnquotedFold:         FoldUpper,
		Pagination:           PageRownum,
		ConcatOp:             "||",
		AnalysisOnly:         false,
		SupportsSchema:       true,
		MaintenanceDatabases: []string{},
		NativeDriver:         native,
	}
}

func withMaintenanceDBs(s Spec, dbs ...string) Spec {
	s.MaintenanceDatabases = dbs
	return s
}

func ansiBase(id core.DialectId, label, category string, port int, page PaginationSyntax, analysisOnly bool) Spec {
	return Spec{
		ID:                   id,
		Label:                label,
		Category:             category,
		Family:               core.FamilyANSI,
		Form:                 FormDSN,
		DefaultPort:          port,
		QuoteStyle:           QuoteDoubleQuote,
		QuotedCaseSensitive:  true,
		UnquotedFold:         FoldPreserve,
		Pagination:           page,
		ConcatOp:             "||",
		AnalysisOnly:         analysisOnly,
		SupportsSchema:       true,
		MaintenanceDatabases: []string{},
		NativeDriver:         false,
	}
}

var registry = buildRegistry()

func buildRegistry() map[core.DialectId]Spec {
	list := []Spec{
		// —— Tier 1 主流原生基准 ——
		mysqlBase(core.DialectMySQL, "MySQL", "主流", 3306, false),
		mysqlBase(core.DialectMariaDB, "MariaDB", "主流", 3306, false),
		pgBase(core.DialectPostgres, "PostgreSQL", "主流", 5432, []string{"postgres", "template1"}),
		{
			ID:                   core.DialectSQLServer,
			Label:                "SQL Server",
			Category:             "主流",
			Family:               core.FamilyTSQL,
			Form:                 FormHost,
			DefaultPort:          1433,
			QuoteStyle:           QuoteBracket,
			QuotedCaseSensitive:  false,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageOffsetFetch,
			ConcatOp:             "+",
			AnalysisOnly:         false,
			SupportsSchema:       true,
			MaintenanceDatabases: []string{"master"},
			NativeDriver:         true,
		},
		oracleBase(core.DialectOracle, "Oracle", "主流", FormOracle, 1521, true),
		{
			ID:                   core.DialectSQLite,
			Label:                "SQLite",
			Category:             "主流",
			Family:               core.FamilySQLite,
			Form:                 FormSQLite,
			DefaultPort:          0,
			QuoteStyle:           QuoteDoubleQuote,
			QuotedCaseSensitive:  true,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageLimitOffset,
			ConcatOp:             "||",
			AnalysisOnly:         false,
			SupportsSchema:       false,
			MaintenanceDatabases: []string{},
			NativeDriver:         true,
		},
		{
			ID:                   core.DialectClickHouse,
			Label:                "ClickHouse",
			Category:             "分布式/分析",
			Family:               core.FamilyClickHouse,
			Form:                 FormHost,
			DefaultPort:          8123,
			QuoteStyle:           QuoteBacktick,
			QuotedCaseSensitive:  true,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageLimitOffset,
			ConcatOp:             "||",
			AnalysisOnly:         true,
			SupportsSchema:       false,
			MaintenanceDatabases: []string{"default"},
			NativeDriver:         true,
		},

		// —— Tier 2 MySQL 协议族 ——
		mysqlBase(core.DialectTiDB, "TiDB", "分布式/分析", 4000, false),
		mysqlBase(core.DialectOceanBaseMySQL, "OceanBase (MySQL)", "国产信创", 2881, false),
		oracleBase(core.DialectOceanBaseOracle, "OceanBase (Oracle)", "国产信创", FormOracle, 2881, true),
		mysqlBase(core.DialectPolarDBMySQL, "PolarDB (MySQL)", "国产信创", 3306, false),
		mysqlBase(core.DialectTDSQLMySQL, "TDSQL (MySQL)", "国产信创", 3306, false),
		mysqlBase(core.DialectGoldenDB, "中兴 GoldenDB", "国产信创", 3306, false),
		mysqlBase(core.DialectHotDB, "热璞 HotDB", "国产信创", 3306, false),
		mysqlBase(core.DialectDoris, "Apache Doris", "分布式/分析", 9030, true),
		mysqlBase(core.DialectStarRocks, "StarRocks", "分布式/分析", 9030, true),
		mysqlBase(core.DialectSelectDB, "SelectDB", "分布式/分析", 9030, true),
		mysqlBase(core.DialectADBMySQL, "阿里云 ADB (MySQL)", "分布式/分析", 3306, true),
		mysqlBase(core.DialectGBase8a, "南大通用 GBase 8a", "国产信创", 5258, true),
		mysqlBase(core.DialectKunDB, "星环 KunDB", "国产信创", 3306, false),
		mysqlBase(core.DialectSequoiaDB, "巨杉 SequoiaDB", "国产信创", 3306, false),

		// —— Tier 2 PG 协议族与国产信创 ——
		pgBase(core.DialectKingbase, "人大金仓 KingbaseES", "国产信创", 54321, []string{"kingbase", "postgres", "template1"}),
		withMaintenanceDBs(oracleBase(core.DialectKingbaseOracle, "人大金仓 KingbaseES (Oracle模式)", "国产信创", FormHost, 54321, true), "kingbase", "postgres", "template1"),
		pgBase(core.DialectOpenGauss, "openGauss", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectGaussDB, "华为 GaussDB", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectMogDB, "云和恩墨 MogDB", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectVastbase, "海量数据 Vastbase", "国产信创", 5432, []string{"vastbase", "postgres", "template1"}),
		pgBase(core.DialectHighGo, "瀚高 HighGo", "国产信创", 5866, []string{"highgo", "postgres", "template1"}),
		pgBase(core.DialectUXDB, "优炫 UXDB", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectAntDB, "亚信 AntDB", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectPolarDBPG, "PolarDB (PG)", "国产信创", 5432, []string{"postgres", "template1"}),
		withMaintenanceDBs(oracleBase(core.DialectPolarDBO, "PolarDB-O (Oracle兼容)", "国产信创", FormHost, 5432, true), "postgres", "template1"),
		pgBase(core.DialectTDSQLPG, "TDSQL (PG)", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectGBase8c, "南大通用 GBase 8c", "国产信创", 5432, []string{"postgres", "template1"}),
		pgBase(core.DialectIvorySQL, "IvorySQL", "国产信创", 5432, []string{"postgres", "template1"}),

		// —— Tier 3 国产专有 / 商业 / ODBC ——
		oracleBase(core.DialectDM, "达梦 DM8", "国产信创", FormHost, 5236, true),
		oracleBase(core.DialectOscar, "神通 OSCAR", "国产信创", FormDSN, 2003, false),
		ansiBase(core.DialectDB2, "IBM DB2", "传统商业/ODBC", 50000, PageFetchFirst, false),
		{
			ID:                   core.DialectSybase,
			Label:                "Sybase / SAP ASE",
			Category:             "传统商业/ODBC",
			Family:               core.FamilyTSQL,
			Form:                 FormDSN,
			DefaultPort:          5000,
			QuoteStyle:           QuoteBracket,
			QuotedCaseSensitive:  false,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageTop,
			ConcatOp:             "+",
			AnalysisOnly:         false,
			SupportsSchema:       true,
			MaintenanceDatabases: []string{"master"},
			NativeDriver:         false,
		},
		ansiBase(core.DialectHANA, "SAP HANA", "传统商业/ODBC", 30015, PageLimitOffset, false),
		{
			ID:                   core.DialectInformix,
			Label:                "IBM Informix",
			Category:             "传统商业/ODBC",
			Family:               core.FamilyInformixLike,
			Form:                 FormDSN,
			DefaultPort:          9088,
			QuoteStyle:           QuoteDoubleQuote,
			QuotedCaseSensitive:  true,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageFirstSkip,
			ConcatOp:             "||",
			AnalysisOnly:         false,
			SupportsSchema:       false,
			MaintenanceDatabases: []string{},
			NativeDriver:         false,
		},
		{
			ID:                   core.DialectGBase8s,
			Label:                "南大通用 GBase 8s",
			Category:             "国产信创",
			Family:               core.FamilyInformixLike,
			Form:                 FormDSN,
			DefaultPort:          9088,
			QuoteStyle:           QuoteDoubleQuote,
			QuotedCaseSensitive:  true,
			UnquotedFold:         FoldPreserve,
			Pagination:           PageFirstSkip,
			ConcatOp:             "||",
			AnalysisOnly:         false,
			SupportsSchema:       false,
			MaintenanceDatabases: []string{},
			NativeDriver:         false,
		},
		ansiBase(core.DialectTeradata, "Teradata", "传统商业/ODBC", 1025, PageTop, false),
		ansiBase(core.DialectHive, "Apache Hive / Impala", "分布式/分析", 10000, PageLimitOffset, true),
		ansiBase(core.DialectSnowflake, "Snowflake", "分布式/分析", 443, PageLimitOffset, false),
		ansiBase(core.DialectTrino, "Trino / Presto", "分布式/分析", 8080, PageLimitOffset, true),
		ansiBase(core.DialectGenericODBC, "通用 ODBC 数据源", "传统商业/ODBC", 0, PageLimitOffset, false),
	}

	m := make(map[core.DialectId]Spec, len(list))
	for _, s := range list {
		m[s.ID] = s
	}
	return m
}

// SpecFor 按方言 ID 获取完整规格；未知方言回退至 generic-odbc 规格
func SpecFor(id core.DialectId) Spec {
	if s, ok := registry[id]; ok {
		return s
	}
	return registry[core.DialectGenericODBC]
}

// AllSpecs 按稳定顺序返回全部 47 个方言规格（供连接向导 API 直接吐出）
func AllSpecs() []Spec {
	out := make([]Spec, 0, len(core.AllDialects))
	for _, id := range core.AllDialects {
		out = append(out, SpecFor(id))
	}
	return out
}
