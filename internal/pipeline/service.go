package pipeline

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ExportRequest 大表或自定义 SQL 流式导出请求（支持 csv / json / ndjson / sql / xlsx 及列裁剪与 WHERE 条件过滤）
type ExportRequest struct {
	ConnID      string   `json:"conn_id"`
	Database    string   `json:"database,omitempty"`
	Schema      string   `json:"schema,omitempty"`
	Table       string   `json:"table,omitempty"`
	Columns     []string `json:"columns,omitempty"`
	WhereClause string   `json:"where_clause,omitempty"`
	OrderBy     string   `json:"order_by,omitempty"`
	Limit       int64    `json:"limit,omitempty"`
	SQL         string   `json:"sql,omitempty"`
	Format      string   `json:"format" enum:"csv,json,ndjson,sql,xlsx"`
}

// ColumnMapping 导入源列 → 目标表列映射关系（支持源列映射、固定常量值、跳过及空串转 NULL）
type ColumnMapping struct {
	Mode          string `json:"mode,omitempty" enum:"column,constant,skip,"`
	SourceColumn  string `json:"source_column"`
	TargetColumn  string `json:"target_column"`
	ConstantValue string `json:"constant_value,omitempty"`
	NullIfEmpty   bool   `json:"null_if_empty,omitempty"`
}

// ImportPreviewResult 上传文件导入前的预检结果（列名探测、多 Sheet 识别、样本预览、目标列元数据、自动列映射、风险提示）
type ImportPreviewResult struct {
	UploadID      string              `json:"upload_id"`
	Filename      string              `json:"filename"`
	Format        string              `json:"format"`
	Sheets        []string            `json:"sheets" nullable:"false"`
	SelectedSheet string              `json:"selected_sheet,omitempty"`
	SourceColumns []string            `json:"source_columns" nullable:"false"`
	TargetColumns []catalog.ColumnDef `json:"target_columns" nullable:"false"`
	SampleRows    [][]string          `json:"sample_rows" nullable:"false"`
	AutoMappings  []ColumnMapping     `json:"auto_mappings" nullable:"false"`
	Warnings      []string            `json:"warnings" nullable:"false"`
	EstimatedRows int64               `json:"estimated_rows"`
}

// ImportRequest 流式导入请求（支持部分行范围、条件筛选、高级列映射、Excel Sheet、列值变换、冲突写入策略、后置 SQL 与外键控制）
type ImportRequest struct {
	UploadID        string                `json:"upload_id"`
	Format          string                `json:"format" enum:"csv,tsv,json,ndjson,xlsx"`
	Sheet           string                `json:"sheet,omitempty"`
	ConnID          string                `json:"conn_id"`
	Database        string                `json:"database,omitempty"`
	Schema          string                `json:"schema,omitempty"`
	Table           string                `json:"table"`
	Mappings        []ColumnMapping       `json:"mappings"`
	StartRow        int64                 `json:"start_row,omitempty"`
	MaxRows         int64                 `json:"max_rows,omitempty"`
	FilterLogic     string                `json:"filter_logic,omitempty" enum:"and,or,"`
	Filters         []ImportRowFilter     `json:"filters,omitempty"`
	ConflictMode    string                `json:"conflict_mode,omitempty" enum:"insert,skip,upsert,"`
	ConflictKeys    []string              `json:"conflict_keys,omitempty"`
	Transforms      []ColumnTransformRule `json:"transforms,omitempty"`
	PostSQL         string                `json:"post_sql,omitempty"`
	TruncateFirst   bool                  `json:"truncate_first,omitempty"`
	SkipErrors      bool                  `json:"skip_errors,omitempty"`
	DisableFKChecks bool                  `json:"disable_fk_checks,omitempty"`
}

// TableCopyRequest 同库/跨库/异构表复制请求
type TableCopyRequest struct {
	SourceConnID   string `json:"source_conn_id"`
	SourceDatabase string `json:"source_database,omitempty"`
	SourceSchema   string `json:"source_schema,omitempty"`
	SourceTable    string `json:"source_table"`
	TargetConnID   string `json:"target_conn_id"`
	TargetDatabase string `json:"target_database,omitempty"`
	TargetSchema   string `json:"target_schema,omitempty"`
	TargetTable    string `json:"target_table"`
	IncludeData    bool   `json:"include_data"`
	DropIfExists   bool   `json:"drop_if_exists,omitempty"`
}

// BackupRequest .dbbak 强语义一致性快照逻辑备份请求
type BackupRequest struct {
	ConnID             string   `json:"conn_id"`
	Database           string   `json:"database,omitempty"`
	Schema             string   `json:"schema,omitempty"`
	Tables             []string `json:"tables,omitempty"`
	IncludeViews       bool     `json:"include_views,omitempty"`
	IncludeRoutines    bool     `json:"include_routines,omitempty"`
	ConsistentSnapshot bool     `json:"consistent_snapshot,omitempty"`
	Compression        string   `json:"compression,omitempty" enum:"zstd,zstd_best,gzip,none,"` // 压缩档位：zstd（默认）/ zstd_best / gzip / none
}

// RestoreRequest .dbbak 异构/同构恢复请求
type RestoreRequest struct {
	UploadID       string   `json:"upload_id"`
	TargetConnID   string   `json:"target_conn_id"`
	TargetDatabase string   `json:"target_database,omitempty"`
	TargetSchema   string   `json:"target_schema,omitempty"`
	Tables         []string `json:"tables,omitempty"`
	DropIfExists   bool     `json:"drop_if_exists,omitempty"`
	SkipErrors     bool     `json:"skip_errors,omitempty"`
}

// TransferRequest 跨连接/跨方言多表在线流式直传请求（支持冲突写入策略、列级值变换与后置 SQL 钩子）
type TransferRequest struct {
	SourceConnID       string                `json:"source_conn_id"`
	SourceDatabase     string                `json:"source_database,omitempty"`
	SourceSchema       string                `json:"source_schema,omitempty"`
	Tables             []string              `json:"tables,omitempty"`
	TargetConnID       string                `json:"target_conn_id"`
	TargetDatabase     string                `json:"target_database,omitempty"`
	TargetSchema       string                `json:"target_schema,omitempty"`
	IncludeData        bool                  `json:"include_data"`
	DropIfExists       bool                  `json:"drop_if_exists,omitempty"`
	ConflictMode       string                `json:"conflict_mode,omitempty" enum:"insert,skip,upsert,"`
	ConflictKeys       []string              `json:"conflict_keys,omitempty"`
	Transforms         []ColumnTransformRule `json:"transforms,omitempty"`
	PostSQL            string                `json:"post_sql,omitempty"`
	ConsistentSnapshot bool                  `json:"consistent_snapshot,omitempty"`
	SkipErrors         bool                  `json:"skip_errors,omitempty"`
}

// Service 7 合 1 统一流式数据搬运引擎（全部任务异步运行于独立物理连接，绝不阻塞交互查询页签）
type Service struct {
	sessions      *session.Manager
	catalog       *catalog.Service
	jobs          *job.Manager
	store         *storage.Store
	dataDir       string
	uploadDir     string
	backupDir     string
	minFreeDiskMB int64
}

func NewService(sessions *session.Manager, cat *catalog.Service, jobs *job.Manager, dataDir string) *Service {
	baseDir := strings.TrimSpace(dataDir)
	upDir := filepath.Join(baseDir, "uploads")
	bakDir := filepath.Join(baseDir, "backups")
	if baseDir == "" {
		upDir = filepath.Join(os.TempDir(), "dbstudio-uploads")
		bakDir = filepath.Join(os.TempDir(), "dbstudio-backups")
	}
	_ = os.MkdirAll(upDir, 0o700)
	_ = os.MkdirAll(bakDir, 0o700)
	return &Service{
		sessions:      sessions,
		catalog:       cat,
		jobs:          jobs,
		dataDir:       baseDir,
		uploadDir:     upDir,
		backupDir:     bakDir,
		minFreeDiskMB: defaultBackupMinFreeDiskMB,
	}
}

// SaveUpload 将前端上传的导入文件或 .dbbak 归档安全写入隔离暂存区，返回唯一 upload_id
func (s *Service) SaveUpload(filename string, r io.Reader) (uploadID string, savedPath string, size int64, err error) {
	uploadID = "up-" + uuid.NewString()[:12]
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = ".dat"
	}
	savedPath = filepath.Join(s.uploadDir, uploadID+ext)
	f, err := os.Create(savedPath)
	if err != nil {
		return "", "", 0, core.NewError(core.CodeInternal, "保存上传文件失败", err)
	}
	defer func() { _ = f.Close() }()
	n, err := io.Copy(f, r)
	if err != nil {
		_ = os.Remove(savedPath)
		return "", "", 0, core.NewError(core.CodeInternal, "写入上传文件失败", err)
	}
	return uploadID, savedPath, n, nil
}

