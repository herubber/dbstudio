package pipeline

import (
	"archive/zip"
	"bufio"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// StreamXLSXWriter 纯 Go 零外部依赖的流式 Excel (.xlsx / OOXML) 写出器：
// 使用 inlineStr 内联字符串流式写入 worksheet XML，内存恒定 O(1)，百万行不爆内存，
// 导出的 .xlsx 可被 Microsoft Excel、WPS、LibreOffice Calc 100% 原生打开。
type StreamXLSXWriter struct {
	zw      *zip.Writer
	sheetW  *bufio.Writer
	rowNum  int
	closed  bool
}

func NewStreamXLSXWriter(w io.Writer, sheetName string) (*StreamXLSXWriter, error) {
	if strings.TrimSpace(sheetName) == "" {
		sheetName = "Data"
	}
	// Excel 工作表名限制：最长 31 字符且不可含 : \ / ? * [ ]
	replacer := strings.NewReplacer(":", "_", "\\", "_", "/", "_", "?", "_", "*", "_", "[", "_", "]", "_")
	sheetName = replacer.Replace(sheetName)
	if runes := []rune(sheetName); len(runes) > 31 {
		sheetName = string(runes[:31])
	}

	zw := zip.NewWriter(w)
	staticFiles := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`,
		"xl/workbook.xml": fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="%s" sheetId="1" r:id="rId1"/></sheets>
</workbook>`, escapeXMLAttr(sheetName)),
	}

	for name, content := range staticFiles {
		fw, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := io.WriteString(fw, content); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}

	sw, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		_ = zw.Close()
		return nil, err
	}
	bw := bufio.NewWriterSize(sw, 64*1024)
	if _, err := bw.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`); err != nil {
		_ = zw.Close()
		return nil, err
	}

	return &StreamXLSXWriter{zw: zw, sheetW: bw}, nil
}

func (x *StreamXLSXWriter) WriteHeader(cols []string) error {
	x.rowNum++
	if _, err := fmt.Fprintf(x.sheetW, `<row r="%d">`, x.rowNum); err != nil {
		return err
	}
	for i, name := range cols {
		ref := colName(i) + strconv.Itoa(x.rowNum)
		if err := x.writeInlineString(ref, name); err != nil {
			return err
		}
	}
	_, err := x.sheetW.WriteString("</row>")
	return err
}

func (x *StreamXLSXWriter) WriteRow(vals []core.Value) error {
	x.rowNum++
	if _, err := fmt.Fprintf(x.sheetW, `<row r="%d">`, x.rowNum); err != nil {
		return err
	}
	for i, v := range vals {
		if v.IsNull() {
			continue
		}
		ref := colName(i) + strconv.Itoa(x.rowNum)
		switch v.Kind {
		case core.KindInt64:
			if v.I64 > 9007199254740991 || v.I64 < -9007199254740991 {
				// 超过 Excel 15 位双精度安全范围的长整数（如雪花 ID）按文本写出防止精度截断
				if err := x.writeInlineString(ref, strconv.FormatInt(v.I64, 10)); err != nil {
					return err
				}
			} else if _, err := fmt.Fprintf(x.sheetW, `<c r="%s"><v>%d</v></c>`, ref, v.I64); err != nil {
				return err
			}
		case core.KindUint64:
			if v.U64 > 9007199254740991 {
				if err := x.writeInlineString(ref, strconv.FormatUint(v.U64, 10)); err != nil {
					return err
				}
			} else if _, err := fmt.Fprintf(x.sheetW, `<c r="%s"><v>%d</v></c>`, ref, v.U64); err != nil {
				return err
			}
		case core.KindFloat64:
			if _, err := fmt.Fprintf(x.sheetW, `<c r="%s"><v>%s</v></c>`, ref, strconv.FormatFloat(v.F64, 'g', -1, 64)); err != nil {
				return err
			}
		case core.KindBool:
			b := "0"
			if v.Bool {
				b = "1"
			}
			if _, err := fmt.Fprintf(x.sheetW, `<c r="%s" t="b"><v>%s</v></c>`, ref, b); err != nil {
				return err
			}
		default:
			if err := x.writeInlineString(ref, FormatValuePlainText(v)); err != nil {
				return err
			}
		}
	}
	_, err := x.sheetW.WriteString("</row>")
	return err
}

func (x *StreamXLSXWriter) writeInlineString(ref, s string) error {
	if _, err := fmt.Fprintf(x.sheetW, `<c r="%s" t="inlineStr"><is><t>`, ref); err != nil {
		return err
	}
	if err := xml.EscapeText(x.sheetW, []byte(sanitizeXMLString(s))); err != nil {
		return err
	}
	_, err := x.sheetW.WriteString(`</t></is></c>`)
	return err
}

func (x *StreamXLSXWriter) Close() error {
	if x.closed {
		return nil
	}
	x.closed = true
	if _, err := x.sheetW.WriteString(`</sheetData></worksheet>`); err != nil {
		_ = x.zw.Close()
		return err
	}
	if err := x.sheetW.Flush(); err != nil {
		_ = x.zw.Close()
		return err
	}
	return x.zw.Close()
}

func colName(idx int) string {
	var buf []byte
	for n := idx + 1; n > 0; {
		n--
		buf = append(buf, byte('A'+(n%26)))
		n /= 26
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

func escapeXMLAttr(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(sanitizeXMLString(s)))
	return b.String()
}

// sanitizeXMLString 剔除 XML 1.0 非法控制字符，确保 Excel 100% 顺利打开
func sanitizeXMLString(s string) string {
	return strings.Map(func(r rune) rune {
		if r == 0x09 || r == 0x0A || r == 0x0D || (r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || (r >= 0x10000 && r <= 0x10FFFF) {
			return r
		}
		return -1
	}, s)
}
