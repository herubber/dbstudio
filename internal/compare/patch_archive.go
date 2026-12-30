package compare

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

const (
	dbpatchFormatVersion = 1
	patchChunkMaxRows    = 2000
)

// patchTypedValue 紧凑 9 态强语义值封装（与 .dbbak 同构，100% 保留 Decimal / Uint64 / Bytes / Temporal 哨兵语义）
type patchTypedValue struct {
	K   core.ValueKind `json:"k"`
	I   int64          `json:"i,omitempty"`
	U   uint64         `json:"u,omitempty"`
	F   float64        `json:"f,omitempty"`
	B   bool           `json:"b,omitempty"`
	S   string         `json:"s,omitempty"`
	Sub string         `json:"sub,omitempty"`
	Sen int8           `json:"sen,omitempty"`
}

func encodePatchValue(v core.Value) patchTypedValue {
	switch v.Kind {
	case core.KindNull:
		return patchTypedValue{K: core.KindNull}
	case core.KindBool:
		return patchTypedValue{K: core.KindBool, B: v.Bool}
	case core.KindInt64:
		return patchTypedValue{K: core.KindInt64, I: v.I64}
	case core.KindUint64:
		return patchTypedValue{K: core.KindUint64, U: v.U64}
	case core.KindFloat64:
		return patchTypedValue{K: core.KindFloat64, F: v.F64}
	case core.KindDecimal:
		return patchTypedValue{K: core.KindDecimal, S: v.Str}
	case core.KindText:
		return patchTypedValue{K: core.KindText, S: v.Str}
	case core.KindTemporal:
		return patchTypedValue{K: core.KindTemporal, S: v.Temporal.Raw, Sub: v.Temporal.SubKind, Sen: v.Temporal.Sentinel}
	case core.KindBytes:
		return patchTypedValue{K: core.KindBytes, S: base64.StdEncoding.EncodeToString(v.Bytes)}
	default:
		return patchTypedValue{K: core.KindText, S: v.Str}
	}
}

func decodePatchValue(tv patchTypedValue) core.Value {
	switch tv.K {
	case core.KindNull:
		return core.NullValue()
	case core.KindBool:
		return core.BoolValue(tv.B)
	case core.KindInt64:
		return core.Int64Value(tv.I)
	case core.KindUint64:
		return core.Uint64Value(tv.U)
	case core.KindFloat64:
		return core.Float64Value(tv.F)
	case core.KindDecimal:
		return core.DecimalValue(tv.S)
	case core.KindTemporal:
		return core.TemporalValueOf(tv.S, tv.Sub, tv.Sen)
	case core.KindBytes:
		raw, err := base64.StdEncoding.DecodeString(tv.S)
		if err != nil {
			return core.BytesValue([]byte(tv.S))
		}
		return core.BytesValue(raw)
	default:
		return core.TextValue(tv.S)
	}
}

func encodePatchSlice(vals []core.Value) []patchTypedValue {
	if len(vals) == 0 {
		return nil
	}
	out := make([]patchTypedValue, len(vals))
	for i, v := range vals {
		out[i] = encodePatchValue(v)
	}
	return out
}

func decodePatchSlice(vals []patchTypedValue) []core.Value {
	if len(vals) == 0 {
		return nil
	}
	out := make([]core.Value, len(vals))
	for i, v := range vals {
		out[i] = decodePatchValue(v)
	}
	return out
}

// PatchTableMeta .dbpatch 清单中记录的单表结构元数据与变更统计
type PatchTableMeta struct {
	TableIdx    int      `json:"table_idx"`
	Schema      string   `json:"schema,omitempty"`
	Table       string   `json:"table"`
	Columns     []string `json:"columns" nullable:"false"`
	PKCols      []string `json:"pk_cols" nullable:"false"`
	PKIdx       []int    `json:"pk_idx" nullable:"false"`
	HasSelfFK   bool     `json:"has_self_fk,omitempty"`
	FKParents   []string `json:"fk_parents,omitempty"`
	InsertCount int64    `json:"insert_count"`
	UpdateCount int64    `json:"update_count"`
	DeleteCount int64    `json:"delete_count"`
}

// PatchChunkMeta 单个 zstd 压缩分片的索引与完整性摘要（每片最多 2000 条，支持 O(1) 内存正序重放与严格 LIFO 倒序回滚）
type PatchChunkMeta struct {
	File   string `json:"file"`
	Count  int    `json:"count"`
	SHA256 string `json:"sha256"`
}

// PatchManifest .dbpatch 归档根目录 manifest.json
type PatchManifest struct {
	FormatVersion  int              `json:"format_version"`
	CreatedAt      string           `json:"created_at"`
	SyncMode       string           `json:"sync_mode"` // stream_sync | row_patch
	SourceLabel    string           `json:"source_label,omitempty"`
	SourceDialect  string           `json:"source_dialect,omitempty"`
	TargetDialect  core.DialectId   `json:"target_dialect"`
	TargetConnID   string           `json:"target_conn_id,omitempty"`
	TargetDatabase string           `json:"target_database,omitempty"`
	TargetSchema   string           `json:"target_schema,omitempty"`
	HasCycleFK     bool             `json:"has_cycle_fk,omitempty"`
	Partial        bool             `json:"partial,omitempty"`
	TotalInsert    int64            `json:"total_insert"`
	TotalUpdate    int64            `json:"total_update"`
	TotalDelete    int64            `json:"total_delete"`
	TotalRows      int64            `json:"total_rows"`
	Tables         []PatchTableMeta `json:"tables" nullable:"false"`
	Chunks         []PatchChunkMeta `json:"chunks" nullable:"false"`
}

