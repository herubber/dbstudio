package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
)

type SplitSQLRequest struct {
	Body struct {
		Dialect   core.DialectId `json:"dialect" doc:"数据库方言标识"`
		SQL       string         `json:"sql" doc:"待分割的 SQL 脚本文本"`
		CursorPos *int           `json:"cursor_pos,omitempty" doc:"可选光标字节偏移（传入时一并返回光标所在语句下标）"`
	}
}

type SplitStatementItem struct {
	Span   query.StatementSpan `json:"span"`
	Meta   query.StatementMeta `json:"meta"`
	Params []string            `json:"params" nullable:"false"`
}

type SplitSQLResponse struct {
	Body struct {
		Statements     []SplitStatementItem `json:"statements" nullable:"false"`
		ActiveIndex    int                  `json:"active_index" doc:"若传入 cursor_pos 则返回命中语句下标（-1 表示无）"`
		AllNamedParams []string             `json:"all_named_params" nullable:"false"`
	}
}

type CompleteRequest struct {
	Body query.CompletionRequest
}

type CompleteResponse struct {
	Body query.CompletionResponse
}

type EditorContextRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Schema    string `query:"schema" doc:"可选当前 schema"`
	Refresh   bool   `query:"refresh" doc:"是否跳过缓存强制重新自省"`
}

type EditorContextResponse struct {
	Body query.EditorContextSnapshot
}

type HoverHTTPRequest struct {
	Body query.HoverRequest
}

type HoverHTTPResponse struct {
	Body query.HoverResponse
}

type DiagnoseHTTPRequest struct {
	Body query.DiagnoseRequest
}

type DiagnoseHTTPResponse struct {
	Body query.DiagnoseResponse
}

type ExpandStarHTTPRequest struct {
	Body query.ExpandStarRequest
}

type ExpandStarHTTPResponse struct {
	Body query.ExpandStarResponse
}

type QueryPageRequest struct {
	Body query.PageRequest
}

type QueryPageResponse struct {
	Body query.PageResponse
}

type EditBeginRequest struct {
	Body struct {
		SessionID  string `json:"session_id"`
		SQL        string `json:"sql"`
		SchemaHint string `json:"schema_hint,omitempty"`
		TableHint  string `json:"table_hint,omitempty" doc:"多表确认后用户选定的目标表名"`
	}
}

type EditPlanResponse struct {
	Body query.EditPlanResult
}

type EditBatchHTTPRequest struct {
	Body query.EditBatchRequest
}

type EditPreviewResponse struct {
	Body query.EditPreviewResult
}

type EditApplyResponse struct {
	Body query.EditApplyResult
}