func (s *Service) resolveUploadPath(uploadID string) (string, error) {
	if strings.HasPrefix(uploadID, "local:") {
		return s.resolveLocalUploadID(uploadID)
	}
	if strings.Contains(uploadID, "/") || strings.Contains(uploadID, "\\") || strings.Contains(uploadID, "..") {
		return "", core.NewError(core.CodeBadRequest, "非法的 upload_id", nil)
	}
	matches, err := filepath.Glob(filepath.Join(s.uploadDir, uploadID+".*"))
	if err != nil || len(matches) == 0 {
		return "", core.NewError(core.CodeNotFound, "上传文件不存在或已过期: "+uploadID, nil)
	}
	return matches[0], nil
}

// openDedicatedSession 为后台搬运任务借用独立 ephemeral 物理会话，避免干扰前端交互页签
func (s *Service) openDedicatedSession(ctx context.Context, connID, database string) (session.OpenResult, func(), error) {
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return session.OpenResult{}, nil, err
	}
	cleanup := func() {
		s.sessions.Close(context.Background(), res.SessionID)
	}
	return res, cleanup, nil
}

// ---- 1. 流式大表 / 查询导出 (CSV / JSON / NDJSON / SQL / Excel .xlsx) ----

func (s *Service) StartExport(req ExportRequest) (job.Record, error) {
	if req.ConnID == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "导出必须提供 conn_id", nil)
	}
	if strings.TrimSpace(req.Table) == "" && strings.TrimSpace(req.SQL) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "导出必须提供 table 或 sql", nil)
	}
	// 提前校验 WHERE / ORDER BY 片段合法性，非法片段同步报错而非进后台才失败
	if strings.TrimSpace(req.SQL) == "" {
		if _, vErr := BuildExportSQL(req, core.DialectSQLite); vErr != nil {
			return job.Record{}, vErr
		}
	}
	fmtLower := strings.ToLower(strings.TrimSpace(req.Format))
	if fmtLower == "" {
		fmtLower = "csv"
	}
	label := req.Table
	if label == "" {
		label = "query_result"
	}
	title := fmt.Sprintf("导出 %s (%s)", label, strings.ToUpper(fmtLower))

	rec := s.jobs.SubmitWithMeta(job.KindExport, title, job.SubmitMeta{SourceConnID: req.ConnID}, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("建立独立只读连接")
		sess, closeSess, err := s.openDedicatedSession(ctx, req.ConnID, req.Database)
		if err != nil {
			return err
		}
		defer closeSess()

		querySQL, buildErr := BuildExportSQL(req, sess.Dialect)
		if buildErr != nil {
			return buildErr
		}

		artDir, err := s.jobs.ArtifactDir(rep.JobID())
		if err != nil {
			return err
		}
		fileName := fmt.Sprintf("%s_%s.%s", sanitizeArchiveFileName(label), time.Now().Format("20060102_150405"), fmtLower)
		filePath := filepath.Join(artDir, fileName)

		rep.SetStage("流式读取并写入 " + strings.ToUpper(fmtLower))
		rep.Log("开始执行导出查询：%s", querySQL)

		err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			cur, qErr := conn.Query(ctx, querySQL)
			if qErr != nil {
				rep.Log("导出查询执行失败（SQL: %s）：%v", truncateDiagnosticSQL(querySQL, 400), qErr)
				return fmt.Errorf("导出 %s 查询失败: %w", label, qErr)
			}
			defer func() { _ = cur.Close() }()

			cols := cur.Columns()
			colNames := make([]string, len(cols))
			for i, c := range cols {
				colNames[i] = c.Name
			}

			outFile, fErr := os.Create(filePath)
			if fErr != nil {
				return fErr
			}
			defer func() { _ = outFile.Close() }()

			var writeRow func([]core.Value) error
			var finish func() error

			switch fmtLower {
			case "csv":
				_, _ = outFile.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM 兼容中文 Excel 直接双击
				cw := csv.NewWriter(outFile)
				if err := cw.Write(colNames); err != nil {
					return err
				}
				recBuf := make([]string, len(colNames))
				writeRow = func(row []core.Value) error {
					for i := range colNames {
						if i < len(row) {
							recBuf[i] = FormatValuePlainText(row[i])
						} else {
							recBuf[i] = ""
						}
					}
					return cw.Write(recBuf)
				}
				finish = func() error { cw.Flush(); return cw.Error() }

			case "json":
				bw := bufio.NewWriterSize(outFile, 64*1024)
				_, _ = bw.WriteString("[\n")
				first := true
				writeRow = func(row []core.Value) error {
					obj := make(map[string]any, len(colNames))
					for i, name := range colNames {
						if i < len(row) {
							obj[name] = row[i].ToWireJSON()
						} else {
							obj[name] = nil
						}
					}
					b, mErr := json.Marshal(obj)
					if mErr != nil {
						return mErr
					}
					if !first {
						_, _ = bw.WriteString(",\n")
					}
					first = false
					_, _ = bw.WriteString("  ")
					_, err := bw.Write(b)
					return err
				}
				finish = func() error {
					_, _ = bw.WriteString("\n]\n")
					return bw.Flush()
				}

			case "ndjson":
				bw := bufio.NewWriterSize(outFile, 64*1024)
				writeRow = func(row []core.Value) error {
					obj := make(map[string]any, len(colNames))
					for i, name := range colNames {
						if i < len(row) {
							obj[name] = row[i].ToWireJSON()
						} else {
							obj[name] = nil
						}
					}
					b, mErr := json.Marshal(obj)
					if mErr != nil {
						return mErr
					}
					if _, err := bw.Write(b); err != nil {
						return err
					}
					return bw.WriteByte('\n')
				}
				finish = bw.Flush

			case "sql":
				bw := bufio.NewWriterSize(outFile, 64*1024)
				tblRef := quoteExecTableRef(req.Schema, label, sess.Dialect)
				qColNames := make([]string, len(colNames))
				for i, n := range colNames {
					qColNames[i] = dialect.QuoteIdent(n, sess.Dialect, core.QuoteAlways)
				}
				colHeader := strings.Join(qColNames, ", ")
				writeRow = func(row []core.Value) error {
					var sb strings.Builder
					fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES (", tblRef, colHeader)
					for i := range colNames {
						if i > 0 {
							sb.WriteString(", ")
						}
						if i < len(row) {
							sb.WriteString(FormatValueSQLLiteral(row[i], sess.Dialect))
						} else {
							sb.WriteString("NULL")
						}
					}
					sb.WriteString(");\n")
					_, err := bw.WriteString(sb.String())
					return err
				}
				finish = bw.Flush

			case "xlsx":
				xw, xErr := NewStreamXLSXWriter(outFile, label)
				if xErr != nil {
					return xErr
				}
				if err := xw.WriteHeader(colNames); err != nil {
					return err
				}
				writeRow = xw.WriteRow
				finish = xw.Close

			default:
				return core.NewError(core.CodeBadRequest, "不支持的导出格式: "+fmtLower, nil)
			}

			var total int64
			for {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				rows, hasMore, cErr := cur.NextChunk(ctx, 500)
				if cErr != nil {
					return cErr
				}
				for _, r := range rows {
					if err := writeRow(r); err != nil {
						return err
					}
					total++
				}
				rep.SetRows(total, 0)
				if !hasMore {
					break
				}
			}
			return finish()
		})
		if err != nil {
			return err
		}

		rep.SetArtifact(filePath, fileName)
		return nil
	})
	return rec, nil
}

// ---- 2. 导入预检 (PreviewImport) 与流式导入 (StartImport) ----

func (s *Service) PreviewImport(
	ctx context.Context,
	uploadID, filename, format, sheet, connID, database, schema, table string,
) (ImportPreviewResult, error) {
	filePath, err := s.resolveUploadPath(uploadID)
	if err != nil {
		return ImportPreviewResult{}, err
	}
	if strings.TrimSpace(filename) == "" {
		filename = filepath.Base(filePath)
	}
	fmtLower := strings.ToLower(strings.TrimSpace(format))
	if fmtLower == "" {
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(filename)), ".")
		if ext == "" {
			ext = strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), ".")
		}
		if ext == "jsonl" {
			ext = "ndjson"
		}
		if ext == "txt" {
			ext = "csv"
		}
		fmtLower = ext
	}

	srcCols, samples, estRows, sheets, selectedSheet, err := readImportSample(filePath, fmtLower, sheet, 10)
	if err != nil {
		return ImportPreviewResult{}, err
	}

	res := ImportPreviewResult{
		UploadID:      uploadID,
		Filename:      filename,
		Format:        fmtLower,
		Sheets:        sheets,
		SelectedSheet: selectedSheet,
		SourceColumns: srcCols,
		TargetColumns: []catalog.ColumnDef{},
		SampleRows:    samples,
		AutoMappings:  []ColumnMapping{},
		Warnings:      []string{},
		EstimatedRows: estRows,
	}

	// 若指定了目标表，自动自省真实表结构并生成智能列映射 + 返回目标表列元数据 + 必填列缺失预警
	if connID != "" && table != "" {
		sess, closeSess, oErr := s.openDedicatedSession(ctx, connID, database)
		if oErr == nil {
			defer closeSess()
			if ts, iErr := s.catalog.IntrospectTable(ctx, sess.SessionID, schema, table); iErr == nil && ts != nil {
				res.TargetColumns = ts.Columns
				res.AutoMappings = buildAutoMappings(srcCols, ts.Columns)
				mappedTargets := make(map[string]bool)
				for _, m := range res.AutoMappings {
					if m.Mode != "skip" && m.TargetColumn != "" {
						mappedTargets[strings.ToLower(m.TargetColumn)] = true
					}
				}
				for _, tc := range ts.Columns {
					if !tc.Nullable && !tc.AutoIncrement && tc.DefaultExpr == nil && !mappedTargets[strings.ToLower(tc.Name)] {
						res.Warnings = append(res.Warnings, fmt.Sprintf("目标表必填列 %q 尚未映射来源列（导入时可能触发 NOT NULL 约束失败）", tc.Name))
					}
				}
			}
		}
	}
	if len(res.AutoMappings) == 0 {
		res.AutoMappings = buildAutoMappings(srcCols, nil)
	}
	return res, nil
}

