package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/storage"
	"github.com/herubber/dbstudio/internal/sysinfo"
)

const (
	defaultBackupMinFreeDiskMB int64 = 512
	backupDiskCheckEveryBytes  int64 = 32 << 20 // 每写入 32MB 压缩数据执行一次微秒级 statfs 水位检查
)

// ManagedBackupMeta 受管备份归属与触发来源元数据
type ManagedBackupMeta struct {
	OwnerUserID   string
	OwnerUsername string
	TriggerKind   string // manual | pre_sync
}

// RestoreDryRunTable 恢复预检单表计划摘要
type RestoreDryRunTable struct {
	Schema      string   `json:"schema,omitempty"`
	Name        string   `json:"name"`
	RowCount    int64    `json:"row_count"`
	ColumnCount int      `json:"column_count"`
	Warnings    []string `json:"warnings,omitempty"`
	DDLPreview  []string `json:"ddl_preview,omitempty"`
}

// RestoreDryRunResult 恢复前干跑预览结果（零数据库写入）
type RestoreDryRunResult struct {
	BackupID      string               `json:"backup_id,omitempty"`
	SourceDialect core.DialectId       `json:"source_dialect"`
	TargetDialect core.DialectId       `json:"target_dialect"`
	TargetSchema  string               `json:"target_schema,omitempty"`
	DropIfExists  bool                 `json:"drop_if_exists"`
	TableCount    int                  `json:"table_count"`
	TotalRows     int64                `json:"total_rows"`
	HasCycleFK    bool                 `json:"has_cycle_fk"`
	Tables        []RestoreDryRunTable `json:"tables"`
}

// SetStore 注入持久化配置仓，启用 <dataDir>/backups 受管持久化备份记录（跨 Web / stdio / MCP 共享）
func (s *Service) SetStore(st *storage.Store) {
	s.store = st
}

// HasManagedStore 返回当前搬运引擎是否已启用持久化受管备份仓
func (s *Service) HasManagedStore() bool {
	return s != nil && s.store != nil && strings.TrimSpace(s.backupDir) != ""
}

// SetMinFreeDiskMB 设置备份/搬运磁盘剩余安全水位（MB），最低不低于 200MB（默认 512MB）
func (s *Service) SetMinFreeDiskMB(mb int64) {
	if mb < 200 {
		mb = defaultBackupMinFreeDiskMB
	}
	s.minFreeDiskMB = mb
}

func (s *Service) effectiveMinFreeDiskMB() int64 {
	if s != nil && s.minFreeDiskMB >= 200 {
		return s.minFreeDiskMB
	}
	return defaultBackupMinFreeDiskMB
}

// NewManagedBackupID 生成符合严格正则白名单 ^bak-[a-z0-9]{12,32}$ 的受管备份 ID
func NewManagedBackupID() string {
	return "bak-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

// checkBackupDiskWaterline 检查备份目录所在挂载点的剩余磁盘空间，防止写满磁盘拖垮同目录 SQLite dbstudio.db
func (s *Service) checkBackupDiskWaterline(dir string) error {
	target := strings.TrimSpace(dir)
	if target == "" {
		target = s.backupDir
	}
	if target == "" {
		target = s.dataDir
	}
	if target == "" {
		return nil
	}
	minMB := s.effectiveMinFreeDiskMB()
	if du := sysinfo.GetDiskUsage(target); du.Available {
		minBytes := uint64(minMB) << 20
		if du.FreeBytes < minBytes {
			return core.NewError(core.CodeInternal, fmt.Sprintf(
				"服务端可用磁盘空间不足（当前剩余 %.1f MB，低于安全水位 %d MB），已中止备份以保护配置库，请清理旧备份后重试",
				float64(du.FreeBytes)/(1024*1024), minMB,
			), nil)
		}
	}
	return nil
}

// ResolveManagedBackupPath 按受管 backup_id 解析并校验磁盘文件路径：
// 1. 严格正则白名单；2. 边界相对路径检查；3. os.Lstat 强制校验为常规文件（彻底拒绝任何软链接/目录/设备文件）。
func (s *Service) ResolveManagedBackupPath(backupID string) (string, error) {
	bid := strings.TrimSpace(backupID)
	if !storage.IsValidManagedBackupID(bid) {
		return "", core.NewError(core.CodeBadRequest, "非法的受管备份 ID 格式: "+bid, nil)
	}
	if strings.TrimSpace(s.backupDir) == "" {
		return "", core.NewError(core.CodeInternal, "受管备份目录未初始化", nil)
	}
	baseAbs, err := filepath.Abs(s.backupDir)
	if err != nil {
		return "", core.NewError(core.CodeInternal, "解析受管备份根目录失败", err)
	}
	target := filepath.Join(baseAbs, bid+".dbbak")
	rel, err := filepath.Rel(baseAbs, target)
	if err != nil || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)) {
		return "", core.NewError(core.CodeForbidden, "非法的受管备份路径边界", nil)
	}
	fi, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", core.NewError(core.CodeNotFound, "受管备份文件不存在或已被清理: "+bid, nil)
		}
		return "", core.NewError(core.CodeInternal, "检查受管备份文件失败", err)
	}
	if !fi.Mode().IsRegular() {
		return "", core.NewError(core.CodeForbidden, "拒绝访问非常规受管备份文件（禁止软链接或特殊文件）: "+bid, nil)
	}
	return target, nil
}

