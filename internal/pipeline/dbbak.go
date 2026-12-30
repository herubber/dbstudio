package pipeline

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
)

const dbbakFormatVersion = 2

// NormalizeBackupCompression 归一化 .dbbak 压缩档位（默认 zstd，兼容 zstd_best / gzip / none）
func NormalizeBackupCompression(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "zstd_best", "best":
		return "zstd_best"
	case "gzip", "gz":
		return "gzip"
	case "none", "store", "off":
		return "none"
	default:
		return "zstd"
	}
}

type countingWriter struct {
	w          io.Writer
	n          int64
	guardEvery int64
	nextGuard  int64
	onGuard    func() error
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil {
		return n, err
	}
	if c.onGuard != nil && c.guardEvery > 0 && c.n >= c.nextGuard {
		c.nextGuard = c.n + c.guardEvery
		if gErr := c.onGuard(); gErr != nil {
			return n, gErr
		}
	}
	return n, nil
}

// BackupObjectSource 备份包中保存的视图/函数/存储过程/触发器原文源码
type BackupObjectSource struct {
	Kind   catalog.ObjectKind `json:"kind"`
	Schema string             `json:"schema,omitempty"`
	Name   string             `json:"name"`
	SQL    string             `json:"sql"`
}

// BackupTableEntry 清单中记录的单表摘要与强校验指纹
type BackupTableEntry struct {
	Schema          string              `json:"schema,omitempty"`
	Name            string              `json:"name"`
	RowCount        int64               `json:"row_count"`
	DataFile        string              `json:"data_file"`
	Compression     string              `json:"compression,omitempty"`
	RawBytes        int64               `json:"raw_bytes,omitempty"`
	CompressedBytes int64               `json:"compressed_bytes,omitempty"`
	SHA256          string              `json:"sha256"`
	SchemaDef       catalog.TableSchema `json:"schema_def"`
}

// BackupManifest .dbbak 归档清单（ZIP 根目录 manifest.json）
type BackupManifest struct {
	FormatVersion   int                  `json:"format_version"`
	CreatedAt       string               `json:"created_at"`
	SourceDialect   core.DialectId       `json:"source_dialect"`
	SourceVersion   string               `json:"source_version,omitempty"`
	Database        string               `json:"database,omitempty"`
	Schema          string               `json:"schema,omitempty"`
	SnapshotMode    string               `json:"snapshot_mode,omitempty"`
	Compression     string               `json:"compression,omitempty"`
	RawBytes        int64                `json:"raw_bytes,omitempty"`
	CompressedBytes int64                `json:"compressed_bytes,omitempty"`
	Tables          []BackupTableEntry   `json:"tables" nullable:"false"`
	Objects         []BackupObjectSource `json:"objects" nullable:"false"`
}

// BackupInspectResult .dbbak 预检摘要（恢复前供前端向导展示与确认）
type BackupInspectResult struct {
	FormatVersion   int                  `json:"format_version"`
	CreatedAt       string               `json:"created_at"`
	SourceDialect   core.DialectId       `json:"source_dialect"`
	SourceVersion   string               `json:"source_version,omitempty"`
	Database        string               `json:"database,omitempty"`
	Schema          string               `json:"schema,omitempty"`
	SnapshotMode    string               `json:"snapshot_mode,omitempty"`
	Compression     string               `json:"compression,omitempty"`
	RawBytes        int64                `json:"raw_bytes,omitempty"`
	CompressedBytes int64                `json:"compressed_bytes,omitempty"`
	FileSizeBytes   int64                `json:"file_size_bytes,omitempty"`
	Tables          []BackupTableSummary `json:"tables" nullable:"false"`
	ObjectCount     int                  `json:"object_count"`
	TotalRows       int64                `json:"total_rows"`
}

type BackupTableSummary struct {
	Schema      string `json:"schema,omitempty"`
	Name        string `json:"name"`
	RowCount    int64  `json:"row_count"`
	ColumnCount int    `json:"column_count"`
}

// typedValue 9 态强语义持久化封装（100% 保留 Decimal / Uint64 / Bytes / Temporal 哨兵语义）
type typedValue struct {
	K   core.ValueKind `json:"k"`
	I   int64          `json:"i,omitempty"`
	U   uint64         `json:"u,omitempty"`
	F   float64        `json:"f,omitempty"`
	B   bool           `json:"b,omitempty"`
	S   string         `json:"s,omitempty"`
	Sub string         `json:"sub,omitempty"`
	Sen int8           `json:"sen,omitempty"`
}