// buildAutoMappings 根据源列名与目标列元数据生成智能映射：同名列自动匹配，未匹配源列标记为 skip 供界面微调
func buildAutoMappings(srcCols []string, targetCols []catalog.ColumnDef) []ColumnMapping {
	if len(targetCols) == 0 {
		out := make([]ColumnMapping, 0, len(srcCols))
		for _, sc := range srcCols {
			out = append(out, ColumnMapping{
				Mode:         "column",
				SourceColumn: sc,
				TargetColumn: sc,
				NullIfEmpty:  true,
			})
		}
		return out
	}
	targetByLower := make(map[string]catalog.ColumnDef, len(targetCols))
	for _, c := range targetCols {
		targetByLower[strings.ToLower(c.Name)] = c
	}
	usedTarget := make(map[string]bool)
	out := make([]ColumnMapping, 0, len(srcCols))
	for _, sc := range srcCols {
		key := strings.ToLower(strings.TrimSpace(sc))
		if tc, ok := targetByLower[key]; ok && !usedTarget[key] {
			usedTarget[key] = true
			out = append(out, ColumnMapping{
				Mode:         "column",
				SourceColumn: sc,
				TargetColumn: tc.Name,
				NullIfEmpty:  true,
			})
		} else {
			out = append(out, ColumnMapping{
				Mode:         "skip",
				SourceColumn: sc,
				TargetColumn: "",
				NullIfEmpty:  true,
			})
		}
	}
	return out
}

type singleImportStats struct {
	ReadRows     int64
	FilteredRows int64
	WrittenRows  int64
	FailedRows   int64
}

func normalizeActiveMappings(mappings []ColumnMapping) []ColumnMapping {
	out := make([]ColumnMapping, 0, len(mappings))
	for _, m := range mappings {
		mode := strings.ToLower(strings.TrimSpace(m.Mode))
		if mode == "skip" {
			continue
		}
		if strings.TrimSpace(m.TargetColumn) == "" {
			continue
		}
		if mode == "" {
			if strings.TrimSpace(m.SourceColumn) != "" {
				mode = "column"
			} else {
				continue
			}
		}
		if mode == "column" && strings.TrimSpace(m.SourceColumn) == "" {
			continue
		}
		m.Mode = mode
		out = append(out, m)
	}
	return out
}

func (s *Service) StartImport(req ImportRequest) (job.Record, error) {
	filePath, err := s.resolveUploadPath(req.UploadID)
	if err != nil {
		return job.Record{}, err
	}
	if req.ConnID == "" || strings.TrimSpace(req.Table) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "导入必须指定目标连接与目标表", nil)
	}
	activeMappings := normalizeActiveMappings(req.Mappings)
	if len(activeMappings) == 0 {
		return job.Record{}, core.NewError(core.CodeBadRequest, "请至少映射一个有效的目标列（非跳过）", nil)
	}
	req.Mappings = activeMappings

	title := fmt.Sprintf("导入数据 → %s (%s)", req.Table, strings.ToUpper(req.Format))
	rec := s.jobs.SubmitWithMeta(job.KindImport, title, job.SubmitMeta{TargetConnID: req.ConnID}, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("连接目标库并加载表结构")
		sess, closeSess, err := s.openDedicatedSession(ctx, req.ConnID, req.Database)
		if err != nil {
			return err
		}
		defer closeSess()

		ts, err := s.catalog.IntrospectTable(ctx, sess.SessionID, req.Schema, req.Table)
		if err != nil {
			return err
		}

		return s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			if req.DisableFKChecks {
				restoreFK := toggleSessionFKChecks(ctx, conn, sess.Dialect, true, rep)
				defer restoreFK()
			}
			if req.TruncateFirst {
				rep.SetStage("清空目标表既有数据")
				for _, st := range schemaops.EmitTruncateTable(req.Schema, req.Table, schemaops.EmitOptions{Dialect: sess.Dialect, QuoteMode: core.QuoteAlways}) {
					if _, err := conn.ExecPlain(ctx, st); err != nil {
						rep.Log("清空表 %s 失败（SQL: %s）：%v", req.Table, truncateDiagnosticSQL(st, 300), err)
						return fmt.Errorf("清空表 %s 失败: %w", req.Table, err)
					}
				}
			}

			rep.SetStage("流式解析并批量写入")
			var totalWritten int64
			stats, impErr := executeSingleTableImport(ctx, conn, sess.Dialect, filePath, ts, req, rep, &totalWritten)
			if impErr != nil {
				rep.Log("导入表 %s 失败（列数: %d，已写入: %d 行，冲突策略: %s）：%v",
					req.Table, len(req.Mappings), stats.WrittenRows, req.ConflictMode, impErr)
				return fmt.Errorf("导入表 %s 失败: %w", req.Table, impErr)
			}
			rep.SetRows(stats.WrittenRows, stats.WrittenRows)
			if stats.FilteredRows > 0 || stats.FailedRows > 0 {
				rep.Log("导入完成：读取 %d 行，条件/范围跳过 %d 行，成功写入 %d 行，失败跳过 %d 行",
					stats.ReadRows, stats.FilteredRows, stats.WrittenRows, stats.FailedRows)
			} else {
				rep.Log("导入完成：共写入 %d 行", stats.WrittenRows)
			}
			if strings.TrimSpace(req.PostSQL) != "" {
				rep.SetStage("执行后置 SQL 钩子")
				if _, pErr := ExecPostSQLHooks(ctx, conn, req.PostSQL, req.SkipErrors, rep); pErr != nil {
					return pErr
				}
			}
			return nil
		})
	})
	return rec, nil
}