// PatchRecord 单条已真实 COMMIT 的结构化增量变更记录（一份记录同时具备正向重放与精确逆向回滚所需全部数据）
type PatchRecord struct {
	T      int               `json:"t"`                // 对应 manifest.Tables[T]
	Op     string            `json:"op"`               // i=新增 | u=更新 | d=删除
	PK     []patchTypedValue `json:"pk,omitempty"`     // 主键值数组（u / d 必填；i 当主键不在列集合或用于快速索引时可填）
	After  []patchTypedValue `json:"after,omitempty"`  // i：新增后的完整行值
	Before []patchTypedValue `json:"before,omitempty"` // d：删除前的完整旧行值
	Cols   []int             `json:"cols,omitempty"`   // u：发生变更的列下标数组
	Old    []patchTypedValue `json:"old,omitempty"`    // u：变动列的原值（用于精确回滚）
	New    []patchTypedValue `json:"new,omitempty"`    // u：变动列的新值（用于正向重放）
}

// PatchArchiveWriter 流式分片 .dbpatch 写入器（并发安全、O(1) 内存、仅在 COMMIT 成功后记录）
type PatchArchiveWriter struct {
	mu       sync.Mutex
	filePath string
	file     *os.File
	zw       *zip.Writer
	manifest PatchManifest
	buf      []PatchRecord
	chunkSeq int
	closed   bool
}

func NewPatchArchiveWriter(
	filePath string,
	syncMode string,
	sourceLabel, sourceDialect string,
	targetDialect core.DialectId,
	target EndpointRef,
	hasCycleFK bool,
) (*PatchArchiveWriter, error) {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &PatchArchiveWriter{
		filePath: filePath,
		file:     f,
		zw:       zip.NewWriter(f),
		manifest: PatchManifest{
			FormatVersion:  dbpatchFormatVersion,
			CreatedAt:      time.Now().Format(time.RFC3339),
			SyncMode:       syncMode,
			SourceLabel:    sourceLabel,
			SourceDialect:  sourceDialect,
			TargetDialect:  targetDialect,
			TargetConnID:   target.ConnID,
			TargetDatabase: target.Database,
			TargetSchema:   target.Schema,
			HasCycleFK:     hasCycleFK,
			Tables:         []PatchTableMeta{},
			Chunks:         []PatchChunkMeta{},
		},
		buf: make([]PatchRecord, 0, patchChunkMaxRows),
	}, nil
}

// RegisterTable 向变更包注册一张目标表的结构元数据并返回紧凑表索引
func (w *PatchArchiveWriter) RegisterTable(schema, table string, cols, pkCols []string, pkIdx []int, hasSelfFK bool, fkParents []string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	idx := len(w.manifest.Tables)
	w.manifest.Tables = append(w.manifest.Tables, PatchTableMeta{
		TableIdx:  idx,
		Schema:    schema,
		Table:     table,
		Columns:   append([]string{}, cols...),
		PKCols:    append([]string{}, pkCols...),
		PKIdx:     append([]int{}, pkIdx...),
		HasSelfFK: hasSelfFK,
		FKParents: append([]string{}, fkParents...),
	})
	return idx
}

