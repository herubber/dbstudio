package catalog

import (
	"context"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// TableKind 表级对象类型
type TableKind string

const (
	KindTable TableKind = "table"
	KindView  TableKind = "view"
	KindMView TableKind = "mview"
)

// RoutineKind 程序体与触发器对象类型
type RoutineKind string

const (
	KindFunction  RoutineKind = "function"
	KindProcedure RoutineKind = "procedure"
	KindTrigger   RoutineKind = "trigger"
)

// ObjectKind 单对象源码查询支持的对象类别
type ObjectKind string

const (
	ObjectTable     ObjectKind = "table"
	ObjectView      ObjectKind = "view"
	ObjectMView     ObjectKind = "mview"
	ObjectFunction  ObjectKind = "function"
	ObjectProcedure ObjectKind = "procedure"
	ObjectTrigger   ObjectKind = "trigger"
)

// DatabaseInfo 数据库目录条目
type DatabaseInfo struct {
	Name      string `json:"name"`
	Charset   string `json:"charset,omitempty"`
	Collation string `json:"collation,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Comment   string `json:"comment,omitempty"`
}

// SchemaInfo 模式目录条目（PG/Kingbase/MSSQL/Oracle 等支持模式的方言）
type SchemaInfo struct {
	Name    string `json:"name"`
	Owner   string `json:"owner,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// TableSummary 表/视图/物化视图摘要（供对象树懒加载与补全快速消费）
type TableSummary struct {
	Schema        string    `json:"schema,omitempty"`
	Name          string    `json:"name"`
	Kind          TableKind `json:"kind" enum:"table,view,mview"`
	Comment       string    `json:"comment,omitempty"`
	EstimatedRows *int64    `json:"estimated_rows,omitempty"`
	Engine        string    `json:"engine,omitempty"`
}

// ColumnDef 权威列定义（直接来自系统目录，零 SQL 文本往返失真）
type ColumnDef struct {
	Name          string  `json:"name"`
	OriginalName  string  `json:"original_name,omitempty"` // 改表 Diff 识别列重命名用，目录自省时为空
	Ordinal       int     `json:"ordinal"`
	DataType      string  `json:"data_type"`
	Nullable      bool    `json:"nullable"`
	DefaultExpr   *string `json:"default_expr,omitempty"`
	AutoIncrement bool    `json:"auto_increment"`
	IsPrimaryKey  bool    `json:"is_primary_key"`
	Comment       string  `json:"comment,omitempty"`
	Charset       string  `json:"charset,omitempty"`
	Collation     string  `json:"collation,omitempty"`
}

// IndexDef 索引/唯一约束定义
type IndexDef struct {
	Name         string   `json:"name"`
	Columns      []string `json:"columns" nullable:"false"`
	Unique       bool     `json:"unique"`
	Primary      bool     `json:"primary"`
	IndexType    string   `json:"index_type,omitempty"`
	Where        string   `json:"where,omitempty"`        // 条件索引（Partial/Filtered Index）WHERE 谓词
	Concurrently bool     `json:"concurrently,omitempty"` // PG 族并发创建索引（不阻塞写入）
	Comment      string   `json:"comment,omitempty"`      // 索引注释（MySQL / PG 等支持）
}

// ForeignKeyDef 外键约束定义
type ForeignKeyDef struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns" nullable:"false"`
	RefSchema  string   `json:"ref_schema,omitempty"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns" nullable:"false"`
	OnDelete   string   `json:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty"`
}

// CheckDef 检查约束定义
type CheckDef struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

// TriggerDef 表触发器定义
type TriggerDef struct {
	Name   string `json:"name"`
	Timing string `json:"timing,omitempty"`
	Event  string `json:"event,omitempty"`
	SQL    string `json:"sql"`
}

// TableSchema 规范化权威表结构模型（对象树/设计表/ER图/补全/编辑/结构比对/迁移唯一事实源）
type TableSchema struct {
	Schema      string          `json:"schema,omitempty"`
	Name        string          `json:"name"`
	Kind        TableKind       `json:"kind" enum:"table,view,mview"`
	Comment     string          `json:"comment,omitempty"`
	Engine      string          `json:"engine,omitempty"`
	Charset     string          `json:"charset,omitempty"`
	Collation   string          `json:"collation,omitempty"`
	Columns     []ColumnDef     `json:"columns" nullable:"false"`
	PrimaryKey  []string        `json:"primary_key" nullable:"false"`
	Indexes     []IndexDef      `json:"indexes" nullable:"false"`
	ForeignKeys []ForeignKeyDef `json:"foreign_keys" nullable:"false"`
	Checks      []CheckDef      `json:"checks" nullable:"false"`
	Triggers    []TriggerDef    `json:"triggers" nullable:"false"`
}

// RoutineParam 存储过程或自定义函数的单个参数定义
type RoutineParam struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Mode        string `json:"mode,omitempty"`         // IN | OUT | INOUT | VARIADIC
	DefaultExpr string `json:"default_expr,omitempty"` // 参数默认值表达式（若声明）
}