func encodeTypedValue(v core.Value) typedValue {
	switch v.Kind {
	case core.KindNull:
		return typedValue{K: core.KindNull}
	case core.KindBool:
		return typedValue{K: core.KindBool, B: v.Bool}
	case core.KindInt64:
		return typedValue{K: core.KindInt64, I: v.I64}
	case core.KindUint64:
		return typedValue{K: core.KindUint64, U: v.U64}
	case core.KindFloat64:
		return typedValue{K: core.KindFloat64, F: v.F64}
	case core.KindDecimal:
		return typedValue{K: core.KindDecimal, S: v.Str}
	case core.KindText:
		return typedValue{K: core.KindText, S: v.Str}
	case core.KindTemporal:
		return typedValue{K: core.KindTemporal, S: v.Temporal.Raw, Sub: v.Temporal.SubKind, Sen: v.Temporal.Sentinel}
	case core.KindBytes:
		return typedValue{K: core.KindBytes, S: base64.StdEncoding.EncodeToString(v.Bytes)}
	default:
		return typedValue{K: core.KindText, S: v.Str}
	}
}

func decodeTypedValue(tv typedValue) core.Value {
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

// DBBakWriter 流式写出 .dbbak 归档（ZIP + 可选 zstd/gzip/无压缩 9 态强语义 JSON-Lines + SHA-256 校验）
type DBBakWriter struct {
	file           *os.File
	zw             *zip.Writer
	compression    string
	manifest       BackupManifest
	diskGuard      func() error
	diskGuardEvery int64
}

func NewDBBakWriter(filePath string, dialectID core.DialectId, serverVer, database, schema, snapshotMode string) (*DBBakWriter, error) {
	return NewDBBakWriterWithCompression(filePath, dialectID, serverVer, database, schema, snapshotMode, "zstd")
}

func NewDBBakWriterWithCompression(filePath string, dialectID core.DialectId, serverVer, database, schema, snapshotMode, compression string) (*DBBakWriter, error) {
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "创建 .dbbak 备份文件失败", err)
	}
	comp := NormalizeBackupCompression(compression)
	return &DBBakWriter{
		file:        f,
		zw:          zip.NewWriter(f),
		compression: comp,
		manifest: BackupManifest{
			FormatVersion: dbbakFormatVersion,
			CreatedAt:     time.Now().Format(time.RFC3339),
			SourceDialect: dialectID,
			SourceVersion: serverVer,
			Database:      database,
			Schema:        schema,
			SnapshotMode:  snapshotMode,
			Compression:   comp,
			Tables:        []BackupTableEntry{},
			Objects:       []BackupObjectSource{},
		},
	}, nil
}

// SetDiskGuard 挂载流式写入周期性磁盘安全水位检查钩子（每写入 everyBytes 压缩字节执行一次 statfs，默认 32MB）
func (w *DBBakWriter) SetDiskGuard(everyBytes int64, fn func() error) {
	if everyBytes <= 0 {
		everyBytes = 32 << 20
	}
	w.diskGuardEvery = everyBytes
	w.diskGuard = fn
}

// Manifest 返回当前归档统计摘要（用于备份完成后日志汇总压缩率）
func (w *DBBakWriter) Manifest() BackupManifest {
	return w.manifest
}

// WriteTableData 流式写入单表强语义行块，返回该表写入行数与 SHA-256 摘要
func (w *DBBakWriter) WriteTableData(
	ts catalog.TableSchema,
	streamFn func(emitRow func([]core.Value) error) error,
) (int64, error) {
	safeName := sanitizeArchiveFileName(ts.Name)
	ext := ".jsonl.zst"
	switch w.compression {
	case "gzip":
		ext = ".jsonl.gz"
	case "none":
		ext = ".jsonl"
	}
	dataFile := path.Join("data", fmt.Sprintf("%03d_%s%s", len(w.manifest.Tables)+1, safeName, ext))

	// 内层已使用 zstd/gzip（或显式 none 极速直写），外层 ZIP 用 Store 避免双重压缩浪费 CPU
	hdr := &zip.FileHeader{
		Name:   dataFile,
		Method: zip.Store,
	}
	entryW, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return 0, err
	}

	hasher := sha256.New()
	compCounter := &countingWriter{
		w:          io.MultiWriter(entryW, hasher),
		guardEvery: w.diskGuardEvery,
		nextGuard:  w.diskGuardEvery,
		onGuard:    w.diskGuard,
	}

	var (
		compWriter io.Writer
		closeComp  func() error
	)
	switch w.compression {
	case "gzip":
		gz := gzip.NewWriter(compCounter)
		compWriter = gz
		closeComp = gz.Close
	case "none":
		compWriter = compCounter
		closeComp = func() error { return nil }
	default:
		level := zstd.SpeedDefault
		if w.compression == "zstd_best" {
			level = zstd.SpeedBestCompression
		}
		zw, zErr := zstd.NewWriter(compCounter, zstd.WithEncoderLevel(level))
		if zErr != nil {
			return 0, zErr
		}
		compWriter = zw
		closeComp = zw.Close
	}

	rawCounter := &countingWriter{w: compWriter}
	bw := bufio.NewWriterSize(rawCounter, 64*1024)
	enc := json.NewEncoder(bw)

	var count int64
	err = streamFn(func(row []core.Value) error {
		encoded := make([]typedValue, len(row))
		for i, v := range row {
			encoded[i] = encodeTypedValue(v)
		}
		if encErr := enc.Encode(encoded); encErr != nil {
			return encErr
		}
		count++
		return nil
	})
	if err != nil {
		_ = closeComp()
		return count, err
	}
	if err := bw.Flush(); err != nil {
		_ = closeComp()
		return count, err
	}
	if err := closeComp(); err != nil {
		return count, err
	}

	w.manifest.RawBytes += rawCounter.n
	w.manifest.CompressedBytes += compCounter.n
	w.manifest.Tables = append(w.manifest.Tables, BackupTableEntry{
		Schema:          ts.Schema,
		Name:            ts.Name,
		RowCount:        count,
		DataFile:        dataFile,
		Compression:     w.compression,
		RawBytes:        rawCounter.n,
		CompressedBytes: compCounter.n,
		SHA256:          hex.EncodeToString(hasher.Sum(nil)),
		SchemaDef:       ts,
	})
	return count, nil
}

