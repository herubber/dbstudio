package catalog

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

var verMajorMinorRe = regexp.MustCompile(`(\d+)\.(\d+)`)

// DetectSessionFeatures 运行时活体探测当前数据库会话支持的向量扩展、GIS 空间类型、索引算法与操作符类
func DetectSessionFeatures(ctx context.Context, conn driver.Conn, dial core.DialectId) SessionFeatures {
	out := SessionFeatures{
		VectorTypes:        []string{},
		VectorIndexMethods: []string{},
		VectorOpClasses:    []string{},
		GISTypes:           []string{},
		IndexMethods:       []string{},
		Extensions:         []ExtensionInfo{},
	}

	switch {
	case dial == core.DialectKingbaseOracle || dial == core.DialectPolarDBO || dial.Family() == core.FamilyPGLike:
		detectPGFeatures(ctx, conn, &out)
	case dial.Family() == core.FamilyMySQLLike:
		detectMySQLFeatures(ctx, conn, dial, &out)
	case dial.Family() == core.FamilyOracleLike:
		detectOracleFeatures(ctx, conn, &out)
	case dial.Family() == core.FamilyTSQL:
		detectTSQLFeatures(ctx, conn, &out)
	case dial.Family() == core.FamilyClickHouse:
		out.VectorSupported = true
		out.VectorTypes = []string{"Array(Float32)"}
		out.GISSupported = true
		out.GISTypes = []string{"Point", "Ring", "Polygon", "MultiPolygon"}
	}
	return out
}

func detectPGFeatures(ctx context.Context, conn driver.Conn, out *SessionFeatures) {
	if rows, err := queryAllRows(ctx, conn, "SELECT version()"); err == nil && len(rows) > 0 {
		out.ServerVersion = strings.TrimSpace(valStr(rows[0], 0))
	}

	// 1. 已安装扩展（vector / kingbase_vector / pgvector / postgis / kgis / vchord / pg_trgm 等）
	if rows, err := queryAllRows(ctx, conn, `
		SELECT e.extname, COALESCE(e.extversion, ''), COALESCE(n.nspname, '')
		FROM pg_catalog.pg_extension e
		LEFT JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
		ORDER BY e.extname
	`); err == nil {
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if name == "" {
				continue
			}
			out.Extensions = append(out.Extensions, ExtensionInfo{
				Name:    name,
				Version: strings.TrimSpace(valStr(r, 1)),
				Schema:  strings.TrimSpace(valStr(r, 2)),
			})
			low := strings.ToLower(name)
			if low == "vector" || strings.Contains(low, "vector") || strings.Contains(low, "vchord") || strings.Contains(low, "diskann") {
				out.VectorSupported = true
			}
			if strings.Contains(low, "postgis") || low == "kgis" || strings.Contains(low, "spatial") {
				out.GISSupported = true
			}
		}
	}

	// 2. 探测已注册类型（覆盖内核内置或扩展提供的 vector / halfvec / sparsevec / geometry / geography）
	if rows, err := queryAllRows(ctx, conn, `
		SELECT DISTINCT lower(typname)
		FROM pg_catalog.pg_type
		WHERE lower(typname) IN ('vector', 'halfvec', 'sparsevec', 'geometry', 'geography')
		ORDER BY lower(typname)
	`); err == nil {
		for _, r := range rows {
			tn := strings.ToLower(strings.TrimSpace(valStr(r, 0)))
			switch tn {
			case "vector", "halfvec", "sparsevec":
				out.VectorSupported = true
				out.VectorTypes = appendUniqueStr(out.VectorTypes, tn)
			case "geometry", "geography":
				out.GISSupported = true
				out.GISTypes = appendUniqueStr(out.GISTypes, tn)
			}
		}
	}

	// 3. 探测已注册索引访问方法（btree / hash / gin / gist / brin / spgist / hnsw / ivfflat / diskann / vchordrq 等）
	amSQL := `SELECT amname FROM pg_catalog.pg_am WHERE amtype = 'i' ORDER BY amname`
	rows, err := queryAllRows(ctx, conn, amSQL)
	if err != nil {
		// PG 9.5 及以下无 amtype 字段，降级全查
		rows, err = queryAllRows(ctx, conn, `SELECT amname FROM pg_catalog.pg_am ORDER BY amname`)
	}
	if err == nil {
		for _, r := range rows {
			am := strings.ToUpper(strings.TrimSpace(valStr(r, 0)))
			if am == "" {
				continue
			}
			out.IndexMethods = appendUniqueStr(out.IndexMethods, am)
			switch am {
			case "HNSW", "IVFFLAT", "DISKANN", "VCHORDRQ", "VCHORDG", "IVFPQ", "IVF_FLAT", "IVF_PQ":
				out.VectorSupported = true
				out.VectorIndexMethods = appendUniqueStr(out.VectorIndexMethods, am)
			}
		}
	}

	// 4. 探测当前实例可用的向量操作符类（vector_cosine_ops / vector_l2_ops / vector_ip_ops / halfvec_* 等）
	if out.VectorSupported {
		if opRows, err := queryAllRows(ctx, conn, `
			SELECT DISTINCT oc.opcname
			FROM pg_catalog.pg_opclass oc
			JOIN pg_catalog.pg_am am ON am.oid = oc.opcmethod
			WHERE lower(am.amname) IN ('hnsw', 'ivfflat', 'diskann', 'vchordrq', 'vchordg', 'ivfpq')
			   OR lower(oc.opcname) LIKE 'vector\_%' ESCAPE '\'
			   OR lower(oc.opcname) LIKE 'halfvec\_%' ESCAPE '\'
			   OR lower(oc.opcname) LIKE 'sparsevec\_%' ESCAPE '\'
			ORDER BY oc.opcname
		`); err == nil {
			for _, r := range opRows {
				if opc := strings.TrimSpace(valStr(r, 0)); opc != "" {
					out.VectorOpClasses = appendUniqueStr(out.VectorOpClasses, opc)
				}
			}
		}
	}
}

