package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
)

type mysqlProvider struct{}

func (mysqlProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME
		FROM information_schema.SCHEMATA
		ORDER BY SCHEMA_NAME
	`)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 0)
		if name == "" {
			continue
		}
		out = append(out, DatabaseInfo{
			Name:      name,
			Charset:   valStr(r, 1),
			Collation: valStr(r, 2),
		})
	}
	return out, nil
}

func (mysqlProvider) ListSchemas(_ context.Context, _ driver.Conn) ([]SchemaInfo, error) {
	// MySQL 族中库即模式，无独立 schema 层级
	return []SchemaInfo{}, nil
}

func (mysqlProvider) ListTablespaces(ctx context.Context, conn driver.Conn) ([]TablespaceInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT DISTINCT TABLESPACE_NAME
		FROM information_schema.FILES
		WHERE TABLESPACE_NAME IS NOT NULL
		  AND TABLESPACE_NAME <> ''
		  AND TABLESPACE_NAME NOT LIKE 'innodb_%'
		ORDER BY TABLESPACE_NAME
	`)
	if err != nil {
		return []TablespaceInfo{}, nil
	}
	out := make([]TablespaceInfo, 0, len(rows))
	for _, r := range rows {
		if name := strings.TrimSpace(valStr(r, 0)); name != "" {
			out = append(out, TablespaceInfo{Name: name})
		}
	}
	return out, nil
}

func (mysqlProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	dbExpr := "DATABASE()"
	if strings.TrimSpace(schema) != "" {
		dbExpr = "'" + escSQL(schema) + "'"
	}
	// 使用 BINARY 精确比较库名，防止 Linux 大小写敏感实例误混同名库
	sql := fmt.Sprintf(`
		SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, COALESCE(TABLE_COMMENT, ''), TABLE_ROWS, COALESCE(ENGINE, '')
		FROM information_schema.TABLES
		WHERE BINARY TABLE_SCHEMA = %s
		ORDER BY TABLE_NAME
	`, dbExpr)
	rows, err := queryAllRows(ctx, conn, sql)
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
		if strings.Contains(strings.ToUpper(valStr(r, 2)), "VIEW") {
			kind = KindView
		}
		out = append(out, TableSummary{
			Schema:        valStr(r, 0),
			Name:          name,
			Kind:          kind,
			Comment:       valStr(r, 3),
			EstimatedRows: valInt64Ptr(r, 4),
			Engine:        valStr(r, 5),
		})
	}
	return out, nil
}

