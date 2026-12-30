package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// oracleDMProvider 统一服务 Oracle / OceanBase-Oracle / 达梦 DM8（三者共用 Oracle 数据字典视图族，差异处精确分支）
type oracleDMProvider struct {
	isDM bool
}

func (p oracleDMProvider) defaultOwner(ctx context.Context, conn driver.Conn, schema string) string {
	if s := strings.TrimSpace(schema); s != "" {
		return strings.ToUpper(s)
	}
	sqlText := "SELECT USER FROM DUAL"
	if p.isDM {
		sqlText = "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"
	}
	if rows, err := queryAllRows(ctx, conn, sqlText); err == nil && len(rows) > 0 {
		if u := strings.TrimSpace(valStr(rows[0], 0)); u != "" {
			return u
		}
	}
	return "SYSDBA"
}

func (p oracleDMProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	if p.isDM {
		if rows, err := queryAllRows(ctx, conn, "SELECT NAME FROM V$DATABASE"); err == nil && len(rows) > 0 {
			out := make([]DatabaseInfo, 0, len(rows))
			for _, r := range rows {
				if n := valStr(r, 0); n != "" {
					out = append(out, DatabaseInfo{Name: n})
				}
			}
			if len(out) > 0 {
				return out, nil
			}
		}
	}
	if rows, err := queryAllRows(ctx, conn, "SELECT SYS_CONTEXT('USERENV', 'DB_NAME') FROM DUAL"); err == nil && len(rows) > 0 {
		if n := valStr(rows[0], 0); n != "" {
			return []DatabaseInfo{{Name: n}}, nil
		}
	}
	return []DatabaseInfo{{Name: "ORCL"}}, nil
}

func (p oracleDMProvider) ListSchemas(ctx context.Context, conn driver.Conn) ([]SchemaInfo, error) {
	var sqlText string
	if p.isDM {
		sqlText = `SELECT NAME FROM SYS.SYSOBJECTS WHERE TYPE$ = 'SCH' AND NAME NOT IN ('SYS','SYSAUDITOR','SYSSSO','CTISYS','SYSDBA_INTERNAL') ORDER BY NAME`
	} else {
		sqlText = `SELECT USERNAME FROM ALL_USERS WHERE USERNAME NOT IN (
			'SYS','SYSTEM','OUTLN','DIP','ORACLE_OCM','DBSNMP','APPQOSSYS','WMSYS','EXFSYS','CTXSYS',
			'XDB','ANONYMOUS','ORDSYS','ORDDATA','ORDPLUGINS','SI_INFORMTN_SCHEMA','MDSYS','OLAPSYS',
			'MDDATA','SPATIAL_WFS_ADMIN_USR','SPATIAL_CSW_ADMIN_USR','SYSMAN','MGMT_VIEW','FLOWS_FILES',
			'APEX_PUBLIC_USER','OWBSYS','GSMADMIN_INTERNAL','AUDSYS','OJVMSYS','DVSYS','LBACSYS'
		) ORDER BY USERNAME`
	}
	rows, err := queryAllRows(ctx, conn, sqlText)
	if err != nil {
		// 降级返回当前用户默认模式
		return []SchemaInfo{{Name: p.defaultOwner(ctx, conn, "")}}, nil
	}
	out := make([]SchemaInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, SchemaInfo{Name: name})
		}
	}
	if len(out) == 0 {
		out = append(out, SchemaInfo{Name: p.defaultOwner(ctx, conn, "")})
	}
	return out, nil
}

func (p oracleDMProvider) ListTablespaces(ctx context.Context, conn driver.Conn) ([]TablespaceInfo, error) {
	rows, err := queryAllRows(ctx, conn, `SELECT TABLESPACE_NAME FROM USER_TABLESPACES ORDER BY TABLESPACE_NAME`)
	if err != nil {
		rows, err = queryAllRows(ctx, conn, `SELECT TABLESPACE_NAME FROM DBA_TABLESPACES ORDER BY TABLESPACE_NAME`)
		if err != nil {
			return []TablespaceInfo{}, nil
		}
	}
	out := make([]TablespaceInfo, 0, len(rows))
	for _, r := range rows {
		if name := strings.TrimSpace(valStr(r, 0)); name != "" {
			out = append(out, TablespaceInfo{Name: name})
		}
	}
	return out, nil
}

