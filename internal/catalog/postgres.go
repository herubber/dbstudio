package catalog

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

type postgresProvider struct{}

// kingbaseCharSuffixRe 剥离 KingbaseES format_type 附带的 `char`/`byte` 长度单位（如 character varying(50 char)）
var kingbaseCharSuffixRe = regexp.MustCompile(`(?i)\((\d+)\s+(?:char|byte)\)`)

// normalizePGFormatType 归一化 PG 与 KingbaseES 的 format_type 输出
func normalizePGFormatType(raw string) string {
	return kingbaseCharSuffixRe.ReplaceAllString(strings.TrimSpace(raw), "($1)")
}

func pgServerVersionNum(ctx context.Context, conn driver.Conn) int {
	rows, err := queryAllRows(ctx, conn, "SELECT current_setting('server_version_num')")
	if err != nil || len(rows) == 0 {
		return 100000
	}
	n, err := strconv.Atoi(strings.TrimSpace(valStr(rows[0], 0)))
	if err != nil {
		return 100000
	}
	return n
}

func (postgresProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT d.datname,
		       pg_encoding_to_char(d.encoding),
		       d.datcollate,
		       pg_get_userbyid(d.datdba),
		       COALESCE(shobj_description(d.oid, 'pg_database'), '')
		FROM pg_catalog.pg_database d
		WHERE NOT d.datistemplate
		ORDER BY d.datname
	`)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, DatabaseInfo{
				Name:      name,
				Charset:   valStr(r, 1),
				Collation: valStr(r, 2),
				Owner:     valStr(r, 3),
				Comment:   valStr(r, 4),
			})
		}
	}
	return out, nil
}

func (postgresProvider) ListSchemas(ctx context.Context, conn driver.Conn) ([]SchemaInfo, error) {
	// 排除 PG 及 KingbaseES/openGauss 系统模式
	rows, err := queryAllRows(ctx, conn, `
		SELECT n.nspname,
		       pg_get_userbyid(n.nspowner),
		       COALESCE(obj_description(n.oid, 'pg_namespace'), '')
		FROM pg_catalog.pg_namespace n
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast', 'sys', 'sys_catalog', 'sysmac', 'sysaudit', 'dbms_output', 'utl_file')
		  AND n.nspname NOT LIKE 'pg\_temp%'
		  AND n.nspname NOT LIKE 'pg\_toast%'
		  AND n.nspname NOT LIKE 'sys\_%'
		  AND n.nspname NOT LIKE 'xlog\_%'
		ORDER BY CASE WHEN n.nspname = 'public' THEN 0 ELSE 1 END, n.nspname
	`)
	if err != nil {
		return nil, err
	}
	out := make([]SchemaInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, SchemaInfo{
				Name:    name,
				Owner:   valStr(r, 1),
				Comment: valStr(r, 2),
			})
		}
	}
	return out, nil
}

func (postgresProvider) ListTablespaces(ctx context.Context, conn driver.Conn) ([]TablespaceInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT spcname,
		       COALESCE(pg_catalog.pg_get_userbyid(spcowner), ''),
		       COALESCE(pg_catalog.pg_tablespace_location(oid), ''),
		       COALESCE(pg_catalog.shobj_description(oid, 'pg_tablespace'), '')
		FROM pg_catalog.pg_tablespace
		WHERE spcname <> 'pg_global'
		ORDER BY CASE WHEN spcname = 'pg_default' THEN 0 ELSE 1 END, spcname
	`)
	if err != nil {
		// 降级兼容受限权限账号或旧版 PG/Kingbase
		rows, err = queryAllRows(ctx, conn, `
			SELECT spcname
			FROM pg_catalog.pg_tablespace
			WHERE spcname <> 'pg_global'
			ORDER BY CASE WHEN spcname = 'pg_default' THEN 0 ELSE 1 END, spcname
		`)
		if err != nil {
			return []TablespaceInfo{}, nil
		}
	}
	out := make([]TablespaceInfo, 0, len(rows))
	for _, r := range rows {
		name := strings.TrimSpace(valStr(r, 0))
		if name == "" {
			continue
		}
		out = append(out, TablespaceInfo{
			Name:     name,
			Owner:    strings.TrimSpace(valStr(r, 1)),
			Location: strings.TrimSpace(valStr(r, 2)),
			Comment:  strings.TrimSpace(valStr(r, 3)),
		})
	}
	return out, nil
}

