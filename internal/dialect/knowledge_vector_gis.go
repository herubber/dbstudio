package dialect

import "strings"

// enrichVectorAndGISKnowledge 为支持向量扩展（KingbaseES V9R1 / pgvector / MySQL 9 / MariaDB / TiDB / OceanBase / Oracle 23ai）
// 与 GIS 空间的方言补充高频数据类型、函数签名与代码片段（仅在知识包尚未定义时补充，不覆盖显式配置）
func enrichVectorAndGISKnowledge(
	packKey string,
	types map[string]struct{},
	snippets map[string]DialectSnippet,
	funcs map[string]FunctionDoc,
) {
	addTypes := func(list ...string) {
		for _, t := range list {
			types[strings.ToUpper(t)] = struct{}{}
		}
	}
	addSnippet := func(sn DialectSnippet) {
		if _, exists := snippets[sn.Prefix]; !exists {
			snippets[sn.Prefix] = sn
		}
	}
	addFunc := func(fn FunctionDoc) {
		k := strings.ToUpper(fn.Name)
		if _, exists := funcs[k]; !exists {
			funcs[k] = fn
		}
	}

	switch strings.ToLower(packKey) {
	case "postgres", "kingbase", "kingbase-oracle", "opengauss", "polardb-pg", "polardb-o":
		addTypes("VECTOR", "HALFVEC", "SPARSEVEC", "GEOMETRY", "GEOGRAPHY")

		addFunc(FunctionDoc{
			Name:     "cosine_distance",
			Category: "scalar",
			Summary:  "向量余弦距离（等价于 <=> 操作符，值越小越相似）",
			Overloads: []FuncOverload{{
				Signature:  "cosine_distance(vector, vector)",
				InsertText: "cosine_distance(${1:embedding}, ${2:'[0.1,0.2]'::vector})",
				Returns:    "double precision",
				Params: []FuncParamDoc{
					{Name: "a", Desc: "向量列或向量字面量"},
					{Name: "b", Desc: "目标查询向量"},
				},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "l2_distance",
			Category: "scalar",
			Summary:  "向量欧氏距离（等价于 <-> 操作符）",
			Overloads: []FuncOverload{{
				Signature:  "l2_distance(vector, vector)",
				InsertText: "l2_distance(${1:embedding}, ${2:'[0.1,0.2]'::vector})",
				Returns:    "double precision",
				Params: []FuncParamDoc{
					{Name: "a", Desc: "向量列或向量字面量"},
					{Name: "b", Desc: "目标查询向量"},
				},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "inner_product",
			Category: "scalar",
			Summary:  "向量内积（点积，<#> 为负内积）",
			Overloads: []FuncOverload{{
				Signature:  "inner_product(vector, vector)",
				InsertText: "inner_product(${1:embedding}, ${2:'[0.1,0.2]'::vector})",
				Returns:    "double precision",
				Params: []FuncParamDoc{
					{Name: "a", Desc: "向量列"},
					{Name: "b", Desc: "目标查询向量"},
				},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "vector_dims",
			Category: "scalar",
			Summary:  "返回向量维度数量",
			Overloads: []FuncOverload{{
				Signature:  "vector_dims(vector)",
				InsertText: "vector_dims(${1:embedding})",
				Returns:    "integer",
				Params:     []FuncParamDoc{{Name: "v", Desc: "向量值"}},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "vector_norm",
			Category: "scalar",
			Summary:  "返回向量 L2 欧氏范数（模长）",
			Overloads: []FuncOverload{{
				Signature:  "vector_norm(vector)",
				InsertText: "vector_norm(${1:embedding})",
				Returns:    "double precision",
				Params:     []FuncParamDoc{{Name: "v", Desc: "向量值"}},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "ST_AsText",
			Category: "scalar",
			Summary:  "将空间几何对象转为人类可读的 WKT 文本（PostGIS / KGIS）",
			Overloads: []FuncOverload{{
				Signature:  "ST_AsText(geometry)",
				InsertText: "ST_AsText(${1:geom})",
				Returns:    "text",
				Params:     []FuncParamDoc{{Name: "geom", Desc: "空间几何列"}},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "ST_AsGeoJSON",
			Category: "scalar",
			Summary:  "将空间几何对象转为 GeoJSON 字符串（PostGIS / KGIS）",
			Overloads: []FuncOverload{{
				Signature:  "ST_AsGeoJSON(geometry)",
				InsertText: "ST_AsGeoJSON(${1:geom})",
				Returns:    "text",
				Params:     []FuncParamDoc{{Name: "geom", Desc: "空间几何列"}},
			}},
		})
		addFunc(FunctionDoc{
			Name:     "ST_GeomFromText",
			Category: "scalar",
			Summary:  "从 WKT 文本与 SRID 构造空间几何对象",
			Overloads: []FuncOverload{{
				Signature:  "ST_GeomFromText(wkt, srid)",
				InsertText: "ST_GeomFromText(${1:'POINT(116.397 39.908)'}, ${2:4326})",
				Returns:    "geometry",
				Params: []FuncParamDoc{
					{Name: "wkt", Desc: "WKT 几何字符串"},
					{Name: "srid", Desc: "坐标系 SRID，如 4326"},
				},
			}},
		})

		addSnippet(DialectSnippet{
			Prefix:     "knn",
			Label:      "向量余弦相似度 KNN 检索（Kingbase V9R1 / pgvector）",
			Doc:        "使用 <=> 余弦距离操作符按相似度倒序取 Top-K（配合 HNSW/IVFFlat 索引）",
			InsertText: "SELECT ${1:id}, 1 - (${2:embedding} <=> '${3:[0.1, 0.2, 0.3]}'::vector) AS similarity\nFROM ${4:table_name}\nORDER BY ${2:embedding} <=> '${3:[0.1, 0.2, 0.3]}'::vector\nLIMIT ${5:10};",
		})
		addSnippet(DialectSnippet{
			Prefix:     "hnsw",
			Label:      "创建 HNSW 向量索引（Kingbase V9R1 / pgvector）",
			Doc:        "创建高性能多层图近似最近邻向量索引",
			InsertText: "CREATE INDEX ${1:idx_tbl_embedding_hnsw}\nON ${2:table_name}\nUSING hnsw (${3:embedding} ${4:vector_cosine_ops})\nWITH (m = ${5:16}, ef_construction = ${6:64});",
		})
		addSnippet(DialectSnippet{
			Prefix:     "ivfflat",
			Label:      "创建 IVFFlat 向量索引（Kingbase V9R1 / pgvector）",
			Doc:        "创建聚类倒排向量索引（低内存占用）",
			InsertText: "CREATE INDEX ${1:idx_tbl_embedding_ivf}\nON ${2:table_name}\nUSING ivfflat (${3:embedding} ${4:vector_cosine_ops})\nWITH (lists = ${5:100});",
		})
		addSnippet(DialectSnippet{
			Prefix:     "partof",
			Label:      "创建分区子表（PARTITION OF）",
			Doc:        "PG / 金仓声明式分区子表挂载模板",
			InsertText: "CREATE TABLE ${1:parent_202601}\nPARTITION OF ${2:parent_table}\nFOR VALUES FROM ('${3:2026-01-01}') TO ('${4:2026-02-01}');",
		})
		addSnippet(DialectSnippet{
			Prefix:     "gis_near",
			Label:      "GIS 半径附近空间检索（ST_DWithin）",
			Doc:        "按 WGS84 经纬度半径（米）检索附近点位",
			InsertText: "SELECT ${1:*}\nFROM ${2:places}\nWHERE ST_DWithin(\n  ${3:geom}::geography,\n  ST_SetSRID(ST_MakePoint(${4:116.397}, ${5:39.908}), 4326)::geography,\n  ${6:1000}\n);",
		})

	case "mysql", "mariadb", "tidb", "oceanbase-mysql":
		addTypes("VECTOR", "GEOMETRY", "POINT", "LINESTRING", "POLYGON", "MULTIPOINT", "MULTIPOLYGON")
		addSnippet(DialectSnippet{
			Prefix:     "vec_idx",
			Label:      "创建向量索引（MariaDB / TiDB / OceanBase）",
			Doc:        "MySQL 协议族向量索引模板",
			InsertText: "CREATE VECTOR INDEX ${1:idx_emb} ON ${2:table_name} (${3:embedding});",
		})
		addSnippet(DialectSnippet{
			Prefix:     "gis_wkt",
			Label:      "MySQL 空间 WKT 文本查询",
			Doc:        "将 GEOMETRY/POINT 字段转为 WKT 字符串读取",
			InsertText: "SELECT ${1:id}, ST_AsText(${2:geom}) AS wkt, ST_SRID(${2:geom}) AS srid\nFROM ${3:table_name}\nLIMIT ${4:100};",
		})

	case "oracle", "dm", "oceanbase-oracle":
		addTypes("VECTOR", "SDO_GEOMETRY")
		addSnippet(DialectSnippet{
			Prefix:     "vec_idx",
			Label:      "Oracle 23ai 向量索引",
			Doc:        "创建内存近邻图向量索引（COSINE / EUCLIDEAN）",
			InsertText: "CREATE VECTOR INDEX ${1:IDX_EMB_VEC} ON ${2:TABLE_NAME} (${3:EMBEDDING})\nORGANIZATION INMEMORY NEIGHBOR GRAPH\nDISTANCE ${4:COSINE};",
		})

	case "sqlserver", "mssql":
		addTypes("VECTOR", "GEOMETRY", "GEOGRAPHY")
	}
}