func (p oracleDMProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	owner := escSQL(p.defaultOwner(ctx, conn, schema))
	out := make([]TableSummary, 0)

	tblSQL := fmt.Sprintf(`
		SELECT t.TABLE_NAME, COALESCE(c.COMMENTS, ''), t.NUM_ROWS
		FROM ALL_TABLES t
		LEFT JOIN ALL_TAB_COMMENTS c ON c.OWNER = t.OWNER AND c.TABLE_NAME = t.TABLE_NAME AND c.TABLE_TYPE = 'TABLE'
		WHERE t.OWNER = '%s'
		ORDER BY t.TABLE_NAME`, owner)
	if rows, err := queryAllRows(ctx, conn, tblSQL); err == nil {
		for _, r := range rows {
			out = append(out, TableSummary{
				Schema:        owner,
				Name:          valStr(r, 0),
				Kind:          KindTable,
				Comment:       valStr(r, 1),
				EstimatedRows: valInt64Ptr(r, 2),
			})
		}
	} else {
		// 无 ALL_TAB_COMMENTS 权限时降级只查 ALL_TABLES
		if rows2, err2 := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT TABLE_NAME FROM ALL_TABLES WHERE OWNER = '%s' ORDER BY TABLE_NAME`, owner)); err2 == nil {
			for _, r := range rows2 {
				out = append(out, TableSummary{Schema: owner, Name: valStr(r, 0), Kind: KindTable})
			}
		} else {
			return nil, err
		}
	}

	if vRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT VIEW_NAME FROM ALL_VIEWS WHERE OWNER = '%s' ORDER BY VIEW_NAME`, owner)); err == nil {
		for _, r := range vRows {
			out = append(out, TableSummary{Schema: owner, Name: valStr(r, 0), Kind: KindView})
		}
	}
	if mvRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT MVIEW_NAME FROM ALL_MVIEWS WHERE OWNER = '%s' ORDER BY MVIEW_NAME`, owner)); err == nil {
		for _, r := range mvRows {
			out = append(out, TableSummary{Schema: owner, Name: valStr(r, 0), Kind: KindMView})
		}
	}
	return out, nil
}

func (p oracleDMProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	owner := escSQL(p.defaultOwner(ctx, conn, schema))
	tbl := escSQL(table)
	ts := initEmptyTableSchema(owner, table, KindTable)

	// 表注释与表空间、分区状态
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT COMMENTS FROM ALL_TAB_COMMENTS WHERE OWNER = '%s' AND TABLE_NAME = '%s'`, owner, tbl)); err == nil && len(rows) > 0 {
		ts.Comment = valStr(rows[0], 0)
	}
	isPartitioned := false
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT COALESCE(TABLESPACE_NAME, ''), COALESCE(PARTITIONED, '') FROM ALL_TABLES WHERE OWNER = '%s' AND TABLE_NAME = '%s'`, owner, tbl)); err == nil && len(rows) > 0 {
		ts.Tablespace = strings.TrimSpace(valStr(rows[0], 0))
		isPartitioned = strings.EqualFold(strings.TrimSpace(valStr(rows[0], 1)), "YES")
	}

	// 列定义
	colSQL := fmt.Sprintf(`
		SELECT c.COLUMN_ID, c.COLUMN_NAME, c.DATA_TYPE, c.DATA_LENGTH, c.DATA_PRECISION, c.DATA_SCALE,
		       c.NULLABLE, c.DATA_DEFAULT, COALESCE(cm.COMMENTS, '')
		FROM ALL_TAB_COLUMNS c
		LEFT JOIN ALL_COL_COMMENTS cm ON cm.OWNER = c.OWNER AND cm.TABLE_NAME = c.TABLE_NAME AND cm.COLUMN_NAME = c.COLUMN_NAME
		WHERE c.OWNER = '%s' AND c.TABLE_NAME = '%s'
		ORDER BY c.COLUMN_ID`, owner, tbl)
	colRows, err := queryAllRows(ctx, conn, colSQL)
	if err != nil {
		return nil, err
	}
	for idx, r := range colRows {
		dtype := valStr(r, 2)
		dlen := valInt64Ptr(r, 3)
		dprec := valInt64Ptr(r, 4)
		dscale := valInt64Ptr(r, 5)
		fullType := formatOracleColType(dtype, dlen, dprec, dscale)
		ord := idx + 1
		if op := valInt64Ptr(r, 0); op != nil && *op > 0 {
			ord = int(*op)
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:        valStr(r, 1),
			Ordinal:     ord,
			DataType:    fullType,
			Nullable:    !strings.EqualFold(valStr(r, 6), "N"),
			DefaultExpr: valStrPtr(r, 7),
			Comment:     valStr(r, 8),
		})
	}

	// 主键列
	pkSQL := fmt.Sprintf(`
		SELECT cc.COLUMN_NAME
		FROM ALL_CONSTRAINTS c
		JOIN ALL_CONS_COLUMNS cc ON cc.OWNER = c.OWNER AND cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		WHERE c.OWNER = '%s' AND c.TABLE_NAME = '%s' AND c.CONSTRAINT_TYPE = 'P'
		ORDER BY cc.POSITION`, owner, tbl)
	if pkRows, err := queryAllRows(ctx, conn, pkSQL); err == nil {
		pkSet := make(map[string]bool)
		for _, r := range pkRows {
			cn := valStr(r, 0)
			if cn != "" {
				ts.PrimaryKey = append(ts.PrimaryKey, cn)
				pkSet[strings.ToUpper(cn)] = true
			}
		}
		for i := range ts.Columns {
			if pkSet[strings.ToUpper(ts.Columns[i].Name)] {
				ts.Columns[i].IsPrimaryKey = true
			}
		}
	}

	// 索引（含索引类型：NORMAL / BITMAP / NORMAL/REV 与索引表空间）
	idxSQL := fmt.Sprintf(`
		SELECT i.INDEX_NAME, i.UNIQUENESS, ic.COLUMN_NAME, COALESCE(i.INDEX_TYPE, ''), COALESCE(i.TABLESPACE_NAME, '')
		FROM ALL_INDEXES i
		JOIN ALL_IND_COLUMNS ic ON ic.INDEX_OWNER = i.OWNER AND ic.INDEX_NAME = i.INDEX_NAME
		WHERE i.TABLE_OWNER = '%s' AND i.TABLE_NAME = '%s'
		ORDER BY i.INDEX_NAME, ic.COLUMN_POSITION`, owner, tbl)
	if idxRows, err := queryAllRows(ctx, conn, idxSQL); err == nil {
		idxMap := make(map[string]*IndexDef)
		var idxOrder []string
		for _, r := range idxRows {
			in := valStr(r, 0)
			if in == "" {
				continue
			}
			ent, ok := idxMap[in]
			if !ok {
				ent = &IndexDef{
					Name:       in,
					Unique:     strings.EqualFold(valStr(r, 1), "UNIQUE"),
					Columns:    []string{},
					IndexType:  strings.TrimSpace(valStr(r, 3)),
					Tablespace: strings.TrimSpace(valStr(r, 4)),
				}
				idxMap[in] = ent
				idxOrder = append(idxOrder, in)
			}
			ent.Columns = append(ent.Columns, valStr(r, 2))
		}
		for _, k := range idxOrder {
			ts.Indexes = append(ts.Indexes, *idxMap[k])
		}
	}

	// 外键约束
	fkSQL := fmt.Sprintf(`
		SELECT c.CONSTRAINT_NAME, cc.COLUMN_NAME, rc.OWNER, rc.TABLE_NAME, rcc.COLUMN_NAME, COALESCE(c.DELETE_RULE, '')
		FROM ALL_CONSTRAINTS c
		JOIN ALL_CONS_COLUMNS cc ON cc.OWNER = c.OWNER AND cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		JOIN ALL_CONSTRAINTS rc ON rc.OWNER = c.R_OWNER AND rc.CONSTRAINT_NAME = c.R_CONSTRAINT_NAME
		JOIN ALL_CONS_COLUMNS rcc ON rcc.OWNER = rc.OWNER AND rcc.CONSTRAINT_NAME = rc.CONSTRAINT_NAME AND rcc.POSITION = cc.POSITION
		WHERE c.OWNER = '%s' AND c.TABLE_NAME = '%s' AND c.CONSTRAINT_TYPE = 'R'
		ORDER BY c.CONSTRAINT_NAME, cc.POSITION`, owner, tbl)
	if fkRows, err := queryAllRows(ctx, conn, fkSQL); err == nil {
		fkMap := make(map[string]*ForeignKeyDef)
		var fkOrder []string
		for _, r := range fkRows {
			fn := valStr(r, 0)
			ent, ok := fkMap[fn]
			if !ok {
				ent = &ForeignKeyDef{
					Name:       fn,
					Columns:    []string{},
					RefSchema:  valStr(r, 2),
					RefTable:   valStr(r, 3),
					RefColumns: []string{},
					OnDelete:   valStr(r, 5),
				}
				fkMap[fn] = ent
				fkOrder = append(fkOrder, fn)
			}
			ent.Columns = append(ent.Columns, valStr(r, 1))
			ent.RefColumns = append(ent.RefColumns, valStr(r, 4))
		}
		for _, k := range fkOrder {
			ts.ForeignKeys = append(ts.ForeignKeys, *fkMap[k])
		}
	}

	// 检查约束（排除系统自动为 NOT NULL 生成的 "COL" IS NOT NULL 伪检查项）
	chkSQL := fmt.Sprintf(`
		SELECT CONSTRAINT_NAME, SEARCH_CONDITION
		FROM ALL_CONSTRAINTS
		WHERE OWNER = '%s' AND TABLE_NAME = '%s' AND CONSTRAINT_TYPE = 'C'
		ORDER BY CONSTRAINT_NAME`, owner, tbl)
	if chkRows, err := queryAllRows(ctx, conn, chkSQL); err == nil {
		for _, r := range chkRows {
			cname := strings.TrimSpace(valStr(r, 0))
			expr := strings.TrimSpace(valStr(r, 1))
			if expr == "" {
				continue
			}
			upExpr := strings.ToUpper(expr)
			if strings.HasSuffix(upExpr, " IS NOT NULL") && !strings.Contains(upExpr, " AND ") && !strings.Contains(upExpr, " OR ") {
				continue
			}
			ts.Checks = append(ts.Checks, CheckDef{Name: cname, Expression: expr})
		}
	}

	// 分区主表元数据自省（权限受限时静默忽略）
	if isPartitioned {
		if ptRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT COALESCE(PARTITIONING_TYPE, ''), PARTITION_COUNT
			FROM ALL_PART_TABLES
			WHERE OWNER = '%s' AND TABLE_NAME = '%s'`, owner, tbl)); err == nil && len(ptRows) > 0 {
			strat := strings.ToUpper(strings.TrimSpace(valStr(ptRows[0], 0)))
			var keyCols []string
			if kcRows, kErr := queryAllRows(ctx, conn, fmt.Sprintf(`
				SELECT COLUMN_NAME
				FROM ALL_PART_KEY_COLUMNS
				WHERE OWNER = '%s' AND NAME = '%s' AND OBJECT_TYPE = 'TABLE'
				ORDER BY COLUMN_POSITION`, owner, tbl)); kErr == nil {
				for _, kr := range kcRows {
					if cn := strings.TrimSpace(valStr(kr, 0)); cn != "" {
						keyCols = append(keyCols, cn)
					}
				}
			}
			partDef := &TablePartitionDef{
				Mode:       "parent",
				Strategy:   strat,
				Expression: strings.Join(keyCols, ", "),
				Partitions: []PartitionChildDef{},
			}
			if pCnt := valInt64Ptr(ptRows[0], 1); pCnt != nil && *pCnt > 0 {
				partDef.PartitionNum = int(*pCnt)
			}
			ts.Partition = partDef
		}
	}

	return ts, nil
}