func (postgresProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}
	verNum := pgServerVersionNum(ctx, conn)
	var rows [][]core.Value
	var err error
	if verNum >= 100000 {
		// 直查 pg_class + pg_namespace + pg_tablespace + pg_partitioned_table + pg_inherits，兼顾表空间、分区主表与子分区归属父表
		rows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT n.nspname,
			       c.relname,
			       c.relkind::text,
			       COALESCE(obj_description(c.oid, 'pg_class'), ''),
			       CASE WHEN c.reltuples >= 0 THEN c.reltuples::bigint ELSE NULL END,
			       COALESCE(ts.spcname, ''),
			       COALESCE(pt.partstrat::text, ''),
			       COALESCE(pn.nspname, ''),
			       COALESCE(pc.relname, '')
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			LEFT JOIN pg_catalog.pg_tablespace ts ON ts.oid = c.reltablespace
			LEFT JOIN pg_catalog.pg_partitioned_table pt ON pt.partrelid = c.oid
			LEFT JOIN pg_catalog.pg_inherits inh ON inh.inhrelid = c.oid AND c.relispartition
			LEFT JOIN pg_catalog.pg_class pc ON pc.oid = inh.inhparent
			LEFT JOIN pg_catalog.pg_namespace pn ON pn.oid = pc.relnamespace
			WHERE n.nspname = %s
			  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
			ORDER BY c.relname
		`, schExpr))
	}
	if verNum < 100000 || err != nil {
		// PG 9.6 或精简权限降级：不联 pg_partitioned_table
		rows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT n.nspname,
			       c.relname,
			       c.relkind::text,
			       COALESCE(obj_description(c.oid, 'pg_class'), ''),
			       CASE WHEN c.reltuples >= 0 THEN c.reltuples::bigint ELSE NULL END,
			       COALESCE(ts.spcname, ''),
			       '',
			       '',
			       ''
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			LEFT JOIN pg_catalog.pg_tablespace ts ON ts.oid = c.reltablespace
			WHERE n.nspname = %s
			  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
			ORDER BY c.relname
		`, schExpr))
		if err != nil {
			return nil, err
		}
	}
	out := make([]TableSummary, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 1)
		if name == "" {
			continue
		}
		relKind := strings.TrimSpace(valStr(r, 2))
		kind := KindTable
		switch relKind {
		case "v":
			kind = KindView
		case "m":
			kind = KindMView
		}
		partStrat := pgPartStrategyName(valStr(r, 6))
		out = append(out, TableSummary{
			Schema:            valStr(r, 0),
			Name:              name,
			Kind:              kind,
			Comment:           valStr(r, 3),
			EstimatedRows:     valInt64Ptr(r, 4),
			Tablespace:        strings.TrimSpace(valStr(r, 5)),
			IsPartitioned:     relKind == "p",
			PartitionStrategy: partStrat,
			ParentSchema:      strings.TrimSpace(valStr(r, 7)),
			ParentTable:       strings.TrimSpace(valStr(r, 8)),
		})
	}
	return out, nil
}