// RecordBatch 追加一批已真实 COMMIT 的变更记录；满 2000 条自动落盘为一个独立 zstd 压缩分片
func (w *PatchArchiveWriter) RecordBatch(recs []PatchRecord) error {
	if len(recs) == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	for _, r := range recs {
		if r.T >= 0 && r.T < len(w.manifest.Tables) {
			switch r.Op {
			case "i":
				w.manifest.Tables[r.T].InsertCount++
				w.manifest.TotalInsert++
			case "u":
				w.manifest.Tables[r.T].UpdateCount++
				w.manifest.TotalUpdate++
			case "d":
				w.manifest.Tables[r.T].DeleteCount++
				w.manifest.TotalDelete++
			}
			w.manifest.TotalRows++
		}
		w.buf = append(w.buf, r)
		if len(w.buf) >= patchChunkMaxRows {
			if err := w.flushChunkLocked(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *PatchArchiveWriter) flushChunkLocked() error {
	if len(w.buf) == 0 {
		return nil
	}
	w.chunkSeq++
	entryName := fmt.Sprintf("chunks/%06d.jsonl.zst", w.chunkSeq)
	hdr := &zip.FileHeader{
		Name:     entryName,
		Method:   zip.Store, // 外层 ZIP Store，内部直接使用高速 zstd 压缩避免二次压缩浪费 CPU
		Modified: time.Now(),
	}
	entryWriter, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	enc, err := zstd.NewWriter(io.MultiWriter(entryWriter, hasher), zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(enc, 64*1024)
	for _, rec := range w.buf {
		raw, mErr := json.Marshal(rec)
		if mErr != nil {
			_ = enc.Close()
			return mErr
		}
		if _, wErr := bw.Write(raw); wErr != nil {
			_ = enc.Close()
			return wErr
		}
		if wErr := bw.WriteByte('\n'); wErr != nil {
			_ = enc.Close()
			return wErr
		}
	}
	if err := bw.Flush(); err != nil {
		_ = enc.Close()
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	w.manifest.Chunks = append(w.manifest.Chunks, PatchChunkMeta{
		File:   entryName,
		Count:  len(w.buf),
		SHA256: hex.EncodeToString(hasher.Sum(nil)),
	})
	w.buf = w.buf[:0]
	return nil
}

// Close 刷新尾部分片并写入 manifest.json；若总提交行数为 0 则自动清理空文件并返回 (0, nil)
func (w *PatchArchiveWriter) Close(partial bool) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return w.manifest.TotalRows, nil
	}
	w.closed = true

	if w.manifest.TotalRows == 0 {
		_ = w.zw.Close()
		_ = w.file.Close()
		_ = os.Remove(w.filePath)
		return 0, nil
	}

	if err := w.flushChunkLocked(); err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return w.manifest.TotalRows, err
	}
	w.manifest.Partial = partial

	mHdr := &zip.FileHeader{
		Name:     "manifest.json",
		Method:   zip.Deflate,
		Modified: time.Now(),
	}
	mw, err := w.zw.CreateHeader(mHdr)
	if err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return w.manifest.TotalRows, err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(w.manifest); err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return w.manifest.TotalRows, err
	}
	if err := w.zw.Close(); err != nil {
		_ = w.file.Close()
		return w.manifest.TotalRows, err
	}
	if err := w.file.Close(); err != nil {
		return w.manifest.TotalRows, err
	}
	return w.manifest.TotalRows, nil
}

// BuildInsertPatchRecord 构造新增行对应的紧凑变更包记录
func BuildInsertPatchRecord(tableIdx int, row []core.Value, pkIdx []int) PatchRecord {
	var pkVals []core.Value
	hasAllPKInRow := len(pkIdx) > 0
	for _, pos := range pkIdx {
		if pos < 0 || pos >= len(row) {
			hasAllPKInRow = false
			break
		}
	}
	if !hasAllPKInRow {
		pkVals = nil
	}
	return PatchRecord{
		T:     tableIdx,
		Op:    "i",
		PK:    encodePatchSlice(pkVals),
		After: encodePatchSlice(row),
	}
}

// BuildInsertPatchRecordWithPK 构造新增行变更记录（显式保存主键，适用于自定义匹配键不在列集合中的边界场景）
func BuildInsertPatchRecordWithPK(tableIdx int, row, pkVals []core.Value) PatchRecord {
	return PatchRecord{
		T:     tableIdx,
		Op:    "i",
		PK:    encodePatchSlice(pkVals),
		After: encodePatchSlice(row),
	}
}

// BuildUpdatePatchRecord 构造变更行对应的紧凑变更包记录（只存变动列的新旧值，极大压缩体积）
func BuildUpdatePatchRecord(tableIdx int, pkVals []core.Value, changedIdx []int, oldRow, newRow []core.Value) PatchRecord {
	oldDiff := make([]patchTypedValue, len(changedIdx))
	newDiff := make([]patchTypedValue, len(changedIdx))
	for i, ci := range changedIdx {
		if ci >= 0 && ci < len(oldRow) {
			oldDiff[i] = encodePatchValue(oldRow[ci])
		} else {
			oldDiff[i] = patchTypedValue{K: core.KindNull}
		}
		if ci >= 0 && ci < len(newRow) {
			newDiff[i] = encodePatchValue(newRow[ci])
		} else {
			newDiff[i] = patchTypedValue{K: core.KindNull}
		}
	}
	return PatchRecord{
		T:    tableIdx,
		Op:   "u",
		PK:   encodePatchSlice(pkVals),
		Cols: append([]int{}, changedIdx...),
		Old:  oldDiff,
		New:  newDiff,
	}
}

// BuildDeletePatchRecord 构造删除行对应的紧凑变更包记录（保存删除前完整旧行供精确恢复）
func BuildDeletePatchRecord(tableIdx int, pkVals, oldRow []core.Value) PatchRecord {
	return PatchRecord{
		T:      tableIdx,
		Op:     "d",
		PK:     encodePatchSlice(pkVals),
		Before: encodePatchSlice(oldRow),
	}
}

// ---- .dbpatch 预检 / 导出 SQL / 流式正向重放与精确回滚 ----

// PatchInspectRequest 预检 .dbpatch 变更包请求（支持历史任务产物或外部上传文件二选一）
type PatchInspectRequest struct {
	JobID        string `json:"job_id,omitempty"`
	ArtifactName string `json:"artifact_name,omitempty"`
	UploadID     string `json:"upload_id,omitempty"`
}

// PatchInspectResult 预检 .dbpatch 变更包摘要
type PatchInspectResult struct {
	Filename       string           `json:"filename"`
	FileSizeBytes  int64            `json:"file_size_bytes"`
	FormatVersion  int              `json:"format_version"`
	CreatedAt      string           `json:"created_at"`
	SyncMode       string           `json:"sync_mode"`
	SourceLabel    string           `json:"source_label,omitempty"`
	SourceDialect  string           `json:"source_dialect,omitempty"`
	TargetDialect  core.DialectId   `json:"target_dialect"`
	TargetConnID   string           `json:"target_conn_id,omitempty"`
	TargetDatabase string           `json:"target_database,omitempty"`
	TargetSchema   string           `json:"target_schema,omitempty"`
	HasCycleFK     bool             `json:"has_cycle_fk,omitempty"`
	Partial        bool             `json:"partial,omitempty"`
	ChunkCount     int              `json:"chunk_count"`
	TotalInsert    int64            `json:"total_insert"`
	TotalUpdate    int64            `json:"total_update"`
	TotalDelete    int64            `json:"total_delete"`
	TotalRows      int64            `json:"total_rows"`
	Tables         []PatchTableMeta `json:"tables" nullable:"false"`
}

// PatchApplyRequest 从 .dbpatch 变更包提交后台流式正向重放或精确回滚任务
type PatchApplyRequest struct {
	JobID            string      `json:"job_id,omitempty"`
	ArtifactName     string      `json:"artifact_name,omitempty"`
	UploadID         string      `json:"upload_id,omitempty"`
	Target           EndpointRef `json:"target"`
	Direction        string      `json:"direction" enum:"forward,rollback"` // forward=正向重放 | rollback=严格 LIFO 精确回滚
	Tables           []string    `json:"tables,omitempty"`                  // 可选：仅重放或回滚勾选的表（留空=全部表）
	SkipErrors       bool        `json:"skip_errors,omitempty"`
	DisableFKChecks  bool        `json:"disable_fk_checks,omitempty"`
	BackupBeforeSync bool        `json:"backup_before_sync,omitempty"` // 执行重放/回滚前先对目标涉及表自动 .dbbak 备份
}

func (s *Service) resolvePatchArchivePath(jobID, artifactName, uploadID string) (filePath, displayName string, err error) {
	if strings.TrimSpace(jobID) != "" {
		if s.jobs == nil {
			return "", "", core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
		}
		if strings.TrimSpace(artifactName) != "" {
			p, name, ok := s.jobs.ArtifactInfoByName(jobID, artifactName)
			if !ok {
				return "", "", core.NewError(core.CodeNotFound, fmt.Sprintf("未在任务 %s 中找到变更包 %q", jobID, artifactName), nil)
			}
			return p, name, nil
		}
		rec, ok := s.jobs.Get(jobID)
		if !ok {
			return "", "", core.NewError(core.CodeNotFound, fmt.Sprintf("未找到任务 %s", jobID), nil)
		}
		for _, art := range rec.Artifacts {
			if art.Kind == "patch" || strings.HasSuffix(strings.ToLower(art.Name), ".dbpatch") {
				if p, name, found := s.jobs.ArtifactInfoByName(jobID, art.Name); found {
					return p, name, nil
				}
			}
		}
		p, name, found := s.jobs.ArtifactInfo(jobID)
		if !found || !strings.HasSuffix(strings.ToLower(name), ".dbpatch") {
			return "", "", core.NewError(core.CodeNotFound, fmt.Sprintf("任务 %s 未生成 .dbpatch 增量变更包", jobID), nil)
		}
		return p, name, nil
	}
	if strings.TrimSpace(uploadID) != "" {
		if s.pipeline == nil {
			return "", "", core.NewError(core.CodeInternal, "文件暂存服务未初始化", nil)
		}
		p, rErr := s.pipeline.ResolveUploadPath(uploadID)
		if rErr != nil {
			return "", "", rErr
		}
		return p, filepath.Base(p), nil
	}
	return "", "", core.NewError(core.CodeBadRequest, "请提供 job_id 或 upload_id 定位 .dbpatch 变更包", nil)
}

func readPatchManifest(zr *zip.ReadCloser) (*PatchManifest, error) {
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				return nil, core.NewError(core.CodeBadRequest, "读取 .dbpatch manifest.json 失败", err)
			}
			defer func() { _ = rc.Close() }()
			var m PatchManifest
			if err := json.NewDecoder(rc).Decode(&m); err != nil {
				return nil, core.NewError(core.CodeBadRequest, "解析 .dbpatch manifest.json 失败（文件可能已损坏或非有效变更包）", err)
			}
			if m.Tables == nil {
				m.Tables = []PatchTableMeta{}
			}
			if m.Chunks == nil {
				m.Chunks = []PatchChunkMeta{}
			}
			return &m, nil
		}
	}
	return nil, core.NewError(core.CodeBadRequest, "无效的 .dbpatch 文件：缺少 manifest.json", nil)
}

