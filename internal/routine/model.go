package routine

import (
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// RoutineDetail 单个存储过程/函数/触发器的完整工作区视图快照
type RoutineDetail struct {
	Info          catalog.RoutineInfo `json:"info"`
	Source        string              `json:"source"`
	Dialect       core.DialectId      `json:"dialect"`
	ServerVersion string              `json:"server_version,omitempty"`
	Capabilities  core.Capabilities   `json:"capabilities"`
	VersionNotes  []string            `json:"version_notes,omitempty" doc:"当前方言及版本的语法/调试注意事项"`
}

// TemplateRequest 新建存储过程/函数/触发器模板请求
type TemplateRequest struct {
	SessionID string              `json:"session_id"`
	Kind      catalog.RoutineKind `json:"kind" enum:"function,procedure,trigger"`
	Schema    string              `json:"schema,omitempty"`
	Name      string              `json:"name,omitempty"`
}

// TemplateResult 模板生成结果
type TemplateResult struct {
	Source       string   `json:"source"`
	Dialect      string   `json:"dialect"`
	VersionNotes []string `json:"version_notes,omitempty"`
}

// CompileRequest 编译/保存部署存储过程/函数/触发器请求
type CompileRequest struct {
	SessionID    string              `json:"session_id"`
	Kind         catalog.RoutineKind `json:"kind" enum:"function,procedure,trigger"`
	Schema       string              `json:"schema,omitempty"`
	Name         string              `json:"name,omitempty"`
	OID          string              `json:"oid,omitempty"`
	Source       string              `json:"source"`
	CompileDebug bool                `json:"compile_debug,omitempty" doc:"Oracle/达梦编译后是否附加 COMPILE DEBUG 以支持原生调试"`
}

// CompileResult 编译/保存结果（含精确行列错误、警告及对象有效性状态）
type CompileResult struct {
	Success       bool                     `json:"success"`
	Status        string                   `json:"status,omitempty" doc:"VALID / INVALID / ERROR"`
	DurationMs    int64                    `json:"duration_ms"`
	AffectedRows  int64                    `json:"affected_rows,omitempty"`
	Diagnostics   []core.CompileDiagnostic `json:"diagnostics" nullable:"false"`
	Notices       []driver.ServerNotice    `json:"notices" nullable:"false"`
	RefreshedInfo *catalog.RoutineInfo     `json:"refreshed_info,omitempty"`
	Error         *core.DbError            `json:"error,omitempty"`
}

// ParamInput 试跑时传入的单个参数值
type ParamInput struct {
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Mode   string `json:"mode,omitempty"` // IN | OUT | INOUT | VARIADIC
	Value  string `json:"value,omitempty"`
	IsNull bool   `json:"is_null,omitempty"`
	IsRaw  bool   `json:"is_raw,omitempty" doc:"为 true 时按原始 SQL 表达式拼接（如 ARRAY[1,2]、NOW()）"`
}

// ParamOutput 试跑结束后回读的返回值或 OUT/INOUT 参数结果
type ParamOutput struct {
	Name  string `json:"name"`
	Mode  string `json:"mode"` // RETURN | OUT | INOUT
	Type  string `json:"type,omitempty"`
	Value any    `json:"value"`
}

// ResultSetPayload 面向前后端契约的强语义结果集（行单元格已转为 ValueWire）
type ResultSetPayload struct {
	Columns   []driver.ColumnMeta `json:"columns" nullable:"false"`
	Rows      [][]any             `json:"rows" nullable:"false"`
	Truncated bool                `json:"truncated,omitempty"`
}

// ExecuteRequest 可视化参数试跑请求
type ExecuteRequest struct {
	SessionID     string              `json:"session_id"`
	Kind          catalog.RoutineKind `json:"kind" enum:"function,procedure,trigger"`
	Schema        string              `json:"schema,omitempty"`
	Name          string              `json:"name"`
	OID           string              `json:"oid,omitempty"`
	SubKind       string              `json:"sub_kind,omitempty"`
	ReturnType    string              `json:"return_type,omitempty"`
	Params        []ParamInput        `json:"params,omitempty"`
	RollbackAfter bool                `json:"rollback_after,omitempty" doc:"是否在独立事务中执行并在结束后自动 ROLLBACK（沙箱试跑）"`
	MaxRows       int                 `json:"max_rows,omitempty" doc:"每个结果集最多返回行数（默认 500）"`
}

// ExecuteResult 试跑完整执行结果
type ExecuteResult struct {
	Success      bool                     `json:"success"`
	DurationMs   int64                    `json:"duration_ms"`
	GeneratedSQL string                   `json:"generated_sql"`
	RolledBack   bool                     `json:"rolled_back,omitempty"`
	RollbackNote string                   `json:"rollback_note,omitempty"`
	AffectedRows int64                    `json:"affected_rows,omitempty"`
	Outputs      []ParamOutput            `json:"outputs" nullable:"false"`
	ResultSets   []ResultSetPayload       `json:"result_sets" nullable:"false"`
	Notices      []driver.ServerNotice    `json:"notices" nullable:"false"`
	Diagnostics  []core.CompileDiagnostic `json:"diagnostics" nullable:"false"`
	Error        *core.DbError            `json:"error,omitempty"`
}