func detectMySQLFeatures(ctx context.Context, conn driver.Conn, dial core.DialectId, out *SessionFeatures) {
	out.GISSupported = true
	out.GISTypes = []string{"GEOMETRY", "POINT", "LINESTRING", "POLYGON", "MULTIPOINT", "MULTIPOLYGON"}
	out.IndexMethods = []string{"BTREE", "HASH", "FULLTEXT", "SPATIAL"}

	if rows, err := queryAllRows(ctx, conn, "SELECT VERSION()"); err == nil && len(rows) > 0 {
		out.ServerVersion = strings.TrimSpace(valStr(rows[0], 0))
	}

	verLow := strings.ToLower(out.ServerVersion)
	maj, min := parseMajorMinor(out.ServerVersion)

	switch {
	case dial == core.DialectMariaDB || strings.Contains(verLow, "mariadb"):
		if maj > 11 || (maj == 11 && min >= 7) {
			out.VectorSupported = true
			out.VectorTypes = []string{"VECTOR(1536)"}
			out.VectorIndexMethods = []string{"VECTOR"}
			out.VectorOpClasses = []string{"cosine", "euclidean"}
			out.IndexMethods = appendUniqueStr(out.IndexMethods, "VECTOR")
		}
	case dial == core.DialectOceanBaseMySQL || strings.Contains(verLow, "oceanbase"):
		if maj > 4 || (maj == 4 && min >= 3) {
			out.VectorSupported = true
			out.VectorTypes = []string{"VECTOR(1536)"}
			out.VectorIndexMethods = []string{"VECTOR"}
			out.VectorOpClasses = []string{"cosine", "l2", "inner_product"}
			out.IndexMethods = appendUniqueStr(out.IndexMethods, "VECTOR")
		}
	case dial == core.DialectTiDB || strings.Contains(verLow, "tidb"):
		if maj > 8 || (maj == 8 && min >= 4) {
			out.VectorSupported = true
			out.VectorTypes = []string{"VECTOR(1536)"}
			out.VectorIndexMethods = []string{"VECTOR"}
			out.VectorOpClasses = []string{"VEC_COSINE_DISTANCE", "VEC_L2_DISTANCE"}
			out.IndexMethods = appendUniqueStr(out.IndexMethods, "VECTOR")
		}
	default:
		// MySQL 9.0+ 原生支持 VECTOR(n)
		if maj >= 9 {
			out.VectorSupported = true
			out.VectorTypes = []string{"VECTOR(1536)"}
		}
	}
}

func detectOracleFeatures(ctx context.Context, conn driver.Conn, out *SessionFeatures) {
	out.GISSupported = true
	out.GISTypes = []string{"SDO_GEOMETRY"}
	out.IndexMethods = []string{"NORMAL", "BITMAP", "REVERSE", "SPATIAL"}

	if rows, err := queryAllRows(ctx, conn, "SELECT BANNER FROM V$VERSION WHERE ROWNUM = 1"); err == nil && len(rows) > 0 {
		out.ServerVersion = strings.TrimSpace(valStr(rows[0], 0))
	}
	maj, _ := parseMajorMinor(out.ServerVersion)
	if maj >= 23 {
		out.VectorSupported = true
		out.VectorTypes = []string{"VECTOR(1536, FLOAT32)"}
		out.VectorIndexMethods = []string{"VECTOR"}
		out.VectorOpClasses = []string{"COSINE", "EUCLIDEAN", "DOT"}
		out.IndexMethods = appendUniqueStr(out.IndexMethods, "VECTOR")
	}
}

func detectTSQLFeatures(ctx context.Context, conn driver.Conn, out *SessionFeatures) {
	out.GISSupported = true
	out.GISTypes = []string{"GEOMETRY", "GEOGRAPHY"}
	out.IndexMethods = []string{"NONCLUSTERED", "CLUSTERED", "NONCLUSTERED COLUMNSTORE", "CLUSTERED COLUMNSTORE", "SPATIAL"}

	if rows, err := queryAllRows(ctx, conn, "SELECT CAST(SERVERPROPERTY('ProductVersion') AS NVARCHAR(64))"); err == nil && len(rows) > 0 {
		out.ServerVersion = strings.TrimSpace(valStr(rows[0], 0))
	}
	maj, _ := parseMajorMinor(out.ServerVersion)
	// SQL Server 2025 (ProductVersion 17.x) 支持原生 VECTOR(n)
	if maj >= 17 {
		out.VectorSupported = true
		out.VectorTypes = []string{"VECTOR(1536)"}
		out.VectorIndexMethods = []string{"VECTOR"}
		out.VectorOpClasses = []string{"cosine", "euclidean", "dot"}
		out.IndexMethods = appendUniqueStr(out.IndexMethods, "VECTOR")
	}
}

func parseMajorMinor(ver string) (int, int) {
	m := verMajorMinorRe.FindStringSubmatch(ver)
	if len(m) != 3 {
		return 0, 0
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return maj, min
}

func appendUniqueStr(list []string, item string) []string {
	for _, existing := range list {
		if strings.EqualFold(existing, item) {
			return list
		}
	}
	return append(list, item)
}