func (w *DBBakWriter) AddObjectSource(obj BackupObjectSource) {
	w.manifest.Objects = append(w.manifest.Objects, obj)
}

func (w *DBBakWriter) Close() error {
	mw, err := w.zw.Create("manifest.json")
	if err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return err
	}
	raw, err := json.MarshalIndent(w.manifest, "", "  ")
	if err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return err
	}
	if _, err := mw.Write(raw); err != nil {
		_ = w.zw.Close()
		_ = w.file.Close()
		return err
	}
	if err := w.zw.Close(); err != nil {
		_ = w.file.Close()
		return err
	}
	return w.file.Close()
}

// ReadDBBakManifest 解析 .dbbak 清单并验证格式合法性
func ReadDBBakManifest(filePath string) (*BackupManifest, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, core.NewError(core.CodeBadRequest, "无法打开 .dbbak 归档文件（格式无效）", err)
	}
	defer func() { _ = zr.Close() }()

	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			var m BackupManifest
			if err := json.NewDecoder(rc).Decode(&m); err != nil {
				return nil, core.NewError(core.CodeBadRequest, "解析 .dbbak 清单失败", err)
			}
			if m.Tables == nil {
				m.Tables = []BackupTableEntry{}
			}
			if m.Objects == nil {
				m.Objects = []BackupObjectSource{}
			}
			return &m, nil
		}
	}
	return nil, core.NewError(core.CodeBadRequest, ".dbbak 缺少 manifest.json 清单", nil)
}

// StreamDBBakTable 流式读取 .dbbak 中某张表的全部 9 态强语义行，并校验 SHA-256 完整性
func StreamDBBakTable(filePath string, entry BackupTableEntry, onRow func([]core.Value) error) error {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	var target *zip.File
	for _, f := range zr.File {
		if f.Name == entry.DataFile {
			target = f
			break
		}
	}
	if target == nil {
		return core.NewError(core.CodeNotFound, "备份包缺少数据文件: "+entry.DataFile, nil)
	}

	rc, err := target.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	hasher := sha256.New()
	tee := io.TeeReader(rc, hasher)

	// 按条目压缩标记与文件名后缀自动选择解码器（100% 向后兼容旧版 .jsonl.gz 及新版 .jsonl.zst / .jsonl）
	lowFile := strings.ToLower(entry.DataFile)
	compKind := strings.ToLower(strings.TrimSpace(entry.Compression))
	var (
		plainReader io.Reader
		closeDec    = func() {}
	)
	switch {
	case strings.HasSuffix(lowFile, ".zst") || compKind == "zstd" || compKind == "zstd_best":
		zrDec, zErr := zstd.NewReader(tee)
		if zErr != nil {
			return zErr
		}
		plainReader = zrDec
		closeDec = zrDec.Close
	case strings.HasSuffix(lowFile, ".gz") || compKind == "gzip":
		gz, gErr := gzip.NewReader(tee)
		if gErr != nil {
			return gErr
		}
		plainReader = gz
		closeDec = func() { _ = gz.Close() }
	default:
		plainReader = tee
	}
	defer closeDec()

	br := bufio.NewReaderSize(plainReader, 64*1024)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var encoded []typedValue
				if err := json.Unmarshal([]byte(trimmed), &encoded); err != nil {
					return core.NewError(core.CodeBadRequest, "解码备份行块失败", err)
				}
				row := make([]core.Value, len(encoded))
				for i, tv := range encoded {
					row[i] = decodeTypedValue(tv)
				}
				if err := onRow(row); err != nil {
					return err
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}

	// 排空底层剩余字节并核验 SHA-256 指纹
	_, _ = io.Copy(io.Discard, tee)
	if entry.SHA256 != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(actual, entry.SHA256) {
			return core.NewError(core.CodeInternal, fmt.Sprintf("表 %s 数据块 SHA-256 校验失败（备份文件可能已损坏）", entry.Name), nil)
		}
	}
	return nil
}

func sanitizeArchiveFileName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "table"
	}
	return b.String()
}

func formatByteSize(b int64) string {
	switch {
	case b >= 1024*1024*1024:
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	case b >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(b)/(1024*1024))
	case b >= 1024:
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}