func resolveConflictKeys(explicit []string, ts *catalog.TableSchema) []string {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		for _, k := range explicit {
			if t := strings.TrimSpace(k); t != "" {
				out = append(out, t)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if ts == nil {
		return nil
	}
	if len(ts.PrimaryKey) > 0 {
		return append([]string{}, ts.PrimaryKey...)
	}
	var pk []string
	for _, c := range ts.Columns {
		if c.IsPrimaryKey {
			pk = append(pk, c.Name)
		}
	}
	return pk
}

func executeSingleTableImport(
	ctx context.Context,
	conn driver.Conn,
	d core.DialectId,
	filePath string,
	ts *catalog.TableSchema,
	req ImportRequest,
	rep *job.Reporter,
	totalWritten *int64,
) (singleImportStats, error) {
	activeMappings := normalizeActiveMappings(req.Mappings)
	if len(activeMappings) == 0 {
		return singleImportStats{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("表 %q 没有有效的列映射", req.Table), nil)
	}
	colDefByLower := make(map[string]catalog.ColumnDef, len(ts.Columns))
	for _, c := range ts.Columns {
		colDefByLower[strings.ToLower(c.Name)] = c
	}

	targetCols := make([]string, len(activeMappings))
	targetDefs := make([]catalog.ColumnDef, len(activeMappings))
	for i, m := range activeMappings {
		targetCols[i] = m.TargetColumn
		targetDefs[i] = colDefByLower[strings.ToLower(m.TargetColumn)]
	}

	compiledTx, txErr := CompileRowTransforms(req.Table, targetCols, req.Transforms)
	if txErr != nil {
		return singleImportStats{}, txErr
	}
	conflictMode := strings.ToLower(strings.TrimSpace(req.ConflictMode))
	conflictKeys := resolveConflictKeys(req.ConflictKeys, ts)
	if (conflictMode == "upsert" || conflictMode == "skip") && len(conflictKeys) == 0 && d.Family() != core.FamilyMySQLLike {
		rep.Warn(fmt.Sprintf("表 %s 未检测到主键且未指定 conflict_keys，冲突策略 %s 可能退化", req.Table, conflictMode))
	}

	bw := newBatchTableWriterWithOpts(conn, d, BatchWriterOptions{
		Schema:       req.Schema,
		Table:        req.Table,
		Columns:      targetCols,
		ConflictMode: conflictMode,
		ConflictKeys: conflictKeys,
		SkipErrors:   req.SkipErrors,
		OnWarn:       rep.Warn,
	})
	var stats singleImportStats

	streamErr := streamImportRecords(filePath, req.Format, req.Sheet, activeMappings, targetDefs, importStreamOptions{
		StartRow:    req.StartRow,
		MaxRows:     req.MaxRows,
		FilterLogic: req.FilterLogic,
		Filters:     req.Filters,
	}, &stats, func(vals []core.Value) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if compiledTx.RuleCount() > 0 {
			vals = compiledTx.ApplyRow(vals)
		}
		if err := bw.AddRow(ctx, vals); err != nil {
			return err
		}
		*totalWritten++
		if *totalWritten%200 == 0 {
			rep.SetRows(*totalWritten, 0)
		}
		return nil
	})
	if streamErr != nil {
		bw.rollbackQuiet(ctx)
		return stats, streamErr
	}
	if err := bw.Close(ctx); err != nil {
		return stats, err
	}
	stats.WrittenRows = bw.written
	stats.FailedRows = bw.failed
	return stats, nil
}

// ---- 3. 同/异构表复制 (StartTableCopy) ----

func (s *Service) StartTableCopy(req TableCopyRequest) (job.Record, error) {
	return s.startTableCopyWithMeta(req, "", nil, false, job.SubmitMeta{
		SourceConnID: req.SourceConnID,
		TargetConnID: req.TargetConnID,
	})
}

func (s *Service) startTableCopyWithMeta(
	req TableCopyRequest,
	conflictMode string,
	conflictKeys []string,
	skipErrors bool,
	meta job.SubmitMeta,
) (job.Record, error) {
	if req.SourceConnID == "" || req.TargetConnID == "" || req.SourceTable == "" || req.TargetTable == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "表复制缺少必要的源/目标连接或表名", nil)
	}
	title := fmt.Sprintf("复制表 %s → %s", req.SourceTable, req.TargetTable)
	meta.SourceConnID = strings.TrimSpace(req.SourceConnID)
	meta.TargetConnID = strings.TrimSpace(req.TargetConnID)

	rec := s.jobs.SubmitWithMeta(job.KindCopy, title, meta, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("连接源库与目标库")
		srcSess, closeSrc, err := s.openDedicatedSession(ctx, req.SourceConnID, req.SourceDatabase)
		if err != nil {
			return err
		}
		defer closeSrc()

		dstSess, closeDst, err := s.openDedicatedSession(ctx, req.TargetConnID, req.TargetDatabase)
		if err != nil {
			return err
		}
		defer closeDst()

		rep.SetStage("自省源表并翻译目标方言 DDL")
		srcTS, err := s.catalog.IntrospectTable(ctx, srcSess.SessionID, req.SourceSchema, req.SourceTable)
		if err != nil {
			return err
		}
		dstTS, warns := TranslateTableSchema(*srcTS, srcSess.Dialect, dstSess.Dialect, req.TargetSchema, req.TargetTable)
		for _, w := range warns {
			rep.Warn(w)
		}
		// 避免复制出的新表与同库旧索引重名
		for i := range dstTS.Indexes {
			if !dstTS.Indexes[i].Primary {
				dstTS.Indexes[i].Name = fmt.Sprintf("idx_%s_%d", sanitizeArchiveFileName(dstTS.Name), i+1)
			}
		}

		skipCreate := false
		if !req.DropIfExists && (strings.EqualFold(conflictMode, "upsert") || strings.EqualFold(conflictMode, "skip")) {
			if dstSummaries, lErr := s.catalog.ListTables(ctx, dstSess.SessionID, req.TargetSchema); lErr == nil {
				for _, t := range dstSummaries {
					if t.Kind == catalog.KindTable && strings.EqualFold(t.Name, dstTS.Name) {
						skipCreate = true
						break
					}
				}
			}
		}

		// 目标库建表
		if !skipCreate {
			err = s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
				opts := schemaops.EmitOptions{Dialect: dstSess.Dialect, QuoteMode: core.QuoteAlways}
				if req.DropIfExists {
					tblRef := quoteExecTableRef(dstTS.Schema, dstTS.Name, dstSess.Dialect)
					_, _ = dstConn.ExecPlain(ctx, "DROP TABLE IF EXISTS "+tblRef)
				}
				plan := schemaops.EmitCreateTable(dstTS, opts)
				for _, st := range plan.Statements {
					if _, execErr := dstConn.ExecPlain(ctx, st); execErr != nil {
						if skipErrors {
							rep.Warn(fmt.Sprintf("复制建表 %s 跳过错误：%v", dstTS.Name, execErr))
						} else {
							rep.Log("复制建表 %s 失败（DDL: %s）：%v", dstTS.Name, truncateDiagnosticSQL(st, 400), execErr)
							return fmt.Errorf("复制建表 %s 失败: %w", dstTS.Name, execErr)
						}
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			rep.Log("目标表 %s 结构已创建完成", dstTS.Name)
		} else {
			rep.Log("目标表 %s 已存在，直接以 %s 模式增量写入数据", dstTS.Name, strings.ToUpper(conflictMode))
		}

		if !req.IncludeData {
			return nil
		}

		rep.SetStage("流式搬运表数据")
		var totalRows int64
		ckeys := resolveConflictKeys(conflictKeys, &dstTS)
		return s.streamCopySingleTable(ctx, srcSess, dstSess, *srcTS, dstTS, conflictMode, ckeys, nil, skipErrors, rep, &totalRows)
	})
	return rec, nil
}

// ---- 4. .dbbak 强语义一致性快照备份 (StartBackup) ----

func (s *Service) StartBackup(req BackupRequest) (job.Record, error) {
	if req.ConnID == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "备份必须指定 conn_id", nil)
	}
	label := req.Database
	if label == "" {
		label = "database"
	}
	if req.Schema != "" {
		label += "_" + req.Schema
	}
	title := fmt.Sprintf("逻辑备份 %s (.dbbak)", label)

	rec := s.jobs.SubmitWithMeta(job.KindBackup, title, job.SubmitMeta{SourceConnID: req.ConnID}, func(ctx context.Context, rep *job.Reporter) error {
		filePath, fileName, err := s.RunBackupToArtifact(ctx, req, rep, label)
		if err != nil {
			return err
		}
		rep.SetArtifact(filePath, fileName)
		return nil
	})
	return rec, nil
}

// RunBackupToArtifact 在指定任务上下文内同步执行 .dbbak 逻辑备份并写入任务产物目录（供逻辑备份与同步前自动备份共同复用）
func (s *Service) RunBackupToArtifact(
	ctx context.Context,
	req BackupRequest,
	rep *job.Reporter,
	label string,
) (string, string, error) {
	if strings.TrimSpace(label) == "" {
		label = "backup"
	}
	artDir, err := s.jobs.ArtifactDir(rep.JobID())
	if err != nil {
		return "", "", err
	}
	if err := s.checkBackupDiskWaterline(artDir); err != nil {
		return "", "", err
	}
	fileName := fmt.Sprintf("%s_%s.dbbak", sanitizeArchiveFileName(label), time.Now().Format("20060102_150405"))
	filePath := filepath.Join(artDir, fileName)
	if _, err := s.runBackupToFile(ctx, req, rep, filePath, artDir); err != nil {
		_ = os.Remove(filePath)
		return "", "", err
	}
	return filePath, fileName, nil
}