func (p oracleDMProvider) ListRoutines(ctx context.Context, conn driver.Conn, schema string) ([]RoutineInfo, error) {
	owner := escSQL(p.defaultOwner(ctx, conn, schema))
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT OBJECT_NAME, OBJECT_TYPE, STATUS, OBJECT_ID
		FROM ALL_OBJECTS
		WHERE OWNER = '%s' AND OBJECT_TYPE IN ('FUNCTION', 'PROCEDURE', 'TRIGGER')
		ORDER BY OBJECT_TYPE, OBJECT_NAME`, owner))
	if err != nil {
		// 兜底兼容精简权限或老版本
		rows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT OBJECT_NAME, OBJECT_TYPE
			FROM ALL_OBJECTS
			WHERE OWNER = '%s' AND OBJECT_TYPE IN ('FUNCTION', 'PROCEDURE', 'TRIGGER')
			ORDER BY OBJECT_TYPE, OBJECT_NAME`, owner))
		if err != nil {
			return []RoutineInfo{}, nil
		}
	}

	// 批量拉取 ALL_ARGUMENTS 参数签名（Oracle 11g~23c / 达梦 DM8 均支持，低权限失败时静默降级）
	paramMap := make(map[string][]RoutineParam)
	retMap := make(map[string]string)
	if aRows, aErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT OBJECT_NAME, POSITION, ARGUMENT_NAME, DATA_TYPE, IN_OUT
		FROM ALL_ARGUMENTS
		WHERE OWNER = '%s' AND PACKAGE_NAME IS NULL AND DATA_LEVEL = 0
		ORDER BY OBJECT_NAME, POSITION`, owner)); aErr == nil {
		for _, ar := range aRows {
			objName := strings.ToUpper(strings.TrimSpace(valStr(ar, 0)))
			pos := strings.TrimSpace(valStr(ar, 1))
			argName := strings.TrimSpace(valStr(ar, 2))
			dataType := strings.TrimSpace(valStr(ar, 3))
			inOut := strings.ToUpper(strings.TrimSpace(valStr(ar, 4)))
			if objName == "" {
				continue
			}
			if pos == "0" || argName == "" {
				if dataType != "" {
					retMap[objName] = dataType
				}
				continue
			}
			mode := "IN"
			switch inOut {
			case "OUT":
				mode = "OUT"
			case "IN/OUT", "INOUT":
				mode = "INOUT"
			}
			paramMap[objName] = append(paramMap[objName], RoutineParam{
				Name: argName,
				Type: dataType,
				Mode: mode,
			})
		}
	}

	out := make([]RoutineInfo, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 0)
		kind := KindFunction
		subKind := "scalar"
		switch strings.ToUpper(valStr(r, 1)) {
		case "PROCEDURE":
			kind = KindProcedure
			subKind = "procedure"
		case "TRIGGER":
			kind = KindTrigger
			subKind = "trigger"
		}
		status := strings.ToUpper(strings.TrimSpace(valStr(r, 2)))
		if status == "" {
			status = "VALID"
		}
		oid := strings.TrimSpace(valStr(r, 3))
		params := paramMap[strings.ToUpper(name)]
		var sig string
		if kind != KindTrigger {
			sig = formatRoutineSignature(name, params)
		}
		out = append(out, RoutineInfo{
			Schema:     owner,
			Name:       name,
			Kind:       kind,
			OID:        oid,
			Language:   "plsql",
			Status:     status,
			SubKind:    subKind,
			Params:     params,
			Signature:  sig,
			ReturnType: retMap[strings.ToUpper(name)],
		})
	}
	return out, nil
}

func (p oracleDMProvider) GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, schema, name string) (string, error) {
	owner := escSQL(p.defaultOwner(ctx, conn, schema))
	obj := escSQL(name)
	metaType := strings.ToUpper(string(kind))
	if kind == ObjectMView {
		metaType = "MATERIALIZED_VIEW"
	}
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT DBMS_METADATA.GET_DDL('%s', '%s', '%s') FROM DUAL`, metaType, obj, owner)); err == nil && len(rows) > 0 {
		if ddl := strings.TrimSpace(valStr(rows[0], 0)); ddl != "" {
			return ddl, nil
		}
	}
	if kind == ObjectView {
		if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT TEXT FROM ALL_VIEWS WHERE OWNER = '%s' AND VIEW_NAME = '%s'`, owner, obj)); err == nil && len(rows) > 0 {
			return fmt.Sprintf("CREATE OR REPLACE VIEW %s.%s AS\n%s", owner, name, valStr(rows[0], 0)), nil
		}
	}
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT TEXT FROM ALL_SOURCE WHERE OWNER = '%s' AND NAME = '%s' AND TYPE = '%s' ORDER BY LINE`, owner, obj, metaType)); err == nil && len(rows) > 0 {
		var sb strings.Builder
		for _, r := range rows {
			sb.WriteString(valStr(r, 0))
		}
		if s := strings.TrimSpace(sb.String()); s != "" {
			if !strings.HasPrefix(strings.ToUpper(s), "CREATE") {
				s = "CREATE OR REPLACE " + s
			}
			return s, nil
		}
	}
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT TEXT FROM ALL_SOURCE WHERE OWNER = '%s' AND NAME = '%s' ORDER BY LINE`, owner, obj)); err == nil && len(rows) > 0 {
		var sb strings.Builder
		for _, r := range rows {
			sb.WriteString(valStr(r, 0))
		}
		if s := strings.TrimSpace(sb.String()); s != "" {
			if !strings.HasPrefix(strings.ToUpper(s), "CREATE") {
				s = "CREATE OR REPLACE " + s
			}
			return s, nil
		}
	}
	return "", core.NewError(core.CodeNotFound, fmt.Sprintf("未能读取对象 %s.%s 源码", owner, name), nil)
}

func formatOracleColType(base string, length, prec, scale *int64) string {
	up := strings.ToUpper(strings.TrimSpace(base))
	switch {
	case (up == "VARCHAR2" || up == "NVARCHAR2" || up == "VARCHAR" || up == "CHAR" || up == "NCHAR" || up == "RAW") && length != nil && *length > 0:
		return fmt.Sprintf("%s(%d)", up, *length)
	case (up == "NUMBER" || up == "DECIMAL" || up == "NUMERIC") && prec != nil && *prec > 0:
		if scale != nil && *scale > 0 {
			return fmt.Sprintf("%s(%d,%d)", up, *prec, *scale)
		}
		return fmt.Sprintf("%s(%d)", up, *prec)
	default:
		return up
	}
}
