package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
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

type DataDiffExportHTTPRequest struct {
	Body compare.DataDiffExportRequest
}

type DataRowPatchHTTPRequest struct {
	Body compare.DataRowPatchRequest
}

type DataRowPatchPreviewHTTPResponse struct {
	Body compare.DataRowPatchPreviewResult
}

type DataRowPatchApplyHTTPResponse struct {
	Body compare.DataRowPatchApplyResult
}

type SyncProfileListResponse struct {
	Body struct {
		Profiles []storage.SyncProfileRecord `json:"profiles" nullable:"false"`
	}
}

type SyncProfileSaveHTTPRequest struct {
	Body storage.SyncProfileRecord
}

type SyncProfileHTTPResponse struct {
	Body storage.SyncProfileRecord
}

type SyncProfileIDPath struct {
	ID string `path:"id" doc:"增量迁移方案 ID"`
}

type SyncProfileDeleteResponse struct {
	Body struct {
		Deleted bool `json:"deleted"`
	}
}

type InspectCompareTablesHTTPRequest struct {
	Body compare.InspectCompareTablesRequest
}

type InspectCompareTablesHTTPResponse struct {
	Body compare.InspectCompareTablesResult
}

type ValidateWhereHTTPRequest struct {
	Body compare.ValidateWhereRequest
}

type ValidateWhereHTTPResponse struct {
	Body compare.ValidateWhereResult
}

type CellRuleTestHTTPRequest struct {
	Body compare.CellRuleTestRequest
}

type CellRuleTestHTTPResponse struct {
	Body compare.CellRuleTestResult
}

type PatchInspectHTTPRequest struct {
	Body compare.PatchInspectRequest
}

type PatchInspectHTTPResponse struct {
	Body compare.PatchInspectResult
}

type PatchApplyHTTPRequest struct {
	Body compare.PatchApplyRequest
}

