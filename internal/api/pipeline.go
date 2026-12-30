package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/sysinfo"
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
	}, func(ctx context.Context, _ *struct{}) (*JobsListResponse, error) {
		resp := &JobsListResponse{}
		if s.jobs != nil {
			actor := principalFromContext(ctx)
			authOn := s.auth != nil && s.auth.IsEnabled(ctx)
			allowAll := (!authOn || actor.IsAdmin()) && actor.TokenPolicy == nil
			items := s.jobs.ListForUser(actor.UserID, allowAll)
			if actor.TokenPolicy != nil {
				filtered := make([]job.Record, 0, len(items))
				for _, rec := range items {
					if s.canTokenAccessJob(ctx, rec) {
						filtered = append(filtered, rec)
					}
				}
				items = filtered
			}
			resp.Body.Jobs = items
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
	}, func(ctx context.Context, req *JobIDPath) (*JobRecordResponse, error) {
		if s.jobs == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "任务中心未初始化", nil))
		}
		if !s.canActorAccessJob(ctx, req.JobID) {
			return nil, mapHumaError(core.NewError(core.CodeForbidden, "无权查看该后台任务", nil))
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
	}, func(ctx context.Context, req *JobIDPath) (*JobCancelResponse, error) {
		resp := &JobCancelResponse{}
		if s.jobs != nil {
			if !s.canActorAccessJob(ctx, req.JobID) {
				return nil, mapHumaError(core.NewError(core.CodeForbidden, "无权取消该后台任务", nil))
			}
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
	}, func(ctx context.Context, req *JobIDPath) (*JobDeleteResponse, error) {
		resp := &JobDeleteResponse{}
		if s.jobs != nil {
			if !s.canActorAccessJob(ctx, req.JobID) {
				return nil, mapHumaError(core.NewError(core.CodeForbidden, "无权删除该后台任务", nil))
			}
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
	}, func(ctx context.Context, req *ExportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartExport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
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
	}, func(ctx context.Context, req *ImportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartImport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startBatchImportJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/import/batch",
		Summary:     "提交多表/多 Sheet 批量流式导入任务（自动按目标库外键依赖拓扑排序，逆序清空、正序灌入）",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *BatchImportHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartBatchImport(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startTableCopyJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/copy",
		Summary:     "提交同/异构表复制任务（仅结构或结构+数据）",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *TableCopyHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartTableCopy(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startBackupJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/backup",
		Summary:     "提交 .dbbak 强语义一致性快照备份任务",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *BackupHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartBackup(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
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
	}, func(ctx context.Context, req *RestoreHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartRestore(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "startTransferJob",
		Method:      http.MethodPost,
		Path:        "/api/v1/pipeline/transfer",
		Summary:     "提交跨库/跨方言多表在线流式直传任务",
		Tags:        []string{"Pipeline"},
	}, func(ctx context.Context, req *TransferHTTPRequest) (*JobRecordResponse, error) {
		if s.pipeline == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "搬运引擎未初始化", nil))
		}
		rec, err := s.pipeline.StartTransfer(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		s.bindJobOwner(ctx, &rec)
		return &JobRecordResponse{Body: rec}, nil
	})

	// ---- 原生流式二进制上传与产物下载端点 ----

	s.mux.HandleFunc("POST /api/v1/pipeline/upload", s.handlePipelineUpload)
	s.mux.HandleFunc("GET /api/v1/jobs/{job_id}/artifact", s.handleJobArtifactDownload)
}

func (s *Server) bindJobOwner(ctx context.Context, rec *job.Record) {
	if s.jobs == nil || rec == nil {
		return
	}
	actor := principalFromContext(ctx)
	if actor.UserID != "" {
		rec.OwnerUserID = actor.UserID
		rec.OwnerUsername = actor.Username
		s.jobs.SetOwner(rec.ID, actor.UserID, actor.Username)
	}
}

// canActorAccessJob 统一校验多账号与分级策略令牌的任务访问权限（策略令牌即使由管理员签发亦受降权沙盒约束）
func (s *Server) canActorAccessJob(ctx context.Context, jobID string) bool {
	if s.jobs == nil {
		return false
	}
	actor := principalFromContext(ctx)
	authOn := s.auth != nil && s.auth.IsEnabled(ctx)
	rec, ok := s.jobs.Get(jobID)
	if !ok {
		return true // 交给调用方返回 404
	}
	if actor.TokenPolicy != nil {
		if rec.OwnerUserID != "" && rec.OwnerUserID != actor.UserID {
			return false
		}
		return s.canTokenAccessJob(ctx, rec)
	}
	if authOn && !s.jobs.CanAccess(jobID, actor.UserID, actor.IsAdmin()) {
		return false
	}
	return true
}

func (s *Server) canTokenAccessJob(ctx context.Context, rec job.Record) bool {
	actor := principalFromContext(ctx)
	if actor.TokenPolicy == nil {
		return true
	}
	if rec.OwnerUserID != "" && rec.OwnerUserID != actor.UserID {
		return false
	}
	if s.store == nil {
		return actor.TokenPolicy.Normalize().DefaultAccess != "denied"
	}
	pol := actor.TokenPolicy.Normalize()
	for _, cid := range []string{rec.SourceConnID, rec.TargetConnID} {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		prof, err := s.store.GetConnection(ctx, cid)
		if err != nil {
			return false
		}
		if lvl, _ := pol.EffectiveConnAccess(prof); lvl == "denied" {
			return false
		}
	}
	return true
}

func (s *Server) handlePipelineUpload(w http.ResponseWriter, r *http.Request) {
	if s.pipeline == nil {
		http.Error(w, "pipeline service unavailable", http.StatusServiceUnavailable)
		return
	}
	// 1. 磁盘安全水位校验（含 Content-Length 预检，防止大文件上传打爆磁盘）
	dataDir := "."
	if s.store != nil && s.store.DataDir() != "" {
		dataDir = s.store.DataDir()
	}
	minFreeBytes := uint64(s.minFreeDiskMB()) << 20
	if du := sysinfo.GetDiskUsage(dataDir); du.Available {
		if du.FreeBytes < minFreeBytes {
			writeUploadJSONError(w, http.StatusInsufficientStorage, fmt.Sprintf(
				"服务端可用磁盘空间不足（当前剩余 %.1f MB，低于安全水位 %d MB），已中止上传，请清理旧产物或扩容后重试",
				float64(du.FreeBytes)/(1024*1024), s.minFreeDiskMB()))
			return
		}
		if r.ContentLength > 0 && uint64(r.ContentLength)+minFreeBytes > du.FreeBytes {
			writeUploadJSONError(w, http.StatusInsufficientStorage, fmt.Sprintf(
				"待上传文件约 %.1f MB，将触及磁盘剩余安全水位（当前可用 %.1f MB，预留 %d MB），请清理旧产物或扩容后重试",
				float64(r.ContentLength)/(1024*1024), float64(du.FreeBytes)/(1024*1024), s.minFreeDiskMB()))
			return
		}
	}

	// 2. 按配置的上传上限施加硬限制（maxUploadMB == 0 表示不做大小限制，仅按磁盘水位保护；预留 1MB 给 multipart 边界头）
	maxMB := s.maxUploadMB()
	if maxMB > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, (maxMB<<20)+(1<<20))
	}

	// 3. 使用 MultipartReader 纯流式直写落盘（零 /tmp 临时文件中转，内存恒定数十 KB，避免双倍磁盘占用）
	mr, err := r.MultipartReader()
	if err != nil {
		writeUploadJSONError(w, http.StatusBadRequest, "解析 multipart 流失败: "+err.Error())
		return
	}

	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			writeUploadJSONError(w, http.StatusBadRequest, "缺少 file 上传字段")
			return
		}
		if nextErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(nextErr, &maxBytesErr) || strings.Contains(strings.ToLower(nextErr.Error()), "request body too large") {
				writeUploadJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("上传文件超过当前单次上限（%d MB）", maxMB))
				return
			}
			writeUploadJSONError(w, http.StatusBadRequest, "读取上传流失败: "+nextErr.Error())
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}

		filename := part.FileName()
		upID, _, size, saveErr := s.pipeline.SaveUpload(filename, part)
		_ = part.Close()
		if saveErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(saveErr, &maxBytesErr) || strings.Contains(strings.ToLower(saveErr.Error()), "request body too large") {
				writeUploadJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("上传文件超过当前单次上限（%d MB）", maxMB))
				return
			}
			writeUploadJSONError(w, http.StatusInternalServerError, saveErr.Error())
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"upload_id": upID,
			"filename":  filename,
			"size":      size,
		})
		return
	}
}

func writeUploadJSONError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"detail": detail})
}

func (s *Server) handleJobArtifactDownload(w http.ResponseWriter, r *http.Request) {
	if s.jobs == nil {
		http.NotFound(w, r)
		return
	}
	jobID := r.PathValue("job_id")
	if !s.canActorAccessJob(r.Context(), jobID) {
		writeJSONUnauthorized(w, http.StatusForbidden, string(core.CodeForbidden), "无权下载该任务的产物文件")
		return
	}
	reqName := strings.TrimSpace(r.URL.Query().Get("name"))
	filePath, downloadName, ok := s.jobs.ArtifactInfoByName(jobID, reqName)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if downloadName == "" {
		downloadName = jobID + ".dat"
	}
	// 净化下载文件名防止 Content-Disposition Header 注入
	safeName := strings.NewReplacer("\"", "_", "\r", "", "\n", "", "\\", "_").Replace(downloadName)
	encoded := url.PathEscape(safeName)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, safeName, encoded))
	http.ServeFile(w, r, filePath)
}
