package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

type mssqlProvider struct{}

func (mssqlProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT name, COALESCE(collation_name, ''), COALESCE(SUSER_SNAME(owner_sid), '')
		FROM sys.databases
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, DatabaseInfo{
				Name:      name,
				Collation: valStr(r, 1),
				Owner:     valStr(r, 2),
			})
		}
	}
	return out, nil
}

func (mssqlProvider) ListSchemas(ctx context.Context, conn driver.Conn) ([]SchemaInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT s.name, COALESCE(USER_NAME(s.principal_id), '')
		FROM sys.schemas s
		WHERE s.name NOT IN (
			'db_accessadmin','db_backupoperator','db_datareader','db_datawriter',
			'db_ddladmin','db_denydatareader','db_denydatawriter','db_owner',
			'db_securityadmin','guest','INFORMATION_SCHEMA','sys'
		)
		ORDER BY CASE WHEN s.name = 'dbo' THEN 0 ELSE 1 END, s.name
	`)
	if err != nil {
		return nil, err
	}
	out := make([]SchemaInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, SchemaInfo{Name: name, Owner: valStr(r, 1)})
		}
	}
	return out, nil
}

func (mssqlProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	sch := strings.TrimSpace(schema)
	if sch == "" {
		sch = "dbo"
	}
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT s.name, o.name, RTRIM(o.type),
		       COALESCE(CAST(ep.value AS NVARCHAR(MAX)), N''),
		       ps.est_rows
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		LEFT JOIN sys.extended_properties ep
		  ON ep.major_id = o.object_id AND ep.minor_id = 0 AND ep.name = 'MS_Description'
		LEFT JOIN (
		  SELECT object_id, SUM(row_count) AS est_rows
		  FROM sys.dm_db_partition_stats
		  WHERE index_id IN (0, 1)
		  GROUP BY object_id
		) ps ON ps.object_id = o.object_id
		WHERE s.name = N'%s' AND o.type IN ('U', 'V') AND o.is_ms_shipped = 0
		ORDER BY o.name
	`, escSQL(sch)))
	if err != nil {
		return nil, err
	}
	out := make([]TableSummary, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 1)
		if name == "" {
			continue
		}
		kind := KindTable
		if strings.EqualFold(strings.TrimSpace(valStr(r, 2)), "V") {
			kind = KindView
		}
		var estRows *int64
		if kind == KindTable && len(r) > 4 {
			estRows = valInt64Ptr(r, 4)
		}
		out = append(out, TableSummary{
			Schema:        valStr(r, 0),
			Name:          name,
			Kind:          kind,
			Comment:       valStr(r, 3),
			EstimatedRows: estRows,
		})
	}
	return out, nil
}

