package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
)

type JobIDPath struct {
	JobID string `path:"job_id"`
}

type JobsListResponse struct {
	Body struct {
		Jobs []job.Record `json:"jobs" nullable:"false"`
	}
}

type JobRecordResponse struct {
	Body job.Record
}

type JobCancelResponse struct {
	Body struct {
		Cancelled bool `json:"cancelled"`
	}
}

type JobDeleteResponse struct {
	Body struct {
		Deleted bool `json:"deleted"`
	}
}

type ExportHTTPRequest struct {
	Body pipeline.ExportRequest
}

type ImportPreviewHTTPRequest struct {
	Body struct {
		UploadID string `json:"upload_id"`
		Filename string `json:"filename,omitempty"`
		Format   string `json:"format,omitempty"`
		Sheet    string `json:"sheet,omitempty"`
		ConnID   string `json:"conn_id,omitempty"`
		Database string `json:"database,omitempty"`
		Schema   string `json:"schema,omitempty"`
		Table    string `json:"table,omitempty"`
	}
}

type ImportPreviewHTTPResponse struct {
	Body pipeline.ImportPreviewResult
}

type ImportHTTPRequest struct {
	Body pipeline.ImportRequest
}

type BatchImportHTTPRequest struct {
	Body pipeline.BatchImportRequest
}

type ImportOrderPlanHTTPRequest struct {
	Body struct {
		ConnID   string   `json:"conn_id"`
		Database string   `json:"database,omitempty"`
		Schema   string   `json:"schema,omitempty"`
		Tables   []string `json:"tables"`
	}
}

type ImportOrderPlanHTTPResponse struct {
	Body pipeline.ImportOrderPlan
}

type LocalUploadsQuery struct {
	Kind string `query:"kind" enum:"all,import,backup," doc:"文件类型筛选（import=导入文件 / backup=.dbbak 备份 / all=全部）"`
}

type LocalUploadsHTTPResponse struct {
	Body pipeline.LocalUploadsResult
}

type TableCopyHTTPRequest struct {
	Body pipeline.TableCopyRequest
}

type BackupHTTPRequest struct {
	Body pipeline.BackupRequest
}

type BackupInspectHTTPRequest struct {
	Body struct {
		UploadID string `json:"upload_id"`
	}
}

type BackupInspectHTTPResponse struct {
	Body pipeline.BackupInspectResult
}

type RestoreHTTPRequest struct {
	Body pipeline.RestoreRequest
}

type TransferHTTPRequest struct {
	Body pipeline.TransferRequest
}