// runBackupToFile 核心 .dbbak 逻辑备份执行器（附带周期性磁盘安全水位熔断，供产物备份与受管持久化备份共同复用）
func (s *Service) runBackupToFile(
	ctx context.Context,
	req BackupRequest,
	rep *job.Reporter,
	filePath string,
	diskCheckDir string,
) (BackupManifest, error) {
	rep.SetStage("连接源库并自省表结构")
	sess, closeSess, err := s.openDedicatedSession(ctx, req.ConnID, req.Database)
	if err != nil {
		return BackupManifest{}, err
	}
	defer closeSess()

	targetTables := req.Tables
	allSummaries, err := s.catalog.ListTables(ctx, sess.SessionID, req.Schema)
	if err != nil {
		return BackupManifest{}, err
	}
	if len(targetTables) == 0 {
		for _, t := range allSummaries {
			if t.Kind == catalog.KindTable {
				targetTables = append(targetTables, t.Name)
			}
		}
	}

	schemas := make([]catalog.TableSchema, 0, len(targetTables))
	for _, name := range targetTables {
		ts, iErr := s.catalog.IntrospectTable(ctx, sess.SessionID, req.Schema, name)
		if iErr != nil {
			rep.Warn(fmt.Sprintf("跳过无法自省的表 %s：%v", name, iErr))
			continue
		}
		schemas = append(schemas, *ts)
	}

	ordered, hasCycle := TopoSortTables(schemas)
	if hasCycle {
		rep.Warn("检测到循环外键引用，恢复时将自动采用「先建表导数，后补外键」策略")
	}
	rep.SetTables(0, len(ordered))

	var extraObjects []BackupObjectSource
	if req.IncludeViews {
		for _, t := range allSummaries {
			if t.Kind == catalog.KindTable {
				continue
			}
			kind := catalog.ObjectView
			if t.Kind == catalog.KindMView {
				kind = catalog.ObjectMView
			}
			if srcSQL, sErr := s.catalog.GetObjectSource(ctx, sess.SessionID, kind, req.Schema, t.Name); sErr == nil && srcSQL != "" {
				extraObjects = append(extraObjects, BackupObjectSource{Kind: kind, Schema: req.Schema, Name: t.Name, SQL: srcSQL})
			}
		}
	}
	if req.IncludeRoutines {
		if rts, rErr := s.catalog.ListRoutines(ctx, sess.SessionID, req.Schema); rErr == nil {
			for _, rt := range rts {
				kind := catalog.ObjectFunction
				switch rt.Kind {
				case catalog.KindProcedure:
					kind = catalog.ObjectProcedure
				case catalog.KindTrigger:
					kind = catalog.ObjectTrigger
				}
				if srcSQL, sErr := s.catalog.GetObjectSource(ctx, sess.SessionID, kind, req.Schema, rt.Name); sErr == nil && srcSQL != "" {
					extraObjects = append(extraObjects, BackupObjectSource{Kind: kind, Schema: req.Schema, Name: rt.Name, SQL: srcSQL})
				}
			}
		}
	}

	var totalRows int64
	var finalManifest BackupManifest
	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		snapMode := "非快照直读"
		releaseSnap := func() {}
		if req.ConsistentSnapshot {
			snapMode, releaseSnap = beginConsistentSnapshot(ctx, conn)
			rep.Log("已开启一致性读快照：%s", snapMode)
		}
		defer releaseSnap()

		compMode := NormalizeBackupCompression(req.Compression)
		bw, wErr := NewDBBakWriterWithCompression(filePath, sess.Dialect, sess.ServerVersion, sess.Database, req.Schema, snapMode, compMode)
		if wErr != nil {
			return wErr
		}
		bw.SetDiskGuard(backupDiskCheckEveryBytes, func() error {
			return s.checkBackupDiskWaterline(diskCheckDir)
		})

		for idx, ts := range ordered {
			if ctx.Err() != nil {
				_ = bw.Close()
				return ctx.Err()
			}
			rep.SetStage(fmt.Sprintf("正在备份表 (%d/%d): %s", idx+1, len(ordered), ts.Name))
			if len(ts.Columns) == 0 {
				_ = bw.Close()
				colErr := core.NewError(core.CodeInternal, fmt.Sprintf("表 %s 未自省到任何列定义，无法读取数据", ts.Name), nil)
				rep.Log("备份表 %s 失败：%v", ts.Name, colErr)
				return colErr
			}
			// 机器执行的底层 SELECT 强制加引号，彻底免疫保留字表名/列名（如 MSSQL dbo.User）
			tblRef := quoteExecTableRef(ts.Schema, ts.Name, sess.Dialect)
			colList := make([]string, len(ts.Columns))
			for ci, c := range ts.Columns {
				colList[ci] = dialect.QuoteIdent(c.Name, sess.Dialect, core.QuoteAlways)
			}
			selSQL := fmt.Sprintf("SELECT %s FROM %s", strings.Join(colList, ", "), tblRef)

			tblCount, tErr := bw.WriteTableData(ts, func(emitRow func([]core.Value) error) error {
				cur, qErr := conn.Query(ctx, selSQL)
				if qErr != nil {
					return qErr
				}
				defer func() { _ = cur.Close() }()
				for {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					rows, hasMore, nErr := cur.NextChunk(ctx, 500)
					if nErr != nil {
						return nErr
					}
					for _, r := range rows {
						if err := emitRow(r); err != nil {
							return err
						}
						totalRows++
					}
					rep.SetRows(totalRows, 0)
					if !hasMore {
						break
					}
				}
				return nil
			})
			if tErr != nil {
				_ = bw.Close()
				rep.Log("备份表 %s 失败（表引用: %s，SQL: %s）：%v", ts.Name, tblRef, truncateDiagnosticSQL(selSQL, 400), tErr)
				return fmt.Errorf("备份表 %s 失败: %w", ts.Name, tErr)
			}
			rep.SetTables(idx+1, len(ordered))
			rep.Log("已备份表 %s：%d 行", ts.Name, tblCount)
		}

		for _, obj := range extraObjects {
			bw.AddObjectSource(obj)
		}
		if cErr := bw.Close(); cErr != nil {
			return cErr
		}
		man := bw.Manifest()
		finalManifest = man
		if man.RawBytes > 0 {
			savedPct := (1.0 - float64(man.CompressedBytes)/float64(man.RawBytes)) * 100.0
			if savedPct < 0 {
				savedPct = 0
			}
			rep.Log("备份压缩完成（%s）：原始 %s → 压缩后 %s（节省 %.1f%%）",
				man.Compression, formatByteSize(man.RawBytes), formatByteSize(man.CompressedBytes), savedPct)
		}
		return nil
	})
	if err != nil {
		return BackupManifest{}, err
	}
	return finalManifest, nil
}

// ---- 5. .dbbak 预检 (InspectBackup) 与同/异构恢复 (StartRestore) ----

func (s *Service) InspectBackup(uploadID string) (BackupInspectResult, error) {
	filePath, err := s.resolveUploadPath(uploadID)
	if err != nil {
		return BackupInspectResult{}, err
	}
	return s.InspectBackupFromPath(filePath)
}

func (s *Service) StartRestore(req RestoreRequest) (job.Record, error) {
	filePath, err := s.resolveUploadPath(req.UploadID)
	if err != nil {
		return job.Record{}, err
	}
	return s.startRestoreFromPath(filePath, req, job.SubmitMeta{TargetConnID: req.TargetConnID})
}

func (s *Service) startRestoreFromPath(filePath string, req RestoreRequest, meta job.SubmitMeta) (job.Record, error) {
	if req.TargetConnID == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "恢复必须指定目标连接", nil)
	}
	manifest, err := ReadDBBakManifest(filePath)
	if err != nil {
		return job.Record{}, err
	}

	title := fmt.Sprintf("恢复备份 (%s → 目标库)", manifest.SourceDialect)
	meta.TargetConnID = strings.TrimSpace(req.TargetConnID)
	rec := s.jobs.SubmitWithMeta(job.KindRestore, title, meta, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("连接目标库")
		dstSess, closeDst, err := s.openDedicatedSession(ctx, req.TargetConnID, req.TargetDatabase)
		if err != nil {
			return err
		}
		defer closeDst()

		filterSet := make(map[string]bool)
		for _, n := range req.Tables {
			filterSet[strings.ToLower(n)] = true
		}
		var selected []BackupTableEntry
		var expectedRows int64
		for _, t := range manifest.Tables {
			if len(filterSet) > 0 && !filterSet[strings.ToLower(t.Name)] {
				continue
			}
			selected = append(selected, t)
			expectedRows += t.RowCount
		}

		// 按外键依赖拓扑重排，确保主表先建先灌
		schemaList := make([]catalog.TableSchema, len(selected))
		entryByName := make(map[string]BackupTableEntry, len(selected))
		for i, e := range selected {
			schemaList[i] = e.SchemaDef
			entryByName[strings.ToLower(e.Name)] = e
		}
		orderedSchemas, _ := TopoSortTables(schemaList)
		rep.SetTables(0, len(orderedSchemas))

		var doneRows int64
		return s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
			// 若勾选恢复前删表，先按「子表 → 父表（逆序）」删除，避免目标库既有外键阻止删除父表
			if req.DropIfExists {
				rep.SetStage("按外键逆序清理目标旧表")
				for i := len(orderedSchemas) - 1; i >= 0; i-- {
					ts := orderedSchemas[i]
					tblRef := quoteExecTableRef(req.TargetSchema, ts.Name, dstSess.Dialect)
					_, _ = dstConn.ExecPlain(ctx, "DROP TABLE IF EXISTS "+tblRef)
				}
			}

			// 第一阶段：逐表建表（若遇循环外键则先剔除外键稍后补加）+ 回灌强语义 9 态数据
			var deferredFKSQL []string
			opts := schemaops.EmitOptions{Dialect: dstSess.Dialect, QuoteMode: core.QuoteAlways}

			for idx, srcTS := range orderedSchemas {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				entry := entryByName[strings.ToLower(srcTS.Name)]
				rep.SetStage(fmt.Sprintf("恢复表 (%d/%d): %s", idx+1, len(orderedSchemas), srcTS.Name))

				dstTS, warns := TranslateTableSchema(srcTS, manifest.SourceDialect, dstSess.Dialect, req.TargetSchema, srcTS.Name)
				for _, w := range warns {
					rep.Warn(w)
				}

				// 除 SQLite 外，把外键延后到所有表数据灌完后统一施加，彻底避开外键循环与导入性能损耗
				if dstSess.Dialect.Family() != core.FamilySQLite && len(dstTS.ForeignKeys) > 0 {
					fks := dstTS.ForeignKeys
					dstTS.ForeignKeys = nil
					tblRef := quoteExecTableRef(dstTS.Schema, dstTS.Name, dstSess.Dialect)
					for _, fk := range fks {
						if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
							continue
						}
						refTbl := quoteExecTableRef(fk.RefSchema, fk.RefTable, dstSess.Dialect)
						qSrcCols := make([]string, len(fk.Columns))
						for i, c := range fk.Columns {
							qSrcCols[i] = dialect.QuoteIdent(c, dstSess.Dialect, core.QuoteAlways)
						}
						qRefCols := make([]string, len(fk.RefColumns))
						for i, c := range fk.RefColumns {
							qRefCols[i] = dialect.QuoteIdent(c, dstSess.Dialect, core.QuoteAlways)
						}
						deferredFKSQL = append(deferredFKSQL, fmt.Sprintf(
							"ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
							tblRef, dialect.QuoteIdent(fk.Name, dstSess.Dialect, core.QuoteAlways),
							strings.Join(qSrcCols, ", "), refTbl, strings.Join(qRefCols, ", "),
						))
					}
				}

				plan := schemaops.EmitCreateTable(dstTS, opts)
				for _, st := range plan.Statements {
					if _, execErr := dstConn.ExecPlain(ctx, st); execErr != nil {
						if req.SkipErrors {
							rep.Warn(fmt.Sprintf("建表 DDL 跳过错误 (%s): %v", dstTS.Name, execErr))
						} else {
							rep.Log("恢复建表 %s 失败（DDL: %s）：%v", dstTS.Name, truncateDiagnosticSQL(st, 400), execErr)
							return fmt.Errorf("恢复建表 %s 失败: %w", dstTS.Name, execErr)
						}
					}
				}

				// 流式读取 9 态强语义数据块并批量灌入
				colNames := make([]string, len(dstTS.Columns))
				for ci, c := range dstTS.Columns {
					colNames[ci] = c.Name
				}
				bw := newBatchTableWriter(dstConn, dstSess.Dialect, dstTS.Schema, dstTS.Name, colNames, req.SkipErrors, rep.Warn)
				err := StreamDBBakTable(filePath, entry, func(row []core.Value) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if err := bw.AddRow(ctx, row); err != nil {
						return err
					}
					doneRows++
					if doneRows%200 == 0 {
						rep.SetRows(doneRows, expectedRows)
					}
					return nil
				})
				if err != nil {
					bw.rollbackQuiet(ctx)
					rep.Log("恢复表 %s 数据写入失败（列数: %d，本表已写入: %d 行）：%v", dstTS.Name, len(colNames), bw.written, err)
					return fmt.Errorf("恢复表 %s 数据失败: %w", dstTS.Name, err)
				}
				if err := bw.Close(ctx); err != nil {
					rep.Log("恢复表 %s 提交尾部批次失败（列数: %d，本表已写入: %d 行）：%v", dstTS.Name, len(colNames), bw.written, err)
					return fmt.Errorf("恢复表 %s 提交失败: %w", dstTS.Name, err)
				}
				rep.SetRows(doneRows, expectedRows)
				rep.SetTables(idx+1, len(orderedSchemas))
				rep.Log("已恢复表 %s：%d 行", dstTS.Name, bw.written)
			}

			// 补施外键约束
			if len(deferredFKSQL) > 0 {
				rep.SetStage("补建外键约束")
				for _, st := range deferredFKSQL {
					if _, fkErr := dstConn.ExecPlain(ctx, st); fkErr != nil {
						rep.Warn(fmt.Sprintf("补建外键提示：%v", fkErr))
					}
				}
			}
			return nil
		})
	})
	return rec, nil
}