func (postgresProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, core.NewError(core.CodeBadRequest, "表名不能为空", nil)
	}
	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}
	escTable := escSQL(table)

	// 1. 表 OID 与基础信息（含表空间、UNLOGGED 持久性、reloptions 存储参数与分区标志）
	verNum := pgServerVersionNum(ctx, conn)
	isPartSelect := "false"
	if verNum >= 100000 {
		isPartSelect = "c.relispartition"
	}
	tRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.oid::bigint,
		       n.nspname,
		       c.relkind::text,
		       COALESCE(obj_description(c.oid, 'pg_class'), ''),
		       c.relname,
		       COALESCE(ts.spcname, ''),
		       c.relpersistence::text,
		       COALESCE(array_to_string(c.reloptions, chr(31)), ''),
		       %s
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_tablespace ts ON ts.oid = c.reltablespace
		WHERE n.nspname = %s AND c.relname = '%s'
		  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
	`, isPartSelect, schExpr, escTable))
	if err != nil {
		return nil, err
	}
	if len(tRows) == 0 {
		tRows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT c.oid::bigint,
			       n.nspname,
			       c.relkind::text,
			       COALESCE(obj_description(c.oid, 'pg_class'), ''),
			       c.relname,
			       COALESCE(ts.spcname, ''),
			       c.relpersistence::text,
			       COALESCE(array_to_string(c.reloptions, chr(31)), ''),
			       %s
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			LEFT JOIN pg_catalog.pg_tablespace ts ON ts.oid = c.reltablespace
			WHERE n.nspname = %s AND LOWER(c.relname) = LOWER('%s')
			  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
			LIMIT 1
		`, isPartSelect, schExpr, escTable))
		if err != nil {
			return nil, err
		}
		if len(tRows) > 0 {
			if realName := valStr(tRows[0], 4); realName != "" {
				table = realName
			}
		}
	}
	if len(tRows) == 0 {
		return nil, core.NewError(core.CodeNotFound, "表不存在: "+table, nil)
	}

	relOID := valStr(tRows[0], 0)
	resolvedSchema := valStr(tRows[0], 1)
	relKind := strings.TrimSpace(valStr(tRows[0], 2))
	kind := KindTable
	switch relKind {
	case "v":
		kind = KindView
	case "m":
		kind = KindMView
	}
	ts := initEmptyTableSchema(resolvedSchema, table, kind)
	ts.Comment = valStr(tRows[0], 3)
	ts.Tablespace = strings.TrimSpace(valStr(tRows[0], 5))
	ts.Unlogged = strings.EqualFold(strings.TrimSpace(valStr(tRows[0], 6)), "u")
	if opts := parsePGStorageOptions(valStr(tRows[0], 7)); len(opts) > 0 {
		ts.StorageParams = opts
	}
	relIsPartition := valBool(tRows[0], 8)

	// 2. 权威列信息（直查 pg_attribute + format_type，免疫 Kingbase character_maximum_length=-1 坑，同时兼容 PG 9.6 无 attidentity / PG 12+ attgenerated）
	identitySelect := "''"
	if verNum >= 100000 {
		identitySelect = "a.attidentity::text"
	}
	generatedSelect := "''"
	if verNum >= 120000 {
		generatedSelect = "a.attgenerated::text"
	}
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT a.attname,
		       a.attnum,
		       pg_catalog.format_type(a.atttypid, a.atttypmod),
		       NOT a.attnotnull,
		       pg_catalog.pg_get_expr(ad.adbin, ad.adrelid),
		       %s,
		       COALESCE(pg_catalog.col_description(a.attrelid, a.attnum), ''),
		       COALESCE(coll.collname, ''),
		       %s
		FROM pg_catalog.pg_attribute a
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		LEFT JOIN pg_catalog.pg_collation coll ON coll.oid = a.attcollation AND a.attcollation <> 0
		WHERE a.attrelid = %s AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attnum
	`, identitySelect, generatedSelect, relOID))
	if err != nil {
		return nil, err
	}

	for _, r := range colRows {
		defPtr := valStrPtr(r, 4)
		identFlag := strings.TrimSpace(valStr(r, 5))
		genFlag := strings.ToLower(strings.TrimSpace(valStr(r, 8)))
		genExpr := ""
		genStored := false
		if genFlag == "s" || genFlag == "v" {
			if defPtr != nil {
				genExpr = strings.TrimSpace(*defPtr)
			}
			genStored = genFlag == "s"
			defPtr = nil
		}
		autoInc := identFlag == "a" || identFlag == "d"
		if !autoInc && defPtr != nil && strings.Contains(strings.ToLower(*defPtr), "nextval(") {
			autoInc = true
		}
		ord := 0
		if p := valInt64Ptr(r, 1); p != nil {
			ord = int(*p)
		}
		coll := valStr(r, 7)
		if coll == "default" {
			coll = ""
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:            valStr(r, 0),
			Ordinal:         ord,
			DataType:        normalizePGFormatType(valStr(r, 2)),
			Nullable:        valBool(r, 3),
			DefaultExpr:     defPtr,
			AutoIncrement:   autoInc,
			GeneratedExpr:   genExpr,
			GeneratedStored: genStored,
			Comment:         valStr(r, 6),
			Collation:       coll,
		})
	}

	// 3. 主键列（精确按 conkey 顺序还原）
	pkRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT a.attname
		FROM pg_catalog.pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS u(attnum, ord)
		JOIN pg_catalog.pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = u.attnum
		WHERE c.conrelid = %s AND c.contype = 'p'
		ORDER BY u.ord
	`, relOID))
	if err == nil {
		pkSet := make(map[string]bool, len(pkRows))
		for _, r := range pkRows {
			if col := valStr(r, 0); col != "" {
				ts.PrimaryKey = append(ts.PrimaryKey, col)
				pkSet[col] = true
			}
		}
		for i := range ts.Columns {
			if pkSet[ts.Columns[i].Name] {
				ts.Columns[i].IsPrimaryKey = true
			}
		}
	}

	// 4. 索引（含唯一索引、表达式索引、条件索引 WHERE、操作符类 OpClass、WITH 构建参数、表空间与注释）
	idxRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT ic.relname,
		       ix.indisunique,
		       ix.indisprimary,
		       am.amname,
		       (
		         SELECT string_agg(
		           CASE WHEN k.attnum > 0 THEN a.attname
		                ELSE COALESCE(pg_catalog.pg_get_indexdef(ix.indexrelid, k.ord::int4, true), '')
		           END,
		           chr(31) ORDER BY k.ord
		         )
		         FROM unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
		         LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum
		       ),
		       COALESCE(pg_catalog.pg_get_expr(ix.indpred, ix.indrelid), ''),
		       COALESCE(pg_catalog.obj_description(ic.oid, 'pg_class'), ''),
		       COALESCE(its.spcname, ''),
		       COALESCE((
		         SELECT oc.opcname
		         FROM unnest(ix.indclass::oid[]) WITH ORDINALITY AS c(oid, ord)
		         JOIN pg_catalog.pg_opclass oc ON oc.oid = c.oid
		         WHERE c.ord = 1 AND (NOT oc.opcdefault OR lower(am.amname) IN ('hnsw', 'ivfflat', 'diskann', 'vchordrq', 'vchordg'))
		         LIMIT 1
		       ), ''),
		       COALESCE(array_to_string(ic.reloptions, chr(31)), '')
		FROM pg_catalog.pg_index ix
		JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
		JOIN pg_catalog.pg_am am ON am.oid = ic.relam
		LEFT JOIN pg_catalog.pg_tablespace its ON its.oid = ic.reltablespace
		WHERE ix.indrelid = %s AND NOT ix.indisprimary
		ORDER BY ic.relname
	`, relOID))
	if err == nil {
		for _, r := range idxRows {
			name := valStr(r, 0)
			rawCols := valStr(r, 4)
			if name == "" || rawCols == "" {
				continue
			}
			parts := strings.Split(rawCols, "\x1f")
			cols := make([]string, 0, len(parts))
			for _, p := range parts {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					cols = append(cols, trimmed)
				}
			}
			if len(cols) == 0 {
				continue
			}
			ts.Indexes = append(ts.Indexes, IndexDef{
				Name:       name,
				Columns:    cols,
				Unique:     valBool(r, 1),
				Primary:    valBool(r, 2),
				IndexType:  valStr(r, 3),
				OpClass:    strings.TrimSpace(valStr(r, 8)),
				WithParams: parsePGStorageOptions(valStr(r, 9)),
				Where:      strings.TrimSpace(valStr(r, 5)),
				Tablespace: strings.TrimSpace(valStr(r, 7)),
				Comment:    strings.TrimSpace(valStr(r, 6)),
			})
		}
	}

	// 5. 外键约束
	fkRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.conname,
		       (SELECT string_agg(a.attname, ',' ORDER BY u.ord)
		          FROM unnest(c.conkey) WITH ORDINALITY AS u(attnum, ord)
		          JOIN pg_catalog.pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = u.attnum),
		       rn.nspname,
		       rc.relname,
		       (SELECT string_agg(a.attname, ',' ORDER BY u.ord)
		          FROM unnest(c.confkey) WITH ORDINALITY AS u(attnum, ord)
		          JOIN pg_catalog.pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = u.attnum),
		       c.confdeltype::text,
		       c.confupdtype::text
		FROM pg_catalog.pg_constraint c
		JOIN pg_catalog.pg_class rc ON rc.oid = c.confrelid
		JOIN pg_catalog.pg_namespace rn ON rn.oid = rc.relnamespace
		WHERE c.conrelid = %s AND c.contype = 'f'
		ORDER BY c.conname
	`, relOID))
	if err == nil {
		for _, r := range fkRows {
			name := valStr(r, 0)
			colsCSV := valStr(r, 1)
			refColsCSV := valStr(r, 4)
			if name == "" || colsCSV == "" || refColsCSV == "" {
				continue
			}
			ts.ForeignKeys = append(ts.ForeignKeys, ForeignKeyDef{
				Name:       name,
				Columns:    strings.Split(colsCSV, ","),
				RefSchema:  valStr(r, 2),
				RefTable:   valStr(r, 3),
				RefColumns: strings.Split(refColsCSV, ","),
				OnDelete:   pgFKAction(valStr(r, 5)),
				OnUpdate:   pgFKAction(valStr(r, 6)),
			})
		}
	}

	// 6. CHECK 约束
	if ckRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.conname, pg_catalog.pg_get_constraintdef(c.oid)
		FROM pg_catalog.pg_constraint c
		WHERE c.conrelid = %s AND c.contype = 'c'
		ORDER BY c.conname
	`, relOID)); err == nil {
		for _, r := range ckRows {
			if name := valStr(r, 0); name != "" {
				expr := valStr(r, 1)
				expr = strings.TrimPrefix(expr, "CHECK ")
				ts.Checks = append(ts.Checks, CheckDef{Name: name, Expression: expr})
			}
		}
	}

	// 7. 表触发器（排除内部外键触发器）
	if trigRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT t.tgname, pg_catalog.pg_get_triggerdef(t.oid)
		FROM pg_catalog.pg_trigger t
		WHERE t.tgrelid = %s AND NOT t.tgisinternal
		ORDER BY t.tgname
	`, relOID)); err == nil {
		for _, r := range trigRows {
			if name := valStr(r, 0); name != "" {
				ts.Triggers = append(ts.Triggers, TriggerDef{
					Name: name,
					SQL:  valStr(r, 1),
				})
			}
		}
	}

	// 8. 声明式分区自省（PG 10+ / KingbaseES V8/V9）：同时支持分区主表 (relkind='p') 与分区子表 (relispartition=true)
	if verNum >= 100000 {
		if relKind == "p" {
			partDef := &TablePartitionDef{
				Mode:       "parent",
				Partitions: []PartitionChildDef{},
			}
			if pkRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
				SELECT COALESCE(pt.partstrat::text, ''), COALESCE(pg_catalog.pg_get_partkeydef(%s::oid), '')
				FROM pg_catalog.pg_partitioned_table pt
				WHERE pt.partrelid = %s
			`, relOID, relOID)); err == nil && len(pkRows) > 0 {
				strat := pgPartStrategyName(valStr(pkRows[0], 0))
				defStrat, expr := parsePGPartitionKeyDef(valStr(pkRows[0], 1))
				if strat == "" {
					strat = defStrat
				}
				partDef.Strategy = strat
				partDef.Expression = expr
			}
			if childRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
				SELECT cn.nspname,
				       cc.relname,
				       COALESCE(pg_catalog.pg_get_expr(cc.relpartbound, cc.oid), ''),
				       COALESCE(cts.spcname, '')
				FROM pg_catalog.pg_inherits i
				JOIN pg_catalog.pg_class cc ON cc.oid = i.inhrelid
				JOIN pg_catalog.pg_namespace cn ON cn.oid = cc.relnamespace
				LEFT JOIN pg_catalog.pg_tablespace cts ON cts.oid = cc.reltablespace
				WHERE i.inhparent = %s
				ORDER BY cn.nspname, cc.relname
			`, relOID)); err == nil {
				for _, cr := range childRows {
					cname := strings.TrimSpace(valStr(cr, 1))
					if cname == "" {
						continue
					}
					rawBound := strings.TrimSpace(valStr(cr, 2))
					bKind, rFrom, rTo, lVals, hMod, hRem := parsePGPartitionBound(rawBound)
					partDef.Partitions = append(partDef.Partitions, PartitionChildDef{
						Schema:        strings.TrimSpace(valStr(cr, 0)),
						Name:          cname,
						BoundKind:     bKind,
						RangeFrom:     rFrom,
						RangeTo:       rTo,
						ListValues:    lVals,
						HashModulus:   hMod,
						HashRemainder: hRem,
						BoundExpr:     rawBound,
						Tablespace:    strings.TrimSpace(valStr(cr, 3)),
						Existing:      true,
					})
				}
			}
			ts.Partition = partDef
		} else if relIsPartition {
			if pRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
				SELECT pn.nspname,
				       pc.relname,
				       COALESCE(pt.partstrat::text, ''),
				       COALESCE(pg_catalog.pg_get_expr(cc.relpartbound, cc.oid), '')
				FROM pg_catalog.pg_inherits i
				JOIN pg_catalog.pg_class cc ON cc.oid = i.inhrelid
				JOIN pg_catalog.pg_class pc ON pc.oid = i.inhparent
				JOIN pg_catalog.pg_namespace pn ON pn.oid = pc.relnamespace
				LEFT JOIN pg_catalog.pg_partitioned_table pt ON pt.partrelid = pc.oid
				WHERE i.inhrelid = %s
				LIMIT 1
			`, relOID)); err == nil && len(pRows) > 0 {
				rawBound := strings.TrimSpace(valStr(pRows[0], 3))
				bKind, rFrom, rTo, lVals, hMod, hRem := parsePGPartitionBound(rawBound)
				ts.Partition = &TablePartitionDef{
					Mode:          "child",
					Strategy:      pgPartStrategyName(valStr(pRows[0], 2)),
					ParentSchema:  strings.TrimSpace(valStr(pRows[0], 0)),
					ParentTable:   strings.TrimSpace(valStr(pRows[0], 1)),
					BoundKind:     bKind,
					RangeFrom:     rFrom,
					RangeTo:       rTo,
					ListValues:    lVals,
					HashModulus:   hMod,
					HashRemainder: hRem,
					BoundExpr:     rawBound,
				}
			}
		}
	}

	return ts, nil
}

func pgPartStrategyName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "r", "range":
		return "RANGE"
	case "l", "list":
		return "LIST"
	case "h", "hash":
		return "HASH"
	default:
		return ""
	}
}

func parsePGStorageOptions(raw string) []StorageParam {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "\x1f")
	out := make([]StorageParam, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if eq := strings.IndexByte(p, '='); eq > 0 {
			out = append(out, StorageParam{
				Key:   strings.TrimSpace(p[:eq]),
				Value: strings.TrimSpace(p[eq+1:]),
			})
		}
	}
	return out
}

func parsePGPartitionKeyDef(def string) (strategy, expr string) {
	s := strings.TrimSpace(def)
	if s == "" {
		return "", ""
	}
	openIdx := strings.IndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if openIdx <= 0 || closeIdx <= openIdx {
		return strings.ToUpper(s), ""
	}
	return strings.ToUpper(strings.TrimSpace(s[:openIdx])), strings.TrimSpace(s[openIdx+1 : closeIdx])
}

// extractParenGroup 从 s[start:]（start 处为 '('）提取完整配对括号内内容及右括号索引
func extractParenGroup(s string, start int) (inner string, endIdx int, ok bool) {
	if start < 0 || start >= len(s) || s[start] != '(' {
		return "", -1, false
	}
	depth := 0
	inSingle := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' {
			if inSingle && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if inSingle {
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[start+1 : i]), i, true
			}
		}
	}
	return "", -1, false
}

var pgHashModRe = regexp.MustCompile(`(?i)modulus\s+(\d+)`)
var pgHashRemRe = regexp.MustCompile(`(?i)remainder\s+(\d+)`)

// parsePGPartitionBound 解析 PG pg_get_expr(relpartbound, oid) 边界表达式为结构化字段
func parsePGPartitionBound(raw string) (kind, rangeFrom, rangeTo, listValues string, hashMod, hashRem int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", "", 0, 0
	}
	upper := strings.ToUpper(s)
	if upper == "DEFAULT" {
		return "default", "", "", "", 0, 0
	}
	body := s
	if strings.HasPrefix(upper, "FOR VALUES ") {
		body = strings.TrimSpace(s[len("FOR VALUES "):])
		upper = strings.ToUpper(body)
	}
	switch {
	case strings.HasPrefix(upper, "FROM"):
		rest := strings.TrimSpace(body[len("FROM"):])
		fromInner, endIdx, ok := extractParenGroup(rest, strings.IndexByte(rest, '('))
		if !ok {
			return "raw", "", "", "", 0, 0
		}
		afterFrom := strings.TrimSpace(rest[endIdx+1:])
		if !strings.HasPrefix(strings.ToUpper(afterFrom), "TO") {
			return "raw", "", "", "", 0, 0
		}
		toRest := strings.TrimSpace(afterFrom[len("TO"):])
		toInner, _, ok2 := extractParenGroup(toRest, strings.IndexByte(toRest, '('))
		if !ok2 {
			return "raw", "", "", "", 0, 0
		}
		return "range", fromInner, toInner, "", 0, 0
	case strings.HasPrefix(upper, "IN"):
		rest := strings.TrimSpace(body[len("IN"):])
		inInner, _, ok := extractParenGroup(rest, strings.IndexByte(rest, '('))
		if !ok {
			return "raw", "", "", "", 0, 0
		}
		return "list", "", "", inInner, 0, 0
	case strings.HasPrefix(upper, "WITH"):
		rest := strings.TrimSpace(body[len("WITH"):])
		withInner, _, ok := extractParenGroup(rest, strings.IndexByte(rest, '('))
		if !ok {
			return "raw", "", "", "", 0, 0
		}
		mm := pgHashModRe.FindStringSubmatch(withInner)
		rm := pgHashRemRe.FindStringSubmatch(withInner)
		if len(mm) == 2 && len(rm) == 2 {
			mVal, err1 := strconv.Atoi(mm[1])
			rVal, err2 := strconv.Atoi(rm[1])
			if err1 == nil && err2 == nil {
				return "hash", "", "", "", mVal, rVal
			}
		}
		return "raw", "", "", "", 0, 0
	default:
		return "raw", "", "", "", 0, 0
	}
}

func pgFKAction(code string) string {
	switch strings.TrimSpace(code) {
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	case "r":
		return "RESTRICT"
	default:
		return "NO ACTION"
	}
}

func (postgresProvider) ListRoutines(ctx context.Context, conn driver.Conn, schema string) ([]RoutineInfo, error) {
	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}
	verNum := pgServerVersionNum(ctx, conn)
	out := make([]RoutineInfo, 0)

	// PG 11+ 有 prokind 区分函数/过程；PG 9.6/10 与部分老版国产库无 prokind，平滑降级仅查函数
	var procSQL string
	if verNum >= 110000 {
		procSQL = fmt.Sprintf(`
			SELECT n.nspname, p.proname, p.prokind::text,
			       pg_catalog.pg_get_function_arguments(p.oid),
			       COALESCE(pg_catalog.pg_get_function_result(p.oid), ''),
			       COALESCE(pg_catalog.obj_description(p.oid, 'pg_proc'), ''),
			       p.oid::text,
			       COALESCE(l.lanname, ''),
			       pg_catalog.pg_get_function_identity_arguments(p.oid)
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			LEFT JOIN pg_catalog.pg_language l ON l.oid = p.prolang
			WHERE n.nspname = %s AND p.prokind IN ('f', 'p')
			ORDER BY p.proname, p.oid
		`, schExpr)
	} else {
		procSQL = fmt.Sprintf(`
			SELECT n.nspname, p.proname, 'f',
			       pg_catalog.pg_get_function_arguments(p.oid),
			       COALESCE(pg_catalog.pg_get_function_result(p.oid), ''),
			       COALESCE(pg_catalog.obj_description(p.oid, 'pg_proc'), ''),
			       p.oid::text,
			       COALESCE(l.lanname, ''),
			       pg_catalog.pg_get_function_identity_arguments(p.oid)
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			LEFT JOIN pg_catalog.pg_language l ON l.oid = p.prolang
			WHERE n.nspname = %s AND NOT p.proisagg
			ORDER BY p.proname, p.oid
		`, schExpr)
	}
	if rows, err := queryAllRows(ctx, conn, procSQL); err == nil {
		seen := make(map[string]bool)
		for _, r := range rows {
			sch := valStr(r, 0)
			name := valStr(r, 1)
			if name == "" {
				continue
			}
			kind := KindFunction
			subKind := "scalar"
			if strings.TrimSpace(valStr(r, 2)) == "p" {
				kind = KindProcedure
				subKind = "procedure"
			}
			argsRaw := strings.TrimSpace(valStr(r, 3))
			retType := strings.TrimSpace(valStr(r, 4))
			oidStr := strings.TrimSpace(valStr(r, 6))
			lang := strings.TrimSpace(valStr(r, 7))
			identArgs := strings.TrimSpace(valStr(r, 8))
			if kind == KindFunction {
				upperRet := strings.ToUpper(retType)
				if strings.HasPrefix(upperRet, "TABLE(") || strings.HasPrefix(upperRet, "SETOF ") {
					subKind = "table"
				}
			}
			key := string(kind) + "|" + sch + "|" + name + "|" + argsRaw + "|" + oidStr
			if seen[key] {
				continue
			}
			seen[key] = true
			params := parsePGRoutineArgs(argsRaw)
			sig := name + "(" + argsRaw + ")"
			out = append(out, RoutineInfo{
				Schema:       sch,
				Name:         name,
				Kind:         kind,
				OID:          oidStr,
				SpecificName: identArgs,
				Language:     lang,
				Status:       "VALID",
				SubKind:      subKind,
				Params:       params,
				Signature:    sig,
				ReturnType:   retType,
				Comment:      strings.TrimSpace(valStr(r, 5)),
			})
		}
	}

	if trigRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT DISTINCT n.nspname, t.tgname
		FROM pg_catalog.pg_trigger t
		JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE NOT t.tgisinternal AND n.nspname = %s
		ORDER BY t.tgname
	`, schExpr)); err == nil {
		for _, r := range trigRows {
			if name := valStr(r, 1); name != "" {
				out = append(out, RoutineInfo{Schema: valStr(r, 0), Name: name, Kind: KindTrigger})
			}
		}
	}
	return out, nil
}

