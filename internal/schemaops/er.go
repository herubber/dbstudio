package schemaops

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
)

// ERColumnSemanticTagInfo 字段安全语义徽标元数据定义（白名单 5 类，前后端与 SVG/MD/HTML 共享单一事实源）
type ERColumnSemanticTagInfo struct {
	Code      string `json:"code"`
	Label     string `json:"label"`
	ShortText string `json:"short_text"` // 用于离线 SVG 胶囊渲染（零 Emoji 缺字风险）
	Color     string `json:"color"`
}

// AllowedColumnSemanticTags 字段安全语义徽标白名单列表（严格约束，避免自由文本撑乱卡片行高）
var AllowedColumnSemanticTags = []ERColumnSemanticTagInfo{
	{Code: "encrypted", Label: "密文存储", ShortText: "密", Color: "#f59e0b"},
	{Code: "blind_index", Label: "盲索引", ShortText: "盲", Color: "#8b5cf6"},
	{Code: "masked", Label: "脱敏展示", ShortText: "脱", Color: "#06b6d4"},
	{Code: "immutable", Label: "历史不可变", ShortText: "定", Color: "#64748b"},
	{Code: "business_key", Label: "稳定业务键", ShortText: "键", Color: "#10b981"},
}

var allowedColumnSemanticTagMap = func() map[string]ERColumnSemanticTagInfo {
	m := make(map[string]ERColumnSemanticTagInfo, len(AllowedColumnSemanticTags))
	for _, it := range AllowedColumnSemanticTags {
		m[it.Code] = it
	}
	return m
}()

