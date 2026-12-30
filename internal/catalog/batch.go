package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/driver"
)

// IntrospectTablesBatch PostgreSQL / KingbaseES / OpenGauss 批量目录自省加速：
// 将 N 张表的 7×N 次 SQL 往返压缩为 6 次批量 OID 集合查询，跨 SSH 隧道场景提速 25~40 倍。
func (p postgresProvider) IntrospectTablesBatch(ctx context.Context, conn driver.Conn, schema string, tables []string) ([]TableSchema, error) {
	if len(tables) == 0 {
		return []TableSchema{}, nil
	}
	if len(tables) == 1 {
		ts, err := p.IntrospectTable(ctx, conn, schema, tables[0])
		if err != nil || ts == nil {
			return []TableSchema{}, err
		}
		return []TableSchema{*ts}, nil
	}

	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}

	lowerSet := make([]string, 0, len(tables))
	seenReq := make(map[string]bool, len(tables))
	cleanReqs := make([]string, 0, len(tables))
	for _, raw := range tables {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		if !seenReq[low] {
			seenReq[low] = true
			lowerSet = append(lowerSet, "'"+escSQL(low)+"'")
		}
		cleanReqs = append(cleanReqs, t)
	}
	if len(lowerSet) == 0 {
		return []TableSchema{}, nil
	}

	verNum := pgServerVersionNum(ctx, conn)
	isPartSelect := "false"
	if verNum >= 100000 {
		isPartSelect = "c.relispartition"
	}

	// 1. 一次查出全部候选表 OID 与基础属性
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
		WHERE n.nspname = %s
		  AND LOWER(c.relname) IN (%s)
		  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
	`, isPartSelect, schExpr, strings.Join(lowerSet, ",")))
	if err != nil {
		return fallbackIntrospectSequential(ctx, p, conn, schema, cleanReqs), nil
	}
	if len(tRows) == 0 {
		return []TableSchema{}, nil
	}

	type pgMeta struct {
		oid         string
		relKind     string
		isPartition bool
		ts          *TableSchema
	}
	byExact := make(map[string]*pgMeta, len(tRows))
	byLower := make(map[string]*pgMeta, len(tRows))
	byOID := make(map[string]*pgMeta, len(tRows))

	for _, r := range tRows {
		oid := strings.TrimSpace(valStr(r, 0))
		resolvedSch := valStr(r, 1)
		relKind := strings.TrimSpace(valStr(r, 2))
		realName := valStr(r, 4)
		if oid == "" || realName == "" {
			continue
		}
		kind := KindTable
		switch relKind {
		case "v":
			kind = KindView
		case "m":
			kind = KindMView
		}
		ts := initEmptyTableSchema(resolvedSch, realName, kind)
		ts.Comment = valStr(r, 3)
		ts.Tablespace = strings.TrimSpace(valStr(r, 5))
		ts.Unlogged = strings.EqualFold(strings.TrimSpace(valStr(r, 6)), "u")
		if opts := parsePGStorageOptions(valStr(r, 7)); len(opts) > 0 {
			ts.StorageParams = opts
		}
		m := &pgMeta{
			oid:         oid,
			relKind:     relKind,
			isPartition: valBool(r, 8),
			ts:          ts,
		}
		byExact[realName] = m
		if _, exists := byLower[strings.ToLower(realName)]; !exists {
			byLower[strings.ToLower(realName)] = m
		}
		byOID[oid] = m
	}

	// 按请求顺序挑出命中的 OID（精确大小写优先）
	ordered := make([]*pgMeta, 0, len(cleanReqs))
	pickedOID := make(map[string]bool, len(cleanReqs))
	oidSQLList := make([]string, 0, len(cleanReqs))
	for _, reqName := range cleanReqs {
		m := byExact[reqName]
		if m == nil {
			m = byLower[strings.ToLower(reqName)]
		}
		if m == nil || pickedOID[m.oid] {
			continue
		}
		pickedOID[m.oid] = true
		ordered = append(ordered, m)
		oidSQLList = append(oidSQLList, m.oid)
	}
	if len(oidSQLList) == 0 {
		return []TableSchema{}, nil
	}
	inOIDs := strings.Join(oidSQLList, ",")

	// 2. 批量查询全部列
	identitySelect := "''"
	if verNum >= 100000 {
		identitySelect = "a.attidentity::text"
	}
	generatedSelect := "''"
	if verNum >= 120000 {
		generatedSelect = "a.attgenerated::text"
	}
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT a.attrelid::bigint,
		       a.attname,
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
		WHERE a.attrelid IN (%s) AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attrelid, a.attnum
	`, identitySelect, generatedSelect, inOIDs))
	if err != nil {
		return fallbackIntrospectSequential(ctx, p, conn, schema, cleanReqs), nil
	}
	for _, r := range colRows {
		m := byOID[strings.TrimSpace(valStr(r, 0))]
		if m == nil || !pickedOID[m.oid] {
			continue
		}
		defPtr := valStrPtr(r, 5)
		identFlag := strings.TrimSpace(valStr(r, 6))
		genFlag := strings.ToLower(strings.TrimSpace(valStr(r, 9)))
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
		if ptr := valInt64Ptr(r, 2); ptr != nil {
			ord = int(*ptr)
		}
		coll := valStr(r, 8)
		if coll == "default" {
			coll = ""
		}
		m.ts.Columns = append(m.ts.Columns, ColumnDef{
			Name:            valStr(r, 1),
			Ordinal:         ord,
			DataType:        normalizePGFormatType(valStr(r, 3)),
			Nullable:        valBool(r, 4),
			DefaultExpr:     defPtr,
			AutoIncrement:   autoInc,
			GeneratedExpr:   genExpr,
			GeneratedStored: genStored,
			Comment:         valStr(r, 7),
			Collation:       coll,
		})
	}

	// 3. 批量主键列
	if pkRows, pkErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.conrelid::bigint, a.attname
		FROM pg_catalog.pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS u(attnum, ord)
		JOIN pg_catalog.pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = u.attnum
		WHERE c.conrelid IN (%s) AND c.contype = 'p'
		ORDER BY c.conrelid, u.ord
	`, inOIDs)); pkErr == nil {
		pkSets := make(map[string]map[string]bool)
		for _, r := range pkRows {
			oid := strings.TrimSpace(valStr(r, 0))
			col := valStr(r, 1)
			m := byOID[oid]
			if m == nil || col == "" {
				continue
			}
			m.ts.PrimaryKey = append(m.ts.PrimaryKey, col)
			if pkSets[oid] == nil {
				pkSets[oid] = make(map[string]bool)
			}
			pkSets[oid][col] = true
		}
		for oid, set := range pkSets {
			if m := byOID[oid]; m != nil {
				for i := range m.ts.Columns {
					if set[m.ts.Columns[i].Name] {
						m.ts.Columns[i].IsPrimaryKey = true
					}
				}
			}
		}
	}

	// 4. 批量索引（含部分索引 WHERE 与操作符类 OpClass）
	if idxRows, ixErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT ix.indrelid::bigint,
		       ic.relname,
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
		WHERE ix.indrelid IN (%s) AND NOT ix.indisprimary
		ORDER BY ix.indrelid, ic.relname
	`, inOIDs)); ixErr == nil {
		for _, r := range idxRows {
			m := byOID[strings.TrimSpace(valStr(r, 0))]
			name := valStr(r, 1)
			rawCols := valStr(r, 5)
			if m == nil || name == "" || rawCols == "" {
				continue
			}
			parts := strings.Split(rawCols, "\x1f")
			cols := make([]string, 0, len(parts))
			for _, pt := range parts {
				if trimmed := strings.TrimSpace(pt); trimmed != "" {
					cols = append(cols, trimmed)
				}
			}
			if len(cols) == 0 {
				continue
			}
			m.ts.Indexes = append(m.ts.Indexes, IndexDef{
				Name:       name,
				Columns:    cols,
				Unique:     valBool(r, 2),
				Primary:    valBool(r, 3),
				IndexType:  valStr(r, 4),
				OpClass:    strings.TrimSpace(valStr(r, 9)),
				WithParams: parsePGStorageOptions(valStr(r, 10)),
				Where:      strings.TrimSpace(valStr(r, 6)),
				Tablespace: strings.TrimSpace(valStr(r, 8)),
				Comment:    strings.TrimSpace(valStr(r, 7)),
			})
		}
	}

	// 5. 批量外键约束
	if fkRows, fkErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.conrelid::bigint,
		       c.conname,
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
		WHERE c.conrelid IN (%s) AND c.contype = 'f'
		ORDER BY c.conrelid, c.conname
	`, inOIDs)); fkErr == nil {
		for _, r := range fkRows {
			m := byOID[strings.TrimSpace(valStr(r, 0))]
			name := valStr(r, 1)
			colsCSV := valStr(r, 2)
			refColsCSV := valStr(r, 5)
			if m == nil || name == "" || colsCSV == "" || refColsCSV == "" {
				continue
			}
			m.ts.ForeignKeys = append(m.ts.ForeignKeys, ForeignKeyDef{
				Name:       name,
				Columns:    strings.Split(colsCSV, ","),
				RefSchema:  valStr(r, 3),
				RefTable:   valStr(r, 4),
				RefColumns: strings.Split(refColsCSV, ","),
				OnDelete:   pgFKAction(valStr(r, 6)),
				OnUpdate:   pgFKAction(valStr(r, 7)),
			})
		}
	}

	// 6. 批量 CHECK 约束与触发器
	if ckRows, ckErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT c.conrelid::bigint, c.conname, pg_catalog.pg_get_constraintdef(c.oid)
		FROM pg_catalog.pg_constraint c
		WHERE c.conrelid IN (%s) AND c.contype = 'c'
		ORDER BY c.conrelid, c.conname
	`, inOIDs)); ckErr == nil {
		for _, r := range ckRows {
			m := byOID[strings.TrimSpace(valStr(r, 0))]
			name := valStr(r, 1)
			if m != nil && name != "" {
				expr := strings.TrimPrefix(valStr(r, 2), "CHECK ")
				m.ts.Checks = append(m.ts.Checks, CheckDef{Name: name, Expression: expr})
			}
		}
	}
	if trigRows, tgErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT t.tgrelid::bigint, t.tgname, pg_catalog.pg_get_triggerdef(t.oid)
		FROM pg_catalog.pg_trigger t
		WHERE t.tgrelid IN (%s) AND NOT t.tgisinternal
		ORDER BY t.tgrelid, t.tgname
	`, inOIDs)); tgErr == nil {
		for _, r := range trigRows {
			m := byOID[strings.TrimSpace(valStr(r, 0))]
			name := valStr(r, 1)
			if m != nil && name != "" {
				m.ts.Triggers = append(m.ts.Triggers, TriggerDef{Name: name, SQL: valStr(r, 2)})
			}
		}
	}

	// 7. 仅对极少数含分区的表补充分区定义（零丢失）
	out := make([]TableSchema, 0, len(ordered))
	for _, m := range ordered {
		if verNum >= 100000 && (m.relKind == "p" || m.isPartition) {
			if fullTS, fErr := p.IntrospectTable(ctx, conn, m.ts.Schema, m.ts.Name); fErr == nil && fullTS != nil {
				out = append(out, *fullTS)
				continue
			}
		}
		out = append(out, *m.ts)
	}
	return out, nil
}

// IntrospectTablesBatch MySQL / MariaDB / TiDB / OceanBase 批量目录自省加速：
// 将 N 张表的 7×N 次 information_schema 往返合并为 5~6 次批量 IN 查询。
func (p mysqlProvider) IntrospectTablesBatch(ctx context.Context, conn driver.Conn, schema string, tables []string) ([]TableSchema, error) {
	if len(tables) == 0 {
		return []TableSchema{}, nil
	}
	if len(tables) == 1 {
		ts, err := p.IntrospectTable(ctx, conn, schema, tables[0])
		if err != nil || ts == nil {
			return []TableSchema{}, err
		}
		return []TableSchema{*ts}, nil
	}

	dbExpr := "DATABASE()"
	if strings.TrimSpace(schema) != "" {
		dbExpr = "'" + escSQL(schema) + "'"
	}

	lowerSet := make([]string, 0, len(tables))
	seenReq := make(map[string]bool, len(tables))
	cleanReqs := make([]string, 0, len(tables))
	for _, raw := range tables {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		if !seenReq[low] {
			seenReq[low] = true
			lowerSet = append(lowerSet, "'"+escSQL(low)+"'")
		}
		cleanReqs = append(cleanReqs, t)
	}
	if len(lowerSet) == 0 {
		return []TableSchema{}, nil
	}

	tRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TABLE_SCHEMA, TABLE_TYPE, COALESCE(ENGINE, ''), COALESCE(TABLE_COLLATION, ''), COALESCE(TABLE_COMMENT, ''), TABLE_NAME
		FROM information_schema.TABLES
		WHERE BINARY TABLE_SCHEMA = %s AND LOWER(TABLE_NAME) IN (%s)
	`, dbExpr, strings.Join(lowerSet, ",")))
	if err != nil {
		return fallbackIntrospectSequential(ctx, p, conn, schema, cleanReqs), nil
	}
	if len(tRows) == 0 {
		return []TableSchema{}, nil
	}

	byExact := make(map[string]*TableSchema, len(tRows))
	byLower := make(map[string]*TableSchema, len(tRows))
	for _, r := range tRows {
		realName := valStr(r, 5)
		if realName == "" {
			continue
		}
		kind := KindTable
		if strings.Contains(strings.ToUpper(valStr(r, 1)), "VIEW") {
			kind = KindView
		}
		ts := initEmptyTableSchema(valStr(r, 0), realName, kind)
		ts.Engine = valStr(r, 2)
		ts.Collation = valStr(r, 3)
		if idx := strings.IndexByte(ts.Collation, '_'); idx > 0 {
			ts.Charset = ts.Collation[:idx]
		}
		ts.Comment = valStr(r, 4)
		byExact[realName] = ts
		if _, ok := byLower[strings.ToLower(realName)]; !ok {
			byLower[strings.ToLower(realName)] = ts
		}
	}

	ordered := make([]*TableSchema, 0, len(cleanReqs))
	byReal := make(map[string]*TableSchema, len(cleanReqs))
	realInSQL := make([]string, 0, len(cleanReqs))
	for _, reqName := range cleanReqs {
		ts := byExact[reqName]
		if ts == nil {
			ts = byLower[strings.ToLower(reqName)]
		}
		if ts == nil || byReal[ts.Name] != nil {
			continue
		}
		byReal[ts.Name] = ts
		ordered = append(ordered, ts)
		realInSQL = append(realInSQL, "'"+escSQL(ts.Name)+"'")
	}
	if len(realInSQL) == 0 {
		return []TableSchema{}, nil
	}
	inNames := strings.Join(realInSQL, ",")

	// 2. 批量列定义
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT,
		       EXTRA, COLUMN_KEY, COALESCE(COLUMN_COMMENT, ''),
		       COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, ''),
		       COALESCE(GENERATION_EXPRESSION, '')
		FROM information_schema.COLUMNS
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME IN (%s)
		ORDER BY TABLE_NAME, ORDINAL_POSITION
	`, dbExpr, inNames))
	if err != nil {
		colRows, err = queryAllRows(ctx, conn, fmt.Sprintf(`
			SELECT TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT,
			       EXTRA, COLUMN_KEY, COALESCE(COLUMN_COMMENT, ''),
			       COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, '')
			FROM information_schema.COLUMNS
			WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME IN (%s)
			ORDER BY TABLE_NAME, ORDINAL_POSITION
		`, dbExpr, inNames))
		if err != nil {
			return fallbackIntrospectSequential(ctx, p, conn, schema, cleanReqs), nil
		}
	}
	pkSetByTbl := make(map[string]map[string]bool)
	for _, r := range colRows {
		ts := byReal[valStr(r, 0)]
		if ts == nil {
			continue
		}
		name := valStr(r, 1)
		ord := 0
		if ptr := valInt64Ptr(r, 2); ptr != nil {
			ord = int(*ptr)
		}
		isPK := strings.EqualFold(valStr(r, 7), "PRI")
		if isPK {
			if pkSetByTbl[ts.Name] == nil {
				pkSetByTbl[ts.Name] = make(map[string]bool)
			}
			pkSetByTbl[ts.Name][name] = true
		}
		extra := valStr(r, 6)
		extraUp := strings.ToUpper(extra)
		genExpr := ""
		if len(r) > 11 {
			genExpr = strings.TrimSpace(valStr(r, 11))
		}
		defPtr := valStrPtr(r, 5)
		genStored := false
		if genExpr != "" || strings.Contains(extraUp, "GENERATED") {
			genStored = strings.Contains(extraUp, "STORED")
			defPtr = nil
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:            name,
			Ordinal:         ord,
			DataType:        valStr(r, 3),
			Nullable:        strings.EqualFold(valStr(r, 4), "YES"),
			DefaultExpr:     defPtr,
			AutoIncrement:   strings.Contains(strings.ToLower(extra), "auto_increment"),
			IsPrimaryKey:    isPK,
			GeneratedExpr:   genExpr,
			GeneratedStored: genStored,
			Comment:         valStr(r, 8),
			Charset:         valStr(r, 9),
			Collation:       valStr(r, 10),
		})
	}

	// 3. 批量索引与主键列序
	if idxRows, ixErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT TABLE_NAME, INDEX_NAME, COLUMN_NAME, NON_UNIQUE, COALESCE(INDEX_TYPE, ''), COALESCE(INDEX_COMMENT, '')
		FROM information_schema.STATISTICS
		WHERE BINARY TABLE_SCHEMA = %s AND BINARY TABLE_NAME IN (%s)
		ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX
	`, dbExpr, inNames)); ixErr == nil {
		idxOrderByTbl := make(map[string][]string)
		idxMapByTbl := make(map[string]map[string]*IndexDef)
		for _, r := range idxRows {
			tblName := valStr(r, 0)
			ts := byReal[tblName]
			idxName := valStr(r, 1)
			colName := valStr(r, 2)
			if ts == nil || idxName == "" || colName == "" {
				continue
			}
			isPrimary := strings.EqualFold(idxName, "PRIMARY")
			if isPrimary {
				ts.PrimaryKey = append(ts.PrimaryKey, colName)
			}
			if idxMapByTbl[tblName] == nil {
				idxMapByTbl[tblName] = make(map[string]*IndexDef)
			}
			entry, ok := idxMapByTbl[tblName][idxName]
			if !ok {
				entry = &IndexDef{
					Name:      idxName,
					Columns:   []string{},
					Unique:    !valBool(r, 3),
					Primary:   isPrimary,
					IndexType: valStr(r, 4),
					Comment:   strings.TrimSpace(valStr(r, 5)),
				}
				idxMapByTbl[tblName][idxName] = entry
				idxOrderByTbl[tblName] = append(idxOrderByTbl[tblName], idxName)
			}
			entry.Columns = append(entry.Columns, colName)
		}
		for tblName, names := range idxOrderByTbl {
			ts := byReal[tblName]
			for _, name := range names {
				if ix := idxMapByTbl[tblName][name]; !ix.Primary {
					ts.Indexes = append(ts.Indexes, *ix)
				}
			}
		}
	}
	for _, ts := range ordered {
		if len(ts.PrimaryKey) == 0 && len(pkSetByTbl[ts.Name]) > 0 {
			for _, col := range ts.Columns {
				if pkSetByTbl[ts.Name][col.Name] {
					ts.PrimaryKey = append(ts.PrimaryKey, col.Name)
				}
			}
		}
	}

	// 4. 批量外键
	if fkRows, fkErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT kcu.TABLE_NAME, kcu.CONSTRAINT_NAME, kcu.COLUMN_NAME, kcu.REFERENCED_TABLE_SCHEMA,
		       kcu.REFERENCED_TABLE_NAME, kcu.REFERENCED_COLUMN_NAME,
		       COALESCE(rc.DELETE_RULE, ''), COALESCE(rc.UPDATE_RULE, '')
		FROM information_schema.KEY_COLUMN_USAGE kcu
		LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
		  ON rc.CONSTRAINT_SCHEMA = kcu.TABLE_SCHEMA
		 AND rc.TABLE_NAME = kcu.TABLE_NAME
		 AND rc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
		WHERE BINARY kcu.TABLE_SCHEMA = %s
		  AND BINARY kcu.TABLE_NAME IN (%s)
		  AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY kcu.TABLE_NAME, kcu.CONSTRAINT_NAME, kcu.ORDINAL_POSITION
	`, dbExpr, inNames)); fkErr == nil {
		fkOrderByTbl := make(map[string][]string)
		fkMapByTbl := make(map[string]map[string]*ForeignKeyDef)
		for _, r := range fkRows {
			tblName := valStr(r, 0)
			ts := byReal[tblName]
			name := valStr(r, 1)
			if ts == nil || name == "" {
				continue
			}
			if fkMapByTbl[tblName] == nil {
				fkMapByTbl[tblName] = make(map[string]*ForeignKeyDef)
			}
			fk, ok := fkMapByTbl[tblName][name]
			if !ok {
				fk = &ForeignKeyDef{
					Name:       name,
					Columns:    []string{},
					RefSchema:  valStr(r, 3),
					RefTable:   valStr(r, 4),
					RefColumns: []string{},
					OnDelete:   valStr(r, 6),
					OnUpdate:   valStr(r, 7),
				}
				fkMapByTbl[tblName][name] = fk
				fkOrderByTbl[tblName] = append(fkOrderByTbl[tblName], name)
			}
			fk.Columns = append(fk.Columns, valStr(r, 2))
			fk.RefColumns = append(fk.RefColumns, valStr(r, 5))
		}
		for tblName, names := range fkOrderByTbl {
			ts := byReal[tblName]
			for _, name := range names {
				ts.ForeignKeys = append(ts.ForeignKeys, *fkMapByTbl[tblName][name])
			}
		}
	}

	// 5. 批量 CHECK 约束与触发器
	if ckRows, ckErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT tc.TABLE_NAME, tc.CONSTRAINT_NAME, cc.CHECK_CLAUSE
		FROM information_schema.TABLE_CONSTRAINTS tc
		JOIN information_schema.CHECK_CONSTRAINTS cc
		  ON cc.CONSTRAINT_SCHEMA = tc.CONSTRAINT_SCHEMA
		 AND cc.CONSTRAINT_NAME = tc.CONSTRAINT_NAME
		WHERE BINARY tc.TABLE_SCHEMA = %s AND BINARY tc.TABLE_NAME IN (%s)
		  AND tc.CONSTRAINT_TYPE = 'CHECK'
		ORDER BY tc.TABLE_NAME, tc.CONSTRAINT_NAME
	`, dbExpr, inNames)); ckErr == nil {
		for _, r := range ckRows {
			if ts := byReal[valStr(r, 0)]; ts != nil {
				if name := valStr(r, 1); name != "" {
					ts.Checks = append(ts.Checks, CheckDef{Name: name, Expression: valStr(r, 2)})
				}
			}
		}
	}

	if trigRows, tgErr := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT EVENT_OBJECT_TABLE, TRIGGER_NAME, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT
		FROM information_schema.TRIGGERS
		WHERE BINARY EVENT_OBJECT_SCHEMA = %s AND BINARY EVENT_OBJECT_TABLE IN (%s)
		ORDER BY EVENT_OBJECT_TABLE, TRIGGER_NAME
	`, dbExpr, inNames)); tgErr == nil {
		for _, r := range trigRows {
			if ts := byReal[valStr(r, 0)]; ts != nil {
				if name := valStr(r, 1); name != "" {
					ts.Triggers = append(ts.Triggers, TriggerDef{
						Name:   name,
						Timing: valStr(r, 2),
						Event:  valStr(r, 3),
						SQL:    valStr(r, 4),
					})
				}
			}
		}
	}

	out := make([]TableSchema, 0, len(ordered))
	for _, ts := range ordered {
		out = append(out, *ts)
	}
	return out, nil
}

func fallbackIntrospectSequential(ctx context.Context, p Provider, conn driver.Conn, schema string, tables []string) []TableSchema {
	out := make([]TableSchema, 0, len(tables))
	for _, tbl := range tables {
		ts, err := p.IntrospectTable(ctx, conn, schema, tbl)
		if err == nil && ts != nil {
			out = append(out, *ts)
		}
	}
	return out
}
