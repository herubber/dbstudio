package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
)

type RoutineDetailHTTPRequest struct {
	SessionID string              `path:"session_id" doc:"会话 ID"`
	Kind      catalog.RoutineKind `query:"kind" required:"true" enum:"function,procedure,trigger" doc:"对象类型"`
	Name      string              `query:"name" required:"true" doc:"对象名称"`
	Schema    string              `query:"schema" doc:"可选模式名"`
	OID       string              `query:"oid" doc:"可选对象 OID（区分 PG 重载函数）"`
}

type RoutineDetailHTTPResponse struct {
	Body routine.RoutineDetail
}

type RoutineTemplateHTTPRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Body      struct {
		Kind   catalog.RoutineKind `json:"kind" enum:"function,procedure,trigger" doc:"对象类型"`
		Schema string              `json:"schema,omitempty" doc:"可选模式名"`
		Name   string              `json:"name,omitempty" doc:"可选名称"`
	}
}

type RoutineTemplateHTTPResponse struct {
	Body routine.TemplateResult
}

type RoutineCompileHTTPRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Body      struct {
		Kind         catalog.RoutineKind `json:"kind" enum:"function,procedure,trigger" doc:"对象类型"`
		Schema       string              `json:"schema,omitempty" doc:"可选模式名"`
		Name         string              `json:"name,omitempty" doc:"可选对象名称"`
		OID          string              `json:"oid,omitempty" doc:"可选对象 OID"`
		Source       string              `json:"source" required:"true" doc:"待编译部署的完整 DDL 源码"`
		CompileDebug bool                `json:"compile_debug,omitempty" doc:"Oracle/达梦编译后是否启用 DEBUG 符号"`
	}
}

type RoutineCompileHTTPResponse struct {
	Body routine.CompileResult
}

type RoutineExecuteHTTPRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Body      struct {
		Kind          catalog.RoutineKind  `json:"kind" enum:"function,procedure,trigger" doc:"对象类型"`
		Schema        string               `json:"schema,omitempty" doc:"可选模式名"`
		Name          string               `json:"name" required:"true" doc:"对象名称"`
		OID           string               `json:"oid,omitempty" doc:"可选对象 OID"`
		SubKind       string               `json:"sub_kind,omitempty" doc:"scalar / table / procedure"`
		ReturnType    string               `json:"return_type,omitempty" doc:"返回值类型"`
		Params        []routine.ParamInput `json:"params,omitempty" doc:"入参/出参输入列表"`
		RollbackAfter bool                 `json:"rollback_after,omitempty" doc:"在独立事务中试跑并自动回滚"`
		MaxRows       int                  `json:"max_rows,omitempty" doc:"单结果集最大行数（默认 500）"`
	}
}

type RoutineExecuteHTTPResponse struct {
	Body routine.ExecuteResult
}

func (s *Server) registerRoutineRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getRoutineDetail",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/routines/detail",
		Summary:     "获取存储过程/函数/触发器的完整元数据、可编辑源码与版本差异提示",
		Tags:        []string{"Routine"},
	}, func(ctx context.Context, req *RoutineDetailHTTPRequest) (*RoutineDetailHTTPResponse, error) {
		if s.routines == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "程序体服务未初始化", nil))
		}
		res, err := s.routines.GetDetail(ctx, req.SessionID, req.Kind, req.Schema, req.Name, req.OID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &RoutineDetailHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "generateRoutineTemplate",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/routines/template",
		Summary:     "按当前方言及数据库版本生成新建存储过程/函数/触发器模板",
		Tags:        []string{"Routine"},
	}, func(ctx context.Context, req *RoutineTemplateHTTPRequest) (*RoutineTemplateHTTPResponse, error) {
		if s.routines == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "程序体服务未初始化", nil))
		}
		res, err := s.routines.GenerateTemplate(ctx, routine.TemplateRequest{
			SessionID: req.SessionID,
			Kind:      req.Body.Kind,
			Schema:    req.Body.Schema,
			Name:      req.Body.Name,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &RoutineTemplateHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compileRoutine",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/routines/compile",
		Summary:     "编译保存存储过程/函数/触发器并返回精准行列错误诊断与对象有效性",
		Tags:        []string{"Routine"},
	}, func(ctx context.Context, req *RoutineCompileHTTPRequest) (*RoutineCompileHTTPResponse, error) {
		if s.routines == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "程序体服务未初始化", nil))
		}
		res, err := s.routines.Compile(ctx, routine.CompileRequest{
			SessionID:    req.SessionID,
			Kind:         req.Body.Kind,
			Schema:       req.Body.Schema,
			Name:         req.Body.Name,
			OID:          req.Body.OID,
			Source:       req.Body.Source,
			CompileDebug: req.Body.CompileDebug,
		}, func(n driver.ServerNotice) {
			if s.wsHub != nil {
				s.wsHub.broadcast("routine.notice", map[string]any{
					"session_id": req.SessionID,
					"notice":     n,
				})
			}
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &RoutineCompileHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "executeRoutine",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/routines/execute",
		Summary:     "参数化试跑存储过程/函数（支持 IN/OUT/INOUT、多结果集、实时日志与事务回滚沙箱）",
		Tags:        []string{"Routine"},
	}, func(ctx context.Context, req *RoutineExecuteHTTPRequest) (*RoutineExecuteHTTPResponse, error) {
		if s.routines == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "程序体服务未初始化", nil))
		}
		res, err := s.routines.Execute(ctx, routine.ExecuteRequest{
			SessionID:     req.SessionID,
			Kind:          req.Body.Kind,
			Schema:        req.Body.Schema,
			Name:          req.Body.Name,
			OID:           req.Body.OID,
			SubKind:       req.Body.SubKind,
			ReturnType:    req.Body.ReturnType,
			Params:        req.Body.Params,
			RollbackAfter: req.Body.RollbackAfter,
			MaxRows:       req.Body.MaxRows,
		}, func(n driver.ServerNotice) {
			if s.wsHub != nil {
				s.wsHub.broadcast("routine.notice", map[string]any{
					"session_id": req.SessionID,
					"notice":     n,
				})
			}
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &RoutineExecuteHTTPResponse{Body: res}, nil
	})
}