func (mysqlProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, core.NewError(core.CodeBadRequest, "表名不能为空", nil)
	}
	dbExpr := "DATABASE()"
	if strings.TrimSpace(schema) != "" {
		dbExpr = "'" + escSQL(schema) + "'"
	}
	escTable := escSQL(table)

	// 1. 表基本信息（优先精确大小写匹配，未命中时再做忽略大小写回退，兼容手敲小写补全驼峰表列）
	tRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TABLE_SCHEMA, TABLE_TYPE, COALESCE(ENGINE, ''), COALESCE(TABLE_COLLATION, ''), COALESCE(TABLE_COMMENT, ''), TABLE_NAME
		FROM information_schema.TABLES
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME = '%s'
	`, dbExpr, escTable))
	if err != nil {
		return nil, err
	}
	if len(tRows) == 0 {
		tRows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT TABLE_SCHEMA, TABLE_TYPE, COALESCE(ENGINE, ''), COALESCE(TABLE_COLLATION, ''), COALESCE(TABLE_COMMENT, ''), TABLE_NAME
			FROM information_schema.TABLES
			WHERE BINARY TABLE_SCHEMA = %s AND LOWER(TABLE_NAME) = LOWER('%s')
			LIMIT 1
		`, dbExpr, escTable))
		if err != nil {
			return nil, err
		}
		if len(tRows) > 0 {
			if realName := valStr(tRows[0], 5); realName != "" {
				table = realName
				escTable = escSQL(table)
			}
		}
	}
	if len(tRows) == 0 {
		return nil, core.NewError(core.CodeNotFound, "表不存在: "+table, nil)
	}

	resolvedSchema := valStr(tRows[0], 0)
	kind := KindTable
	if strings.Contains(strings.ToUpper(valStr(tRows[0], 1)), "VIEW") {
		kind = KindView
	}
	ts := initEmptyTableSchema(resolvedSchema, table, kind)
	ts.Engine = valStr(tRows[0], 2)
	ts.Collation = valStr(tRows[0], 3)
	if idx := strings.IndexByte(ts.Collation, '_'); idx > 0 {
		ts.Charset = ts.Collation[:idx]
	}
	ts.Comment = valStr(tRows[0], 4)

	// 2. 列定义（直接来自 information_schema.COLUMNS，兼顾 MySQL 5.7.6+/8+ 生成列表达式并自动兼容老版本）
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT COLUMN_NAME, ORDINAL_POSITION, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT,
		       EXTRA, COLUMN_KEY, COALESCE(COLUMN_COMMENT, ''),
		       COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, ''),
		       COALESCE(GENERATION_EXPRESSION, '')
		FROM information_schema.COLUMNS
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME = '%s'
		ORDER BY ORDINAL_POSITION
	`, dbExpr, escTable))
	if err != nil {
		colRows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT COLUMN_NAME, ORDINAL_POSITION, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT,
			       EXTRA, COLUMN_KEY, COALESCE(COLUMN_COMMENT, ''),
			       COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, '')
			FROM information_schema.COLUMNS
			WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME = '%s'
			ORDER BY ORDINAL_POSITION
		`, dbExpr, escTable))
		if err != nil {
			return nil, err
		}
	}
	pkSet := make(map[string]bool)
	for _, r := range colRows {
		name := valStr(r, 0)
		ord := 0
		if p := valInt64Ptr(r, 1); p != nil {
			ord = int(*p)
		}
		isPK := strings.EqualFold(valStr(r, 6), "PRI")
		if isPK {
			pkSet[name] = true
		}
		extra := valStr(r, 5)
		extraUp := strings.ToUpper(extra)
		genExpr := ""
		if len(r) > 10 {
			genExpr = strings.TrimSpace(valStr(r, 10))
		}
		defPtr := valStrPtr(r, 4)
		genStored := false
		if genExpr != "" || strings.Contains(extraUp, "GENERATED") {
			genStored = strings.Contains(extraUp, "STORED")
			defPtr = nil
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:            name,
			Ordinal:         ord,
			DataType:        valStr(r, 2),
			Nullable:        strings.EqualFold(valStr(r, 3), "YES"),
			DefaultExpr:     defPtr,
			AutoIncrement:   strings.Contains(strings.ToLower(extra), "auto_increment"),
			IsPrimaryKey:    isPK,
			GeneratedExpr:   genExpr,
			GeneratedStored: genStored,
			Comment:         valStr(r, 7),
			Charset:         valStr(r, 8),
			Collation:       valStr(r, 9),
		})
	}

	// 3. 索引与主键列序（按 SEQ_IN_INDEX 精确还原复合主键顺序，含索引类型与索引注释）
	idxRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT INDEX_NAME, COLUMN_NAME, NON_UNIQUE, COALESCE(INDEX_TYPE, ''), COALESCE(INDEX_COMMENT, '')
		FROM information_schema.STATISTICS
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME = '%s'
		ORDER BY INDEX_NAME, SEQ_IN_INDEX
	`, dbExpr, escTable))
	if err == nil {
		idxOrder := make([]string, 0)
		idxMap := make(map[string]*IndexDef)
		for _, r := range idxRows {
			idxName := valStr(r, 0)
			colName := valStr(r, 1)
			if idxName == "" || colName == "" {
				continue
			}
			isPrimary := strings.EqualFold(idxName, "PRIMARY")
			if isPrimary {
				ts.PrimaryKey = append(ts.PrimaryKey, colName)
			}
			entry, ok := idxMap[idxName]
			if !ok {
				entry = &IndexDef{
					Name:      idxName,
					Columns:   []string{},
					Unique:    !valBool(r, 2),
					Primary:   isPrimary,
					IndexType: valStr(r, 3),
					Comment:   strings.TrimSpace(valStr(r, 4)),
				}
				idxMap[idxName] = entry
				idxOrder = append(idxOrder, idxName)
			}
			entry.Columns = append(entry.Columns, colName)
		}
		for _, name := range idxOrder {
			if !idxMap[name].Primary {
				ts.Indexes = append(ts.Indexes, *idxMap[name])
			}
		}
	}
	if len(ts.PrimaryKey) == 0 && len(pkSet) > 0 {
		for _, col := range ts.Columns {
			if pkSet[col.Name] {
				ts.PrimaryKey = append(ts.PrimaryKey, col.Name)
			}
		}
	}

	// 4. 外键约束
	fkRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT kcu.CONSTRAINT_NAME, kcu.COLUMN_NAME, kcu.REFERENCED_TABLE_SCHEMA,
		       kcu.REFERENCED_TABLE_NAME, kcu.REFERENCED_COLUMN_NAME,
		       COALESCE(rc.DELETE_RULE, ''), COALESCE(rc.UPDATE_RULE, '')
		FROM information_schema.KEY_COLUMN_USAGE kcu
		LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
		  ON rc.CONSTRAINT_SCHEMA = kcu.TABLE_SCHEMA
		 AND rc.TABLE_NAME = kcu.TABLE_NAME
		 AND rc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
		WHERE BINARY kcu.TABLE_SCHEMA = %s
		  AND BINARY kcu.TABLE_NAME = '%s'
		  AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY kcu.CONSTRAINT_NAME, kcu.ORDINAL_POSITION
	`, dbExpr, escTable))
	if err == nil {
		fkOrder := make([]string, 0)
		fkMap := make(map[string]*ForeignKeyDef)
		for _, r := range fkRows {
			name := valStr(r, 0)
			if name == "" {
				continue
			}
			fk, ok := fkMap[name]
			if !ok {
				fk = &ForeignKeyDef{
					Name:       name,
					Columns:    []string{},
					RefSchema:  valStr(r, 2),
					RefTable:   valStr(r, 3),
					RefColumns: []string{},
					OnDelete:   valStr(r, 5),
					OnUpdate:   valStr(r, 6),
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

	// 5. CHECK 约束（MySQL 8.0.16+，老版本不支持该视图时静默降级）
	if ckRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT tc.CONSTRAINT_NAME, cc.CHECK_CLAUSE
		FROM information_schema.TABLE_CONSTRAINTS tc
		JOIN information_schema.CHECK_CONSTRAINTS cc
		  ON cc.CONSTRAINT_SCHEMA = tc.CONSTRAINT_SCHEMA
		 AND cc.CONSTRAINT_NAME = tc.CONSTRAINT_NAME
		WHERE BINARY tc.TABLE_SCHEMA = %s AND BINARY tc.TABLE_NAME = '%s'
		  AND tc.CONSTRAINT_TYPE = 'CHECK'
		ORDER BY tc.CONSTRAINT_NAME
	`, dbExpr, escTable)); err == nil {
		for _, r := range ckRows {
			if name := valStr(r, 0); name != "" {
				ts.Checks = append(ts.Checks, CheckDef{
					Name:       name,
					Expression: valStr(r, 1),
				})
			}
		}
	}

	// 6. 触发器
	if trigRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TRIGGER_NAME, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT
		FROM information_schema.TRIGGERS
		WHERE BINARY EVENT_OBJECT_SCHEMA = %s AND BINARY EVENT_OBJECT_TABLE = '%s'
		ORDER BY TRIGGER_NAME
	`, dbExpr, escTable)); err == nil {
		for _, r := range trigRows {
			if name := valStr(r, 0); name != "" {
				ts.Triggers = append(ts.Triggers, TriggerDef{
					Name:   name,
					Timing: valStr(r, 1),
					Event:  valStr(r, 2),
					SQL:    valStr(r, 3),
				})
			}
		}
	}

	// 7. 分区信息（information_schema.PARTITIONS，无分区或权限不足时静默跳过）
	if partRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT COALESCE(PARTITION_METHOD, ''),
		       COALESCE(PARTITION_EXPRESSION, ''),
		       COALESCE(PARTITION_NAME, ''),
		       COALESCE(PARTITION_DESCRIPTION, '')
		FROM information_schema.PARTITIONS
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME = '%s'
		  AND PARTITION_NAME IS NOT NULL
		ORDER BY PARTITION_ORDINAL_POSITION
	`, dbExpr, escTable)); err == nil && len(partRows) > 0 {
		method := strings.ToUpper(strings.TrimSpace(valStr(partRows[0], 0)))
		expr := strings.TrimSpace(valStr(partRows[0], 1))
		if method != "" {
			partDef := &TablePartitionDef{
				Mode:       "parent",
				Strategy:   method,
				Expression: expr,
				Partitions: make([]PartitionChildDef, 0, len(partRows)),
			}
			for _, pr := range partRows {
				pName := strings.TrimSpace(valStr(pr, 2))
				pDesc := strings.TrimSpace(valStr(pr, 3))
				if pName == "" {
					continue
				}
				child := PartitionChildDef{
					Name:      pName,
					BoundExpr: pDesc,
					Existing:  true,
				}
				switch {
				case strings.HasPrefix(method, "RANGE"):
					child.BoundKind = "range"
					child.RangeTo = pDesc
				case strings.HasPrefix(method, "LIST"):
					child.BoundKind = "list"
					child.ListValues = pDesc
				default:
					child.BoundKind = "hash"
				}
				partDef.Partitions = append(partDef.Partitions, child)
			}
			if strings.Contains(method, "HASH") || strings.Contains(method, "KEY") {
				partDef.PartitionNum = len(partDef.Partitions)
			}
			ts.Partition = partDef
		}
	}

	return ts, nil
}

func (mysqlProvider) ListRoutines(ctx context.Context, conn driver.Conn, schema string) ([]RoutineInfo, error) {
	dbExpr := "DATABASE()"
	if strings.TrimSpace(schema) != "" {
		dbExpr = "'" + escSQL(schema) + "'"
	}
	out := make([]RoutineInfo, 0)
	// 先容错拉取参数表，用于组装存储过程/自定义函数完整调用签名
	paramMap := make(map[string][]RoutineParam)
	if pRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT SPECIFIC_NAME, PARAMETER_MODE, PARAMETER_NAME, DTD_IDENTIFIER
		FROM information_schema.PARAMETERS
		WHERE BINARY SPECIFIC_SCHEMA = %s AND ORDINAL_POSITION > 0
		ORDER BY SPECIFIC_NAME, ORDINAL_POSITION
	`, dbExpr)); err == nil {
		for _, r := range pRows {
			spec := strings.ToLower(valStr(r, 0))
			if spec == "" {
				continue
			}
			pName := strings.TrimSpace(valStr(r, 2))
			if pName == "" {
				pName = fmt.Sprintf("arg%d", len(paramMap[spec])+1)
			}
			paramMap[spec] = append(paramMap[spec], RoutineParam{
				Name: pName,
				Mode: strings.TrimSpace(valStr(r, 1)),
				Type: strings.TrimSpace(valStr(r, 3)),
			})
		}
	}

	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT ROUTINE_SCHEMA, ROUTINE_NAME, ROUTINE_TYPE, DTD_IDENTIFIER, ROUTINE_COMMENT
		FROM information_schema.ROUTINES
		WHERE BINARY ROUTINE_SCHEMA = %s
		ORDER BY ROUTINE_NAME
	`, dbExpr)); err == nil {
		for _, r := range rows {
			name := valStr(r, 1)
			if name == "" {
				continue
			}
			kind := KindFunction
			subKind := "scalar"
			if strings.EqualFold(valStr(r, 2), "PROCEDURE") {
				kind = KindProcedure
				subKind = "procedure"
			}
			params := paramMap[strings.ToLower(name)]
			out = append(out, RoutineInfo{
				Schema:       valStr(r, 0),
				Name:         name,
				Kind:         kind,
				SpecificName: name,
				Language:     "sql",
				Status:       "VALID",
				SubKind:      subKind,
				Params:       params,
				Signature:    formatRoutineSignature(name, params),
				ReturnType:   strings.TrimSpace(valStr(r, 3)),
				Comment:      strings.TrimSpace(valStr(r, 4)),
			})
		}
	}
	if rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TRIGGER_SCHEMA, TRIGGER_NAME
		FROM information_schema.TRIGGERS
		WHERE BINARY TRIGGER_SCHEMA = %s
		ORDER BY TRIGGER_NAME
	`, dbExpr)); err == nil {
		for _, r := range rows {
			if name := valStr(r, 1); name != "" {
				out = append(out, RoutineInfo{Schema: valStr(r, 0), Name: name, Kind: KindTrigger})
			}
		}
	}
	return out, nil
}

func (mysqlProvider) GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, schema, name string) (string, error) {
	qualified := dialect.QuoteQualified(schema, name, "", conn.Dialect(), core.QuoteAlways)
	var showSQL string
	colIdx := 1
	switch kind {
	case ObjectTable:
		showSQL = "SHOW CREATE TABLE " + qualified
		colIdx = 1
	case ObjectView:
		showSQL = "SHOW CREATE VIEW " + qualified
		colIdx = 1
	case ObjectFunction:
		showSQL = "SHOW CREATE FUNCTION " + qualified
		colIdx = 2
	case ObjectProcedure:
		showSQL = "SHOW CREATE PROCEDURE " + qualified
		colIdx = 2
	case ObjectTrigger:
		showSQL = "SHOW CREATE TRIGGER " + qualified
		colIdx = 2
	default:
		return "", core.NewError(core.CodeUnsupported, "MySQL 不支持查看该对象源码: "+string(kind), nil)
	}

	rows, err := queryAllRows(ctx, conn, showSQL)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 || colIdx >= len(rows[0]) {
		return "", core.NewError(core.CodeNotFound, "对象不存在或无权限查看源码: "+name, nil)
	}
	return valStr(rows[0], colIdx), nil
}