// NormalizeColumnSemanticTags 规范化并按白名单过滤去重列语义徽标
func NormalizeColumnSemanticTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		code := strings.ToLower(strings.TrimSpace(raw))
		if code == "" || seen[code] {
			continue
		}
		if _, ok := allowedColumnSemanticTagMap[code]; !ok {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ColumnSemanticTagMeta 查询指定语义徽标元数据
func ColumnSemanticTagMeta(code string) (ERColumnSemanticTagInfo, bool) {
	info, ok := allowedColumnSemanticTagMap[strings.ToLower(strings.TrimSpace(code))]
	return info, ok
}

// ERColumn 供 ER 图表卡片渲染与无损设计态建模的列定义（向后兼容旧版 6 字段快照）
type ERColumn struct {
	Name            string   `json:"name"`
	DataType        string   `json:"data_type"`
	Nullable        bool     `json:"nullable"`
	IsPrimaryKey    bool     `json:"is_primary_key"`
	IsForeignKey    bool     `json:"is_foreign_key"`
	DefaultExpr     string   `json:"default_expr,omitempty"`
	AutoIncrement   bool     `json:"auto_increment,omitempty"`
	Unique          bool     `json:"unique,omitempty"`
	GeneratedExpr   string   `json:"generated_expr,omitempty"`
	GeneratedStored bool     `json:"generated_stored,omitempty"`
	Comment         string   `json:"comment,omitempty"`
	SemanticTags    []string `json:"semantic_tags,omitempty"` // 白名单安全语义徽标：encrypted|blind_index|masked|immutable|business_key
}

// ERNode ER 图中的一张表实体节点（支持真实自省表、设计态草稿表及跨库/跨连接只读外部引用表，无损承载索引、外键与检查约束）
type ERNode struct {
	ID             string                  `json:"id"`
	Schema         string                  `json:"schema,omitempty"`
	Table          string                  `json:"table"`
	Comment        string                  `json:"comment,omitempty"`
	IsDraft        bool                    `json:"is_draft,omitempty"`
	SourceConnID   string                  `json:"source_conn_id,omitempty"`   // 仅跨库/跨连接外来表填写：原始连接 ID
	SourceConnName string                  `json:"source_conn_name,omitempty"` // 离线展示兜底名称（严禁用于鉴权）
	SourceDriver   string                  `json:"source_driver,omitempty"`    // 原始方言标识
	SourceDatabase string                  `json:"source_database,omitempty"`  // 原始数据库名称
	Engine         string                  `json:"engine,omitempty"`
	Charset        string                  `json:"charset,omitempty"`
	EstimatedRows  *int64                  `json:"estimated_rows,omitempty"` // 目录估算行数（pg_class.reltuples / TABLE_ROWS，供体量热力角标渲染）
	Columns        []ERColumn              `json:"columns" nullable:"false"`
	ForeignKeys    []catalog.ForeignKeyDef `json:"foreign_keys,omitempty"`
	Indexes        []catalog.IndexDef      `json:"indexes,omitempty"`
	Checks         []catalog.CheckDef      `json:"checks,omitempty"`
}

// MakeExternalNodeID 为跨库/跨连接外部引用表生成确定性命名空间节点 ID，防止不同库同名表覆盖碰撞
func MakeExternalNodeID(connID, database, schema, table string) string {
	cid := strings.TrimSpace(connID)
	db := strings.TrimSpace(database)
	base := makeNodeID(schema, table)
	return fmt.Sprintf("ext:%s:%s:%s", cid, db, base)
}

// IsExternalRefNode 判断表节点是否为跨连接/跨库的外部只读引用实表（非草稿，且携带显式外部来源字段）
func IsExternalRefNode(ent ERNode) bool {
	if ent.IsDraft {
		return false
	}
	return strings.TrimSpace(ent.SourceConnID) != "" || strings.TrimSpace(ent.SourceDatabase) != ""
}

// EffectiveNodeScope 解析表节点实际归属的连接 ID、数据库名与方言（外来表取节点自身来源，主库表继承图主作用域）
func EffectiveNodeScope(ent ERNode, primaryConnID, primaryDatabase, primaryDriver string) (connID, database, driver string) {
	connID = strings.TrimSpace(ent.SourceConnID)
	if connID == "" {
		connID = strings.TrimSpace(primaryConnID)
	}
	database = strings.TrimSpace(ent.SourceDatabase)
	if database == "" {
		database = strings.TrimSpace(primaryDatabase)
	}
	driver = strings.TrimSpace(ent.SourceDriver)
	if driver == "" {
		driver = strings.TrimSpace(primaryDriver)
	}
	return connID, database, driver
}

// IsNodeInPrimaryScope 判断节点是否归属画布的主连接与主数据库
func IsNodeInPrimaryScope(ent ERNode, primaryConnID, primaryDatabase string) bool {
	if ent.IsDraft {
		return true
	}
	if !IsExternalRefNode(ent) {
		return true
	}
	effConn, effDB, _ := EffectiveNodeScope(ent, primaryConnID, primaryDatabase, "")
	return strings.EqualFold(effConn, strings.TrimSpace(primaryConnID)) &&
		strings.EqualFold(effDB, strings.TrimSpace(primaryDatabase))
}

// CanHavePhysicalFKBetween 判断两张表之间物理上是否允许存在物理外键（跨连接一律禁止；非 MySQL 家族跨库亦禁止）
func CanHavePhysicalFKBetween(src, tgt ERNode, primaryConnID, primaryDatabase, primaryDriver string) bool {
	srcConn, srcDB, srcDrv := EffectiveNodeScope(src, primaryConnID, primaryDatabase, primaryDriver)
	tgtConn, tgtDB, _ := EffectiveNodeScope(tgt, primaryConnID, primaryDatabase, primaryDriver)
	if srcConn != "" && tgtConn != "" && !strings.EqualFold(srcConn, tgtConn) {
		return false
	}
	if srcDB != "" && tgtDB != "" && !strings.EqualFold(srcDB, tgtDB) {
		// MySQL / MariaDB / TiDB 同实例允许跨库物理外键，其余方言家族不允许
		d := core.DialectId(strings.ToLower(srcDrv))
		if d.Family() != core.FamilyMySQLLike {
			return false
		}
	}
	return true
}

// FormatNodeSourceBadge 生成外来表来源展示标签（同连接跨库展示 db，跨连接展示 connName/db）
func FormatNodeSourceBadge(ent ERNode, primaryConnID string) string {
	if !IsExternalRefNode(ent) {
		return ""
	}
	db := strings.TrimSpace(ent.SourceDatabase)
	cid := strings.TrimSpace(ent.SourceConnID)
	cname := strings.TrimSpace(ent.SourceConnName)
	sameConn := cid == "" || (strings.TrimSpace(primaryConnID) != "" && strings.EqualFold(cid, strings.TrimSpace(primaryConnID)))
	if sameConn {
		if db != "" {
			return db
		}
		return cname
	}
	if cname != "" && db != "" {
		return cname + "/" + db
	}
	if cname != "" {
		return cname
	}
	if db != "" {
		return db
	}
	return cid
}

// EREdge ER 图中的一条外键有向关系边（source 子表 → target 主表）
type EREdge struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SourceNodeID string `json:"source_node_id"`
	SourceColumn string `json:"source_column"`
	TargetNodeID string `json:"target_node_id"`
	TargetColumn string `json:"target_column"`
	OnDelete     string `json:"on_delete,omitempty"`
	OnUpdate     string `json:"on_update,omitempty"`
}