func readPatchChunkRecords(fileMap map[string]*zip.File, cm PatchChunkMeta) ([]PatchRecord, error) {
	zf, ok := fileMap[cm.File]
	if !ok {
		return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf(".dbpatch 缺少数据分片 %s", cm.File), nil)
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	hasher := sha256.New()
	tee := io.TeeReader(rc, hasher)
	dec, err := zstd.NewReader(tee)
	if err != nil {
		return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("解压分片 %s 失败", cm.File), err)
	}
	defer dec.Close()

	recs := make([]PatchRecord, 0, cm.Count)
	br := bufio.NewReaderSize(dec, 64*1024)
	for {
		line, rErr := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var r PatchRecord
				if err := json.Unmarshal([]byte(trimmed), &r); err != nil {
					return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("解析分片 %s 变更记录失败", cm.File), err)
				}
				recs = append(recs, r)
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return nil, rErr
		}
	}
	_, _ = io.Copy(io.Discard, tee)
	if cm.SHA256 != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(actual, cm.SHA256) {
			return nil, core.NewError(core.CodeInternal, fmt.Sprintf("分片 %s SHA-256 校验失败（变更包可能已损坏）", cm.File), nil)
		}
	}
	return recs, nil
}

// InspectPatchArchive 毫秒级预检 .dbpatch 变更包清单（只读 manifest.json，不解压分片）
func (s *Service) InspectPatchArchive(req PatchInspectRequest) (*PatchInspectResult, error) {
	filePath, displayName, err := s.resolvePatchArchivePath(req.JobID, req.ArtifactName, req.UploadID)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(filePath)
	if err != nil {
		return nil, core.NewError(core.CodeNotFound, "变更包文件不存在或已被清理", err)
	}
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, core.NewError(core.CodeBadRequest, "打开 .dbpatch 归档失败（非有效 ZIP 格式）", err)
	}
	defer func() { _ = zr.Close() }()

	m, err := readPatchManifest(zr)
	if err != nil {
		return nil, err
	}
	// 过滤掉无实际变更的空表，前端展示更聚焦
	nonEmptyTables := make([]PatchTableMeta, 0, len(m.Tables))
	for _, t := range m.Tables {
		if t.InsertCount > 0 || t.UpdateCount > 0 || t.DeleteCount > 0 {
			nonEmptyTables = append(nonEmptyTables, t)
		}
	}
	return &PatchInspectResult{
		Filename:       displayName,
		FileSizeBytes:  st.Size(),
		FormatVersion:  m.FormatVersion,
		CreatedAt:      m.CreatedAt,
		SyncMode:       m.SyncMode,
		SourceLabel:    m.SourceLabel,
		SourceDialect:  m.SourceDialect,
		TargetDialect:  m.TargetDialect,
		TargetConnID:   m.TargetConnID,
		TargetDatabase: m.TargetDatabase,
		TargetSchema:   m.TargetSchema,
		HasCycleFK:     m.HasCycleFK,
		Partial:        m.Partial,
		ChunkCount:     len(m.Chunks),
		TotalInsert:    m.TotalInsert,
		TotalUpdate:    m.TotalUpdate,
		TotalDelete:    m.TotalDelete,
		TotalRows:      m.TotalRows,
		Tables:         nonEmptyTables,
	}, nil
}

