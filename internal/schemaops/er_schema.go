package schemaops

// 精简嵌套 ER JSON Schema 单一事实源（供 MCP Server 与内置 AI 助手共享，严禁 $ref/$defs/oneOf，确保全模型客户端 100% 兼容）

func ERPositionSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"x": map[string]any{"type": "number"},
			"y": map[string]any{"type": "number"},
		},
	}
}

func ERRelativePlaceSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"near": map[string]any{"type": "string", "description": "参照表名、跨库自然键（如 user_db.users / local.users）或标注 ID"},
			"side": map[string]any{"type": "string", "enum": []string{"right", "left", "bottom", "top"}},
			"gap":  map[string]any{"type": "number", "description": "间距像素（默认 80）"},
		},
	}
}

func ERExternalTableSourceItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"conn_id":              map[string]any{"type": "string", "description": "可选：外部数据库连接 ID；留空默认复用图主连接（适合 MySQL/TiDB/PG 同实例跨库）；无主连接时必填"},
			"database":             map[string]any{"type": "string", "description": "目标数据库名（同连接跨库必填；跨连接留空则取目标连接默认库）"},
			"schema":               map[string]any{"type": "string", "description": "可选：目标默认模式名（tables 内亦支持 schema.table）"},
			"tables":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "推荐：按需引入的外部物理表清单"},
			"introspect_all":       map[string]any{"type": "boolean", "description": "默认 false；显式 true 且 tables 为空时按安全上限最多拉取 50 表"},
			"include_physical_fks": map[string]any{"type": "boolean", "description": "可选：是否自动提取该外部库组内表间物理外键（默认 true）"},
		},
	}
}

func ERDraftColumnItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":           map[string]any{"type": "string"},
			"data_type":      map[string]any{"type": "string"},
			"nullable":       map[string]any{"type": "boolean"},
			"is_primary_key": map[string]any{"type": "boolean"},
			"is_foreign_key": map[string]any{"type": "boolean"},
			"default_expr":   map[string]any{"type": "string"},
			"auto_increment": map[string]any{"type": "boolean"},
			"unique":         map[string]any{"type": "boolean"},
			"comment":        map[string]any{"type": "string"},
			"semantic_tags": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": []string{"encrypted", "blind_index", "masked", "immutable", "business_key"}},
				"description": "可选：字段安全语义徽标（encrypted=密文 / blind_index=盲索引 / masked=脱敏 / immutable=历史不可变 / business_key=稳定业务键）",
			},
		},
		"required": []string{"name", "data_type"},
	}
}

func ERDraftTableItemSchema(includePatchFields bool) map[string]any {
	props := map[string]any{
		"table":        map[string]any{"type": "string"},
		"schema":       map[string]any{"type": "string"},
		"comment":      map[string]any{"type": "string"},
		"engine":       map[string]any{"type": "string"},
		"charset":      map[string]any{"type": "string"},
		"columns":      map[string]any{"type": "array", "items": ERDraftColumnItemSchema()},
		"indexes":      map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "unique": map[string]any{"type": "boolean"}, "columns": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}}},
		"checks":       map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "expression": map[string]any{"type": "string"}}}},
		"position":     ERPositionSchema(),
		"place":        ERRelativePlaceSchema(),
		"width":        map[string]any{"type": "integer"},
		"collapsed":    map[string]any{"type": "boolean"},
		"accent_color": map[string]any{"type": "string", "enum": []string{"", "blue", "emerald", "purple", "amber", "rose", "cyan", "slate"}},
	}
	if includePatchFields {
		props["upsert_columns"] = map[string]any{"type": "array", "items": ERDraftColumnItemSchema()}
		props["remove_columns"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"table"},
	}
}

func ERColumnTagPatchSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"table":  map[string]any{"type": "string", "description": "目标表名或跨库自然键"},
			"column": map[string]any{"type": "string", "description": "目标列名"},
			"tags": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": []string{"encrypted", "blind_index", "masked", "immutable", "business_key"}},
				"description": "安全语义徽标数组（传空数组 [] 清除该列标签）",
			},
		},
		"required": []string{"table", "column", "tags"},
	}
}

func ERNodeStyleItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"table":        map[string]any{"type": "string", "description": "表名或跨库自然键（如 user_db.users / prod/user_db.users / local.users）"},
			"position":     ERPositionSchema(),
			"place":        ERRelativePlaceSchema(),
			"width":        map[string]any{"type": "integer"},
			"collapsed":    map[string]any{"type": "boolean"},
			"accent_color": map[string]any{"type": "string", "enum": []string{"", "blue", "emerald", "purple", "amber", "rose", "cyan", "slate"}},
		},
		"required": []string{"table"},
	}
}

func ERRelationItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":            map[string]any{"type": "string"},
			"source":        map[string]any{"type": "string", "description": "源表名、跨库自然键（如 order_db.orders / user_db.users / local.users）或标注 ID"},
			"target":        map[string]any{"type": "string", "description": "目标表名、跨库自然键或标注 ID"},
			"source_column": map[string]any{"type": "string"},
			"target_column": map[string]any{"type": "string"},
			"column_pairs": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"sourceColumn": map[string]any{"type": "string"},
						"targetColumn": map[string]any{"type": "string"},
					},
				},
			},
			"relation_kind": map[string]any{"type": "string", "enum": []string{"logical", "planned_fk"}},
			"cardinality":   map[string]any{"type": "string", "enum": []string{"1:1", "1:N", "N:1", "N:M"}},
			"note":          map[string]any{"type": "string"},
			"fk_name":       map[string]any{"type": "string"},
			"on_delete":     map[string]any{"type": "string"},
			"on_update":     map[string]any{"type": "string"},
			"source_side":   map[string]any{"type": "string", "enum": []string{"auto", "left", "right", "top", "bottom"}},
			"target_side":   map[string]any{"type": "string", "enum": []string{"auto", "left", "right", "top", "bottom"}},
			"path_type":     map[string]any{"type": "string", "enum": []string{"smoothstep", "bezier"}},
			"bend_offset":   map[string]any{"type": "number"},
			"bidirectional": map[string]any{"type": "boolean", "description": "仅批注/架构连线生效：两端箭头"},
			"animated":      map[string]any{"type": "boolean", "description": "仅批注/架构连线生效：数据流虚线动画"},
		},
		"required": []string{"source", "target"},
	}
}

func ERAnnotationItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":           map[string]any{"type": "string"},
			"type":         map[string]any{"type": "string", "enum": []string{"groupZone", "textNote", "shapeBadge", "enumCard"}},
			"title":        map[string]any{"type": "string"},
			"description":  map[string]any{"type": "string"},
			"text":         map[string]any{"type": "string"},
			"variant":      map[string]any{"type": "string", "enum": []string{"note", "text"}},
			"shape":        map[string]any{"type": "string", "enum": []string{"rounded", "pill", "diamond", "cylinder", "queue"}},
			"icon":         map[string]any{"type": "string", "enum": []string{"none", "service", "user", "clock", "cloud"}},
			"zone_style":   map[string]any{"type": "string", "enum": []string{"box", "lane"}},
			"color":        map[string]any{"type": "string", "enum": []string{"blue", "emerald", "purple", "amber", "rose", "cyan", "slate", "none"}},
			"border_style": map[string]any{"type": "string", "enum": []string{"solid", "dashed"}},
			"font_size":    map[string]any{"type": "string", "enum": []string{"sm", "md", "lg", "xl"}},
			"align":        map[string]any{"type": "string", "enum": []string{"left", "center", "right"}},
			"members":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "分组框成员表名、跨库自然键（如 user_db.users）或标注 ID"},
			"attach_to":    map[string]any{"type": "string", "description": "附着目标表名/跨库自然键（如 orders / user_db.users）或字段级写法（如 orders.status / user_db.users.status）"},
			"enum_items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"code":  map[string]any{"type": "string"},
						"label": map[string]any{"type": "string"},
						"note":  map[string]any{"type": "string"},
					},
					"required": []string{"code", "label"},
				},
			},
			"clear_enum_items": map[string]any{"type": "boolean", "description": "局部更新已有 enumCard 时，仅在显式设为 true 时清空 enum_items（未传 enum_items 时默认保留原码值）"},
			"position":         ERPositionSchema(),
			"place":            ERRelativePlaceSchema(),
			"width":            map[string]any{"type": "integer"},
			"height":           map[string]any{"type": "integer"},
		},
		"required": []string{"type"},
	}
}

func EROptionsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"showComments":   map[string]any{"type": "boolean"},
			"hideIsolated":   map[string]any{"type": "boolean"},
			"compactColumns": map[string]any{"type": "boolean"},
			"edgeLabelMode":  map[string]any{"type": "string", "enum": []string{"compact", "full", "hidden"}},
			"notation":       map[string]any{"type": "string", "enum": []string{"arrow", "crowsfoot"}},
			"hideLegend":     map[string]any{"type": "boolean"},
			"audienceMode":   map[string]any{"type": "string", "enum": []string{"developer", "business"}, "description": "视图受众模式：developer（默认研发视图）| business（大白话业务视图：中文表/列注释为主标题，自动折叠 is_del/insert_time 等通用审计列）"},
			"showGuardrails": map[string]any{"type": "boolean", "description": "可选：是否在表卡片底部自动提炼展示数据库防呆红线（CHECK 约束、部分唯一索引与不可变/密文护栏）"},
			"showRowCounts":  map[string]any{"type": "boolean", "description": "可选：是否在表头叠加目录估算体量与冷热分层角标（如 66.5万行·大表 / 1行·配置 / 只追加·审计）"},
		},
	}
}

func ERViewInputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string", "description": "可选：子视图唯一 ID（更新已有视图或指定稳定 ID 时填写，留空自动生成）"},
			"name":        map[string]any{"type": "string", "description": "专题子视图名称（必填，如：仅 RBAC 鉴权 / 仅行政区划；未传 id 时按名称幂等更新）"},
			"description": map[string]any{"type": "string", "description": "可选：子视图业务范围说明"},
			"tables": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "该子视图可见的表名、跨库自然键（如 user_db.users）或节点 ID 清单（附着枚举卡与交集分组框自动跟随显示）",
			},
			"positions": map[string]any{
				"type":        "object",
				"description": "可选：该子视图专属节点坐标覆写映射（键为表名/自然键/节点 ID，值为 {x, y}；绝不影响全量主视图坐标）",
			},
		},
		"required": []string{"name", "tables"},
	}
}