// DeleteManagedBackupFile 经白名单与 Lstat 常规文件校验后物理删除受管备份文件（不存在则视为幂等成功）
func (s *Service) DeleteManagedBackupFile(backupID string) error {
	bid := strings.TrimSpace(backupID)
	if !storage.IsValidManagedBackupID(bid) {
		return core.NewError(core.CodeBadRequest, "非法的受管备份 ID 格式: "+bid, nil)
	}
	if strings.TrimSpace(s.backupDir) == "" {
		return nil
	}
	p, err := s.ResolveManagedBackupPath(bid)
	if err != nil {
		var dbErr *core.DbError
		if errorsAsDbError(err, &dbErr) && dbErr.Code == core.CodeNotFound {
			return nil
		}
		return err
	}
	if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
		return core.NewError(core.CodeInternal, "删除受管备份文件失败", rmErr)
	}
	return nil
}

func errorsAsDbError(err error, target **core.DbError) bool {
	if err == nil {
		return false
	}
	if de, ok := err.(*core.DbError); ok {
		*target = de
		return true
	}
	return false
}

// RunManagedBackup 在指定任务上下文中执行一致性 .dbbak 备份，经 .tmp 原子落盘至 <dataDir>/backups/<backup_id>.dbbak 并持久化元数据
func (s *Service) RunManagedBackup(
	ctx context.Context,
	req BackupRequest,
	rep *job.Reporter,
	meta ManagedBackupMeta,
) (storage.ManagedBackupRecord, string, error) {
	if strings.TrimSpace(s.backupDir) == "" {
		return storage.ManagedBackupRecord{}, "", core.NewError(core.CodeInternal, "受管备份目录未初始化", nil)
	}
	if err := os.MkdirAll(s.backupDir, 0o700); err != nil {
		return storage.ManagedBackupRecord{}, "", core.NewError(core.CodeInternal, "创建受管备份目录失败", err)
	}
	if err := s.checkBackupDiskWaterline(s.backupDir); err != nil {
		return storage.ManagedBackupRecord{}, "", err
	}

	backupID := NewManagedBackupID()
	finalPath := filepath.Join(s.backupDir, backupID+".dbbak")
	tmpPath := finalPath + ".tmp"

	manifest, err := s.runBackupToFile(ctx, req, rep, tmpPath, s.backupDir)
	if err != nil {
		_ = os.Remove(tmpPath)
		return storage.ManagedBackupRecord{}, "", err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return storage.ManagedBackupRecord{}, "", core.NewError(core.CodeInternal, "原子提交受管备份文件失败", err)
	}

	var sizeBytes int64
	if st, sErr := os.Stat(finalPath); sErr == nil {
		sizeBytes = st.Size()
	}
	var totalRows int64
	for _, t := range manifest.Tables {
		totalRows += t.RowCount
	}

	label := strings.TrimSpace(req.Database)
	if label == "" {
		label = strings.TrimSpace(manifest.Database)
	}
	if label == "" {
		label = "backup"
	}
	if strings.TrimSpace(req.Schema) != "" {
		label += "_" + strings.TrimSpace(req.Schema)
	}
	downloadName := fmt.Sprintf("%s_%s_%s.dbbak", sanitizeArchiveFileName(label), time.Now().Format("20060102_150405"), backupID)
	trig := strings.TrimSpace(meta.TriggerKind)
	if trig == "" {
		trig = "manual"
	}

	rec := storage.ManagedBackupRecord{
		BackupID:       backupID,
		Filename:       downloadName,
		SourceConnID:   strings.TrimSpace(req.ConnID),
		SourceDatabase: firstNonEmpty(strings.TrimSpace(req.Database), manifest.Database),
		SourceSchema:   firstNonEmpty(strings.TrimSpace(req.Schema), manifest.Schema),
		SourceDialect:  string(manifest.SourceDialect),
		OwnerUserID:    strings.TrimSpace(meta.OwnerUserID),
		OwnerUsername:  strings.TrimSpace(meta.OwnerUsername),
		SizeBytes:      sizeBytes,
		TableCount:     len(manifest.Tables),
		TotalRows:      totalRows,
		Compression:    manifest.Compression,
		TriggerKind:    trig,
		JobID:          rep.JobID(),
		CreatedAtMs:    time.Now().UnixMilli(),
	}
	if s.store != nil {
		saved, sErr := s.store.SaveManagedBackup(ctx, rec)
		if sErr != nil {
			_ = os.Remove(finalPath)
			return storage.ManagedBackupRecord{}, "", sErr
		}
		rec = saved
	}
	rep.SetBackupID(rec.BackupID)
	rep.AddArtifact("backup", finalPath, rec.Filename)
	return rec, finalPath, nil
}