// ---- 6. 跨库在线多表流式直传 (StartTransfer) ----

func (s *Service) StartTransfer(req TransferRequest) (job.Record, error) {
	return s.startTransferWithMeta(req, job.SubmitMeta{
		SourceConnID: req.SourceConnID,
		TargetConnID: req.TargetConnID,
	})
}

func (s *Service) startTransferWithMeta(req TransferRequest, meta job.SubmitMeta) (job.Record, error) {
	if req.SourceConnID == "" || req.TargetConnID == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "在线传输必须指定源连接与目标连接", nil)
	}
	title := fmt.Sprintf("在线传输 (%d 表)", len(req.Tables))
	if len(req.Tables) == 0 {
		title = "在线整库/模式传输"
	}
	meta.SourceConnID = strings.TrimSpace(req.SourceConnID)
	meta.TargetConnID = strings.TrimSpace(req.TargetConnID)

	rec := s.jobs.SubmitWithMeta(job.KindTransfer, title, meta, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("建立源库与目标库双通道连接")
		srcSess, closeSrc, err := s.openDedicatedSession(ctx, req.SourceConnID, req.SourceDatabase)
		if err != nil {
			return err
		}
		defer closeSrc()

		dstSess, closeDst, err := s.openDedicatedSession(ctx, req.TargetConnID, req.TargetDatabase)
		if err != nil {
			return err
		}
		defer closeDst()

		targetTables := req.Tables
		if len(targetTables) == 0 {
			summaries, err := s.catalog.ListTables(ctx, srcSess.SessionID, req.SourceSchema)
			if err != nil {
				return err
			}
			for _, t := range summaries {
				if t.Kind == catalog.KindTable {
					targetTables = append(targetTables, t.Name)
				}
			}
		}

		schemas := make([]catalog.TableSchema, 0, len(targetTables))
		for _, name := range targetTables {
			ts, iErr := s.catalog.IntrospectTable(ctx, srcSess.SessionID, req.SourceSchema, name)
			if iErr != nil {
				rep.Warn(fmt.Sprintf("跳过表 %s：%v", name, iErr))
				continue
			}
			schemas = append(schemas, *ts)
		}

		ordered, hasCycle := TopoSortTables(schemas)
		if hasCycle {
			rep.Warn("检测到循环外键引用，传输将采用「先建表灌数、后补施外键」策略")
		}
		rep.SetTables(0, len(ordered))
		var totalRows int64
		var deferredFKSQL []string

		// 若勾选覆盖目标表，先按「子表 → 父表（逆序）」清理旧表，避免外键约束阻断删除父表
		if req.DropIfExists {
			_ = s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
				for i := len(ordered) - 1; i >= 0; i-- {
					tblRef := quoteExecTableRef(req.TargetSchema, ordered[i].Name, dstSess.Dialect)
					_, _ = dstConn.ExecPlain(ctx, "DROP TABLE IF EXISTS "+tblRef)
				}
				return nil
			})
		}

		// 探测目标库已存在表清单：当未勾选 DropIfExists 且启用了 skip/upsert 冲突策略时跳过重复建表直接增量写入
		existingDst := make(map[string]bool)
		if !req.DropIfExists {
			if dstSummaries, lErr := s.catalog.ListTables(ctx, dstSess.SessionID, req.TargetSchema); lErr == nil {
				for _, t := range dstSummaries {
					if t.Kind == catalog.KindTable {
						existingDst[strings.ToLower(t.Name)] = true
					}
				}
			}
		}

		for idx, srcTS := range ordered {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rep.SetStage(fmt.Sprintf("传输表 (%d/%d): %s", idx+1, len(ordered), srcTS.Name))
			dstTS, warns := TranslateTableSchema(srcTS, srcSess.Dialect, dstSess.Dialect, req.TargetSchema, srcTS.Name)
			for _, w := range warns {
				rep.Warn(w)
			}

			skipCreate := !req.DropIfExists && existingDst[strings.ToLower(dstTS.Name)] &&
				(strings.EqualFold(req.ConflictMode, "upsert") || strings.EqualFold(req.ConflictMode, "skip"))

			if !skipCreate {
				// 除 SQLite 外将外键延后到所有表数据灌完后统一施加，彻底避开外键循环并提升大表写入吞吐
				if dstSess.Dialect.Family() != core.FamilySQLite && len(dstTS.ForeignKeys) > 0 {
					fks := dstTS.ForeignKeys
					dstTS.ForeignKeys = nil
					tblRef := quoteExecTableRef(dstTS.Schema, dstTS.Name, dstSess.Dialect)
					for _, fk := range fks {
						if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
							continue
						}
						refTbl := quoteExecTableRef(fk.RefSchema, fk.RefTable, dstSess.Dialect)
						qSrcCols := make([]string, len(fk.Columns))
						for i, c := range fk.Columns {
							qSrcCols[i] = dialect.QuoteIdent(c, dstSess.Dialect, core.QuoteAlways)
						}
						qRefCols := make([]string, len(fk.RefColumns))
						for i, c := range fk.RefColumns {
							qRefCols[i] = dialect.QuoteIdent(c, dstSess.Dialect, core.QuoteAlways)
						}
						deferredFKSQL = append(deferredFKSQL, fmt.Sprintf(
							"ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
							tblRef, dialect.QuoteIdent(fk.Name, dstSess.Dialect, core.QuoteAlways),
							strings.Join(qSrcCols, ", "), refTbl, strings.Join(qRefCols, ", "),
						))
					}
				}

				// 目标库建表
				err = s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
					plan := schemaops.EmitCreateTable(dstTS, schemaops.EmitOptions{Dialect: dstSess.Dialect, QuoteMode: core.QuoteAlways})
					for _, st := range plan.Statements {
						if _, eErr := dstConn.ExecPlain(ctx, st); eErr != nil {
							if req.SkipErrors {
								rep.Warn(fmt.Sprintf("目标建表 %s 跳过错误：%v", dstTS.Name, eErr))
							} else {
								rep.Log("传输建表 %s 失败（DDL: %s）：%v", dstTS.Name, truncateDiagnosticSQL(st, 400), eErr)
								return fmt.Errorf("传输建表 %s 失败: %w", dstTS.Name, eErr)
							}
						}
					}
					return nil
				})
				if err != nil {
					return err
				}
			} else {
				rep.Log("目标表 %s 已存在，直接以 %s 模式增量写入数据", dstTS.Name, strings.ToUpper(req.ConflictMode))
			}

			if req.IncludeData {
				ckeys := resolveConflictKeys(req.ConflictKeys, &dstTS)
				if err := s.streamCopySingleTable(ctx, srcSess, dstSess, srcTS, dstTS, req.ConflictMode, ckeys, req.Transforms, req.SkipErrors, rep, &totalRows); err != nil {
					return err
				}
			}
			rep.SetTables(idx+1, len(ordered))
		}

		if len(deferredFKSQL) > 0 {
			rep.SetStage("补建外键约束")
			_ = s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
				for _, st := range deferredFKSQL {
					if _, fkErr := dstConn.ExecPlain(ctx, st); fkErr != nil {
						rep.Warn(fmt.Sprintf("补建外键提示：%v", fkErr))
					}
				}
				return nil
			})
		}

		if strings.TrimSpace(req.PostSQL) != "" {
			rep.SetStage("执行后置 SQL 钩子")
			err = s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
				_, pErr := ExecPostSQLHooks(ctx, dstConn, req.PostSQL, req.SkipErrors, rep)
				return pErr
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	return rec, nil
}

