package pipeline

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// XLSXSheetMeta 单个 Excel 工作表元信息
type XLSXSheetMeta struct {
	Name   string
	Target string
}

// XLSXWorkbook 纯 Go 零外部依赖的 OOXML (.xlsx) 流式读取器：
// 支持多工作表、sharedStrings、inlineStr、公式结果值、空单元格坐标对齐及 Excel 序列日期还原。
type XLSXWorkbook struct {
	zr            *zip.ReadCloser
	fileMap       map[string]*zip.File
	sheets        []XLSXSheetMeta
	sharedStrings []string
	dateStyleIdx  map[int]bool
}

// OpenXLSX 打开并解析 .xlsx 工作簿元信息（工作表清单、共享字符串与日期样式索引）
func OpenXLSX(filePath string) (*XLSXWorkbook, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, core.NewError(core.CodeBadRequest, "打开 Excel (.xlsx) 文件失败，请确认文件未加密且格式有效", err)
	}
	wb := &XLSXWorkbook{
		zr:           zr,
		fileMap:      make(map[string]*zip.File, len(zr.File)),
		dateStyleIdx: make(map[int]bool),
	}
	for _, f := range zr.File {
		norm := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		wb.fileMap[norm] = f
	}

	if err := wb.loadWorkbookSheets(); err != nil {
		_ = zr.Close()
		return nil, err
	}
	_ = wb.loadSharedStrings()
	_ = wb.loadDateStyles()
	return wb, nil
}

func (wb *XLSXWorkbook) Close() error {
	if wb == nil || wb.zr == nil {
		return nil
	}
	return wb.zr.Close()
}

// SheetNames 返回全部工作表名称（按工作簿内顺序）
func (wb *XLSXWorkbook) SheetNames() []string {
	out := make([]string, len(wb.sheets))
	for i, s := range wb.sheets {
		out[i] = s.Name
	}
	return out
}

func (wb *XLSXWorkbook) loadWorkbookSheets() error {
	wbFile, ok := wb.fileMap["xl/workbook.xml"]
	if !ok {
		return core.NewError(core.CodeBadRequest, "无效的 .xlsx 文件：缺少 xl/workbook.xml", nil)
	}

	// 读取关系表 xl/_rels/workbook.xml.rels，将 rId 映射到实际 worksheet 路径
	relTarget := make(map[string]string)
	if relFile, hasRel := wb.fileMap["xl/_rels/workbook.xml.rels"]; hasRel {
		if rc, err := relFile.Open(); err == nil {
			dec := xml.NewDecoder(rc)
			for {
				tok, tErr := dec.Token()
				if tErr != nil {
					break
				}
				if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "Relationship" {
					var id, target string
					for _, a := range se.Attr {
						switch a.Name.Local {
						case "Id":
							id = a.Value
						case "Target":
							target = a.Value
						}
					}
					if id != "" && target != "" {
						norm := strings.ReplaceAll(target, "\\", "/")
						if strings.HasPrefix(norm, "/") {
							norm = strings.TrimPrefix(path.Clean(norm), "/")
						} else {
							norm = strings.TrimPrefix(path.Clean("/xl/"+norm), "/")
						}
						relTarget[id] = norm
					}
				}
			}
			_ = rc.Close()
		}
	}

	rc, err := wbFile.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	dec := xml.NewDecoder(rc)
	sheetIdx := 0
	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return core.NewError(core.CodeBadRequest, "解析 xl/workbook.xml 失败", tErr)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		sheetIdx++
		var name, rid string
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "name":
				name = a.Value
			case "id":
				rid = a.Value
			}
		}
		target := relTarget[rid]
		if target == "" {
			target = fmt.Sprintf("xl/worksheets/sheet%d.xml", sheetIdx)
		}
		if _, exists := wb.fileMap[target]; exists {
			wb.sheets = append(wb.sheets, XLSXSheetMeta{Name: name, Target: target})
		}
	}
	if len(wb.sheets) == 0 {
		return core.NewError(core.CodeBadRequest, "Excel 文件中未发现有效工作表", nil)
	}
	return nil
}

func (wb *XLSXWorkbook) loadSharedStrings() error {
	ssFile, ok := wb.fileMap["xl/sharedStrings.xml"]
	if !ok {
		return nil
	}
	rc, err := ssFile.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	dec := xml.NewDecoder(rc)
	var inSI, inT bool
	var buf strings.Builder
	for {
		tok, tErr := dec.Token()
		if tErr != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				buf.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.CharData:
			if inSI && inT {
				buf.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				wb.sharedStrings = append(wb.sharedStrings, buf.String())
				inSI = false
			}
		}
	}
	return nil
}

func (wb *XLSXWorkbook) loadDateStyles() error {
	stFile, ok := wb.fileMap["xl/styles.xml"]
	if !ok {
		return nil
	}
	rc, err := stFile.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	customDateFmt := make(map[int]bool)
	dec := xml.NewDecoder(rc)
	inCellXfs := false
	xfIdx := 0
	for {
		tok, tErr := dec.Token()
		if tErr != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				var id int
				var code string
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "numFmtId":
						id, _ = strconv.Atoi(a.Value)
					case "formatCode":
						code = a.Value
					}
				}
				if id > 0 && looksLikeExcelDateFormat(code) {
					customDateFmt[id] = true
				}
			case "cellXfs":
				inCellXfs = true
				xfIdx = 0
			case "xf":
				if inCellXfs {
					var numFmtID int
					for _, a := range t.Attr {
						if a.Name.Local == "numFmtId" {
							numFmtID, _ = strconv.Atoi(a.Value)
						}
					}
					if isBuiltinExcelDateFmt(numFmtID) || customDateFmt[numFmtID] {
						wb.dateStyleIdx[xfIdx] = true
					}
					xfIdx++
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inCellXfs = false
			}
		}
	}
	return nil
}