type SyncProfileWatermarkHTTPRequest struct {
	ID   string `path:"id" doc:"增量迁移方案 ID"`
	Body struct {
		LastSyncAtMs int64 `json:"last_sync_at_ms" doc:"高水位线毫秒时间戳（传入 0 表示重置清空）"`
	}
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
		OperationID: "compare-data-start",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/start",
		Summary:     "第 1 步（异步可取消版）：提交后台并发数据比对任务至 Job Center，实时推流进度并产出完整差异报告 JSON",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataCompareHTTPRequest) (*JobRecordResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rec, err := s.compare.StartDataCompareJob(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-test-cell-rule",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/test-cell-rule",
		Summary:     "单元格级比对与列变换规则实时试算（纯内存复用正式比对引擎，零数据库 IO）",
		Tags:        []string{"compare"},
	}, func(_ context.Context, input *CellRuleTestHTTPRequest) (*CellRuleTestHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.TestCellRule(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &CellRuleTestHTTPResponse{Body: *res}, nil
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
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-preview-rows",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/preview-rows",
		Summary:     "预览可视化逐行勾选与手工修改后的精确同步 DML 及自动生成的逆向回滚 Undo SQL",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataRowPatchHTTPRequest) (*DataRowPatchPreviewHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.PreviewDataRowPatch(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DataRowPatchPreviewHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-apply-rows",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/apply-rows",
		Summary:     "所见即所得执行可视化逐行勾选并手工微调过的精确行变更（支持前置 .dbbak 备份、SAVEPOINT 容错与逆向 Undo SQL）",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataRowPatchHTTPRequest) (*DataRowPatchApplyHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.ApplyDataRowPatch(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DataRowPatchApplyHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-apply-rows-start",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/apply-rows/start",
		Summary:     "异步可取消精确行同步（Job Center 实时进度、外键拓扑与循环外键收敛、持久化落盘 Undo 回滚脚本）",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataRowPatchHTTPRequest) (*JobRecordResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rec, err := s.compare.StartDataRowPatchJob(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-data-export-diff",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/data/export-diff",
		Summary:     "将全量数据差异明细流式导出为 CSV/XLSX 产物供切流前人工复核",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *DataDiffExportHTTPRequest) (*JobRecordResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rec, err := s.compare.StartDataDiffExportJob(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "list-sync-profiles",
		Method:      http.MethodGet,
		Path:        "/api/v1/compare/profiles",
		Summary:     "列出已保存的生产增量迁移与割接方案预设",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, _ *struct{}) (*SyncProfileListResponse, error) {
		resp := &SyncProfileListResponse{}
		if s.store == nil {
			resp.Body.Profiles = []storage.SyncProfileRecord{}
			return resp, nil
		}
		list, err := s.store.ListSyncProfiles(ctx)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp.Body.Profiles = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "save-sync-profile",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/profiles",
		Summary:     "新建或更新生产增量迁移与割接方案预设",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *SyncProfileSaveHTTPRequest) (*SyncProfileHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		saved, err := s.store.SaveSyncProfile(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SyncProfileHTTPResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-inspect-tables",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/inspect-tables",
		Summary:     "单次短连接批量自省双端表列元数据、主键、时间列、外键层级与方言引号规格",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *InspectCompareTablesHTTPRequest) (*InspectCompareTablesHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.InspectCompareTables(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &InspectCompareTablesHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-validate-where",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/validate-where",
		Summary:     "在真实连接上执行 0 行扫描（可选 COUNT）毫秒级预检逐表 WHERE 条件语法、列存在性与引号",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *ValidateWhereHTTPRequest) (*ValidateWhereHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.ValidateWhere(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ValidateWhereHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "update-sync-profile-watermark",
		Method:      http.MethodPut,
		Path:        "/api/v1/compare/profiles/{id}/watermark",
		Summary:     "手动设定或重置增量迁移方案的高水位线时间戳 (last_sync_at)",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *SyncProfileWatermarkHTTPRequest) (*SyncProfileHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		if err := s.store.UpdateSyncProfileWatermark(ctx, input.ID, input.Body.LastSyncAtMs); err != nil {
			return nil, mapHumaError(err)
		}
		updated, err := s.store.GetSyncProfile(ctx, input.ID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SyncProfileHTTPResponse{Body: updated}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-patch-inspect",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/patch/inspect",
		Summary:     "预检分片增量变更包 (.dbpatch) 的清单摘要、涉及表及提交行数",
		Tags:        []string{"compare"},
	}, func(_ context.Context, input *PatchInspectHTTPRequest) (*PatchInspectHTTPResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		res, err := s.compare.InspectPatchArchive(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &PatchInspectHTTPResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "compare-patch-apply",
		Method:      http.MethodPost,
		Path:        "/api/v1/compare/patch/apply",
		Summary:     "从 .dbpatch 变更包提交后台流式正向重放或严格 LIFO 精确回滚任务（支持按表筛选、批量优化与外键收敛）",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *PatchApplyHTTPRequest) (*JobRecordResponse, error) {
		if s.compare == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "比对服务未初始化", nil))
		}
		rec, err := s.compare.StartPatchApplyJob(input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	// 按需流式将 .dbpatch 变更包渲染导出为原生可执行 SQL（零内存堆积，支持预览上限或完整流式下载）
	s.mux.HandleFunc("GET /api/v1/compare/patch/export-sql", s.handlePatchExportSQL)

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "delete-sync-profile",
		Method:      http.MethodDelete,
		Path:        "/api/v1/compare/profiles/{id}",
		Summary:     "删除指定增量迁移方案预设",
		Tags:        []string{"compare"},
	}, func(ctx context.Context, input *SyncProfileIDPath) (*SyncProfileDeleteResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		if err := s.store.DeleteSyncProfile(ctx, input.ID); err != nil {
			return nil, mapHumaError(err)
		}
		resp := &SyncProfileDeleteResponse{}
		resp.Body.Deleted = true
		return resp, nil
	})
}

func (s *Server) handlePatchExportSQL(w http.ResponseWriter, r *http.Request) {
	if s.compare == nil {
		http.Error(w, "compare service unavailable", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	req := compare.PatchInspectRequest{
		JobID:        strings.TrimSpace(q.Get("job_id")),
		ArtifactName: strings.TrimSpace(q.Get("artifact_name")),
		UploadID:     strings.TrimSpace(q.Get("upload_id")),
	}
	direction := strings.TrimSpace(q.Get("direction"))
	if direction == "" {
		direction = "rollback"
	}
	targetDialect := core.DialectId(strings.TrimSpace(q.Get("dialect")))
	schemaOverride := strings.TrimSpace(q.Get("schema"))
	var tables []string
	if rawTables := strings.TrimSpace(q.Get("tables")); rawTables != "" {
		for _, part := range strings.Split(rawTables, ",") {
			if t := strings.TrimSpace(part); t != "" {
				tables = append(tables, t)
			}
		}
	}
	limit := 0
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
			limit = n
		}
	}
	inline := strings.EqualFold(strings.TrimSpace(q.Get("inline")), "1") || strings.EqualFold(strings.TrimSpace(q.Get("inline")), "true")

	// 先快速校验包可读，失败返回干净 HTTP 4xx 而非半截流
	info, err := s.compare.InspectPatchArchive(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	base := strings.TrimSuffix(info.Filename, ".dbpatch")
	downloadName := base + "_forward.sql"
	if strings.EqualFold(direction, "rollback") {
		downloadName = base + "_rollback.sql"
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !inline {
		encoded := url.PathEscape(downloadName)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, downloadName, encoded))
	}
	_, _, _, _, err = s.compare.ExportPatchSQL(req, direction, tables, targetDialect, schemaOverride, limit, w)
	if err != nil {
		_, _ = fmt.Fprintf(w, "\n-- [导出中途报错: %v]\n", err)
	}
}