// streamCopySingleTable 源游标分块读 → 可选列变换 → 目标批量写入（支持原生 UPSERT/SKIP），零全量内存驻留
func (s *Service) streamCopySingleTable(
	ctx context.Context,
	srcSess session.OpenResult,
	dstSess session.OpenResult,
	srcTS catalog.TableSchema,
	dstTS catalog.TableSchema,
	conflictMode string,
	conflictKeys []string,
	transforms []ColumnTransformRule,
	skipErrors bool,
	rep *job.Reporter,
	totalRows *int64,
) error {
	if len(srcTS.Columns) == 0 {
		colErr := core.NewError(core.CodeInternal, fmt.Sprintf("源表 %s 未自省到任何列定义，无法读取数据", srcTS.Name), nil)
		rep.Log("传输表 %s 失败：%v", srcTS.Name, colErr)
		return colErr
	}
	srcTblRef := quoteExecTableRef(srcTS.Schema, srcTS.Name, srcSess.Dialect)
	srcCols := make([]string, len(srcTS.Columns))
	dstColNames := make([]string, len(dstTS.Columns))
	for i, c := range srcTS.Columns {
		srcCols[i] = dialect.QuoteIdent(c.Name, srcSess.Dialect, core.QuoteAlways)
		dstColNames[i] = dstTS.Columns[i].Name
	}
	selSQL := fmt.Sprintf("SELECT %s FROM %s", strings.Join(srcCols, ", "), srcTblRef)

	compiledTx, txErr := CompileRowTransforms(dstTS.Name, dstColNames, transforms)
	if txErr != nil {
		return txErr
	}

	return s.sessions.WithConn(ctx, srcSess.SessionID, func(srcConn driver.Conn, _ session.SessionSummary) error {
		cur, err := srcConn.Query(ctx, selSQL)
		if err != nil {
			rep.Log("读取源表 %s 失败（表引用: %s，SQL: %s）：%v", srcTS.Name, srcTblRef, truncateDiagnosticSQL(selSQL, 400), err)
			return fmt.Errorf("读取源表 %s 失败: %w", srcTS.Name, err)
		}
		defer func() { _ = cur.Close() }()

		return s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
			bw := newBatchTableWriterWithOpts(dstConn, dstSess.Dialect, BatchWriterOptions{
				Schema:       dstTS.Schema,
				Table:        dstTS.Name,
				Columns:      dstColNames,
				ConflictMode: conflictMode,
				ConflictKeys: conflictKeys,
				SkipErrors:   skipErrors,
				OnWarn:       rep.Warn,
			})
			for {
				if ctx.Err() != nil {
					bw.rollbackQuiet(ctx)
					return ctx.Err()
				}
				rows, hasMore, cErr := cur.NextChunk(ctx, 500)
				if cErr != nil {
					bw.rollbackQuiet(ctx)
					rep.Log("流式读取源表 %s 中断（已写入: %d 行）：%v", srcTS.Name, bw.written, cErr)
					return fmt.Errorf("读取源表 %s 失败: %w", srcTS.Name, cErr)
				}
				for _, r := range rows {
					if compiledTx.RuleCount() > 0 {
						r = compiledTx.ApplyRow(r)
					}
					if err := bw.AddRow(ctx, r); err != nil {
						bw.rollbackQuiet(ctx)
						rep.Log("写入目标表 %s 失败（列数: %d，已写入: %d 行，冲突策略: %s）：%v",
							dstTS.Name, len(dstColNames), bw.written, conflictMode, err)
						return fmt.Errorf("写入目标表 %s 失败: %w", dstTS.Name, err)
					}
					*totalRows++
				}
				rep.SetRows(*totalRows, 0)
				if !hasMore {
					break
				}
			}
			if err := bw.Close(ctx); err != nil {
				rep.Log("提交目标表 %s 尾部批次失败（列数: %d，已写入: %d 行）：%v", dstTS.Name, len(dstColNames), bw.written, err)
				return fmt.Errorf("提交目标表 %s 失败: %w", dstTS.Name, err)
			}
			rep.Log("表 %s → %s 数据传输完成：%d 行", srcTS.Name, dstTS.Name, bw.written)
			return nil
		})
	})
}

// ---- 导入文件采样与流式解析 ----

type importStreamOptions struct {
	StartRow    int64
	MaxRows     int64
	FilterLogic string
	Filters     []ImportRowFilter
}

var errStopImportStream = fmt.Errorf("stop_import_stream")

func readImportSample(
	filePath, format, sheet string,
	maxSamples int,
) (cols []string, samples [][]string, estRows int64, sheets []string, selectedSheet string, err error) {
	sheets = []string{}
	if format == "xlsx" {
		wb, oErr := OpenXLSX(filePath)
		if oErr != nil {
			return nil, nil, 0, sheets, "", oErr
		}
		defer func() { _ = wb.Close() }()
		sheets = wb.SheetNames()
		first := true
		sel, sErr := wb.StreamSheet(sheet, func(row []string) error {
			if first {
				first = false
				cols = row
				return nil
			}
			estRows++
			if len(samples) < maxSamples {
				// 对齐表头长度，防止界面表格错位
				padded := make([]string, len(cols))
				copy(padded, row)
				samples = append(samples, padded)
			}
			return nil
		})
		if sErr != nil {
			return nil, nil, 0, sheets, sel, sErr
		}
		if len(cols) == 0 {
			return nil, nil, 0, sheets, sel, core.NewError(core.CodeBadRequest, "所选 Excel 工作表为空，未读取到表头行", nil)
		}
		return cols, samples, estRows, sheets, sel, nil
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, nil, 0, sheets, "", err
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 64*1024)
	// 剥离 UTF-8 BOM
	if bom, _ := br.Peek(3); len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = br.Discard(3)
	}

	switch format {
	case "csv", "tsv":
		r := csv.NewReader(br)
		r.FieldsPerRecord = -1
		if format == "tsv" {
			r.Comma = '\t'
		}
		header, hErr := r.Read()
		if hErr != nil {
			return nil, nil, 0, sheets, "", core.NewError(core.CodeBadRequest, "读取 CSV/TSV 表头失败", hErr)
		}
		cols = header
		for {
			rec, rErr := r.Read()
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				continue
			}
			estRows++
			if len(samples) < maxSamples {
				samples = append(samples, rec)
			}
		}
		return cols, samples, estRows, sheets, "", nil

	case "json":
		var list []map[string]any
		if err := json.NewDecoder(br).Decode(&list); err != nil {
			return nil, nil, 0, sheets, "", core.NewError(core.CodeBadRequest, "解析 JSON 数组失败（需为 [{...}, ...] 结构）", err)
		}
		colSeen := make(map[string]bool)
		for _, obj := range list {
			for k := range obj {
				if !colSeen[k] {
					colSeen[k] = true
					cols = append(cols, k)
				}
			}
		}
		estRows = int64(len(list))
		for i := 0; i < len(list) && i < maxSamples; i++ {
			row := make([]string, len(cols))
			for ci, c := range cols {
				if v, ok := list[i][c]; ok && v != nil {
					row[ci] = fmt.Sprint(v)
				}
			}
			samples = append(samples, row)
		}
		return cols, samples, estRows, sheets, "", nil

	case "ndjson":
		colSeen := make(map[string]bool)
		var sampleObjs []map[string]any
		sc := bufio.NewScanner(br)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var obj map[string]any
			if jErr := json.Unmarshal([]byte(line), &obj); jErr != nil {
				continue
			}
			estRows++
			if len(sampleObjs) < maxSamples {
				sampleObjs = append(sampleObjs, obj)
				for k := range obj {
					if !colSeen[k] {
						colSeen[k] = true
						cols = append(cols, k)
					}
				}
			}
		}
		for _, obj := range sampleObjs {
			row := make([]string, len(cols))
			for ci, c := range cols {
				if v, ok := obj[c]; ok && v != nil {
					row[ci] = fmt.Sprint(v)
				}
			}
			samples = append(samples, row)
		}
		return cols, samples, estRows, sheets, "", nil

	default:
		return nil, nil, 0, sheets, "", core.NewError(core.CodeBadRequest, "不支持的导入文件格式: "+format, nil)
	}
}

