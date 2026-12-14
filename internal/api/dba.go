package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/storage"
)

type ExplainHTTPRequest struct {
	Body dba.ExplainRequest
}

type ExplainHTTPResponse struct {
	Body dba.ExplainReport
}

type DBATargetBody struct {
	ConnID   string `json:"conn_id"`
	Database string `json:"database,omitempty"`
}

type ActivityHTTPRequest struct {
	Body DBATargetBody
}

type ActivityHTTPResponse struct {
	Body dba.ActivitySnapshot
}

type TerminateSessionHTTPRequest struct {
	Body struct {
		ConnID   string `json:"conn_id"`
		Database string `json:"database,omitempty"`
		PID      string `json:"pid"`
		Mode     string `json:"mode,omitempty" enum:"cancel,terminate"`
	}
}

type TerminateSessionHTTPResponse struct {
	Body struct {
		OK bool `json:"ok"`
	}
}

type UsersHTTPRequest struct {
	Body DBATargetBody
}

type UsersHTTPResponse struct {
	Body dba.UserPrivilegeMatrix
}

type VariablesHTTPRequest struct {
	Body struct {
		ConnID   string `json:"conn_id"`
		Database string `json:"database,omitempty"`
		Search   string `json:"search,omitempty"`
	}
}

type VariablesHTTPResponse struct {
	Body dba.ServerVariablesResult
}

type TasksListResponse struct {
	Body struct {
		Tasks []storage.ScheduledTask `json:"tasks" nullable:"false"`
	}
}

type SaveTaskHTTPRequest struct {
	Body storage.ScheduledTask
}

type TaskHTTPResponse struct {
	Body storage.ScheduledTask
}

type TaskIDPath struct {
	TaskID string `path:"task_id"`
}

type TaskRunsPath struct {
	TaskID string `path:"task_id"`
	Limit  int    `query:"limit"`
}

type TaskRunHTTPResponse struct {
	Body storage.TaskRunRecord
}

type TaskRunsListResponse struct {
	Body struct {
		Runs []storage.TaskRunRecord `json:"runs" nullable:"false"`
	}
}

type ValidateCronHTTPRequest struct {
	Body struct {
		CronExpr string `json:"cron_expr"`
	}
}

type ValidateCronHTTPResponse struct {
	Body dba.CronValidationResult
}