func (mssqlProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, core.NewError(core.CodeBadRequest, "表名不能为空", nil)
	}
	sch := strings.TrimSpace(schema)
	if sch == "" {
		sch = "dbo"
	}
	objExpr := fmt.Sprintf("OBJECT_ID(N'[%s].[%s]')", escSQL(strings.ReplaceAll(sch, "]", "]]")), escSQL(strings.ReplaceAll(table, "]", "]]")))

	// 1. 表元信息与注释
	tRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT RTRIM(o.type), COALESCE(CAST(ep.value AS NVARCHAR(MAX)), N'')
		FROM sys.objects o
		LEFT JOIN sys.extended_properties ep
		  ON ep.major_id = o.object_id AND ep.minor_id = 0 AND ep.name = 'MS_Description'
		WHERE o.object_id = %s
	`, objExpr))
	if err != nil {
		return nil, err
	}
	if len(tRows) == 0 {
		return nil, core.NewError(core.CodeNotFound, "表不存在: "+sch+"."+table, nil)
	}
	kind := KindTable
	if strings.EqualFold(strings.TrimSpace(valStr(tRows[0], 0)), "V") {
		kind = KindView
	}
	ts := initEmptyTableSchema(sch, table, kind)
	ts.Comment = valStr(tRows[0], 1)

	// 2. 列定义（含精确类型长度/精度/自增/默认约束/列注释）
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.name, c.column_id, t.name, c.max_length, c.precision, c.scale,
		       c.is_nullable,
		       CASE WHEN ic.object_id IS NULL THEN 0 ELSE 1 END,
		       dc.definition,
		       COALESCE(CAST(ep.value AS NVARCHAR(MAX)), N''),
		       COALESCE(c.collation_name, N'')
		FROM sys.columns c
		JOIN sys.types t ON c.user_type_id = t.user_type_id
		LEFT JOIN sys.identity_columns ic ON ic.object_id = c.object_id AND ic.column_id = c.column_id
		LEFT JOIN sys.default_constraints dc ON dc.parent_object_id = c.object_id AND dc.parent_column_id = c.column_id
		LEFT JOIN sys.extended_properties ep ON ep.major_id = c.object_id AND ep.minor_id = c.column_id AND ep.name = 'MS_Description'
		WHERE c.object_id = %s
		ORDER BY c.column_id
	`, objExpr))
	if err != nil {
		return nil, err
	}

	for _, r := range colRows {
		ord := 0
		if p := valInt64Ptr(r, 1); p != nil {
			ord = int(*p)
		}
		maxLen := int64(0)
		if p := valInt64Ptr(r, 3); p != nil {
			maxLen = *p
		}
		prec := int64(0)
		if p := valInt64Ptr(r, 4); p != nil {
			prec = *p
		}
		scale := int64(0)
		if p := valInt64Ptr(r, 5); p != nil {
			scale = *p
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:          valStr(r, 0),
			Ordinal:       ord,
			DataType:      formatTSQLType(valStr(r, 2), maxLen, prec, scale),
			Nullable:      valBool(r, 6),
			AutoIncrement: valBool(r, 7),
			DefaultExpr:   valStrPtr(r, 8),
			Comment:       valStr(r, 9),
			Collation:     valStr(r, 10),
		})
	}

	// 3. 索引与主键（含索引类型及筛选索引 filter_definition）
	idxRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT i.name, i.is_unique, i.is_primary_key, i.type_desc, c.name, COALESCE(i.filter_definition, '')
		FROM sys.indexes i
		JOIN sys.index_columns ic ON i.object_id = ic.object_id AND i.index_id = ic.index_id
		JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
		WHERE i.object_id = %s AND i.name IS NOT NULL
		  AND ic.key_ordinal > 0 AND ic.is_included_column = 0
		ORDER BY i.index_id, ic.key_ordinal
	`, objExpr))
	if err == nil {
		pkSet := make(map[string]bool)
		idxOrder := make([]string, 0)
		idxMap := make(map[string]*IndexDef)
		for _, r := range idxRows {
			idxName := valStr(r, 0)
			colName := valStr(r, 4)
			isPK := valBool(r, 2)
			if isPK {
				ts.PrimaryKey = append(ts.PrimaryKey, colName)
				pkSet[colName] = true
				continue
			}
			entry, ok := idxMap[idxName]
			if !ok {
				entry = &IndexDef{
					Name:      idxName,
					Columns:   []string{},
					Unique:    valBool(r, 1),
					Primary:   false,
					IndexType: valStr(r, 3),
					Where:     strings.TrimSpace(valStr(r, 5)),
				}
				idxMap[idxName] = entry
				idxOrder = append(idxOrder, idxName)
			}
			entry.Columns = append(entry.Columns, colName)
		}
		for i := range ts.Columns {
			if pkSet[ts.Columns[i].Name] {
				ts.Columns[i].IsPrimaryKey = true
			}
		}
		for _, name := range idxOrder {
			ts.Indexes = append(ts.Indexes, *idxMap[name])
		}
	}

	// 4. 外键约束
	fkRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT fk.name, pc.name,
		       OBJECT_SCHEMA_NAME(fk.referenced_object_id),
		       OBJECT_NAME(fk.referenced_object_id),
		       rc.name,
		       fk.delete_referential_action_desc,
		       fk.update_referential_action_desc
		FROM sys.foreign_keys fk
		JOIN sys.foreign_key_columns fkc ON fk.object_id = fkc.constraint_object_id
		JOIN sys.columns pc ON pc.object_id = fkc.parent_object_id AND pc.column_id = fkc.parent_column_id
		JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
		WHERE fk.parent_object_id = %s
		ORDER BY fk.name, fkc.constraint_column_id
	`, objExpr))
	if err == nil {
		fkOrder := make([]string, 0)
		fkMap := make(map[string]*ForeignKeyDef)
		for _, r := range fkRows {
			name := valStr(r, 0)
			fk, ok := fkMap[name]
			if !ok {
				fk = &ForeignKeyDef{
					Name:       name,
					Columns:    []string{},
					RefSchema:  valStr(r, 2),
					RefTable:   valStr(r, 3),
					RefColumns: []string{},
					OnDelete:   strings.ReplaceAll(valStr(r, 5), "_", " "),
					OnUpdate:   strings.ReplaceAll(valStr(r, 6), "_", " "),
				}
				fkMap[name] = fk
				fkOrder = append(fkOrder, name)
			}
			fk.Columns = append(fk.Columns, valStr(r, 1))
			fk.RefColumns = append(fk.RefColumns, valStr(r, 4))
		}
		for _, name := range fkOrder {
			ts.ForeignKeys = append(ts.ForeignKeys, *fkMap[name])
		}
	}

	// 5. CHECK 约束
	if ckRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT name, definition FROM sys.check_constraints WHERE parent_object_id = %s ORDER BY name
	`, objExpr)); err == nil {
		for _, r := range ckRows {
			if name := valStr(r, 0); name != "" {
				ts.Checks = append(ts.Checks, CheckDef{Name: name, Expression: valStr(r, 1)})
			}
		}
	}

	// 6. 触发器
	if trigRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT tr.name, COALESCE(m.definition, N'')
		FROM sys.triggers tr
		LEFT JOIN sys.sql_modules m ON m.object_id = tr.object_id
		WHERE tr.parent_id = %s
		ORDER BY tr.name
	`, objExpr)); err == nil {
		for _, r := range trigRows {
			if name := valStr(r, 0); name != "" {
				ts.Triggers = append(ts.Triggers, TriggerDef{Name: name, SQL: valStr(r, 1)})
			}
		}
	}

	return ts, nil
}