// buildExecItemFromPatchRecord 将单条结构化 PatchRecord 实时翻译为指定方向（正向重放 / 逆向回滚）的 dmlExecItem
func buildExecItemFromPatchRecord(
	tm PatchTableMeta,
	rec PatchRecord,
	dial core.DialectId,
	schemaOverride string,
	rollback bool,
) (dmlExecItem, bool) {
	schema := tm.Schema
	if strings.TrimSpace(schemaOverride) != "" {
		schema = strings.TrimSpace(schemaOverride)
	}

	resolvePKFromAfter := func(after []core.Value) []core.Value {
		if len(rec.PK) == len(tm.PKCols) && len(rec.PK) > 0 {
			return decodePatchSlice(rec.PK)
		}
		out := make([]core.Value, len(tm.PKIdx))
		for i, pos := range tm.PKIdx {
			if pos >= 0 && pos < len(after) {
				out[i] = after[pos]
			} else {
				out[i] = core.NullValue()
			}
		}
		return out
	}

	if !rollback {
		// 正向重放（Forward Replay）
		switch rec.Op {
		case "i":
			row := decodePatchSlice(rec.After)
			if len(row) != len(tm.Columns) {
				return dmlExecItem{}, false
			}
			return dmlExecItem{
				tableIdx:  tm.TableIdx,
				schema:    schema,
				table:     tm.Table,
				kind:      "insert",
				columns:   tm.Columns,
				pkCols:    tm.PKCols,
				singleSQL: buildInsertDML(dial, schema, tm.Table, tm.Columns, row),
				insertRow: row,
			}, true

		case "u":
			pkVals := decodePatchSlice(rec.PK)
			newVals := decodePatchSlice(rec.New)
			if len(pkVals) != len(tm.PKCols) || len(rec.Cols) == 0 || len(newVals) != len(rec.Cols) {
				return dmlExecItem{}, false
			}
			fullVals := make([]core.Value, len(tm.Columns))
			for i, ci := range rec.Cols {
				if ci >= 0 && ci < len(fullVals) {
					fullVals[ci] = newVals[i]
				}
			}
			return dmlExecItem{
				tableIdx:  tm.TableIdx,
				schema:    schema,
				table:     tm.Table,
				kind:      "update",
				columns:   tm.Columns,
				pkCols:    tm.PKCols,
				singleSQL: buildUpdateDMLWithPKVals(dial, schema, tm.Table, tm.Columns, tm.PKCols, pkVals, rec.Cols, fullVals),
			}, true

		case "d":
			pkVals := decodePatchSlice(rec.PK)
			if len(pkVals) != len(tm.PKCols) {
				return dmlExecItem{}, false
			}
			var spk *core.Value
			if len(pkVals) == 1 && pkVals[0].Kind != core.KindNull {
				v := pkVals[0]
				spk = &v
			}
			return dmlExecItem{
				tableIdx:    tm.TableIdx,
				schema:      schema,
				table:       tm.Table,
				kind:        "delete",
				columns:     tm.Columns,
				pkCols:      tm.PKCols,
				singleSQL:   buildDeleteDML(dial, schema, tm.Table, tm.PKCols, pkVals),
				singlePKVal: spk,
			}, true
		}
		return dmlExecItem{}, false
	}

	// 逆向回滚（Exact LIFO Rollback）
	switch rec.Op {
	case "i":
		// 撤销 INSERT → DELETE by PK
		after := decodePatchSlice(rec.After)
		pkVals := resolvePKFromAfter(after)
		if len(pkVals) != len(tm.PKCols) {
			return dmlExecItem{}, false
		}
		var spk *core.Value
		if len(pkVals) == 1 && pkVals[0].Kind != core.KindNull {
			v := pkVals[0]
			spk = &v
		}
		return dmlExecItem{
			tableIdx:    tm.TableIdx,
			schema:      schema,
			table:       tm.Table,
			kind:        "delete",
			columns:     tm.Columns,
			pkCols:      tm.PKCols,
			singleSQL:   buildDeleteDML(dial, schema, tm.Table, tm.PKCols, pkVals),
			singlePKVal: spk,
		}, true

	case "u":
		// 撤销 UPDATE → 恢复 Old 值
		pkVals := decodePatchSlice(rec.PK)
		oldVals := decodePatchSlice(rec.Old)
		if len(pkVals) != len(tm.PKCols) || len(rec.Cols) == 0 || len(oldVals) != len(rec.Cols) {
			return dmlExecItem{}, false
		}
		fullVals := make([]core.Value, len(tm.Columns))
		for i, ci := range rec.Cols {
			if ci >= 0 && ci < len(fullVals) {
				fullVals[ci] = oldVals[i]
			}
		}
		return dmlExecItem{
			tableIdx:  tm.TableIdx,
			schema:    schema,
			table:     tm.Table,
			kind:      "update",
			columns:   tm.Columns,
			pkCols:    tm.PKCols,
			singleSQL: buildUpdateDMLWithPKVals(dial, schema, tm.Table, tm.Columns, tm.PKCols, pkVals, rec.Cols, fullVals),
		}, true

	case "d":
		// 撤销 DELETE → 重新 INSERT Before 旧行
		before := decodePatchSlice(rec.Before)
		if len(before) != len(tm.Columns) {
			return dmlExecItem{}, false
		}
		return dmlExecItem{
			tableIdx:  tm.TableIdx,
			schema:    schema,
			table:     tm.Table,
			kind:      "insert",
			columns:   tm.Columns,
			pkCols:    tm.PKCols,
			singleSQL: buildInsertDML(dial, schema, tm.Table, tm.Columns, before),
			insertRow: before,
		}, true
	}
	return dmlExecItem{}, false
}