func (s *Server) registerDBARoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "dba-explain",
		Method:      http.MethodPost,
		Path:        "/api/v1/dba/explain",
		Summary:     "多方言执行计划分析（归一化树 + 火焰占比 + 静态反模式规则诊断）",
		Tags:        []string{"dba"},
	}, func(ctx context.Context, input *ExplainHTTPRequest) (*ExplainHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "DBA 运维服务未初始化", nil))
		}
		rep, err := s.dba.Explain(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExplainHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "dba-activity",
		Method:      http.MethodPost,
		Path:        "/api/v1/dba/activity",
		Summary:     "实时查询数据库活跃会话与锁等待链",
		Tags:        []string{"dba"},
	}, func(ctx context.Context, input *ActivityHTTPRequest) (*ActivityHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "DBA 运维服务未初始化", nil))
		}
		snap, err := s.dba.ListActivity(ctx, input.Body.ConnID, input.Body.Database)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ActivityHTTPResponse{Body: *snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "dba-activity-terminate",
		Method:      http.MethodPost,
		Path:        "/api/v1/dba/activity/terminate",
		Summary:     "取消指定会话查询或终止阻塞会话",
		Tags:        []string{"dba"},
	}, func(ctx context.Context, input *TerminateSessionHTTPRequest) (*TerminateSessionHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "DBA 运维服务未初始化", nil))
		}
		if err := s.dba.TerminateSession(ctx, input.Body.ConnID, input.Body.Database, input.Body.PID, input.Body.Mode); err != nil {
			return nil, mapHumaError(err)
		}
		resp := &TerminateSessionHTTPResponse{}
		resp.Body.OK = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "dba-users",
		Method:      http.MethodPost,
		Path:        "/api/v1/dba/users",
		Summary:     "查询数据库用户/角色与权限矩阵",
		Tags:        []string{"dba"},
	}, func(ctx context.Context, input *UsersHTTPRequest) (*UsersHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "DBA 运维服务未初始化", nil))
		}
		res, err := s.dba.ListUsers(ctx, input.Body.ConnID, input.Body.Database)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &UsersHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "dba-variables",
		Method:      http.MethodPost,
		Path:        "/api/v1/dba/variables",
		Summary:     "检索数据库服务器运行参数与系统变量",
		Tags:        []string{"dba"},
	}, func(ctx context.Context, input *VariablesHTTPRequest) (*VariablesHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "DBA 运维服务未初始化", nil))
		}
		res, err := s.dba.ListVariables(ctx, input.Body.ConnID, input.Body.Database, input.Body.Search)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &VariablesHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-list",
		Method:      http.MethodGet,
		Path:        "/api/v1/tasks",
		Summary:     "列出全部定期任务与备份计划",
		Tags:        []string{"tasks"},
	}, func(ctx context.Context, _ *struct{}) (*TasksListResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "定期任务服务未初始化", nil))
		}
		list, err := s.dba.ListTasks(ctx)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &TasksListResponse{}
		resp.Body.Tasks = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-save",
		Method:      http.MethodPost,
		Path:        "/api/v1/tasks",
		Summary:     "新建或更新定期任务（.dbbak 备份计划 / 定时 SQL）",
		Tags:        []string{"tasks"},
	}, func(ctx context.Context, input *SaveTaskHTTPRequest) (*TaskHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "定期任务服务未初始化", nil))
		}
		saved, err := s.dba.SaveTask(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TaskHTTPResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-delete",
		Method:      http.MethodDelete,
		Path:        "/api/v1/tasks/{task_id}",
		Summary:     "删除定期任务及其历史记录",
		Tags:        []string{"tasks"},
	}, func(ctx context.Context, req *TaskIDPath) (*struct{}, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "定期任务服务未初始化", nil))
		}
		if err := s.dba.DeleteTask(ctx, req.TaskID); err != nil {
			return nil, mapHumaError(err)
		}
		return nil, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-run-now",
		Method:      http.MethodPost,
		Path:        "/api/v1/tasks/{task_id}/run",
		Summary:     "立即触发执行一次定期任务并记录结果",
		Tags:        []string{"tasks"},
	}, func(ctx context.Context, req *TaskIDPath) (*TaskRunHTTPResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "定期任务服务未初始化", nil))
		}
		rec, err := s.dba.TriggerTask(ctx, req.TaskID, "manual")
		if err != nil {
			// 若已记录失败回执也返回可读错误
			return nil, mapHumaError(err)
		}
		return &TaskRunHTTPResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-runs-list",
		Method:      http.MethodGet,
		Path:        "/api/v1/tasks/{task_id}/runs",
		Summary:     "查询指定定期任务的历史运行记录",
		Tags:        []string{"tasks"},
	}, func(ctx context.Context, req *TaskRunsPath) (*TaskRunsListResponse, error) {
		if s.dba == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "定期任务服务未初始化", nil))
		}
		runs, err := s.dba.ListTaskRuns(ctx, req.TaskID, req.Limit)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &TaskRunsListResponse{}
		resp.Body.Runs = runs
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "tasks-validate-cron",
		Method:      http.MethodPost,
		Path:        "/api/v1/tasks/validate-cron",
		Summary:     "校验 5 段标准 Cron 表达式并预测未来 5 次触发时刻",
		Tags:        []string{"tasks"},
	}, func(_ context.Context, input *ValidateCronHTTPRequest) (*ValidateCronHTTPResponse, error) {
		return &ValidateCronHTTPResponse{Body: dba.ValidateCron(input.Body.CronExpr)}, nil
	})
}