func isBuiltinExcelDateFmt(id int) bool {
	return (id >= 14 && id <= 22) || (id >= 45 && id <= 47)
}

func looksLikeExcelDateFormat(code string) bool {
	lower := strings.ToLower(code)
	// 去除双引号包裹的字面量和方括号语言/颜色标记
	var clean strings.Builder
	inQuote, inBracket := false, false
	for _, r := range lower {
		if r == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if r == '[' {
			inBracket = true
			continue
		}
		if r == ']' {
			inBracket = false
			continue
		}
		if !inBracket {
			clean.WriteRune(r)
		}
	}
	s := clean.String()
	hasDatePart := strings.Contains(s, "yy") || (strings.Contains(s, "m") && strings.Contains(s, "d"))
	hasTimePart := strings.Contains(s, "h") && strings.Contains(s, "s")
	return hasDatePart || hasTimePart
}

// StreamSheet 流式读取指定工作表（sheetName 为空时读取第 1 个工作表），跳过全空行，返回实际解析的工作表名
func (wb *XLSXWorkbook) StreamSheet(sheetName string, onRow func(row []string) error) (string, error) {
	target := wb.sheets[0]
	if strings.TrimSpace(sheetName) != "" {
		found := false
		for _, s := range wb.sheets {
			if strings.EqualFold(s.Name, strings.TrimSpace(sheetName)) {
				target = s
				found = true
				break
			}
		}
		if !found {
			return "", core.NewError(core.CodeBadRequest, "Excel 工作表不存在: "+sheetName, nil)
		}
	}

	zf, ok := wb.fileMap[target.Target]
	if !ok {
		return "", core.NewError(core.CodeBadRequest, "缺少工作表 XML 内容: "+target.Target, nil)
	}
	rc, err := zf.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()

	dec := xml.NewDecoder(rc)
	var curRow []string
	var inRow, inCell, inV, inIS, inT bool
	var cellType string
	var cellStyle int
	var cellColIdx int
	var nextColIdx int
	var valBuf strings.Builder

	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return target.Name, core.NewError(core.CodeBadRequest, "解析工作表 XML 失败", tErr)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				curRow = curRow[:0]
				nextColIdx = 0
			case "c":
				if inRow {
					inCell = true
					cellType = ""
					cellStyle = -1
					cellColIdx = nextColIdx
					valBuf.Reset()
					for _, a := range t.Attr {
						switch a.Name.Local {
						case "r":
							if idx := parseExcelCellColIndex(a.Value); idx >= 0 {
								cellColIdx = idx
							}
						case "t":
							cellType = a.Value
						case "s":
							cellStyle, _ = strconv.Atoi(a.Value)
						}
					}
					nextColIdx = cellColIdx + 1
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inIS = true
				}
			case "t":
				if inCell && inIS {
					inT = true
				}
			}

		case xml.CharData:
			if inCell && (inV || (inIS && inT)) {
				valBuf.Write(t)
			}

		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "is":
				inIS = false
			case "c":
				if inRow && inCell {
					for len(curRow) <= cellColIdx {
						curRow = append(curRow, "")
					}
					curRow[cellColIdx] = wb.decodeCellValue(cellType, cellStyle, valBuf.String())
					inCell = false
				}
			case "row":
				if inRow {
					inRow = false
					if !isRowAllEmpty(curRow) {
						rowCopy := make([]string, len(curRow))
						copy(rowCopy, curRow)
						if err := onRow(rowCopy); err != nil {
							return target.Name, err
						}
					}
				}
			}
		}
	}
	return target.Name, nil
}

func (wb *XLSXWorkbook) decodeCellValue(cellType string, styleIdx int, raw string) string {
	switch cellType {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(raw))
		if err == nil && idx >= 0 && idx < len(wb.sharedStrings) {
			return wb.sharedStrings[idx]
		}
		return raw
	case "inlineStr", "str", "e":
		return raw
	case "b":
		if strings.TrimSpace(raw) == "1" {
			return "true"
		}
		return "false"
	default:
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && styleIdx >= 0 && wb.dateStyleIdx[styleIdx] {
			if serial, err := strconv.ParseFloat(trimmed, 64); err == nil && serial > 0 && serial < 2958466 {
				return formatExcelSerialDate(serial)
			}
		}
		return raw
	}
}

func formatExcelSerialDate(serial float64) string {
	// Excel 1900 日期系统基准（含 1900 闰年历史偏移，1899-12-30 为 0 点）
	base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	days := int(math.Floor(serial))
	frac := serial - float64(days)
	secs := int(math.Round(frac * 86400))
	t := base.AddDate(0, 0, days).Add(time.Duration(secs) * time.Second)
	if secs == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04:05")
}

func parseExcelCellColIndex(ref string) int {
	col := 0
	hasLetter := false
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c >= 'A' && c <= 'Z' {
			col = col*26 + int(c-'A'+1)
			hasLetter = true
		} else if c >= 'a' && c <= 'z' {
			col = col*26 + int(c-'a'+1)
			hasLetter = true
		} else {
			break
		}
	}
	if !hasLetter {
		return -1
	}
	return col - 1
}

func isRowAllEmpty(row []string) bool {
	for _, s := range row {
		if strings.TrimSpace(s) != "" {
			return false
		}
	}
	return true
}