func streamImportRecords(
	filePath string,
	format string,
	sheet string,
	mappings []ColumnMapping,
	targetDefs []catalog.ColumnDef,
	opts importStreamOptions,
	stats *singleImportStats,
	onRow func([]core.Value) error,
) error {
	hasFilters := len(opts.Filters) > 0
	var matchedCount int64

	// 统一处理「行号范围 + 条件筛选 + 提前达到 MaxRows 截断」的表格类（CSV/TSV/XLSX）记录消费器
	processTabularRow := func(headerLower []string, srcIndices []int, rec []string) error {
		stats.ReadRows++
		if opts.StartRow > 1 && stats.ReadRows < opts.StartRow {
			stats.FilteredRows++
			return nil
		}
		if hasFilters {
			rowMap := make(map[string]string, len(headerLower))
			for i, h := range headerLower {
				if i < len(rec) {
					rowMap[h] = rec[i]
				} else {
					rowMap[h] = ""
				}
			}
			if !MatchesImportFilters(rowMap, opts.Filters, opts.FilterLogic) {
				stats.FilteredRows++
				return nil
			}
		}
		vals := make([]core.Value, len(mappings))
		for i, m := range mappings {
			if m.Mode == "constant" {
				vals[i] = coerceTextToValue(m.ConstantValue, targetDefs[i], m.NullIfEmpty)
				continue
			}
			srcPos := srcIndices[i]
			if srcPos < 0 || srcPos >= len(rec) {
				vals[i] = core.NullValue()
			} else {
				vals[i] = coerceTextToValue(rec[srcPos], targetDefs[i], m.NullIfEmpty)
			}
		}
		if err := onRow(vals); err != nil {
			return err
		}
		matchedCount++
		if opts.MaxRows > 0 && matchedCount >= opts.MaxRows {
			return errStopImportStream
		}
		return nil
	}

	buildHeaderIndex := func(header []string) ([]string, []int) {
		headerLower := make([]string, len(header))
		idxByName := make(map[string]int, len(header))
		for i, h := range header {
			low := strings.ToLower(strings.TrimSpace(h))
			headerLower[i] = low
			idxByName[low] = i
		}
		srcIndices := make([]int, len(mappings))
		for i, m := range mappings {
			if m.Mode == "constant" {
				srcIndices[i] = -1
				continue
			}
			if pos, ok := idxByName[strings.ToLower(strings.TrimSpace(m.SourceColumn))]; ok {
				srcIndices[i] = pos
			} else {
				srcIndices[i] = -1
			}
		}
		return headerLower, srcIndices
	}

	if format == "xlsx" {
		wb, err := OpenXLSX(filePath)
		if err != nil {
			return err
		}
		defer func() { _ = wb.Close() }()
		first := true
		var headerLower []string
		var srcIndices []int
		_, err = wb.StreamSheet(sheet, func(row []string) error {
			if first {
				first = false
				headerLower, srcIndices = buildHeaderIndex(row)
				return nil
			}
			return processTabularRow(headerLower, srcIndices, row)
		})
		if err == errStopImportStream {
			return nil
		}
		return err
	}

	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 64*1024)
	if bom, _ := br.Peek(3); len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = br.Discard(3)
	}

	processObjectRow := func(obj map[string]any) error {
		stats.ReadRows++
		if opts.StartRow > 1 && stats.ReadRows < opts.StartRow {
			stats.FilteredRows++
			return nil
		}
		if hasFilters {
			rowMap := make(map[string]string, len(obj))
			for k, v := range obj {
				if v == nil {
					rowMap[strings.ToLower(strings.TrimSpace(k))] = ""
				} else {
					rowMap[strings.ToLower(strings.TrimSpace(k))] = fmt.Sprint(v)
				}
			}
			if !MatchesImportFilters(rowMap, opts.Filters, opts.FilterLogic) {
				stats.FilteredRows++
				return nil
			}
		}
		vals := mapObjectToValues(obj, mappings, targetDefs)
		if err := onRow(vals); err != nil {
			return err
		}
		matchedCount++
		if opts.MaxRows > 0 && matchedCount >= opts.MaxRows {
			return errStopImportStream
		}
		return nil
	}

	switch format {
	case "csv", "tsv":
		r := csv.NewReader(br)
		r.FieldsPerRecord = -1
		if format == "tsv" {
			r.Comma = '\t'
		}
		header, err := r.Read()
		if err != nil {
			return err
		}
		headerLower, srcIndices := buildHeaderIndex(header)

		for {
			rec, rErr := r.Read()
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				return rErr
			}
			if pErr := processTabularRow(headerLower, srcIndices, rec); pErr != nil {
				if pErr == errStopImportStream {
					return nil
				}
				return pErr
			}
		}
		return nil

	case "json":
		var list []map[string]any
		if err := json.NewDecoder(br).Decode(&list); err != nil {
			return err
		}
		for _, obj := range list {
			if pErr := processObjectRow(obj); pErr != nil {
				if pErr == errStopImportStream {
					return nil
				}
				return pErr
			}
		}
		return nil

	case "ndjson":
		sc := bufio.NewScanner(br)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var obj map[string]any
			if err := json.Unmarshal([]byte(line), &obj); err != nil {
				return err
			}
			if pErr := processObjectRow(obj); pErr != nil {
				if pErr == errStopImportStream {
					return nil
				}
				return pErr
			}
		}
		return sc.Err()

	default:
		return core.NewError(core.CodeBadRequest, "不支持的导入格式: "+format, nil)
	}
}

func mapObjectToValues(obj map[string]any, mappings []ColumnMapping, defs []catalog.ColumnDef) []core.Value {
	// 大小写不敏感索引，兼容 JSON 键大小写与列映射微调
	byLower := make(map[string]any, len(obj))
	for k, v := range obj {
		byLower[strings.ToLower(strings.TrimSpace(k))] = v
	}
	vals := make([]core.Value, len(mappings))
	for i, m := range mappings {
		if m.Mode == "constant" {
			vals[i] = coerceTextToValue(m.ConstantValue, defs[i], m.NullIfEmpty)
			continue
		}
		raw, ok := obj[m.SourceColumn]
		if !ok {
			raw, ok = byLower[strings.ToLower(strings.TrimSpace(m.SourceColumn))]
		}
		if !ok || raw == nil {
			vals[i] = core.NullValue()
			continue
		}
		switch v := raw.(type) {
		case bool:
			vals[i] = core.BoolValue(v)
		case float64:
			if v == float64(int64(v)) && canonicalFromNormalized(defs[i].DataType) != "float" {
				vals[i] = core.Int64Value(int64(v))
			} else {
				vals[i] = core.Float64Value(v)
			}
		case string:
			vals[i] = coerceTextToValue(v, defs[i], m.NullIfEmpty)
		default:
			b, _ := json.Marshal(v)
			vals[i] = core.TextValue(string(b))
		}
	}
	return vals
}

func coerceTextToValue(raw string, def catalog.ColumnDef, nullIfEmpty bool) core.Value {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" && (nullIfEmpty || def.Nullable) {
		return core.NullValue()
	}
	if strings.EqualFold(trimmed, "NULL") && (nullIfEmpty || def.Nullable) {
		return core.NullValue()
	}
	norm := canonicalFromNormalized(def.DataType)
	switch norm {
	case "bool":
		low := strings.ToLower(trimmed)
		if low == "true" || low == "1" || low == "yes" {
			return core.BoolValue(true)
		}
		if low == "false" || low == "0" || low == "no" {
			return core.BoolValue(false)
		}
	case "int", "smallint", "bigint":
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return core.Int64Value(n)
		}
	case "float":
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return core.Float64Value(f)
		}
	case "decimal":
		if trimmed != "" {
			return core.DecimalValue(trimmed)
		}
	}
	return core.TextValue(raw)
}

// quoteExecTableRef 生成机器执行专用、强制加引号的表引用，避免保留字或特殊字符引发语法错误
func quoteExecTableRef(schema, table string, d core.DialectId) string {
	if d.Family() == core.FamilySQLite {
		return dialect.QuoteIdent(table, d, core.QuoteAlways)
	}
	return dialect.QuoteQualified(schema, table, "", d, core.QuoteAlways)
}

// truncateDiagnosticSQL 折叠换行并安全截断只读/DDL 诊断 SQL，便于在任务日志中定位语法或对象问题
func truncateDiagnosticSQL(sqlText string, maxRunes int) string {
	compact := strings.Join(strings.Fields(strings.TrimSpace(sqlText)), " ")
	if maxRunes <= 0 {
		return compact
	}
	runes := []rune(compact)
	if len(runes) <= maxRunes {
		return compact
	}
	return string(runes[:maxRunes]) + "...(已截断)"
}