// ERDiagram 完整离线 ER 关系图数据包
type ERDiagram struct {
	Database        string   `json:"database,omitempty"`
	Schema          string   `json:"schema,omitempty"`
	Nodes           []ERNode `json:"nodes" nullable:"false"`
	Edges           []EREdge `json:"edges" nullable:"false"`
	TruncatedTables int      `json:"truncated_tables,omitempty"`
}

// ERPosition 二维画布坐标
type ERPosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// ERColumnPair 连线中的单组字段映射
type ERColumnPair struct {
	SourceColumn string `json:"sourceColumn"`
	TargetColumn string `json:"targetColumn"`
}

// SavedEREdgeData 持久化连线数据（与前端 erEdges.tsx ERFlowEdgeData 100% 协议对齐）
type SavedEREdgeData struct {
	Origin        string         `json:"origin"`                 // fk | custom | annotation
	RelationKind  string         `json:"relationKind,omitempty"` // logical(默认，业务弱关联) | planned_fk(待落库外键)
	SourceColumn  string         `json:"sourceColumn,omitempty"`
	TargetColumn  string         `json:"targetColumn,omitempty"`
	ColumnPairs   []ERColumnPair `json:"columnPairs,omitempty"`
	Cardinality   string         `json:"cardinality,omitempty"` // 1:1 | 1:N | N:1 | N:M
	Note          string         `json:"note,omitempty"`
	FKName        string         `json:"fkName,omitempty"`
	OnDelete      string         `json:"onDelete,omitempty"`
	OnUpdate      string         `json:"onUpdate,omitempty"`
	PathType      string         `json:"pathType,omitempty"`      // smoothstep | bezier
	BendOffset    float64        `json:"bendOffset,omitempty"`    // -0.35 ~ +0.35
	Bidirectional bool           `json:"bidirectional,omitempty"` // 仅 origin=annotation 生效：双向箭头
	Animated      bool           `json:"animated,omitempty"`      // 仅 origin=annotation 生效：虚线数据流动效
}

// SavedERNode 持久化画布表节点（与前端 SavedERPayload.nodes 100% 对齐）
type SavedERNode struct {
	ID          string     `json:"id"`
	Position    ERPosition `json:"position"`
	Width       int        `json:"width,omitempty"`
	Collapsed   bool       `json:"collapsed,omitempty"`
	AccentColor string     `json:"accentColor,omitempty"` // 可选表头色标：blue | emerald | purple | amber | rose | cyan | slate
	Locked      bool       `json:"locked,omitempty"`      // 单对象布局锁定（禁止拖动/缩放/删除）
	BundleID    string     `json:"bundleId,omitempty"`    // 多对象无框组合 ID（整体联动平移）
	Entity      ERNode     `json:"entity"`
}

// EREnumItem 枚举/状态码字典卡片的单条码值定义
type EREnumItem struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	Note  string `json:"note,omitempty"`
}

// SavedERAnnotationData 持久化画布标注数据（与前端 erAnnotations.tsx 100% 对齐）
type SavedERAnnotationData struct {
	Title        string       `json:"title,omitempty"`
	Description  string       `json:"description,omitempty"`
	Variant      string       `json:"variant,omitempty"`   // textNote: text | note
	Shape        string       `json:"shape,omitempty"`     // shapeBadge: rounded | pill | diamond | cylinder | queue
	Icon         string       `json:"icon,omitempty"`      // shapeBadge 可选前缀小图标: none | service | user | clock | cloud
	ZoneStyle    string       `json:"zoneStyle,omitempty"` // groupZone 样式: box(默认) | lane(左侧 4px 强调条横向泳道)
	Text         string       `json:"text,omitempty"`
	Color        string       `json:"color"` // blue | emerald | purple | amber | rose | cyan | slate | none
	BorderStyle  string       `json:"borderStyle,omitempty"`
	FontSize     string       `json:"fontSize,omitempty"`     // sm | md | lg | xl
	Align        string       `json:"align,omitempty"`        // left | center | right
	Members      []string     `json:"members,omitempty"`      // groupZone 成员节点 ID 列表（供自动包框与溢出检测）
	EnumItems    []EREnumItem `json:"enumItems,omitempty"`    // enumCard 枚举码值清单
	TargetColumn string       `json:"targetColumn,omitempty"` // enumCard/textNote 字段级锚定的目标列名
}