// RoutineInfo 函数/存储过程/触发器目录条目（含可选参数签名、语言、状态与 OID，兼容对象树、智能补全与调试器）
type RoutineInfo struct {
	Schema       string         `json:"schema,omitempty"`
	Name         string         `json:"name"`
	Kind         RoutineKind    `json:"kind" enum:"function,procedure,trigger"`
	OID          string         `json:"oid,omitempty"`           // PG pg_proc.oid / MSSQL object_id / Oracle OBJECT_ID
	SpecificName string         `json:"specific_name,omitempty"` // 区分同名重载的唯一标识或身份参数串
	Language     string         `json:"language,omitempty"`      // plpgsql / sql / plsql / tsql / mysql
	Status       string         `json:"status,omitempty"`        // VALID / INVALID（Oracle / DM 等支持对象有效性）
	SubKind      string         `json:"sub_kind,omitempty"`      // scalar / table / procedure / trigger
	Params       []RoutineParam `json:"params,omitempty"`
	Signature    string         `json:"signature,omitempty"`
	ReturnType   string         `json:"return_type,omitempty"`
	Comment      string         `json:"comment,omitempty"`
}

// LiveFunctionInfo 运行时活体自省采集的当前实例内置/扩展函数或系统过程
type LiveFunctionInfo struct {
	Name        string `json:"name"`
	Schema      string `json:"schema,omitempty"`
	Signature   string `json:"signature,omitempty"`
	ReturnType  string `json:"return_type,omitempty"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
}

// ForeignKeyEdge 表间外键关系边（供智能 JOIN 与 ON 等值条件推荐及 Hover 提示使用）
type ForeignKeyEdge struct {
	FromTable string `json:"from_table"`
	FromCol   string `json:"from_col"`
	ToTable   string `json:"to_table"`
	ToCol     string `json:"to_col"`
}

// LiveCatalogSnapshot 会话级运行时活体自省输出（精准关键字 + 扩展函数）
type LiveCatalogSnapshot struct {
	Functions []LiveFunctionInfo `json:"functions" nullable:"false"`
	Keywords  []string           `json:"keywords" nullable:"false"`
}

// Provider 各方言家族统一实现的系统目录自省接口
type Provider interface {
	ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error)
	ListSchemas(ctx context.Context, conn driver.Conn) ([]SchemaInfo, error)
	ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error)
	IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error)
	ListRoutines(ctx context.Context, conn driver.Conn, schema string) ([]RoutineInfo, error)
	GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, schema, name string) (string, error)
}

// ProviderFor 按方言与真实线协议返回对应系统目录 Provider（全量 47 方言 100% 覆盖）
func ProviderFor(id core.DialectId) (Provider, error) {
	switch id {
	case core.DialectKingbaseOracle, core.DialectPolarDBO:
		// 金仓 Oracle 模式与 PolarDB-O 底层元数据均位于 pg_catalog
		return postgresProvider{}, nil
	case core.DialectDM:
		return oracleDMProvider{isDM: true}, nil
	case core.DialectOracle, core.DialectOceanBaseOracle:
		return oracleDMProvider{isDM: false}, nil
	case core.DialectOscar, core.DialectSybase:
		return ansiODBCProvider{}, nil
	}
	switch id.Family() {
	case core.FamilyMySQLLike:
		return mysqlProvider{}, nil
	case core.FamilyPGLike:
		return postgresProvider{}, nil
	case core.FamilyTSQL:
		return mssqlProvider{}, nil
	case core.FamilySQLite:
		return sqliteProvider{}, nil
	case core.FamilyClickHouse:
		return clickhouseProvider{}, nil
	case core.FamilyOracleLike:
		return oracleDMProvider{isDM: false}, nil
	default:
		return ansiODBCProvider{}, nil
	}
}
