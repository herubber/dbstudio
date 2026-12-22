package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/debugger"
)

type DebugProbeHTTPRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Schema    string `query:"schema" doc:"可选模式名"`
	Name      string `query:"name" doc:"可选对象名称"`
	Kind      string `query:"kind" doc:"可选对象类型 function / procedure"`
}

type DebugProbeHTTPResponse struct {
	Body debugger.ProbeResult
}

type DebugStartHTTPRequest struct {
	Body debugger.StartRequest
}

type DebugStateHTTPResponse struct {
	Body debugger.DebugState
}

type DebugIDPath struct {
	DebugID string `path:"debug_id" doc:"调试会话 ID"`
}

type DebugStepHTTPRequest struct {
	DebugID string `path:"debug_id" doc:"调试会话 ID"`
	Body    struct {
		Action debugger.StepAction `json:"action" required:"true" enum:"continue,step_over,step_into,step_out" doc:"步进动作"`
	}
}

type DebugBreakpointsHTTPRequest struct {
	DebugID string `path:"debug_id" doc:"调试会话 ID"`
	Body    struct {
		Breakpoints []int `json:"breakpoints" nullable:"false" doc:"完整编辑器 1-based 行号断点列表"`
	}
}

type DebugBreakpointsHTTPResponse struct {
	Body struct {
		Breakpoints []int `json:"breakpoints" nullable:"false"`
	}
}

type DebugSetVarHTTPRequest struct {
	DebugID string `path:"debug_id" doc:"调试会话 ID"`
	Body    struct {
		Name  string `json:"name" required:"true" doc:"变量名"`
		Value string `json:"value" required:"true" doc:"新值文本"`
	}
}

type DebugSetVarHTTPResponse struct {
	Body struct {
		Variables []debugger.Variable `json:"variables" nullable:"false"`
	}
}

func (s *Server) registerDebugRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "probeDebugger",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/debug/probe",
		Summary:     "探测当前数据库连接的过程调试器支持级别、服务端扩展/权限状态与配置指引",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugProbeHTTPRequest) (*DebugProbeHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		res, err := s.debugger.Probe(ctx, req.SessionID, req.Schema, req.Name, req.Kind)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DebugProbeHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startDebugSession",
		Method:      http.MethodPost,
		Path:        "/api/v1/debug/sessions",
		Summary:     "启动双连接存储过程/函数断点调试会话",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugStartHTTPRequest) (*DebugStateHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		st, err := s.debugger.Start(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DebugStateHTTPResponse{Body: st}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getDebugState",
		Method:      http.MethodGet,
		Path:        "/api/v1/debug/sessions/{debug_id}",
		Summary:     "查询调试会话当前状态、栈帧与局部变量快照",
		Tags:        []string{"Debugger"},
	}, func(_ context.Context, req *DebugIDPath) (*DebugStateHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		st, err := s.debugger.GetState(req.DebugID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DebugStateHTTPResponse{Body: st}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "stepDebugSession",
		Method:      http.MethodPost,
		Path:        "/api/v1/debug/sessions/{debug_id}/step",
		Summary:     "推进暂停中的调试会话（继续/步过/步入/步出）",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugStepHTTPRequest) (*DebugStateHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		st, err := s.debugger.Step(ctx, req.DebugID, req.Body.Action)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DebugStateHTTPResponse{Body: st}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "setDebugBreakpoints",
		Method:      http.MethodPut,
		Path:        "/api/v1/debug/sessions/{debug_id}/breakpoints",
		Summary:     "动态更新活跃调试会话的行号断点列表",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugBreakpointsHTTPRequest) (*DebugBreakpointsHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		bps, err := s.debugger.SetBreakpoints(ctx, req.DebugID, req.Body.Breakpoints)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &DebugBreakpointsHTTPResponse{}
		resp.Body.Breakpoints = bps
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "setDebugVariable",
		Method:      http.MethodPost,
		Path:        "/api/v1/debug/sessions/{debug_id}/variables",
		Summary:     "在暂停态修改指定局部变量的值（仅原生内核调试支持）",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugSetVarHTTPRequest) (*DebugSetVarHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		vars, err := s.debugger.SetVariable(ctx, req.DebugID, req.Body.Name, req.Body.Value)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &DebugSetVarHTTPResponse{}
		resp.Body.Variables = vars
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "stopDebugSession",
		Method:      http.MethodDelete,
		Path:        "/api/v1/debug/sessions/{debug_id}",
		Summary:     "中止调试会话并立即释放双物理连接与临时资源",
		Tags:        []string{"Debugger"},
	}, func(ctx context.Context, req *DebugIDPath) (*DebugStateHTTPResponse, error) {
		if s.debugger == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "调试器服务未初始化", nil))
		}
		st, err := s.debugger.Stop(ctx, req.DebugID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DebugStateHTTPResponse{Body: st}, nil
	})
}