func formatTSQLType(typeName string, maxLen, prec, scale int64) string {
	lower := strings.ToLower(strings.TrimSpace(typeName))
	switch lower {
	case "nvarchar", "nchar":
		if maxLen < 0 {
			return lower + "(max)"
		}
		return fmt.Sprintf("%s(%d)", lower, maxLen/2)
	case "varchar", "char", "varbinary", "binary":
		if maxLen < 0 {
			return lower + "(max)"
		}
		return fmt.Sprintf("%s(%d)", lower, maxLen)
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", lower, prec, scale)
	case "datetime2", "datetimeoffset", "time":
		return fmt.Sprintf("%s(%d)", lower, scale)
	default:
		return lower
	}
}

func (mssqlProvider) ListRoutines(ctx context.Context, conn driver.Conn, schema string) ([]RoutineInfo, error) {
	sch := strings.TrimSpace(schema)
	if sch == "" {
		sch = "dbo"
	}
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT s.name, o.name, RTRIM(o.type), o.object_id
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		WHERE s.name = N'%s' AND o.type IN ('P', 'FN', 'IF', 'TF', 'TR') AND o.is_ms_shipped = 0
		ORDER BY o.name
	`, escSQL(sch)))
	if err != nil {
		return nil, err
	}
	paramMap := make(map[string][]RoutineParam)
	retMap := make(map[string]string)
	if pRows, pErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT o.object_id, p.parameter_id, p.name, TYPE_NAME(p.user_type_id), p.is_output
		FROM sys.parameters p
		JOIN sys.objects o ON o.object_id = p.object_id
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		WHERE s.name = N'%s' AND o.is_ms_shipped = 0
		ORDER BY o.object_id, p.parameter_id
	`, escSQL(sch))); pErr == nil {
		for _, pr := range pRows {
			oid := valStr(pr, 0)
			pid := valStr(pr, 1)
			pName := strings.TrimSpace(valStr(pr, 2))
			pType := strings.TrimSpace(valStr(pr, 3))
			if pid == "0" || pName == "" {
				if pType != "" {
					retMap[oid] = pType
				}
				continue
			}
			mode := "IN"
			if valBool(pr, 4) {
				mode = "OUT"
			}
			paramMap[oid] = append(paramMap[oid], RoutineParam{
				Name: pName,
				Type: pType,
				Mode: mode,
			})
		}
	}

	out := make([]RoutineInfo, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 1)
		if name == "" {
			continue
		}
		var kind RoutineKind
		subKind := "scalar"
		switch strings.TrimSpace(valStr(r, 2)) {
		case "P":
			kind = KindProcedure
			subKind = "procedure"
		case "TR":
			kind = KindTrigger
			subKind = "trigger"
		case "IF", "TF":
			kind = KindFunction
			subKind = "table"
		default:
			kind = KindFunction
			subKind = "scalar"
		}
		oid := valStr(r, 3)
		params := paramMap[oid]
		var sig string
		if kind != KindTrigger {
			sig = formatRoutineSignature(name, params)
		}
		out = append(out, RoutineInfo{
			Schema:     valStr(r, 0),
			Name:       name,
			Kind:       kind,
			OID:        oid,
			Language:   "tsql",
			Status:     "VALID",
			SubKind:    subKind,
			Params:     params,
			Signature:  sig,
			ReturnType: retMap[oid],
		})
	}
	return out, nil
}

func (mssqlProvider) GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, schema, name string) (string, error) {
	sch := strings.TrimSpace(schema)
	if sch == "" {
		sch = "dbo"
	}
	objExpr := fmt.Sprintf("OBJECT_ID(N'[%s].[%s]')", escSQL(strings.ReplaceAll(sch, "]", "]]")), escSQL(strings.ReplaceAll(name, "]", "]]")))
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf("SELECT OBJECT_DEFINITION(%s)", objExpr))
	if err != nil {
		return "", err
	}
	if len(rows) == 0 || rows[0][0].IsNull() {
		return "", core.NewError(core.CodeNotFound, "对象不存在或无源码定义: "+name, nil)
	}
	return valStr(rows[0], 0), nil
}