func (s *Server) registerQueryRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "splitSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/split",
		Summary:     "按方言规则切分 SQL 脚本、语义分类并提取命名参数",
		Tags:        []string{"Query"},
	}, func(_ context.Context, req *SplitSQLRequest) (*SplitSQLResponse, error) {
		spans := query.SplitSQL(req.Body.Dialect, req.Body.SQL)
		items := make([]SplitStatementItem, 0, len(spans))
		paramSeen := make(map[string]bool)
		allParams := []string{}
		activeIdx := -1

		for i, sp := range spans {
			params := query.ExtractNamedParams(req.Body.Dialect, sp.SQL)
			if params == nil {
				params = []string{}
			}
			for _, p := range params {
				if !paramSeen[p] {
					paramSeen[p] = true
					allParams = append(allParams, p)
				}
			}
			items = append(items, SplitStatementItem{
				Span:   sp,
				Meta:   query.ClassifyStatement(req.Body.Dialect, sp.SQL),
				Params: params,
			})
			if req.Body.CursorPos != nil && *req.Body.CursorPos >= sp.Start && *req.Body.CursorPos <= sp.End {
				activeIdx = i
			}
		}
		if req.Body.CursorPos != nil && activeIdx == -1 && len(spans) > 0 {
			for i, sp := range spans {
				if sp.End <= *req.Body.CursorPos {
					activeIdx = i
				}
			}
			if activeIdx == -1 {
				activeIdx = 0
			}
		}

		resp := &SplitSQLResponse{}
		resp.Body.Statements = items
		resp.Body.ActiveIndex = activeIdx
		resp.Body.AllNamedParams = allParams
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "completeSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/complete",
		Summary:     "7 类上下文方言智能提示补全",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *CompleteRequest) (*CompleteResponse, error) {
		if s.completer == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "补全引擎未初始化", nil))
		}
		res, err := s.completer.Complete(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &CompleteResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getEditorContext",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/editor-context",
		Summary:     "获取或刷新当前会话的编辑器活体自省上下文快照（扩展函数/精确关键字/存储过程签名/外键边）",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *EditorContextRequest) (*EditorContextResponse, error) {
		if s.completer == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "补全引擎未初始化", nil))
		}
		res, err := s.completer.GetEditorContext(ctx, req.SessionID, req.Schema, req.Refresh)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &EditorContextResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "hoverSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/hover",
		Summary:     "解析光标处表/列/外键/存储过程/CTE/内置函数的富文本悬停文档",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *HoverHTTPRequest) (*HoverHTTPResponse, error) {
		if s.completer == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "补全引擎未初始化", nil))
		}
		res, err := s.completer.Hover(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &HoverHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "diagnoseSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/diagnose",
		Summary:     "轻量跨方言静态诊断（未闭合括号引号/低版本函数预警/高危无 WHERE DML/未知表/SELECT * 提示）",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *DiagnoseHTTPRequest) (*DiagnoseHTTPResponse, error) {
		if s.completer == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "补全引擎未初始化", nil))
		}
		res, err := s.completer.Diagnose(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DiagnoseHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "expandStarSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/expand-star",
		Summary:     "一键展开 SELECT * 或 alias.* 为带目标方言引号的完整列清单",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *ExpandStarHTTPRequest) (*ExpandStarHTTPResponse, error) {
		if s.completer == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "补全引擎未初始化", nil))
		}
		res, err := s.completer.ExpandStar(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExpandStarHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "queryPage",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/page",
		Summary:     "分页模式跳页执行 SELECT/WITH 查询",
		Tags:        []string{"Query"},
	}, func(ctx context.Context, req *QueryPageRequest) (*QueryPageResponse, error) {
		if s.runner == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "查询执行器未初始化", nil))
		}
		res, err := s.runner.ExecutePage(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &QueryPageResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "editBegin",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/edit/begin",
		Summary:     "分析结果集可编辑性、真实主键或 JOIN 多表候选清单",
		Tags:        []string{"GridEdit"},
	}, func(ctx context.Context, req *EditBeginRequest) (*EditPlanResponse, error) {
		if s.editor == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "编辑引擎未初始化", nil))
		}
		res, err := s.editor.BeginEdit(ctx, req.Body.SessionID, req.Body.SQL, req.Body.SchemaHint, req.Body.TableHint)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &EditPlanResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "editPreview",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/edit/preview",
		Summary:     "生成结果网格变更对应的目标方言 DML 预览 SQL",
		Tags:        []string{"GridEdit"},
	}, func(ctx context.Context, req *EditBatchHTTPRequest) (*EditPreviewResponse, error) {
		if s.editor == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "编辑引擎未初始化", nil))
		}
		res, err := s.editor.Preview(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &EditPreviewResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "editApply",
		Method:      http.MethodPost,
		Path:        "/api/v1/query/edit/apply",
		Summary:     "执行网格变更并按乐观锁受影响行数做并发冲突拦截",
		Tags:        []string{"GridEdit"},
	}, func(ctx context.Context, req *EditBatchHTTPRequest) (*EditApplyResponse, error) {
		if s.editor == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "编辑引擎未初始化", nil))
		}
		res, err := s.editor.Apply(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &EditApplyResponse{Body: res}, nil
	})
}