// StartManagedBackup 提交持久化受管备份后台任务（支持短等待与跨会话持久化恢复）
func (s *Service) StartManagedBackup(req BackupRequest, owner job.SubmitMeta, triggerKind string) (job.Record, error) {
	if strings.TrimSpace(req.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "备份必须指定连接 ID", nil)
	}
	if err := s.checkBackupDiskWaterline(s.backupDir); err != nil {
		return job.Record{}, err
	}
	label := req.Database
	if label == "" {
		label = "backup"
	}
	if req.Schema != "" {
		label += "_" + req.Schema
	}
	title := fmt.Sprintf("受管逻辑备份 %s (.dbbak)", label)
	owner.SourceConnID = strings.TrimSpace(req.ConnID)

	rec := s.jobs.SubmitWithMeta(job.KindBackup, title, owner, func(ctx context.Context, rep *job.Reporter) error {
		bak, _, err := s.RunManagedBackup(ctx, req, rep, ManagedBackupMeta{
			OwnerUserID:   owner.OwnerUserID,
			OwnerUsername: owner.OwnerUsername,
			TriggerKind:   triggerKind,
		})
		if err != nil {
			return err
		}
		rep.Log("受管备份已持久化：%s（%d 表 / %d 行 / %s）", bak.BackupID, bak.TableCount, bak.TotalRows, formatByteSize(bak.SizeBytes))
		return nil
	})
	return rec, nil
}

// InspectBackupFromPath 读取指定受控路径上的 .dbbak 归档清单与统计摘要
func (s *Service) InspectBackupFromPath(filePath string) (BackupInspectResult, error) {
	m, err := ReadDBBakManifest(filePath)
	if err != nil {
		return BackupInspectResult{}, err
	}
	comp := m.Compression
	if comp == "" {
		comp = "gzip"
	}
	var fileSize int64
	if st, statErr := os.Stat(filePath); statErr == nil {
		fileSize = st.Size()
	}
	out := BackupInspectResult{
		FormatVersion:   m.FormatVersion,
		CreatedAt:       m.CreatedAt,
		SourceDialect:   m.SourceDialect,
		SourceVersion:   m.SourceVersion,
		Database:        m.Database,
		Schema:          m.Schema,
		SnapshotMode:    m.SnapshotMode,
		Compression:     comp,
		RawBytes:        m.RawBytes,
		CompressedBytes: m.CompressedBytes,
		FileSizeBytes:   fileSize,
		Tables:          make([]BackupTableSummary, 0, len(m.Tables)),
		ObjectCount:     len(m.Objects),
	}
	for _, t := range m.Tables {
		out.TotalRows += t.RowCount
		out.Tables = append(out.Tables, BackupTableSummary{
			Schema:      t.Schema,
			Name:        t.Name,
			RowCount:    t.RowCount,
			ColumnCount: len(t.SchemaDef.Columns),
		})
	}
	return out, nil
}

// InspectManagedBackup 按受管 backup_id 执行备份预检
func (s *Service) InspectManagedBackup(backupID string) (BackupInspectResult, error) {
	filePath, err := s.ResolveManagedBackupPath(backupID)
	if err != nil {
		return BackupInspectResult{}, err
	}
	return s.InspectBackupFromPath(filePath)
}