// SavedERAnnotation 持久化画布标注节点（groupZone | textNote | shapeBadge | enumCard）
type SavedERAnnotation struct {
	ID       string                `json:"id"`
	Type     string                `json:"type"` // groupZone | textNote | shapeBadge | enumCard
	Position ERPosition            `json:"position"`
	Width    int                   `json:"width"`
	Height   int                   `json:"height"`
	Locked   bool                  `json:"locked,omitempty"`   // 单对象布局锁定
	BundleID string                `json:"bundleId,omitempty"` // 多对象无框组合 ID
	Data     SavedERAnnotationData `json:"data"`
}

// SavedEREdge 持久化画布连线
type SavedEREdge struct {
	ID           string          `json:"id"`
	Source       string          `json:"source"`
	Target       string          `json:"target"`
	SourceHandle string          `json:"sourceHandle,omitempty"`
	TargetHandle string          `json:"targetHandle,omitempty"`
	Data         SavedEREdgeData `json:"data"`
}

// SavedEROptions 持久化画布视图选项
type SavedEROptions struct {
	ShowComments   bool   `json:"showComments"`
	HideIsolated   bool   `json:"hideIsolated"`
	CompactColumns bool   `json:"compactColumns,omitempty"`
	EdgeLabelMode  string `json:"edgeLabelMode,omitempty"`  // compact | full | hidden
	Notation       string `json:"notation,omitempty"`       // arrow(默认) | crowsfoot(专业鸦足记法)
	HideLegend     bool   `json:"hideLegend,omitempty"`     // 是否折叠画布右下角/右上角图例
	LayoutLocked   bool   `json:"layoutLocked,omitempty"`   // 画布全局布局锁定态（防误拖只读阅览）
	AudienceMode   string `json:"audienceMode,omitempty"`   // developer(默认，研发技术视图) | business(大白话业务视图：表头主显中文注释，自动折叠通用审计列)
	ShowGuardrails bool   `json:"showGuardrails,omitempty"` // 是否在表卡片中提炼展示数据库防呆红线（CHECK / 部分唯一索引 / 不可变列）
	ShowRowCounts  bool   `json:"showRowCounts,omitempty"`  // 是否在表头叠加真实数据体量与冷热角标（如 66.5万行·大表 / 1行·配置 / 只追加·审计）
}

// SavedERView 单模型多子视图（Saved Lens）：仅保存可见节点集合与专属坐标覆写，底层与全量画布 100% 共享表结构、连线与场景
type SavedERView struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Description    string                `json:"description,omitempty"`
	VisibleNodeIDs []string              `json:"visibleNodeIds" nullable:"false"`
	Positions      map[string]ERPosition `json:"positions,omitempty"`
}

// SavedERPayload 与前端 ERDiagramWorkspace 完全一致的 v1 画布快照协议
type SavedERPayload struct {
	Version     int                 `json:"version"`
	Nodes       []SavedERNode       `json:"nodes"`
	Annotations []SavedERAnnotation `json:"annotations,omitempty"`
	Edges       []SavedEREdge       `json:"edges"`
	Views       []SavedERView       `json:"views,omitempty"`
	Options     SavedEROptions      `json:"options"`
}

// PruneRemovedNodeIDsFromViews 从所有子视图中同步清理已删除的节点 ID 及其专属坐标
func PruneRemovedNodeIDsFromViews(payload *SavedERPayload, removedSet map[string]bool) {
	if payload == nil || len(payload.Views) == 0 || len(removedSet) == 0 {
		return
	}
	for i := range payload.Views {
		v := &payload.Views[i]
		if len(v.VisibleNodeIDs) > 0 {
			kept := make([]string, 0, len(v.VisibleNodeIDs))
			for _, id := range v.VisibleNodeIDs {
				if !removedSet[id] {
					kept = append(kept, id)
				}
			}
			v.VisibleNodeIDs = kept
		}
		for id := range removedSet {
			delete(v.Positions, id)
		}
	}
}