// ExportPatchSQL 按需将 .dbpatch 流式渲染为原生可执行 SQL（支持正向或严格 LIFO 回滚、按表过滤、可选行数预览上限）
func (s *Service) ExportPatchSQL(
	req PatchInspectRequest,
	direction string,
	tables []string,
	targetDialect core.DialectId,
	schemaOverride string,
	limit int,
	w io.Writer,
) (exported int64, totalMatched int64, truncated bool, downloadName string, err error) {
	filePath, displayName, err := s.resolvePatchArchivePath(req.JobID, req.ArtifactName, req.UploadID)
	if err != nil {
		return 0, 0, false, "", err
	}
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return 0, 0, false, "", core.NewError(core.CodeBadRequest, "打开 .dbpatch 失败", err)
	}
	defer func() { _ = zr.Close() }()

	m, err := readPatchManifest(zr)
	if err != nil {
		return 0, 0, false, "", err
	}
	if targetDialect == "" {
		targetDialect = m.TargetDialect
	}
	if targetDialect == "" {
		targetDialect = core.DialectPostgres
	}
	rollback := strings.EqualFold(strings.TrimSpace(direction), "rollback")
	allowTables := make(map[string]bool, len(tables))
	for _, t := range tables {
		if low := strings.ToLower(strings.TrimSpace(t)); low != "" {
			allowTables[low] = true
		}
	}

	fileMap := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		fileMap[f.Name] = f
	}

	base := strings.TrimSuffix(displayName, ".dbpatch")
	if rollback {
		downloadName = base + "_rollback.sql"
	} else {
		downloadName = base + "_forward.sql"
	}

	bw := bufio.NewWriterSize(w, 64*1024)
	dirLabel := "正向重放脚本 (Forward SQL)"
	if rollback {
		dirLabel = "精确逆向回滚脚本 (LIFO Rollback SQL)"
	}
	_, _ = fmt.Fprintf(bw, "-- ============================================================\n")
	_, _ = fmt.Fprintf(bw, "-- DBStudio %s\n", dirLabel)
	_, _ = fmt.Fprintf(bw, "-- 来源变更包: %s (采集时间: %s)\n", displayName, m.CreatedAt)
	_, _ = fmt.Fprintf(bw, "-- 目标方言: %s · 覆盖原提交: +%d 新增 / ~%d 变更 / -%d 删除\n", targetDialect, m.TotalInsert, m.TotalUpdate, m.TotalDelete)
	if m.Partial {
		_, _ = fmt.Fprintf(bw, "-- 注意: 原同步任务中途停止，本包仅涵盖停止前已真实 COMMIT 的记录\n")
	}
	if rollback {
		_, _ = fmt.Fprintf(bw, "-- 说明: 已按提交分片严格 LIFO 逆序输出（先恢复旧删与修改，再子表→父表逆序删新插）\n")
	}
	_, _ = fmt.Fprintf(bw, "-- ============================================================\n\n")

	emitRecord := func(rec PatchRecord) error {
		if rec.T < 0 || rec.T >= len(m.Tables) {
			return nil
		}
		tm := m.Tables[rec.T]
		if len(allowTables) > 0 && !allowTables[strings.ToLower(tm.Table)] {
			return nil
		}
		totalMatched++
		if limit > 0 && exported >= int64(limit) {
			truncated = true
			return nil
		}
		it, ok := buildExecItemFromPatchRecord(tm, rec, targetDialect, schemaOverride, rollback)
		if !ok || it.singleSQL == "" {
			return nil
		}
		if _, wErr := bw.WriteString(it.singleSQL); wErr != nil {
			return wErr
		}
		if _, wErr := bw.WriteString(";\n"); wErr != nil {
			return wErr
		}
		exported++
		return nil
	}

	if !rollback {
		for _, cm := range m.Chunks {
			recs, cErr := readPatchChunkRecords(fileMap, cm)
			if cErr != nil {
				return exported, totalMatched, truncated, downloadName, cErr
			}
			for _, rec := range recs {
				if err := emitRecord(rec); err != nil {
					return exported, totalMatched, truncated, downloadName, err
				}
			}
		}
	} else {
		for ci := len(m.Chunks) - 1; ci >= 0; ci-- {
			recs, cErr := readPatchChunkRecords(fileMap, m.Chunks[ci])
			if cErr != nil {
				return exported, totalMatched, truncated, downloadName, cErr
			}
			for ri := len(recs) - 1; ri >= 0; ri-- {
				if err := emitRecord(recs[ri]); err != nil {
					return exported, totalMatched, truncated, downloadName, err
				}
			}
		}
	}

	if truncated {
		_, _ = fmt.Fprintf(bw, "\n-- [预览已截断：共 %d 条，仅展示前 %d 条；完整执行请直接使用后台「一键重放/回滚」或流式下载完整 SQL]\n", totalMatched, exported)
	}
	if err := bw.Flush(); err != nil {
		return exported, totalMatched, truncated, downloadName, err
	}
	return exported, totalMatched, truncated, downloadName, nil
}