// PreviewManagedRestore 按受管 backup_id 执行恢复前干跑预览（连接目标探测方言 + 拓扑排序 + 生成目标 DDL，零写入）
func (s *Service) PreviewManagedRestore(ctx context.Context, backupID string, req RestoreRequest) (RestoreDryRunResult, error) {
	if strings.TrimSpace(req.TargetConnID) == "" {
		return RestoreDryRunResult{}, core.NewError(core.CodeBadRequest, "恢复预检必须指定目标连接", nil)
	}
	filePath, err := s.ResolveManagedBackupPath(backupID)
	if err != nil {
		return RestoreDryRunResult{}, err
	}
	manifest, err := ReadDBBakManifest(filePath)
	if err != nil {
		return RestoreDryRunResult{}, err
	}

	dstSess, closeDst, err := s.openDedicatedSession(ctx, req.TargetConnID, req.TargetDatabase)
	if err != nil {
		return RestoreDryRunResult{}, err
	}
	defer closeDst()

	filterSet := make(map[string]bool)
	for _, n := range req.Tables {
		filterSet[strings.ToLower(strings.TrimSpace(n))] = true
	}
	var selected []BackupTableEntry
	var totalRows int64
	for _, t := range manifest.Tables {
		if len(filterSet) > 0 && !filterSet[strings.ToLower(t.Name)] {
			continue
		}
		selected = append(selected, t)
		totalRows += t.RowCount
	}

	schemaList := make([]catalog.TableSchema, len(selected))
	entryByName := make(map[string]BackupTableEntry, len(selected))
	for i, e := range selected {
		schemaList[i] = e.SchemaDef
		entryByName[strings.ToLower(e.Name)] = e
	}
	orderedSchemas, hasCycle := TopoSortTables(schemaList)
	emitOpts := schemaops.EmitOptions{Dialect: dstSess.Dialect, QuoteMode: core.QuoteAlways}

	res := RestoreDryRunResult{
		BackupID:      strings.TrimSpace(backupID),
		SourceDialect: manifest.SourceDialect,
		TargetDialect: dstSess.Dialect,
		TargetSchema:  req.TargetSchema,
		DropIfExists:  req.DropIfExists,
		TableCount:    len(orderedSchemas),
		TotalRows:     totalRows,
		HasCycleFK:    hasCycle,
		Tables:        make([]RestoreDryRunTable, 0, len(orderedSchemas)),
	}
	for i, srcTS := range orderedSchemas {
		entry := entryByName[strings.ToLower(srcTS.Name)]
		dstTS, warns := TranslateTableSchema(srcTS, manifest.SourceDialect, dstSess.Dialect, req.TargetSchema, srcTS.Name)
		item := RestoreDryRunTable{
			Schema:      dstTS.Schema,
			Name:        dstTS.Name,
			RowCount:    entry.RowCount,
			ColumnCount: len(dstTS.Columns),
			Warnings:    warns,
		}
		// 仅对前 20 张表附带 DDL 预览，防止超大库干跑撑爆响应体
		if i < 20 {
			plan := schemaops.EmitCreateTable(dstTS, emitOpts)
			item.DDLPreview = plan.Statements
		}
		res.Tables = append(res.Tables, item)
	}
	return res, nil
}

// StartManagedRestore 按受管 backup_id 提交同/异构恢复任务，并原子绑定源/目标连接与备份归属
func (s *Service) StartManagedRestore(backupID string, req RestoreRequest, meta job.SubmitMeta) (job.Record, error) {
	filePath, err := s.ResolveManagedBackupPath(backupID)
	if err != nil {
		return job.Record{}, err
	}
	meta.BackupID = strings.TrimSpace(backupID)
	meta.TargetConnID = strings.TrimSpace(req.TargetConnID)
	return s.startRestoreFromPath(filePath, req, meta)
}

// StartTransferWithMeta 提交跨库/同库在线迁移任务（当单表指定 targetTable 时自动走改名克隆），原子绑定源/目标连接归属
func (s *Service) StartTransferWithMeta(req TransferRequest, targetTable string, meta job.SubmitMeta) (job.Record, error) {
	meta.SourceConnID = strings.TrimSpace(req.SourceConnID)
	meta.TargetConnID = strings.TrimSpace(req.TargetConnID)
	tgtTbl := strings.TrimSpace(targetTable)
	if tgtTbl != "" {
		if len(req.Tables) != 1 {
			return job.Record{}, core.NewError(core.CodeBadRequest, "指定 target_table 改名克隆时，tables 必须且仅包含 1 张源表", nil)
		}
		return s.startTableCopyWithMeta(TableCopyRequest{
			SourceConnID:   req.SourceConnID,
			SourceDatabase: req.SourceDatabase,
			SourceSchema:   req.SourceSchema,
			SourceTable:    req.Tables[0],
			TargetConnID:   req.TargetConnID,
			TargetDatabase: req.TargetDatabase,
			TargetSchema:   req.TargetSchema,
			TargetTable:    tgtTbl,
			IncludeData:    req.IncludeData,
			DropIfExists:   req.DropIfExists,
		}, req.ConflictMode, req.ConflictKeys, req.SkipErrors, meta)
	}
	return s.startTransferWithMeta(req, meta)
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}