// RemapNodeIDsInViews 在草稿表转正导致节点 ID 升级（如 users -> public.users）时同步重写所有子视图引用
func RemapNodeIDsInViews(payload *SavedERPayload, idRemap map[string]string) {
	if payload == nil || len(payload.Views) == 0 || len(idRemap) == 0 {
		return
	}
	for i := range payload.Views {
		v := &payload.Views[i]
		if len(v.VisibleNodeIDs) > 0 {
			seen := make(map[string]bool, len(v.VisibleNodeIDs))
			nextIDs := make([]string, 0, len(v.VisibleNodeIDs))
			for _, id := range v.VisibleNodeIDs {
				if mapped, ok := idRemap[id]; ok {
					id = mapped
				}
				if !seen[id] {
					seen[id] = true
					nextIDs = append(nextIDs, id)
				}
			}
			v.VisibleNodeIDs = nextIDs
		}
		if len(v.Positions) > 0 {
			nextPos := make(map[string]ERPosition, len(v.Positions))
			for id, pos := range v.Positions {
				if mapped, ok := idRemap[id]; ok {
					id = mapped
				}
				nextPos[id] = pos
			}
			v.Positions = nextPos
		}
	}
}

// ParseSavedERPayload 安全反序列化画布快照 JSON（自动归一化空切片与默认视图选项）
func ParseSavedERPayload(raw string) (SavedERPayload, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return SavedERPayload{
			Version: 1,
			Nodes:   []SavedERNode{},
			Edges:   []SavedEREdge{},
			Options: SavedEROptions{ShowComments: true, EdgeLabelMode: "compact"},
		}, nil
	}
	var p SavedERPayload
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return SavedERPayload{}, fmt.Errorf("解析 ER 图画布快照失败: %w", err)
	}
	if p.Version <= 0 {
		p.Version = 1
	}
	if p.Nodes == nil {
		p.Nodes = []SavedERNode{}
	}
	if p.Edges == nil {
		p.Edges = []SavedEREdge{}
	}
	if p.Options.EdgeLabelMode == "" {
		p.Options.EdgeLabelMode = "compact"
	}
	return p, nil
}

