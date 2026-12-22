package debugger

import (
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
)

// DebugStatus 调试会话状态枚举
type DebugStatus string

const (
	StatusStarting DebugStatus = "starting"
	StatusRunning  DebugStatus = "running"
	StatusPaused   DebugStatus = "paused"
	StatusFinished DebugStatus = "finished"
	StatusAborted  DebugStatus = "aborted"
	StatusError    DebugStatus = "error"
)

// StepAction 调试单步控制动作枚举
type StepAction string

const (
	ActionContinue StepAction = "continue"
	ActionStepOver StepAction = "step_over"
	ActionStepInto StepAction = "step_into"
	ActionStepOut  StepAction = "step_out"
)

// ProbeResult 当前数据库连接对存储过程/函数调试的能力探测与前置指引
type ProbeResult struct {
	Supported  bool     `json:"supported"`
	Mode       string   `json:"mode" enum:"native,instrumented,none"`
	Ready      bool     `json:"ready"`
	Backend    string   `json:"backend,omitempty" doc:"pldbgapi / dbe_pldebugger / dbms_debug / mysql_instrumented / none"`
	Message    string   `json:"message"`
	SetupHints []string `json:"setup_hints,omitempty" doc:"未就绪时的安装/授权/编译配置指引"`
	Warnings   []string `json:"warnings,omitempty" doc:"调试模式注意事项与风险提示"`
}

// StackFrame 调试暂停时的单层调用栈帧
type StackFrame struct {
	Level      int    `json:"level"`
	TargetName string `json:"target_name"`
	FuncOID    string `json:"func_oid,omitempty"`
	Line       int    `json:"line"`
	Args       string `json:"args,omitempty"`
}

// Variable 调试暂停时的参数或局部变量快照
type Variable struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	Value   string `json:"value"`
	IsNull  bool   `json:"is_null,omitempty"`
	IsConst bool   `json:"is_const,omitempty"`
	Class   string `json:"class,omitempty" doc:"A=参数 / L=局部变量 / G=包变量"`
	Line    int    `json:"line,omitempty"`
}

// StartRequest 启动存储过程/函数调试会话请求
type StartRequest struct {
	SessionID         string               `json:"session_id"`
	OwnerClientID     string               `json:"owner_client_id,omitempty"`
	Kind              catalog.RoutineKind  `json:"kind" enum:"function,procedure,trigger"`
	Schema            string               `json:"schema,omitempty"`
	Name              string               `json:"name"`
	OID               string               `json:"oid,omitempty"`
	SubKind           string               `json:"sub_kind,omitempty"`
	ReturnType        string               `json:"return_type,omitempty"`
	Source            string               `json:"source,omitempty"`
	Params            []routine.ParamInput `json:"params,omitempty"`
	Breakpoints       []int                `json:"breakpoints,omitempty" doc:"编辑器 1-based 行号断点列表"`
	RollbackAfter     bool                 `json:"rollback_after,omitempty" doc:"在独立事务中调试并在结束/中止后自动 ROLLBACK"`
	AllowInstrumented bool                 `json:"allow_instrumented,omitempty" doc:"显式授权 MySQL 沙箱插桩单步模式"`
}

// DebugState 调试会话全量状态快照（用于 HTTP 响应与 WS debug.state 实时推流）
type DebugState struct {
	DebugID        string                     `json:"debug_id"`
	SessionID      string                     `json:"session_id"`
	Status         DebugStatus                `json:"status" enum:"starting,running,paused,finished,aborted,error"`
	Mode           string                     `json:"mode" enum:"native,instrumented,none"`
	Backend        string                     `json:"backend,omitempty"`
	CurrentLine    int                        `json:"current_line,omitempty" doc:"映射到完整源码编辑器的 1-based 当前行"`
	BodyLineOffset int                        `json:"body_line_offset,omitempty"`
	CurrentTarget  string                     `json:"current_target,omitempty"`
	GeneratedSQL   string                     `json:"generated_sql,omitempty"`
	Breakpoints    []int                      `json:"breakpoints" nullable:"false"`
	Frames         []StackFrame               `json:"frames" nullable:"false"`
	Variables      []Variable                 `json:"variables" nullable:"false"`
	Outputs        []routine.ParamOutput      `json:"outputs" nullable:"false"`
	ResultSets     []routine.ResultSetPayload `json:"result_sets" nullable:"false"`
	Notices        []driver.ServerNotice      `json:"notices" nullable:"false"`
	RolledBack     bool                       `json:"rolled_back,omitempty"`
	CanSetVariable bool                       `json:"can_set_variable,omitempty"`
	Error          *core.DbError              `json:"error,omitempty"`
}

// DebugOutputEvent 调试期间实时推送的单条过程输出事件
type DebugOutputEvent struct {
	DebugID string              `json:"debug_id"`
	Notice  driver.ServerNotice `json:"notice"`
}