func (s *Server) registerPipelineRoutes() {
	// ---- 统一任务中心 (Job Center) ----

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listJobs",
		Method:      http.MethodGet,
		Path:        "/api/v1/jobs",
		Summary:     "列出所有运行中与历史后台数据搬运任务",
		Tags:        []string{"Jobs"},
	}, func(_ context.Context, _ *struct{}) (*JobsListResponse, error) {
		resp := &JobsListResponse{}
		if s.jobs != nil {
			resp.Body.Jobs = s.jobs.List()
		} else {
			resp.Body.Jobs = []job.Record{}
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getJob",
		Method:      http.MethodGet,
		Path:        "/api/v1/jobs/{job_id}",
		Summary:     "获取单个任务进度、日志与产物详情",
		Tags:        []string{"Jobs"},
	}, func(_ context.Context, req *JobIDPath) (*JobRecordResponse, error) {
		if s.jobs == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "任务中心未初始化", nil))
		}
		rec, ok := s.jobs.Get(req.JobID)
		if !ok {
			return nil, mapHumaError(core.NewError(core.CodeNotFound, "任务不存在: "+req.JobID, nil))
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "cancelJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/jobs/{job_id}/cancel",
		Summary:     "中止正在运行的后台任务",
		Tags:        []string{"Jobs"},
	}, func(_ context.Context, req *JobIDPath) (*JobCancelResponse, error) {
		resp := &JobCancelResponse{}
		if s.jobs != nil {
			resp.Body.Cancelled = s.jobs.Cancel(req.JobID)
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteJob",
		Method:      http.MethodDelete,
		Path:        "/api/v1/jobs/{job_id}",
		Summary:     "删除任务记录并自动清理关联磁盘产物",
		Tags:        []string{"Jobs"},
	}, func(_ context.Context, req *JobIDPath) (*JobDeleteResponse, error) {
		resp := &JobDeleteResponse{}
		if s.jobs != nil {
			resp.Body.Deleted = s.jobs.Delete(req.JobID)
		}
		return resp, nil
	})

	// ---- 7 合 1 数据搬运控制面 ----

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startExportJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/export",
		Summary:     "提交大表或查询流式导出任务（CSV / JSON / NDJSON / SQL / Excel XLSX）",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *ExportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartExport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listLocalUploads",
		Method:      http.MethodGet,
		Path:        "/api/v1/pipeline/uploads",
		Summary:     "扫描当前项目 upload/uploads 目录与服务端暂存区中可直接选择的导入或备份文件",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *LocalUploadsQuery) (*LocalUploadsHTTPResponse, error) {
		if s.pipeline == nil {
			return &LocalUploadsHTTPResponse{Body: pipeline.LocalUploadsResult{SearchDirs: []string{}, Files: []pipeline.LocalUploadFile{}}}, nil
		}
		return &LocalUploadsHTTPResponse{Body: s.pipeline.ListLocalUploads(req.Kind)}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "previewImport",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/import/preview",
		Summary:     "预检已上传或本地项目目录中的导入文件：探测 Excel 多 Sheet、采样前 10 行、返回目标表列元数据与智能列映射",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *ImportPreviewHTTPRequest) (*ImportPreviewHTTPResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		res, err := s.pipeline.PreviewImport(
			ctx, req.Body.UploadID, req.Body.Filename, req.Body.Format, req.Body.Sheet,
			req.Body.ConnID, req.Body.Database, req.Body.Schema, req.Body.Table,
		)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ImportPreviewHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "planImportOrder",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/import/plan-order",
		Summary:     "分析多张目标表之间的外键依赖并返回父表优先的推荐导入顺序",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *ImportOrderPlanHTTPRequest) (*ImportOrderPlanHTTPResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		plan, err := s.pipeline.PlanImportOrder(ctx, req.Body.ConnID, req.Body.Database, req.Body.Schema, req.Body.Tables)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ImportOrderPlanHTTPResponse{Body: plan}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startImportJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/import",
		Summary:     "提交流式文件导入任务（支持 CSV/TSV/JSON/NDJSON/Excel XLSX、行范围与条件筛选及高级列映射）",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *ImportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartImport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startBatchImportJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/import/batch",
		Summary:     "提交多表/多 Sheet 批量流式导入任务（自动按目标库外键依赖拓扑排序，逆序清空、正序灌入）",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *BatchImportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartBatchImport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startTableCopyJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/copy",
		Summary:     "提交同/异构表复制任务（仅结构或结构+数据）",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *TableCopyHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartTableCopy(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startBackupJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/backup",
		Summary:     "提交 .dbbak 强语义一致性快照备份任务",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *BackupHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartBackup(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "inspectBackup",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/backup/inspect",
		Summary:     "预检已上传 .dbbak 归档的源方言、表清单、行数与对象数",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *BackupInspectHTTPRequest) (*BackupInspectHTTPResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		res, err := s.pipeline.InspectBackup(req.Body.UploadID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &BackupInspectHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startRestoreJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/restore",
		Summary:     "提交 .dbbak 同/异构恢复任务（自动外键拓扑排序与类型翻译）",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *RestoreHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartRestore(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startTransferJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/transfer",
		Summary:     "提交跨库/跨方言多表在线流式直传任务",
		Tags:        []string{"Pipeline"},
	}, func(_ context.Context, req *TransferHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartTransfer(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &JobRecordResponse{Body: rec}, nil
	})

	// ---- 原生流式二进制上传与产物下载端点 ----

	s.mux.HandleFunc("POST /api/v1/pipeline/upload", s.handlePipelineUpload)
	s.mux.HandleFunc("GET /api/v1/jobs/{job_id}/artifact", s.handleJobArtifactDownload)
}

func (s *Server) handlePipelineUpload(w http.ResponseWriter, r *http.Request) {
	if s.pipeline == nil {
		http.Error(w, "pipeline service unavailable", http.StatusServiceUnavailable)
		return
	}
	// 单次上传最大 512 MiB，流式落盘不占过多内存
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": "解析 multipart 上传失败: " + err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": "缺少 file 上传字段"})
		return
	}
	defer func() { _ = file.Close() }()

	upID, _, size, err := s.pipeline.SaveUpload(header.Filename, file)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"upload_id": upID,
		"filename":  header.Filename,
		"size":      size,
	})
}

func (s *Server) handleJobArtifactDownload(w http.ResponseWriter, r *http.Request) {
	if s.jobs == nil {
		http.NotFound(w, r)
		return
	}
	jobID := r.PathValue("job_id")
	reqName := strings.TrimSpace(r.URL.Query().Get("name"))
	filePath, downloadName, ok := s.jobs.ArtifactInfoByName(jobID, reqName)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if downloadName == "" {
		downloadName = jobID + ".dat"
	}
	encoded := url.PathEscape(downloadName)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, downloadName, encoded))
	http.ServeFile(w, r, filePath)
}