// StartPatchApplyJob 提交后台高性能流式变更包执行任务（支持正向重放或严格 LIFO 精确回滚、按表过滤、Multi-Row 批插、批量 DELETE IN、外键多轮收敛与实时进度）
func (s *Service) StartPatchApplyJob(req PatchApplyRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	filePath, displayName, err := s.resolvePatchArchivePath(req.JobID, req.ArtifactName, req.UploadID)
	if err != nil {
		return job.Record{}, err
	}
	// 提交前先快速校验一次清单，避免无效包异步才报错
	zrPre, err := zip.OpenReader(filePath)
	if err != nil {
		return job.Record{}, core.NewError(core.CodeBadRequest, "打开 .dbpatch 变更包失败", err)
	}
	manifestPre, err := readPatchManifest(zrPre)
	_ = zrPre.Close()
	if err != nil {
		return job.Record{}, err
	}

	rollback := strings.EqualFold(strings.TrimSpace(req.Direction), "rollback")
	allowTables := make(map[string]bool, len(req.Tables))
	for _, t := range req.Tables {
		if low := strings.ToLower(strings.TrimSpace(t)); low != "" {
			allowTables[low] = true
		}
	}

	var expectedRows int64
	activeTableNames := make([]string, 0, len(manifestPre.Tables))
	for _, tm := range manifestPre.Tables {
		cnt := tm.InsertCount + tm.UpdateCount + tm.DeleteCount
		if cnt == 0 {
			continue
		}
		if len(allowTables) > 0 && !allowTables[strings.ToLower(tm.Table)] {
			continue
		}
		expectedRows += cnt
		activeTableNames = append(activeTableNames, tm.Table)
	}
	if expectedRows == 0 {
		return job.Record{}, core.NewError(core.CodeBadRequest, "选定范围内没有可执行的变更记录", nil)
	}

	kind := job.KindPatchReplay
	title := fmt.Sprintf("变更包正向重放 · %d 表 (%d 行)", len(activeTableNames), expectedRows)
	if rollback {
		kind = job.KindPatchRollback
		title = fmt.Sprintf("变更包精确回滚 · %d 表 (%d 行)", len(activeTableNames), expectedRows)
	}

	rec := s.jobs.SubmitWithMeta(kind, title, job.SubmitMeta{
		TargetConnID: req.Target.ConnID,
	}, func(ctx context.Context, rep *job.Reporter) error {
		jobStart := time.Now()
		rep.SetRows(0, expectedRows)
		rep.SetTables(0, len(activeTableNames))
		rep.Log("打开增量变更包：%s（共 %d 个压缩分片，预计处理 %d 行）", displayName, len(manifestPre.Chunks), expectedRows)

		zr, oErr := zip.OpenReader(filePath)
		if oErr != nil {
			return core.NewError(core.CodeBadRequest, "打开 .dbpatch 失败", oErr)
		}
		defer func() { _ = zr.Close() }()

		m, mErr := readPatchManifest(zr)
		if mErr != nil {
			return mErr
		}
		fileMap := make(map[string]*zip.File, len(zr.File))
		for _, f := range zr.File {
			fileMap[f.Name] = f
		}

		dstSess, closeDst, oErr := s.openEphemeral(ctx, req.Target)
		if oErr != nil {
			return oErr
		}
		defer closeDst()

		audit := job.AuditSummary{
			SourceDialect: string(m.TargetDialect),
			TargetDialect: string(dstSess.Dialect),
			Tables:        make([]job.TableSyncAudit, 0, len(activeTableNames)),
			PostSQL:       []job.PostSQLAudit{},
		}
		auditByTable := make(map[string]*job.TableSyncAudit, len(activeTableNames))
		modeLabel := "patch_replay"
		if rollback {
			modeLabel = "patch_rollback"
		}
		for _, tn := range activeTableNames {
			audit.Tables = append(audit.Tables, job.TableSyncAudit{
				Table:    tn,
				SyncMode: modeLabel,
				Status:   "ok",
			})
			auditByTable[strings.ToLower(tn)] = &audit.Tables[len(audit.Tables)-1]
		}

		// 可选：执行前先对涉及目标表做一致性 .dbbak 备份
		if req.BackupBeforeSync {
			if s.pipeline == nil {
				rep.Warn("未注入搬运引擎，跳过执行前自动备份")
			} else if len(activeTableNames) > 0 {
				rep.SetStage(fmt.Sprintf("执行前自动备份目标库 %d 张表 (.dbbak)", len(activeTableNames)))
				bakPath, bakName, bErr := s.pipeline.RunBackupToArtifact(ctx, pipeline.BackupRequest{
					ConnID:             req.Target.ConnID,
					Database:           req.Target.Database,
					Schema:             req.Target.Schema,
					Tables:             activeTableNames,
					ConsistentSnapshot: true,
				}, rep, "pre_patch_backup")
				if bErr != nil {
					return core.NewError(core.CodeInternal, "执行前自动备份目标表失败，已中止以保护目标库", bErr)
				}
				audit.BackupArtifact = bakName
				rep.AddArtifact("backup", bakPath, bakName)
				rep.Log("已完成执行前目标库备份：%s", bakName)
			}
		}

		// 可选：临时关闭目标会话外键检查
		restoreFK := func() {}
		if req.DisableFKChecks {
			_ = s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
				restoreFK = pipeline.ToggleSessionFKChecks(ctx, conn, dstSess.Dialect, true, rep)
				return nil
			})
			defer func() {
				_ = s.sessions.WithConn(context.Background(), dstSess.SessionID, func(_ driver.Conn, _ session.SessionSummary) error {
					restoreFK()
					return nil
				})
			}()
		}

		// 当表存在自引用、跨表循环外键、或局部选表且未关闭外键检查时，自动开启外键延迟多轮收敛保护
		needPartialFKDefer := len(allowTables) > 0
		var doneRows int64
		touchedTables := make(map[string]bool)
		var deferredFK []dmlExecItem

		onCommitted := func(committed []dmlExecItem) error {
			for _, it := range committed {
				low := strings.ToLower(it.table)
				if ta := auditByTable[low]; ta != nil {
					switch it.kind {
					case "insert":
						ta.InsertCount++
						audit.TotalInserted++
					case "update":
						ta.UpdateCount++
						audit.TotalUpdated++
					case "delete":
						ta.DeleteCount++
						audit.TotalDeleted++
					}
				}
				if !touchedTables[low] {
					touchedTables[low] = true
					rep.SetTables(len(touchedTables), len(activeTableNames))
				}
				doneRows++
			}
			rep.SetRows(doneRows, expectedRows)
			return nil
		}
		onFailed := func(it dmlExecItem, cause error) {
			low := strings.ToLower(it.table)
			if ta := auditByTable[low]; ta != nil {
				ta.FailedCount++
				ta.Status = "failed"
				if ta.Message == "" && cause != nil {
					ta.Message = cause.Error()
				}
			}
			audit.TotalFailed++
			doneRows++
			rep.SetRows(doneRows, expectedRows)
		}

		chunkCount := len(m.Chunks)
		runChunk := func(chunkIdx, seqNum int) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			cm := m.Chunks[chunkIdx]
			actionWord := "正向重放"
			if rollback {
				actionWord = "精确回滚"
			}
			rep.SetStage(fmt.Sprintf("%s分片 (%d/%d)...", actionWord, seqNum, chunkCount))

			recs, cErr := readPatchChunkRecords(fileMap, cm)
			if cErr != nil {
				return cErr
			}

			items := make([]dmlExecItem, 0, len(recs))
			chunkHasDeferFK := !req.DisableFKChecks && (m.HasCycleFK || needPartialFKDefer)

			if !rollback {
				for _, r := range recs {
					if r.T < 0 || r.T >= len(m.Tables) {
						continue
					}
					tm := m.Tables[r.T]
					if len(allowTables) > 0 && !allowTables[strings.ToLower(tm.Table)] {
						continue
					}
					if !req.DisableFKChecks && tm.HasSelfFK {
						chunkHasDeferFK = true
					}
					if it, ok := buildExecItemFromPatchRecord(tm, r, dstSess.Dialect, req.Target.Schema, false); ok {
						items = append(items, it)
					}
				}
			} else {
				for ri := len(recs) - 1; ri >= 0; ri-- {
					r := recs[ri]
					if r.T < 0 || r.T >= len(m.Tables) {
						continue
					}
					tm := m.Tables[r.T]
					if len(allowTables) > 0 && !allowTables[strings.ToLower(tm.Table)] {
						continue
					}
					if !req.DisableFKChecks && tm.HasSelfFK {
						chunkHasDeferFK = true
					}
					if it, ok := buildExecItemFromPatchRecord(tm, r, dstSess.Dialect, req.Target.Schema, true); ok {
						items = append(items, it)
					}
				}
			}

			if len(items) == 0 {
				return nil
			}
			retryable, eErr := s.execWriteItemsChunked(
				ctx, dstSess.SessionID, dstSess.Dialect, items, req.SkipErrors, chunkHasDeferFK, rep, onCommitted, onFailed,
			)
			if len(retryable) > 0 {
				deferredFK = append(deferredFK, retryable...)
			}
			return eErr
		}

		var execErr error
		if !rollback {
			for ci := 0; ci < chunkCount; ci++ {
				if execErr = runChunk(ci, ci+1); execErr != nil {
					break
				}
			}
		} else {
			for ci := chunkCount - 1; ci >= 0; ci-- {
				if execErr = runChunk(ci, chunkCount-ci); execErr != nil {
					break
				}
			}
		}

		// 若有自引用 / 跨表循环外键触发延迟的记录，执行最多 5 轮多轮收敛
		if execErr == nil && len(deferredFK) > 0 {
			label := "变更包重放外键约束"
			if rollback {
				label = "变更包回滚外键约束"
			}
			rep.SetStage(fmt.Sprintf("%s多轮收敛重试（待收敛 %d 条）...", label, len(deferredFK)))
			execErr = s.convergeDeferredWriteItems(
				ctx, dstSess.SessionID, dstSess.Dialect, deferredFK, req.SkipErrors, rep, onCommitted, onFailed, label,
			)
		}

		audit.DurationMs = time.Since(jobStart).Milliseconds()
		rep.SetAuditSummary(&audit)
		if execErr != nil {
			return execErr
		}
		rep.SetTables(len(activeTableNames), len(activeTableNames))
		rep.Log("变更包%s完成（%dms）：+%d 新增 · ~%d 变更 · -%d 删除 · %d 失败",
			func() string {
				if rollback {
					return "精确回滚"
				}
				return "正向重放"
			}(),
			audit.DurationMs, audit.TotalInserted, audit.TotalUpdated, audit.TotalDeleted, audit.TotalFailed,
		)
		return nil
	})
	return rec, nil
}
