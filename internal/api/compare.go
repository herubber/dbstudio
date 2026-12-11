package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"dbstudio/internal/compare"
	"dbstudio/internal/core"
)

type CompareCapabilitiesResponse struct {
	Body compare.SQLGlotStatus
}

type SchemaCompareHTTPRequest struct {
	Body compare.SchemaCompareRequest
}

type SchemaCompareHTTPResponse struct {
	Body compare.SchemaCompareReport
}

type SchemaSyncApplyHTTPRequest struct {
	Body compare.SchemaSyncApplyRequest
}

type SchemaSyncApplyHTTPResponse struct {
	Body compare.SchemaSyncApplyResult
}

type DataCompareHTTPRequest struct {
	Body compare.DataCompareRequest
}

type DataCompareHTTPResponse struct {
	Body compare.DataCompareReport
}

type DataSyncHTTPRequest struct {
	Body compare.DataSyncRequest
}

type DataSyncPreviewHTTPResponse struct {
	Body compare.DataSyncPreviewResult
}

func (s *Server) registerCompareRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-capabilities",
		Method:      http.MethodGet,
		Path:        "/api/v1/compare/capabilities",
		Summary:     "查询双向比对可选插件（sqlglot-worker）探测状态",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, _ *struct{}) (*CompareCapabilitiesResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		return &CompareCapabilitiesResponse{Body: s.compare.Capabilities(ctx)}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-schema",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/schema",
		Summary:     "第 1 步：只读双向结构比对（含异构映射、风险分级与目标 DDL 预览）",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *SchemaCompareHTTPRequest) (*SchemaCompareHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rep, err := s.compare.CompareSchema(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SchemaCompareHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-schema-apply",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/schema/apply",
		Summary:     "第 2 步：应用用户审核勾选的结构同步 DDL 至目标库",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *SchemaSyncApplyHTTPRequest) (*SchemaSyncApplyHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.ApplySchemaSync(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SchemaSyncApplyHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data",
		Summary:     "第 1 步：主键流式有序归并数据比对（单表 / 多表）",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataCompareHTTPRequest) (*DataCompareHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rep, err := s.compare.CompareData(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DataCompareHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-preview-sql",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/preview-sql",
		Summary:     "预览勾选数据差异的目标方言同步 DML 脚本",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataSyncHTTPRequest) (*DataSyncPreviewHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.PreviewDataSyncSQL(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DataSyncPreviewHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-apply",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/apply",
		Summary:     "第 2 步：提交后台流式数据同步任务至 Job Center",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataSyncHTTPRequest) (*JobRecordResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rec, err := s.compare.StartDataSyncJob(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})
}
