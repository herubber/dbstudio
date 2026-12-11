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

	"dbstudio/internal/catalog"
	"dbstudio/internal/core"
)

const dbbakFormatVersion = 2

// BackupObjectSource 备份包中保存的视图/函数/存储过程/触发器原文源码
type BackupObjectSource struct {
	Kind   catalog.ObjectKind `json:"kind"`
	Schema string             `json:"schema,omitempty"`
	Name   string             `json:"name"`
	SQL    string             `json:"sql"`
}

// BackupTableEntry 清单中记录的单表摘要与强校验指纹
type BackupTableEntry struct {
	Schema   string              `json:"schema,omitempty"`
	Name     string              `json:"name"`
	RowCount int64               `json:"row_count"`
	DataFile string              `json:"data_file"`
	SHA256   string              `json:"sha256"`
	SchemaDef catalog.TableSchema `json:"schema_def"`
}

// BackupManifest .dbbak 归档清单（ZIP 根目录 manifest.json）
type BackupManifest struct {
	FormatVersion int                  `json:"format_version"`
	CreatedAt     string               `json:"created_at"`
	SourceDialect core.DialectId       `json:"source_dialect"`
	SourceVersion string               `json:"source_version,omitempty"`
	Database      string               `json:"database,omitempty"`
	Schema        string               `json:"schema,omitempty"`
	SnapshotMode  string               `json:"snapshot_mode,omitempty"`
	Tables        []BackupTableEntry   `json:"tables" nullable:"false"`
	Objects       []BackupObjectSource `json:"objects" nullable:"false"`
}

// BackupInspectResult .dbbak 预检摘要（恢复前供前端向导展示与确认）
type BackupInspectResult struct {
	FormatVersion int                  `json:"format_version"`
	CreatedAt     string               `json:"created_at"`
	SourceDialect core.DialectId       `json:"source_dialect"`
	SourceVersion string               `json:"source_version,omitempty"`
	Database      string               `json:"database,omitempty"`
	Schema        string               `json:"schema,omitempty"`
	SnapshotMode  string               `json:"snapshot_mode,omitempty"`
	Tables        []BackupTableSummary `json:"tables" nullable:"false"`
	ObjectCount   int                  `json:"object_count"`
	TotalRows     int64                `json:"total_rows"`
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

// DBBakWriter 流式写出 .dbbak 归档（ZIP + gzip 9 态强语义 JSON-Lines + SHA-256 校验）
type DBBakWriter struct {
	file     *os.File
	zw       *zip.Writer
	manifest BackupManifest
}

func NewDBBakWriter(filePath string, dialectID core.DialectId, serverVer, database, schema, snapshotMode string) (*DBBakWriter, error) {
	f, err := os.Create(filePath)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "创建 .dbbak 备份文件失败", err)
	}
	return &DBBakWriter{
		file: f,
		zw:   zip.NewWriter(f),
		manifest: BackupManifest{
			FormatVersion: dbbakFormatVersion,
			CreatedAt:     time.Now().Format(time.RFC3339),
			SourceDialect: dialectID,
			SourceVersion: serverVer,
			Database:      database,
			Schema:        schema,
			SnapshotMode:  snapshotMode,
			Tables:        []BackupTableEntry{},
			Objects:       []BackupObjectSource{},
		},
	}, nil
}

// WriteTableData 流式写入单表强语义行块，返回该表写入行数与 SHA-256 摘要
func (w *DBBakWriter) WriteTableData(
	ts catalog.TableSchema,
	streamFn func(emitRow func([]core.Value) error) error,
) (int64, error) {
	safeName := sanitizeArchiveFileName(ts.Name)
	dataFile := path.Join("data", fmt.Sprintf("%03d_%s.jsonl.gz", len(w.manifest.Tables)+1, safeName))

	// 内层使用 gzip，外层 ZIP 用 Store 避免双重压缩浪费 CPU
	hdr := &zip.FileHeader{
		Name:   dataFile,
		Method: zip.Store,
	}
	entryW, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return 0, err
	}

	hasher := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(entryW, hasher))
	bw := bufio.NewWriterSize(gz, 64*1024)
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
		_ = gz.Close()
		return count, err
	}
	if err := bw.Flush(); err != nil {
		_ = gz.Close()
		return count, err
	}
	if err := gz.Close(); err != nil {
		return count, err
	}

	w.manifest.Tables = append(w.manifest.Tables, BackupTableEntry{
		Schema:    ts.Schema,
		Name:      ts.Name,
		RowCount:  count,
		DataFile:  dataFile,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
		SchemaDef: ts,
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
	gz, err := gzip.NewReader(tee)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	br := bufio.NewReaderSize(gz, 64*1024)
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