func (postgresProvider) GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, schema, name string) (string, error) {
	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}
	escName := escSQL(name)

	var sql string
	switch kind {
	case ObjectView, ObjectMView:
		sql = fmt.Sprintf(`
			SELECT pg_catalog.pg_get_viewdef(c.oid, true)
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = %s AND c.relname = '%s' AND c.relkind IN ('v', 'm')
			LIMIT 1
		`, schExpr, escName)
	case ObjectFunction, ObjectProcedure:
		// 支持以 "oid:<num>" 精准定位重载函数/过程源码
		if strings.HasPrefix(name, "oid:") {
			oidNum := strings.TrimPrefix(name, "oid:")
			sql = fmt.Sprintf(`SELECT pg_catalog.pg_get_functiondef(%s::oid)`, escSQL(oidNum))
		} else {
			sql = fmt.Sprintf(`
				SELECT pg_catalog.pg_get_functiondef(p.oid)
				FROM pg_catalog.pg_proc p
				JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
				WHERE n.nspname = %s AND p.proname = '%s'
				ORDER BY p.oid
				LIMIT 1
			`, schExpr, escName)
		}
	case ObjectTrigger:
		sql = fmt.Sprintf(`
			SELECT pg_catalog.pg_get_triggerdef(t.oid)
			FROM pg_catalog.pg_trigger t
			JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = %s AND t.tgname = '%s' AND NOT t.tgisinternal
			LIMIT 1
		`, schExpr, escName)
	default:
		return "", core.NewError(core.CodeUnsupported, "PG 族源码查看不支持该对象类型: "+string(kind), nil)
	}

	rows, err := queryAllRows(ctx, conn, sql)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", core.NewError(core.CodeNotFound, "对象不存在: "+name, nil)
	}
	return valStr(rows[0], 0), nil
}