// MarshalSavedERPayload 序列化画布快照为标准 JSON
func MarshalSavedERPayload(p SavedERPayload) (string, error) {
	if p.Version <= 0 {
		p.Version = 1
	}
	if p.Nodes == nil {
		p.Nodes = []SavedERNode{}
	}
	if p.Edges == nil {
		p.Edges = []SavedEREdge{}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// BuildERDiagram 从批量自省出的权威 TableSchema 列表构建 ER 节点与外键关系边（无损保留默认值、自增、索引与检查约束）
func BuildERDiagram(database, schema string, tables []catalog.TableSchema) ERDiagram {
	nodeIDByKey := make(map[string]string, len(tables)*2)
	nodes := make([]ERNode, 0, len(tables))

	for _, ts := range tables {
		nid := makeNodeID(ts.Schema, ts.Name)
		nodeIDByKey[strings.ToLower(ts.Name)] = nid
		if ts.Schema != "" {
			nodeIDByKey[strings.ToLower(ts.Schema+"."+ts.Name)] = nid
		}

		fkColSet := make(map[string]bool)
		for _, fk := range ts.ForeignKeys {
			for _, col := range fk.Columns {
				fkColSet[strings.ToLower(col)] = true
			}
		}
		singleUniqueSet := make(map[string]bool)
		for _, idx := range ts.Indexes {
			if idx.Unique && !idx.Primary && len(idx.Columns) == 1 {
				singleUniqueSet[strings.ToLower(idx.Columns[0])] = true
			}
		}

		cols := make([]ERColumn, 0, len(ts.Columns))
		for _, c := range ts.Columns {
			defVal := ""
			if c.DefaultExpr != nil {
				defVal = *c.DefaultExpr
			}
			cols = append(cols, ERColumn{
				Name:            c.Name,
				DataType:        c.DataType,
				Nullable:        c.Nullable,
				IsPrimaryKey:    c.IsPrimaryKey,
				IsForeignKey:    fkColSet[strings.ToLower(c.Name)],
				DefaultExpr:     defVal,
				AutoIncrement:   c.AutoIncrement,
				Unique:          singleUniqueSet[strings.ToLower(c.Name)],
				GeneratedExpr:   c.GeneratedExpr,
				GeneratedStored: c.GeneratedStored,
				Comment:         c.Comment,
			})
		}

		var nonPKIndexes []catalog.IndexDef
		for _, idx := range ts.Indexes {
			if !idx.Primary {
				nonPKIndexes = append(nonPKIndexes, idx)
			}
		}

		var fks []catalog.ForeignKeyDef
		if len(ts.ForeignKeys) > 0 {
			fks = append([]catalog.ForeignKeyDef(nil), ts.ForeignKeys...)
		}

		nodes = append(nodes, ERNode{
			ID:          nid,
			Schema:      ts.Schema,
			Table:       ts.Name,
			Comment:     ts.Comment,
			IsDraft:     false,
			Engine:      ts.Engine,
			Charset:     ts.Charset,
			Columns:     cols,
			ForeignKeys: fks,
			Indexes:     nonPKIndexes,
			Checks:      ts.Checks,
		})
	}

	edges := make([]EREdge, 0)
	edgeSeq := 0
	for _, ts := range tables {
		srcID := makeNodeID(ts.Schema, ts.Name)
		for _, fk := range ts.ForeignKeys {
			targetKey := strings.ToLower(fk.RefTable)
			if fk.RefSchema != "" {
				if _, ok := nodeIDByKey[strings.ToLower(fk.RefSchema+"."+fk.RefTable)]; ok {
					targetKey = strings.ToLower(fk.RefSchema + "." + fk.RefTable)
				}
			}
			tgtID, ok := nodeIDByKey[targetKey]
			if !ok {
				tgtID, ok = nodeIDByKey[strings.ToLower(fk.RefTable)]
			}
			if !ok {
				continue
			}
			srcCol := ""
			if len(fk.Columns) > 0 {
				srcCol = strings.Join(fk.Columns, ",")
			}
			tgtCol := ""
			if len(fk.RefColumns) > 0 {
				tgtCol = strings.Join(fk.RefColumns, ",")
			}
			edgeSeq++
			edges = append(edges, EREdge{
				ID:           fmt.Sprintf("fk-%d-%s-%s", edgeSeq, srcID, tgtID),
				Name:         fk.Name,
				SourceNodeID: srcID,
				SourceColumn: srcCol,
				TargetNodeID: tgtID,
				TargetColumn: tgtCol,
				OnDelete:     fk.OnDelete,
				OnUpdate:     fk.OnUpdate,
			})
		}
	}

	return ERDiagram{
		Database: database,
		Schema:   schema,
		Nodes:    nodes,
		Edges:    edges,
	}
}

// ERNodeToTableSchema 将 ER 表节点（含规划/物理外键边）无损转换为权威 catalog.TableSchema，供 DdlEmitter/数据字典/Diff 复用
func ERNodeToTableSchema(node ERNode, edges []SavedEREdge, nodeByID map[string]ERNode, includePlannedFK bool) catalog.TableSchema {
	cols := make([]catalog.ColumnDef, 0, len(node.Columns))
	pkCols := make([]string, 0)
	existingSingleUnique := make(map[string]bool)
	indexes := make([]catalog.IndexDef, 0, len(node.Indexes))
	for _, idx := range node.Indexes {
		indexes = append(indexes, idx)
		if idx.Unique && len(idx.Columns) == 1 {
			existingSingleUnique[strings.ToLower(idx.Columns[0])] = true
		}
	}

	for i, c := range node.Columns {
		var defPtr *string
		if strings.TrimSpace(c.DefaultExpr) != "" {
			v := c.DefaultExpr
			defPtr = &v
		}
		if c.IsPrimaryKey {
			pkCols = append(pkCols, c.Name)
		}
		if c.Unique && !c.IsPrimaryKey && !existingSingleUnique[strings.ToLower(c.Name)] {
			indexes = append(indexes, catalog.IndexDef{
				Name:    fmt.Sprintf("uk_%s_%s", sanitizeIdentPart(node.Table), sanitizeIdentPart(c.Name)),
				Columns: []string{c.Name},
				Unique:  true,
			})
			existingSingleUnique[strings.ToLower(c.Name)] = true
		}
		cols = append(cols, catalog.ColumnDef{
			Name:            c.Name,
			Ordinal:         i + 1,
			DataType:        c.DataType,
			Nullable:        c.Nullable && !c.IsPrimaryKey,
			DefaultExpr:     defPtr,
			AutoIncrement:   c.AutoIncrement,
			IsPrimaryKey:    c.IsPrimaryKey,
			GeneratedExpr:   c.GeneratedExpr,
			GeneratedStored: c.GeneratedStored,
			Comment:         c.Comment,
		})
	}

	fks := make([]catalog.ForeignKeyDef, 0)
	seenFK := make(map[string]bool)
	for _, e := range edges {
		if e.Source != node.ID {
			continue
		}
		if e.Data.Origin == "annotation" {
			continue
		}
		isPhysical := e.Data.Origin == "fk"
		isPlanned := e.Data.Origin == "custom" && strings.EqualFold(e.Data.RelationKind, "planned_fk")
		if !isPhysical && !(includePlannedFK && isPlanned) {
			continue
		}
		pairs := EdgeColumnPairs(e.Data)
		var srcCols, tgtCols []string
		for _, p := range pairs {
			if strings.TrimSpace(p.SourceColumn) != "" && strings.TrimSpace(p.TargetColumn) != "" {
				srcCols = append(srcCols, strings.TrimSpace(p.SourceColumn))
				tgtCols = append(tgtCols, strings.TrimSpace(p.TargetColumn))
			}
		}
		if len(srcCols) == 0 || len(tgtCols) == 0 {
			continue
		}
		tgtNode, ok := nodeByID[e.Target]
		if !ok {
			continue
		}
		sig := strings.ToLower(fmt.Sprintf("%s->%s.%s:%s", strings.Join(srcCols, ","), tgtNode.Schema, tgtNode.Table, strings.Join(tgtCols, ",")))
		if seenFK[sig] {
			continue
		}
		seenFK[sig] = true
		fkName := strings.TrimSpace(e.Data.FKName)
		if fkName == "" {
			fkName = fmt.Sprintf("fk_%s_%s", sanitizeIdentPart(node.Table), sanitizeIdentPart(strings.Join(srcCols, "_")))
			if len(fkName) > 60 {
				fkName = fkName[:60]
			}
		}
		fks = append(fks, catalog.ForeignKeyDef{
			Name:       fkName,
			Columns:    srcCols,
			RefSchema:  tgtNode.Schema,
			RefTable:   tgtNode.Table,
			RefColumns: tgtCols,
			OnDelete:   e.Data.OnDelete,
			OnUpdate:   e.Data.OnUpdate,
		})
	}

	checks := node.Checks
	if checks == nil {
		checks = []catalog.CheckDef{}
	}

	return catalog.TableSchema{
		Schema:      node.Schema,
		Name:        node.Table,
		Kind:        catalog.KindTable,
		Comment:     node.Comment,
		Engine:      node.Engine,
		Charset:     node.Charset,
		Columns:     cols,
		PrimaryKey:  pkCols,
		Indexes:     indexes,
		ForeignKeys: fks,
		Checks:      checks,
		Triggers:    []catalog.TriggerDef{},
	}
}

// EdgeColumnPairs 统一提取一条连线的字段映射对（兼容旧版逗号串与新版 ColumnPairs）
func EdgeColumnPairs(data SavedEREdgeData) []ERColumnPair {
	if len(data.ColumnPairs) > 0 {
		out := make([]ERColumnPair, 0, len(data.ColumnPairs))
		for _, p := range data.ColumnPairs {
			sc := strings.TrimSpace(p.SourceColumn)
			tc := strings.TrimSpace(p.TargetColumn)
			if sc != "" || tc != "" {
				out = append(out, ERColumnPair{SourceColumn: sc, TargetColumn: tc})
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	srcParts := splitCSVTrim(data.SourceColumn)
	tgtParts := splitCSVTrim(data.TargetColumn)
	n := max(len(srcParts), len(tgtParts))
	if n == 0 {
		return nil
	}
	out := make([]ERColumnPair, 0, n)
	for i := 0; i < n; i++ {
		var sc, tc string
		if i < len(srcParts) {
			sc = srcParts[i]
		}
		if i < len(tgtParts) {
			tc = tgtParts[i]
		}
		out = append(out, ERColumnPair{SourceColumn: sc, TargetColumn: tc})
	}
	return out
}

func splitCSVTrim(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func sanitizeIdentPart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" {
		return "ref"
	}
	return res
}

func makeNodeID(schema, table string) string {
	sch := strings.TrimSpace(schema)
	tbl := strings.TrimSpace(table)
	if sch != "" {
		return sch + "." + tbl
	}
	return tbl
}
