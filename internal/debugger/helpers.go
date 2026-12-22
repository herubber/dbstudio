package debugger

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
)

func queryStrings(ctx context.Context, conn driver.Conn, sqlStr string) ([][]string, error) {
	cur, err := conn.Query(ctx, sqlStr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close() }()
	var out [][]string
	for {
		chunk, more, err := cur.NextChunk(ctx, 200)
		if err != nil {
			return out, err
		}
		for _, r := range chunk {
			row := make([]string, len(r))
			for i, v := range r {
				if v.Kind != core.KindNull {
					row[i] = v.DisplayString()
				}
			}
			out = append(out, row)
		}
		if !more {
			break
		}
	}
	return out, nil
}

func queryOneResultSet(ctx context.Context, conn driver.Conn, sqlStr string, maxRows int) (routine.ResultSetPayload, error) {
	if maxRows <= 0 {
		maxRows = 500
	}
	cur, err := conn.Query(ctx, sqlStr)
	if err != nil {
		return routine.ResultSetPayload{}, err
	}
	defer func() { _ = cur.Close() }()
	cols := cur.Columns()
	if cols == nil {
		cols = []driver.ColumnMeta{}
	}
	rows := make([][]any, 0)
	truncated := false
	for {
		chunk, more, err := cur.NextChunk(ctx, 500)
		if err != nil {
			return routine.ResultSetPayload{Columns: cols, Rows: rows}, err
		}
		for _, r := range chunk {
			if len(rows) >= maxRows {
				truncated = true
				break
			}
			wr := make([]any, len(r))
			for i, v := range r {
				wr[i] = v.ToWireJSON()
			}
			rows = append(rows, wr)
		}
		if !more || truncated {
			break
		}
	}
	return routine.ResultSetPayload{Columns: cols, Rows: rows, Truncated: truncated}, nil
}

func escSingle(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

var reNumLit = regexp.MustCompile(`^[+-]?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?$`)

func formatLiteral(id core.DialectId, p routine.ParamInput) string {
	if p.IsNull {
		return "NULL"
	}
	if p.IsRaw {
		v := strings.TrimSpace(p.Value)
		if v == "" {
			return "NULL"
		}
		return v
	}
	up := strings.ToUpper(strings.TrimSpace(p.Type))
	switch {
	case strings.Contains(up, "INT") || strings.Contains(up, "NUM") || strings.Contains(up, "DEC") ||
		strings.Contains(up, "FLOAT") || strings.Contains(up, "DOUBLE") || strings.Contains(up, "REAL"):
		t := strings.TrimSpace(p.Value)
		if t == "" {
			return "NULL"
		}
		if reNumLit.MatchString(t) {
			return t
		}
	case up == "BOOL" || up == "BOOLEAN" || up == "BIT":
		switch strings.ToLower(strings.TrimSpace(p.Value)) {
		case "true", "1", "t", "yes":
			if id.Family() == core.FamilyOracleLike || id.Family() == core.FamilyTSQL {
				return "1"
			}
			return "TRUE"
		case "false", "0", "f", "no":
			if id.Family() == core.FamilyOracleLike || id.Family() == core.FamilyTSQL {
				return "0"
			}
			return "FALSE"
		}
	}
	return "'" + escSingle(p.Value) + "'"
}

// buildPGCallSQL 构造 PostgreSQL / KingbaseES / openGauss 目标过程或函数的调用语句
func buildPGCallSQL(id core.DialectId, req StartRequest) (string, bool) {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAuto)
	args := make([]string, 0, len(req.Params))
	hasOut := false
	for _, p := range req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		if mode == "OUT" || mode == "INOUT" {
			hasOut = true
		}
		if req.Kind == catalog.KindFunction && mode == "OUT" {
			continue
		}
		if mode == "OUT" {
			args = append(args, "NULL")
			continue
		}
		args = append(args, formatLiteral(id, p))
	}
	isTable := strings.EqualFold(req.SubKind, "table") ||
		strings.HasPrefix(strings.ToUpper(strings.TrimSpace(req.ReturnType)), "TABLE(") ||
		strings.HasPrefix(strings.ToUpper(strings.TrimSpace(req.ReturnType)), "SETOF ")
	if req.Kind == catalog.KindProcedure {
		return fmt.Sprintf("CALL %s(%s)", qualified, strings.Join(args, ", ")), false
	}
	if isTable || hasOut {
		return fmt.Sprintf("SELECT * FROM %s(%s)", qualified, strings.Join(args, ", ")), isTable
	}
	return fmt.Sprintf("SELECT %s(%s) AS result", qualified, strings.Join(args, ", ")), false
}

var reDollarTag = regexp.MustCompile(`(?i)\bAS\s+\$[A-Za-z0-9_]*\$`)

// computePGBodyOffset 计算 pldbg_get_source 返回的函数体（1-based）对应到编辑器完整源码的起始行偏移（1-based）
func computePGBodyOffset(fullSource, bodySource string) int {
	if strings.TrimSpace(fullSource) == "" {
		return 1
	}
	normFull := strings.ReplaceAll(fullSource, "\r\n", "\n")
	normBody := strings.ReplaceAll(bodySource, "\r\n", "\n")

	// 优先精确定位完整 body 子串在 AS $tag$ 之后的位置
	searchFrom := 0
	if loc := reDollarTag.FindStringIndex(normFull); loc != nil {
		searchFrom = loc[1]
	}
	if normBody != "" {
		if idx := strings.Index(normFull[searchFrom:], normBody); idx >= 0 {
			abs := searchFrom + idx
			// 若 body 自身以换行开头，pldbg 行号 1 就是那个空行，对应 abs 所在行
			return 1 + strings.Count(normFull[:abs], "\n")
		}
		// 退化匹配第一个非空行
		bodyLines := strings.Split(normBody, "\n")
		fullLines := strings.Split(normFull, "\n")
		startSearchLine := strings.Count(normFull[:searchFrom], "\n")
		for bi, bl := range bodyLines {
			bt := strings.TrimSpace(bl)
			if bt == "" {
				continue
			}
			for fi := startSearchLine; fi < len(fullLines); fi++ {
				if strings.TrimSpace(fullLines[fi]) == bt {
					// body 的第 bi+1 行对应 full 的第 fi+1 行 => body 第 1 行对应 fi - bi + 1
					off := fi - bi + 1
					if off >= 1 {
						return off
					}
				}
			}
			break
		}
	}
	if searchFrom > 0 {
		base := 1 + strings.Count(normFull[:searchFrom], "\n")
		if strings.HasPrefix(normFull[searchFrom:], "\n") {
			return base + 1
		}
		return base
	}
	return 1
}

func asDbErr(err error) *core.DbError {
	if err == nil {
		return nil
	}
	if d, ok := err.(*core.DbError); ok {
		return d
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
