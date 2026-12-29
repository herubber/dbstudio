package schemaops

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERDraftColumnInput 设计态草稿列定义入参
type ERDraftColumnInput struct {
	Name          string `json:"name"`
	DataType      string `json:"data_type"`
	Nullable      *bool  `json:"nullable,omitempty"`
	IsPrimaryKey  bool   `json:"is_primary_key,omitempty"`
	IsForeignKey  bool   `json:"is_foreign_key,omitempty"`
	DefaultExpr   string `json:"default_expr,omitempty"`
	AutoIncrement bool   `json:"auto_increment,omitempty"`
	Unique        bool   `json:"unique,omitempty"`
	Comment       string `json:"comment,omitempty"`
}

// ERDraftTableInput 设计态草稿表入参（创建或按表名幂等 Upsert）
type ERDraftTableInput struct {
	Table         string               `json:"table"`
	Schema        string               `json:"schema,omitempty"`
	Comment       string               `json:"comment,omitempty"`
	Engine        string               `json:"engine,omitempty"`
	Charset       string               `json:"charset,omitempty"`
	Columns       []ERDraftColumnInput `json:"columns,omitempty"`        // 完整列定义（新建表必填，更新时传入表示整表列覆盖）
	UpsertColumns []ERDraftColumnInput `json:"upsert_columns,omitempty"` // 增量增改列（仅 patch 场景）
	RemoveColumns []string             `json:"remove_columns,omitempty"` // 增量删除列名（仅 patch 场景）
	Indexes       []catalog.IndexDef   `json:"indexes,omitempty"`
	Checks        []catalog.CheckDef   `json:"checks,omitempty"`
	Position      *ERPosition          `json:"position,omitempty"`
	Place         *RelativePlacement   `json:"place,omitempty"`
	Width         int                  `json:"width,omitempty"`
	Collapsed     *bool                `json:"collapsed,omitempty"`
	AccentColor   string               `json:"accent_color,omitempty"` // 可选表头色标：blue|emerald|purple|amber|rose|cyan|slate
}

// ERNodeStyleInput 仅调整表节点几何与展示样式（不改动列定义，极省 Token）
type ERNodeStyleInput struct {
	Table       string             `json:"table"` // 表名或节点 ID（自动兼容 schema.table 与裸表名）
	Position    *ERPosition        `json:"position,omitempty"`
	Place       *RelativePlacement `json:"place,omitempty"`
	Width       int                `json:"width,omitempty"`
	Collapsed   *bool              `json:"collapsed,omitempty"`
	AccentColor *string            `json:"accent_color,omitempty"` // 传 "" 可清除色标
}

// ERRelationInput 声明式逻辑关系/规划外键/批注连线入参（屏蔽 React Flow 底层 Handle 细节）
type ERRelationInput struct {
	ID            string         `json:"id,omitempty"`
	Source        string         `json:"source"`                  // 源表名/节点 ID 或标注 ID
	Target        string         `json:"target"`                  // 目标表名/节点 ID 或标注 ID
	SourceColumn  string         `json:"source_column,omitempty"` // 单列简写
	TargetColumn  string         `json:"target_column,omitempty"` // 单列简写
	ColumnPairs   []ERColumnPair `json:"column_pairs,omitempty"`  // 多列复合关联
	RelationKind  string         `json:"relation_kind,omitempty"` // logical(默认，业务弱关联) | planned_fk(待落库外键)
	Cardinality   string         `json:"cardinality,omitempty"`   // 1:1 | 1:N | N:1 | N:M
	Note          string         `json:"note,omitempty"`          // 业务语义备注
	FKName        string         `json:"fk_name,omitempty"`       // 可选外键约束名
	OnDelete      string         `json:"on_delete,omitempty"`     // 可选 ON DELETE 动作
	OnUpdate      string         `json:"on_update,omitempty"`     // 可选 ON UPDATE 动作
	SourceSide    string         `json:"source_side,omitempty"`   // auto(默认) | left | right | top | bottom
	TargetSide    string         `json:"target_side,omitempty"`   // auto(默认) | left | right | top | bottom
	PathType      string         `json:"path_type,omitempty"`     // smoothstep | bezier
	BendOffset    *float64       `json:"bend_offset,omitempty"`   // -0.35 ~ +0.35
	Bidirectional bool           `json:"bidirectional,omitempty"` // 仅批注/架构连线生效：双向箭头
	Animated      bool           `json:"animated,omitempty"`      // 仅批注/架构连线生效：数据流虚线动画
}

// ERAnnotationInput 声明式分组框 / 文字说明 / 批注便签 / 标注图形 / 枚举字典卡入参
type ERAnnotationInput struct {
	ID          string             `json:"id,omitempty"`
	Type        string             `json:"type"`                   // groupZone | textNote | shapeBadge | enumCard
	Title       string             `json:"title,omitempty"`        // groupZone / enumCard 标题
	Description string             `json:"description,omitempty"`  // groupZone 描述
	Text        string             `json:"text,omitempty"`         // textNote / shapeBadge 正文
	Variant     string             `json:"variant,omitempty"`      // textNote: note(默认) | text
	Shape       string             `json:"shape,omitempty"`        // shapeBadge: rounded(默认) | pill | diamond | cylinder | queue
	Icon        string             `json:"icon,omitempty"`         // shapeBadge 图标前缀: none | service | user | clock | cloud
	ZoneStyle   string             `json:"zone_style,omitempty"`   // groupZone: box(默认) | lane(横向泳道)
	Color       string             `json:"color,omitempty"`        // blue | emerald | purple | amber | rose | cyan | slate | none
	BorderStyle string             `json:"border_style,omitempty"` // solid | dashed
	FontSize    string             `json:"font_size,omitempty"`    // sm | md | lg | xl
	Align       string             `json:"align,omitempty"`        // left | center | right
	Members     []string           `json:"members,omitempty"`      // groupZone 成员表/标注列表（自动包裹计算宽高）
	AttachTo    string             `json:"attach_to,omitempty"`    // 快捷附着目标表（如 orders）或字段级写法（如 orders.status）
	EnumItems   []EREnumItem       `json:"enum_items,omitempty"`   // enumCard 枚举码值列表
	Position    *ERPosition        `json:"position,omitempty"`
	Place       *RelativePlacement `json:"place,omitempty"`
	Width       int                `json:"width,omitempty"`
	Height      int                `json:"height,omitempty"`
}

// ComposeERRequest 语义化创建（或克隆并增强）ER 关系图请求
type ComposeERRequest struct {
	Name               string              `json:"name"`
	Description        string              `json:"description,omitempty"`
	ConnID             string              `json:"conn_id,omitempty"`
	Database           string              `json:"database,omitempty"`
	Schema             string              `json:"schema,omitempty"`
	Driver             string              `json:"driver,omitempty"`
	CloneFromID        string              `json:"clone_from_id,omitempty"` // 可选：从已有 ER 图克隆再叠加本次编辑
	IntrospectAll      *bool               `json:"introspect_all,omitempty"`
	IntrospectTables   []string            `json:"introspect_tables,omitempty"`
	IncludePhysicalFKs *bool               `json:"include_physical_fks,omitempty"`
	DraftTables        []ERDraftTableInput `json:"draft_tables,omitempty"`
	Relations          []ERRelationInput   `json:"relations,omitempty"`
	Annotations        []ERAnnotationInput `json:"annotations,omitempty"`
	NodeStyles         []ERNodeStyleInput  `json:"node_styles,omitempty"`
	LayoutMode         string              `json:"layout_mode,omitempty"` // auto(默认) | grid | manual
	Options            *SavedEROptions     `json:"options,omitempty"`
	DryRun             bool                `json:"dry_run,omitempty"`
}

// PatchERRequest 面向业务自然键的幂等增量修改 ER 关系图请求
type PatchERRequest struct {
	DiagramID           string              `json:"diagram_id"`
	ExpectedUpdatedAtMs int64               `json:"expected_updated_at_ms,omitempty"`
	ChangeSummary       string              `json:"change_summary,omitempty"`
	Name                *string             `json:"name,omitempty"`
	Description         *string             `json:"description,omitempty"`
	ConnID              *string             `json:"conn_id,omitempty"`  // 可选：为无连接设计草稿图后绑定数据库连接（或切换连接）
	Database            *string             `json:"database,omitempty"` // 可选：后绑定或更新归属数据库名
	Schema              *string             `json:"schema,omitempty"`   // 可选：后绑定或更新归属默认模式名
	Driver              *string             `json:"driver,omitempty"`
	RefreshFromDB       bool                `json:"refresh_from_db,omitempty"`
	AddIntrospectTables []string            `json:"add_introspect_tables,omitempty"`
	UpsertDraftTables   []ERDraftTableInput `json:"upsert_draft_tables,omitempty"`
	RemoveTables        []string            `json:"remove_tables,omitempty"`
	MoveOrStyleNodes    []ERNodeStyleInput  `json:"move_or_style_nodes,omitempty"`
	UpsertRelations     []ERRelationInput   `json:"upsert_relations,omitempty"`
	RemoveRelationIDs   []string            `json:"remove_relation_ids,omitempty"`
	UpsertAnnotations   []ERAnnotationInput `json:"upsert_annotations,omitempty"`
	RemoveAnnotationIDs []string            `json:"remove_annotation_ids,omitempty"`
	Relayout            bool                `json:"relayout,omitempty"`
	LayoutMode          string              `json:"layout_mode,omitempty"` // auto | grid | manual
	Options             *SavedEROptions     `json:"options,omitempty"`
	DryRun              bool                `json:"dry_run,omitempty"`
}

// ERDiagramStats ER 图统计计数摘要
type ERDiagramStats struct {
	TotalTables      int `json:"total_tables"`
	RealTables       int `json:"real_tables"`
	DraftTables      int `json:"draft_tables"`
	PhysicalFKs      int `json:"physical_fks"`
	PlannedFKs       int `json:"planned_fks"`
	LogicalRelations int `json:"logical_relations"`
	AnnotationEdges  int `json:"annotation_edges"`
	Groups           int `json:"groups"`
	NotesAndShapes   int `json:"notes_and_shapes"`
	EnumCards        int `json:"enum_cards,omitempty"`
}

// ERSemanticNode 分级语义视图中的表摘要
type ERSemanticNode struct {
	ID             string     `json:"id"`
	Schema         string     `json:"schema,omitempty"`
	Table          string     `json:"table"`
	Comment        string     `json:"comment,omitempty"`
	IsDraft        bool       `json:"is_draft,omitempty"`
	SourceConnID   string     `json:"source_conn_id,omitempty"`
	SourceConnName string     `json:"source_conn_name,omitempty"`
	SourceDriver   string     `json:"source_driver,omitempty"`
	SourceDatabase string     `json:"source_database,omitempty"`
	ColumnCount    int        `json:"column_count"`
	PrimaryKey     []string   `json:"primary_key" nullable:"false"`
	Columns        []ERColumn `json:"columns,omitempty"` // summary 省略；compact 仅含 PK/FK/连线列；full 含全部列
	HiddenColumns  int        `json:"hidden_columns,omitempty"`
	Bounds         *ERRect    `json:"bounds,omitempty"` // compact/full 提供
}

// ERSemanticEdge 分级语义视图中的连线摘要
type ERSemanticEdge struct {
	ID           string         `json:"id"`
	Origin       string         `json:"origin"`
	RelationKind string         `json:"relation_kind,omitempty"`
	Source       string         `json:"source"`
	Target       string         `json:"target"`
	ColumnPairs  []ERColumnPair `json:"column_pairs,omitempty"`
	Cardinality  string         `json:"cardinality,omitempty"`
	Note         string         `json:"note,omitempty"`
	FKName       string         `json:"fk_name,omitempty"`
}

// ERSemanticAnnotation 分级语义视图中的分组与批注摘要
type ERSemanticAnnotation struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Text        string   `json:"text,omitempty"`
	Color       string   `json:"color,omitempty"`
	Members     []string `json:"members,omitempty"`
	Bounds      *ERRect  `json:"bounds,omitempty"`
}

// ERSemanticView 供外部 Agent 与内置 AI 消费的去噪语义视图
type ERSemanticView struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Description    string                 `json:"description,omitempty"`
	ConnID         string                 `json:"conn_id,omitempty"`
	ConnName       string                 `json:"conn_name,omitempty"`
	Driver         string                 `json:"driver,omitempty"`
	Database       string                 `json:"database,omitempty"`
	Schema         string                 `json:"schema,omitempty"`
	UpdatedAtMs    int64                  `json:"updated_at_ms"`
	ViewMode       string                 `json:"view_mode"`
	Stats          ERDiagramStats         `json:"stats"`
	Tables         []ERSemanticNode       `json:"tables" nullable:"false"`
	Relations      []ERSemanticEdge       `json:"relations" nullable:"false"`
	Annotations    []ERSemanticAnnotation `json:"annotations" nullable:"false"`
	IsolatedTables []string               `json:"isolated_tables" nullable:"false"`
	RawPayload     *SavedERPayload        `json:"raw_payload,omitempty"` // 仅当显式需要时可选填充
}

// ERComposeResult 创建或增量修补 ER 图的统一结构化回馈（含体检报告与变更摘要）
type ERComposeResult struct {
	DryRun      bool                          `json:"dry_run"`
	Diagram     storage.SavedERDiagramSummary `json:"diagram"`
	Stats       ERDiagramStats                `json:"stats"`
	Diagnostics ERDiagnostics                 `json:"diagnostics"`
	Changes     []string                      `json:"changes" nullable:"false"`
	Summary     ERSemanticView                `json:"summary"`
}

// ComposeERDiagram 语义化创建（或从已有图克隆）ER 图，融合数据库自省、设计态草稿表、弱关联与混合排版，并输出几何/模型体检报告
func (s *Service) ComposeERDiagram(
	ctx context.Context,
	req ComposeERRequest,
	access storage.ERDiagramAccessContext,
) (ERComposeResult, error) {
	if s.store == nil {
		return ERComposeResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ERComposeResult{}, core.NewError(core.CodeBadRequest, "ER 图名称不能为空", nil)
	}

	var (
		payload      SavedERPayload
		connID       = strings.TrimSpace(req.ConnID)
		connName     = ""
		driverID     = strings.TrimSpace(req.Driver)
		dbName       = strings.TrimSpace(req.Database)
		defaultSch   = strings.TrimSpace(req.Schema)
		desc         = strings.TrimSpace(req.Description)
		warnings     = []string{}
		skipped      = []string{}
		changes      = []string{}
		truncated    = 0
		pinnedNodes  = map[string]bool{}
		pinnedAnnos  = map[string]bool{}
		relPlaceNode = map[string]RelativePlacement{}
		relPlaceAnno = map[string]RelativePlacement{}
	)

	// 1. 若指定了 CloneFromID，则从源 ER 图克隆底座
	if cloneID := strings.TrimSpace(req.CloneFromID); cloneID != "" {
		srcRec, err := s.store.GetERDiagramForAccess(ctx, cloneID, access)
		if err != nil {
			return ERComposeResult{}, err
		}
		p, pErr := ParseSavedERPayload(srcRec.PayloadJSON)
		if pErr != nil {
			return ERComposeResult{}, core.NewError(core.CodeInternal, pErr.Error(), pErr)
		}
		payload = p
		if connID == "" {
			connID = srcRec.ConnID
			connName = srcRec.ConnName
		}
		if driverID == "" {
			driverID = srcRec.Driver
		}
		if dbName == "" {
			dbName = srcRec.Database
		}
		if defaultSch == "" {
			defaultSch = srcRec.Schema
		}
		if desc == "" {
			desc = srcRec.Description
		}
		for _, n := range payload.Nodes {
			pinnedNodes[n.ID] = true
		}
		for _, a := range payload.Annotations {
			pinnedAnnos[a.ID] = true
		}
		changes = append(changes, fmt.Sprintf("克隆自 ER 图 %s (%s)", srcRec.Name, srcRec.ID))
	} else {
		payload = SavedERPayload{
			Version:     1,
			Nodes:       []SavedERNode{},
			Annotations: []SavedERAnnotation{},
			Edges:       []SavedEREdge{},
			Options: SavedEROptions{
				ShowComments:  true,
				HideIsolated:  false,
				EdgeLabelMode: "compact",
			},
		}
	}

	if req.Options != nil {
		payload.Options = *req.Options
		if payload.Options.EdgeLabelMode == "" {
			payload.Options.EdgeLabelMode = "compact"
		}
	}

	// 2. 校验并补齐绑定连接元信息（严格遵循白名单与多账号权限）
	if connID != "" {
		if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
			if _, ok := access.AllowedConnIDs[connID]; !ok {
				return ERComposeResult{}, core.NewError(core.CodeForbidden, "连接 "+connID+" 不在当前允许访问的白名单中", nil)
			}
		}
		okAccess, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
		if accErr != nil {
			return ERComposeResult{}, accErr
		}
		if !okAccess {
			return ERComposeResult{}, core.NewError(core.CodeForbidden, "无权访问目标私有数据库连接", nil)
		}
		prof, gErr := s.store.GetConnection(ctx, connID)
		if gErr != nil {
			return ERComposeResult{}, gErr
		}
		connName = prof.Name
		if driverID == "" {
			driverID = string(prof.Driver)
		}
		if dbName == "" {
			dbName = prof.Database
		}
	}

	// 3. 数据库在线自省（保留并强化跨 Schema 批量自省）
	includeFKs := true
	if req.IncludePhysicalFKs != nil {
		includeFKs = *req.IncludePhysicalFKs
	}
	shouldIntrospect := false
	if req.IntrospectAll != nil {
		shouldIntrospect = *req.IntrospectAll
	} else if connID != "" && len(req.IntrospectTables) == 0 && len(req.DraftTables) == 0 && strings.TrimSpace(req.CloneFromID) == "" {
		shouldIntrospect = true
	}
	if connID != "" && (shouldIntrospect || len(req.IntrospectTables) > 0) {
		tbls, fkEdges, trunc, iWarns, iErr := s.introspectTablesBySpecs(ctx, connID, dbName, defaultSch, req.IntrospectTables, shouldIntrospect)
		if iErr != nil {
			return ERComposeResult{}, iErr
		}
		truncated += trunc
		warnings = append(warnings, iWarns...)
		addedReal := mergeRealNodesIntoPayload(&payload, tbls, false)
		if addedReal > 0 {
			changes = append(changes, fmt.Sprintf("自省纳入 %d 张数据库真实表", addedReal))
		}
		if includeFKs {
			fkAdded := mergeFKEdgesIntoPayload(&payload, fkEdges)
			if fkAdded > 0 {
				changes = append(changes, fmt.Sprintf("提取 %d 条物理外键关系", fkAdded))
			}
		}
	}

	// 4. 合并设计态草稿表（无需已建库，甚至可脱离数据库连接独立建模）
	for _, dt := range req.DraftTables {
		nodeID, created, dtWarns, dtErr := upsertDraftTableIntoPayload(&payload, dt, defaultSch, pinnedNodes, relPlaceNode)
		if dtErr != nil {
			skipped = append(skipped, dtErr.Error())
			continue
		}
		warnings = append(warnings, dtWarns...)
		if created {
			changes = append(changes, "新增设计态草稿表 "+nodeID)
		} else {
			changes = append(changes, "更新设计态草稿表 "+nodeID)
		}
	}

	// 5. 应用针对自省/已有表的样式与位置覆盖
	for _, st := range req.NodeStyles {
		if applyNodeStyle(&payload, st, defaultSch, pinnedNodes, relPlaceNode) {
			changes = append(changes, "调整表节点样式/位置 "+st.Table)
		} else {
			warnings = append(warnings, fmt.Sprintf("node_styles 引用了不存在的表 %q，已忽略", st.Table))
		}
	}

	// 6. 合并分组框、便签与标注图形（含 attach_to 快捷批注连线）
	var extraAttachEdges []ERRelationInput
	for _, ann := range req.Annotations {
		annID, created, attachEdge, aWarns := upsertAnnotationIntoPayload(&payload, ann, defaultSch, pinnedAnnos, relPlaceAnno)
		warnings = append(warnings, aWarns...)
		if attachEdge != nil {
			extraAttachEdges = append(extraAttachEdges, *attachEdge)
		}
		if created {
			changes = append(changes, fmt.Sprintf("新增画布标注 %s (%s)", annID, ann.Type))
		}
	}

	// 7. 合并自定义逻辑关系 / 规划外键 / 批注连线（自动校验列名、精确大小写对齐、去重物理外键）
	allRelations := append(req.Relations, extraAttachEdges...)
	edgeSides := make(map[string][2]string)
	for _, rel := range allRelations {
		eid, action, rWarns, rSkip := upsertRelationIntoPayload(&payload, rel, defaultSch)
		warnings = append(warnings, rWarns...)
		if rSkip != "" {
			skipped = append(skipped, rSkip)
			continue
		}
		if eid != "" {
			edgeSides[eid] = [2]string{rel.SourceSide, rel.TargetSide}
			if action != "" {
				changes = append(changes, action)
			}
		}
	}

	// 8. 混合排版：自动打底 + 显式坐标保留 + 相对定位解析 + 分组自动包框 + 智能连线择边
	layoutMode := strings.TrimSpace(req.LayoutMode)
	if layoutMode == "" {
		if strings.TrimSpace(req.CloneFromID) != "" {
			layoutMode = "manual"
		} else {
			layoutMode = "auto"
		}
	}
	ComputeAutoLayout(&payload, layoutMode, pinnedNodes)
	applyRelativePlacements(&payload, relPlaceNode, relPlaceAnno, defaultSch)
	AutoFitGroupZones(&payload, pinnedAnnos)
	optimizeAllEdgeHandles(&payload, edgeSides)

	// 9. 质量体检
	diag := AnalyzeERDiagnostics(payload, truncated, warnings, skipped)
	stats := ComputeERStats(payload)

	payloadJSON, err := MarshalSavedERPayload(payload)
	if err != nil {
		return ERComposeResult{}, core.NewError(core.CodeInternal, "序列化 ER 画布快照失败", err)
	}

	rec := storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{
			Name:          name,
			Description:   desc,
			ConnID:        connID,
			ConnName:      connName,
			Driver:        driverID,
			Database:      dbName,
			Schema:        defaultSch,
			NodeCount:     len(payload.Nodes),
			EdgeCount:     len(payload.Edges),
			OwnerUserID:   access.UserID,
			OwnerUsername: access.Username,
		},
		PayloadJSON: payloadJSON,
	}

	if req.DryRun {
		rec.ID = "(dry-run)"
		return ERComposeResult{
			DryRun:      true,
			Diagram:     rec.SavedERDiagramSummary,
			Stats:       stats,
			Diagnostics: diag,
			Changes:     changes,
			Summary:     SummarizeERDiagram(rec, "compact"),
		}, nil
	}

	saved, err := s.store.SaveERDiagramWithOptions(ctx, rec, access, storage.SaveERDiagramOptions{
		ChangeSummary: "初始语义构建",
		ActorUsername: access.Username,
	})
	if err != nil {
		return ERComposeResult{}, err
	}
	return ERComposeResult{
		DryRun:      false,
		Diagram:     saved.SavedERDiagramSummary,
		Stats:       stats,
		Diagnostics: diag,
		Changes:     changes,
		Summary:     SummarizeERDiagram(saved, "compact"),
	}, nil
}

// PatchERDiagram 对已有 ER 图执行面向自然键的幂等增量修补（默认 100% 保护人工已拖拽坐标，支持乐观锁与演练模式）
func (s *Service) PatchERDiagram(
	ctx context.Context,
	req PatchERRequest,
	access storage.ERDiagramAccessContext,
) (ERComposeResult, error) {
	if s.store == nil {
		return ERComposeResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	existing, err := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access)
	if err != nil {
		return ERComposeResult{}, err
	}
	if req.ExpectedUpdatedAtMs > 0 && existing.UpdatedAtMs != req.ExpectedUpdatedAtMs {
		conflictErr := core.NewError(core.CodeConflict, "ER 图已被其他会话修改，请重新读取最新版本后再提交修补", nil)
		conflictErr.Detail = fmt.Sprintf("expected_updated_at_ms=%d, current_updated_at_ms=%d", req.ExpectedUpdatedAtMs, existing.UpdatedAtMs)
		return ERComposeResult{}, conflictErr
	}

	payload, err := ParseSavedERPayload(existing.PayloadJSON)
	if err != nil {
		return ERComposeResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}

	defaultSch := strings.TrimSpace(existing.Schema)
	warnings := []string{}
	skipped := []string{}
	changes := []string{}
	truncated := 0

	// 记录原画布所有节点坐标为 pinned（保护人工布局），仅在 req.Relayout=true 时放开
	pinnedNodes := make(map[string]bool, len(payload.Nodes))
	pinnedAnnos := make(map[string]bool, len(payload.Annotations))
	if !req.Relayout {
		for _, n := range payload.Nodes {
			pinnedNodes[n.ID] = true
		}
		for _, a := range payload.Annotations {
			// 未带 members 的分组框保持人工位置；带 members 的允许随成员微调重算，除非本次显式锁定
			if a.Type != "groupZone" || len(a.Data.Members) == 0 {
				pinnedAnnos[a.ID] = true
			}
		}
	}
	relPlaceNode := map[string]RelativePlacement{}
	relPlaceAnno := map[string]RelativePlacement{}

	// 1. 元信息、连接作用域后绑定与选项更新
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" && strings.TrimSpace(*req.Name) != existing.Name {
		existing.Name = strings.TrimSpace(*req.Name)
		changes = append(changes, "重命名为 "+existing.Name)
	}
	if req.Description != nil {
		existing.Description = strings.TrimSpace(*req.Description)
		changes = append(changes, "更新图描述")
	}
	if req.ConnID != nil {
		newCID := strings.TrimSpace(*req.ConnID)
		if newCID != existing.ConnID {
			if newCID != "" {
				if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
					if _, ok := access.AllowedConnIDs[newCID]; !ok {
						return ERComposeResult{}, core.NewError(core.CodeForbidden, "目标连接 "+newCID+" 不在当前白名单中", nil)
					}
				}
				okAcc, accErr := s.store.CanUserAccessConnection(ctx, newCID, access.UserID, access.IncludeAll)
				if accErr != nil {
					return ERComposeResult{}, accErr
				}
				if !okAcc {
					return ERComposeResult{}, core.NewError(core.CodeForbidden, "无权绑定他人私有数据库连接", nil)
				}
				prof, gErr := s.store.GetConnection(ctx, newCID)
				if gErr != nil {
					return ERComposeResult{}, gErr
				}
				existing.ConnID = newCID
				existing.ConnName = prof.Name
				if existing.Driver == "" || req.Driver == nil {
					existing.Driver = string(prof.Driver)
				}
				if existing.Database == "" && req.Database == nil {
					existing.Database = prof.Database
				}
				changes = append(changes, "绑定数据库连接 "+prof.Name)
			} else {
				existing.ConnID = ""
				existing.ConnName = ""
				changes = append(changes, "解除数据库连接绑定（转为独立设计草案）")
			}
		}
	}
	if req.Database != nil {
		existing.Database = strings.TrimSpace(*req.Database)
		changes = append(changes, "更新归属数据库 "+existing.Database)
	}
	if req.Schema != nil {
		existing.Schema = strings.TrimSpace(*req.Schema)
		defaultSch = existing.Schema
		changes = append(changes, "更新默认模式 "+existing.Schema)
	}
	if req.Driver != nil {
		existing.Driver = strings.TrimSpace(*req.Driver)
	}
	if req.Options != nil {
		payload.Options = *req.Options
		if payload.Options.EdgeLabelMode == "" {
			payload.Options.EdgeLabelMode = "compact"
		}
		changes = append(changes, "更新画布显示选项")
	}

	// 2. 在线增量回源刷新实库结构（仅刷新画布上已有表，支持跨库/跨连接按来源分组刷新且做权限校验；草稿未落库保留 / 已建库转正）
	if req.RefreshFromDB {
		hasAnyExternal := false
		for _, n := range payload.Nodes {
			if strings.TrimSpace(n.Entity.SourceConnID) != "" {
				hasAnyExternal = true
				break
			}
		}
		if strings.TrimSpace(existing.ConnID) == "" && !hasAnyExternal {
			warnings = append(warnings, "该 ER 图未绑定数据库连接，无法执行 refresh_from_db")
		} else {
			syncChanges, syncWarns, syncErr := s.refreshPayloadFromDB(ctx, existing.ConnID, existing.Database, defaultSch, &payload, access)
			if syncErr != nil {
				return ERComposeResult{}, syncErr
			}
			changes = append(changes, syncChanges...)
			warnings = append(warnings, syncWarns...)
		}
	}

	// 3. 增量引入数据库真实表
	if len(req.AddIntrospectTables) > 0 {
		if strings.TrimSpace(existing.ConnID) == "" {
			warnings = append(warnings, "该 ER 图未绑定数据库连接，无法自省 add_introspect_tables")
		} else {
			tbls, fkEdges, trunc, iWarns, iErr := s.introspectTablesBySpecs(ctx, existing.ConnID, existing.Database, defaultSch, req.AddIntrospectTables, false)
			if iErr != nil {
				return ERComposeResult{}, iErr
			}
			truncated += trunc
			warnings = append(warnings, iWarns...)
			added := mergeRealNodesIntoPayload(&payload, tbls, true)
			fkAdded := mergeFKEdgesIntoPayload(&payload, fkEdges)
			if added > 0 || fkAdded > 0 {
				changes = append(changes, fmt.Sprintf("增量自省 %d 张真实表、%d 条物理外键", added, fkAdded))
			}
		}
	}

	// 4. 增量删除表（自动级联清理悬挂连线与分组 members）
	if len(req.RemoveTables) > 0 {
		removedSet := make(map[string]bool)
		for _, raw := range req.RemoveTables {
			if nid := resolveTableNodeID(payload, raw, defaultSch); nid != "" {
				removedSet[nid] = true
			} else {
				warnings = append(warnings, fmt.Sprintf("待删除表 %q 不存在，已忽略", raw))
			}
		}
		if len(removedSet) > 0 {
			keptNodes := make([]SavedERNode, 0, len(payload.Nodes))
			for _, n := range payload.Nodes {
				if !removedSet[n.ID] {
					keptNodes = append(keptNodes, n)
				}
			}
			payload.Nodes = keptNodes
			keptEdges := make([]SavedEREdge, 0, len(payload.Edges))
			for _, e := range payload.Edges {
				if !removedSet[e.Source] && !removedSet[e.Target] {
					keptEdges = append(keptEdges, e)
				}
			}
			payload.Edges = keptEdges
			for i := range payload.Annotations {
				if len(payload.Annotations[i].Data.Members) > 0 {
					keptM := make([]string, 0, len(payload.Annotations[i].Data.Members))
					for _, m := range payload.Annotations[i].Data.Members {
						if !removedSet[m] {
							keptM = append(keptM, m)
						}
					}
					payload.Annotations[i].Data.Members = keptM
				}
			}
			changes = append(changes, fmt.Sprintf("移除 %d 张表及其关联悬挂边", len(removedSet)))
		}
	}

	// 5. 增量增改设计态草稿表（支持列级 upsert_columns / remove_columns）
	for _, dt := range req.UpsertDraftTables {
		nid, created, dtWarns, dtErr := upsertDraftTableIntoPayload(&payload, dt, defaultSch, pinnedNodes, relPlaceNode)
		if dtErr != nil {
			skipped = append(skipped, dtErr.Error())
			continue
		}
		warnings = append(warnings, dtWarns...)
		if created {
			changes = append(changes, "新增草稿表 "+nid)
		} else {
			changes = append(changes, "更新草稿表 "+nid)
		}
	}

	// 6. 调整节点坐标 / 相对位置 / 宽 / 折叠态
	for _, st := range req.MoveOrStyleNodes {
		if applyNodeStyle(&payload, st, defaultSch, pinnedNodes, relPlaceNode) {
			changes = append(changes, "移动/调整表节点 "+st.Table)
		} else {
			warnings = append(warnings, fmt.Sprintf("move_or_style_nodes 找不到表 %q，已忽略", st.Table))
		}
	}

	// 7. 删除指定标注（级联清理挂在该标注上的批注连线）
	if len(req.RemoveAnnotationIDs) > 0 {
		rmSet := make(map[string]bool)
		for _, id := range req.RemoveAnnotationIDs {
			rmSet[strings.TrimSpace(id)] = true
		}
		keptAnnos := make([]SavedERAnnotation, 0, len(payload.Annotations))
		removedCnt := 0
		for _, a := range payload.Annotations {
			if rmSet[a.ID] || (a.Data.Title != "" && rmSet[a.Data.Title]) {
				rmSet[a.ID] = true
				removedCnt++
				continue
			}
			keptAnnos = append(keptAnnos, a)
		}
		payload.Annotations = keptAnnos
		if removedCnt > 0 {
			keptEdges := make([]SavedEREdge, 0, len(payload.Edges))
			for _, e := range payload.Edges {
				if !rmSet[e.Source] && !rmSet[e.Target] {
					keptEdges = append(keptEdges, e)
				}
			}
			payload.Edges = keptEdges
			changes = append(changes, fmt.Sprintf("移除 %d 个标注及关联批注线", removedCnt))
		}
	}

	// 8. 增改分组/便签/图形标注
	var extraAttachEdges []ERRelationInput
	for _, ann := range req.UpsertAnnotations {
		annID, created, attachEdge, aWarns := upsertAnnotationIntoPayload(&payload, ann, defaultSch, pinnedAnnos, relPlaceAnno)
		warnings = append(warnings, aWarns...)
		if attachEdge != nil {
			extraAttachEdges = append(extraAttachEdges, *attachEdge)
		}
		if created {
			changes = append(changes, fmt.Sprintf("新增标注 %s (%s)", annID, ann.Type))
		} else {
			changes = append(changes, fmt.Sprintf("更新标注 %s", annID))
		}
	}

	// 9. 删除指定连线
	if len(req.RemoveRelationIDs) > 0 {
		rmSet := make(map[string]bool)
		for _, id := range req.RemoveRelationIDs {
			rmSet[strings.TrimSpace(id)] = true
		}
		kept := make([]SavedEREdge, 0, len(payload.Edges))
		removedCnt := 0
		for _, e := range payload.Edges {
			if rmSet[e.ID] {
				removedCnt++
				continue
			}
			kept = append(kept, e)
		}
		payload.Edges = kept
		if removedCnt > 0 {
			changes = append(changes, fmt.Sprintf("移除 %d 条连线", removedCnt))
		}
	}

	// 10. 增改自定义连线 / 批注连线
	edgeSides := make(map[string][2]string)
	for _, rel := range append(req.UpsertRelations, extraAttachEdges...) {
		eid, action, rWarns, rSkip := upsertRelationIntoPayload(&payload, rel, defaultSch)
		warnings = append(warnings, rWarns...)
		if rSkip != "" {
			skipped = append(skipped, rSkip)
			continue
		}
		if eid != "" {
			edgeSides[eid] = [2]string{rel.SourceSide, rel.TargetSide}
			if action != "" {
				changes = append(changes, action)
			}
		}
	}

	// 11. 对新增未定位表智能放在右侧空白区；仅当 Relayout=true 时整体重排
	if req.Relayout {
		mode := strings.TrimSpace(req.LayoutMode)
		if mode == "" {
			mode = "auto"
		}
		ComputeAutoLayout(&payload, mode, pinnedNodes)
		changes = append(changes, "执行自动重排 ("+mode+")")
	} else {
		placeNewlyAddedNodes(&payload, pinnedNodes)
	}
	applyRelativePlacements(&payload, relPlaceNode, relPlaceAnno, defaultSch)
	AutoFitGroupZones(&payload, pinnedAnnos)
	optimizeAllEdgeHandles(&payload, edgeSides)

	diag := AnalyzeERDiagnostics(payload, truncated, warnings, skipped)
	stats := ComputeERStats(payload)

	payloadJSON, err := MarshalSavedERPayload(payload)
	if err != nil {
		return ERComposeResult{}, core.NewError(core.CodeInternal, "序列化 ER 画布快照失败", err)
	}
	existing.NodeCount = len(payload.Nodes)
	existing.EdgeCount = len(payload.Edges)
	existing.PayloadJSON = payloadJSON

	if req.DryRun {
		return ERComposeResult{
			DryRun:      true,
			Diagram:     existing.SavedERDiagramSummary,
			Stats:       stats,
			Diagnostics: diag,
			Changes:     changes,
			Summary:     SummarizeERDiagram(existing, "compact"),
		}, nil
	}

	summaryText := strings.TrimSpace(req.ChangeSummary)
	if summaryText == "" && len(changes) > 0 {
		limit := min(len(changes), 4)
		summaryText = strings.Join(changes[:limit], "；")
	}
	saved, err := s.store.SaveERDiagramWithOptions(ctx, existing, access, storage.SaveERDiagramOptions{
		ExpectedUpdatedAtMs: req.ExpectedUpdatedAtMs,
		ChangeSummary:       summaryText,
		ActorUsername:       access.Username,
	})
	if err != nil {
		return ERComposeResult{}, err
	}

	return ERComposeResult{
		DryRun:      false,
		Diagram:     saved.SavedERDiagramSummary,
		Stats:       stats,
		Diagnostics: diag,
		Changes:     changes,
		Summary:     SummarizeERDiagram(saved, "compact"),
	}, nil
}

// ComputeERStats 统计画布各类实体与连线数量
func ComputeERStats(payload SavedERPayload) ERDiagramStats {
	st := ERDiagramStats{TotalTables: len(payload.Nodes)}
	for _, n := range payload.Nodes {
		if n.Entity.IsDraft {
			st.DraftTables++
		} else {
			st.RealTables++
		}
	}
	for _, e := range payload.Edges {
		switch e.Data.Origin {
		case "fk":
			st.PhysicalFKs++
		case "annotation":
			st.AnnotationEdges++
		default:
			if strings.EqualFold(e.Data.RelationKind, "planned_fk") {
				st.PlannedFKs++
			} else {
				st.LogicalRelations++
			}
		}
	}
	for _, a := range payload.Annotations {
		switch a.Type {
		case "groupZone":
			st.Groups++
		case "enumCard":
			st.EnumCards++
		default:
			st.NotesAndShapes++
		}
	}
	return st
}

// SummarizeERDiagram 将已保存 ER 图转换为分级语义视图（summary / compact / full），供 MCP 与内置 AI 高效读取
func SummarizeERDiagram(rec storage.SavedERDiagram, viewMode string) ERSemanticView {
	mode := strings.ToLower(strings.TrimSpace(viewMode))
	if mode != "summary" && mode != "full" {
		mode = "compact"
	}
	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		payload = SavedERPayload{Version: 1, Nodes: []SavedERNode{}, Edges: []SavedEREdge{}}
	}
	rectByID := BuildElementRectMap(payload)
	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	connected := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		connected[e.Source] = true
		connected[e.Target] = true
	}

	tables := make([]ERSemanticNode, 0, len(payload.Nodes))
	isolated := make([]string, 0)
	for _, n := range payload.Nodes {
		pks := make([]string, 0)
		for _, c := range n.Entity.Columns {
			if c.IsPrimaryKey {
				pks = append(pks, c.Name)
			}
		}
		sn := ERSemanticNode{
			ID:             n.ID,
			Schema:         n.Entity.Schema,
			Table:          n.Entity.Table,
			Comment:        n.Entity.Comment,
			IsDraft:        n.Entity.IsDraft,
			SourceConnID:   n.Entity.SourceConnID,
			SourceConnName: n.Entity.SourceConnName,
			SourceDriver:   n.Entity.SourceDriver,
			SourceDatabase: n.Entity.SourceDatabase,
			ColumnCount:    len(n.Entity.Columns),
			PrimaryKey:     pks,
		}
		if mode == "compact" {
			visCols, hidden := VisibleEntityColumns(n.Entity, true, linkedByNode[n.ID])
			sn.Columns = visCols
			sn.HiddenColumns = hidden
			r := rectByID[n.ID]
			sn.Bounds = &r
		} else if mode == "full" {
			sn.Columns = n.Entity.Columns
			r := rectByID[n.ID]
			sn.Bounds = &r
		}
		tables = append(tables, sn)
		if !connected[n.ID] {
			isolated = append(isolated, n.ID)
		}
	}

	rels := make([]ERSemanticEdge, 0, len(payload.Edges))
	for _, e := range payload.Edges {
		kind := e.Data.RelationKind
		if e.Data.Origin == "custom" && kind == "" {
			kind = "logical"
		}
		rels = append(rels, ERSemanticEdge{
			ID:           e.ID,
			Origin:       e.Data.Origin,
			RelationKind: kind,
			Source:       e.Source,
			Target:       e.Target,
			ColumnPairs:  EdgeColumnPairs(e.Data),
			Cardinality:  e.Data.Cardinality,
			Note:         e.Data.Note,
			FKName:       e.Data.FKName,
		})
	}

	annos := make([]ERSemanticAnnotation, 0, len(payload.Annotations))
	for _, a := range payload.Annotations {
		sa := ERSemanticAnnotation{
			ID:          a.ID,
			Type:        a.Type,
			Title:       a.Data.Title,
			Description: a.Data.Description,
			Text:        a.Data.Text,
			Color:       a.Data.Color,
			Members:     a.Data.Members,
		}
		if mode != "summary" {
			r := rectByID[a.ID]
			sa.Bounds = &r
		}
		annos = append(annos, sa)
	}

	return ERSemanticView{
		ID:             rec.ID,
		Name:           rec.Name,
		Description:    rec.Description,
		ConnID:         rec.ConnID,
		ConnName:       rec.ConnName,
		Driver:         rec.Driver,
		Database:       rec.Database,
		Schema:         rec.Schema,
		UpdatedAtMs:    rec.UpdatedAtMs,
		ViewMode:       mode,
		Stats:          ComputeERStats(payload),
		Tables:         tables,
		Relations:      rels,
		Annotations:    annos,
		IsolatedTables: isolated,
	}
}

// --- 内部自省、合并、校验与自然键解析辅助函数 ---

func (s *Service) introspectTablesBySpecs(
	ctx context.Context,
	connID, database, defaultSchema string,
	specs []string,
	introspectAll bool,
) ([]ERNode, []EREdge, int, []string, error) {
	if s.sessions == nil || s.catalog == nil {
		return nil, nil, 0, nil, core.NewError(core.CodeInternal, "数据库会话或元数据服务未初始化", nil)
	}
	openRes, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return nil, nil, 0, nil, core.NewError(core.CodeConnFailed, "打开数据库连接自省表结构失败: "+err.Error(), err)
	}
	defer s.sessions.Close(context.Background(), openRes.SessionID)

	var (
		allSchemas []catalog.TableSchema
		truncated  int
		warnings   []string
	)
	if introspectAll && len(specs) == 0 {
		tsList, trunc, err := s.introspectBatchWithMeta(ctx, openRes.SessionID, defaultSchema, nil, 120)
		if err != nil {
			return nil, nil, 0, nil, err
		}
		allSchemas = tsList
		truncated = trunc
	} else {
		// 按 schema 分组批量自省（支持跨 Schema 写法 schema.table）
		bySchema := make(map[string][]string)
		schemaOrder := make([]string, 0)
		for _, raw := range specs {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			sch := defaultSchema
			tbl := t
			if idx := strings.IndexByte(t, '.'); idx > 0 {
				sch = strings.TrimSpace(t[:idx])
				tbl = strings.TrimSpace(t[idx+1:])
			}
			if _, ok := bySchema[sch]; !ok {
				schemaOrder = append(schemaOrder, sch)
			}
			bySchema[sch] = append(bySchema[sch], tbl)
		}
		for _, sch := range schemaOrder {
			names := bySchema[sch]
			for _, tbl := range names {
				ts, tErr := s.catalog.IntrospectTable(ctx, openRes.SessionID, sch, tbl)
				if tErr != nil || ts == nil {
					warnings = append(warnings, fmt.Sprintf("自省表 %s 失败或不存在，已跳过（如需规划未建表请使用 draft_tables）", makeNodeID(sch, tbl)))
					continue
				}
				allSchemas = append(allSchemas, *ts)
			}
		}
	}

	diag := BuildERDiagram(database, defaultSchema, allSchemas)
	return diag.Nodes, diag.Edges, truncated, warnings, nil
}

func (s *Service) refreshPayloadFromDB(
	ctx context.Context,
	connID, database, defaultSchema string,
	payload *SavedERPayload,
	access storage.ERDiagramAccessContext,
) ([]string, []string, error) {
	type scopeKey struct {
		connID   string
		database string
		isExt    bool
	}
	// 按 (effConnID, effDatabase) 对画布中已有表节点分组，仅逐表刷新画布内节点（绝不拉入无关表冲爆专题图）
	groupIdx := make(map[scopeKey][]int)
	var groupOrder []scopeKey
	for i, n := range payload.Nodes {
		effConn, effDB, _ := EffectiveNodeScope(n.Entity, connID, database, "")
		if effConn == "" {
			continue
		}
		sk := scopeKey{
			connID:   effConn,
			database: effDB,
			isExt:    IsExternalRefNode(n.Entity),
		}
		if _, ok := groupIdx[sk]; !ok {
			groupOrder = append(groupOrder, sk)
		}
		groupIdx[sk] = append(groupIdx[sk], i)
	}

	var changes, warnings []string
	promoted, updatedReal, keptDraft, keptMissing, skippedExt := 0, 0, 0, 0, 0
	idRemap := make(map[string]string)
	fetchedByIndex := make(map[int]ERNode)
	var allFKEdges []EREdge

	for _, sk := range groupOrder {
		idxs := groupIdx[sk]
		// 对每个外部引用连接逐一校验多账号与 MCP 白名单权限，严禁越权借壳探测
		if sk.isExt && !strings.EqualFold(sk.connID, strings.TrimSpace(connID)) {
			if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
				if _, ok := access.AllowedConnIDs[sk.connID]; !ok {
					skippedExt += len(idxs)
					warnings = append(warnings, fmt.Sprintf("外部引用连接 %s 不在当前允许访问白名单中，已跳过 %d 张表并保留静态快照", sk.connID, len(idxs)))
					continue
				}
			}
			if s.store != nil {
				okAcc, accErr := s.store.CanUserAccessConnection(ctx, sk.connID, access.UserID, access.IncludeAll)
				if accErr != nil || !okAcc {
					skippedExt += len(idxs)
					warnings = append(warnings, fmt.Sprintf("无权访问外部引用连接 %s，已跳过 %d 张表并保留静态快照", sk.connID, len(idxs)))
					continue
				}
			}
		}

		openRes, err := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   sk.connID,
			Database: sk.database,
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			if sk.isExt {
				skippedExt += len(idxs)
				warnings = append(warnings, fmt.Sprintf("外部引用库 %s/%s 连接失败（%s），已保留 %d 张表原快照", sk.connID, sk.database, err.Error(), len(idxs)))
				continue
			}
			return nil, nil, core.NewError(core.CodeConnFailed, "连接数据库同步结构失败: "+err.Error(), err)
		}

		var groupSchemas []catalog.TableSchema
		schemaByNodeIdx := make(map[int]catalog.TableSchema, len(idxs))
		for _, nodeIdx := range idxs {
			n := payload.Nodes[nodeIdx]
			sch := strings.TrimSpace(n.Entity.Schema)
			if sch == "" && !sk.isExt {
				sch = strings.TrimSpace(defaultSchema)
			}
			ts, tErr := s.catalog.IntrospectTable(ctx, openRes.SessionID, sch, n.Entity.Table)
			if (tErr != nil || ts == nil) && sch != "" {
				ts, tErr = s.catalog.IntrospectTable(ctx, openRes.SessionID, "", n.Entity.Table)
			}
			if tErr == nil && ts != nil {
				schemaByNodeIdx[nodeIdx] = *ts
				groupSchemas = append(groupSchemas, *ts)
			}
		}
		_ = s.sessions.Close(context.Background(), openRes.SessionID)

		if len(groupSchemas) == 0 {
			continue
		}
		diag := BuildERDiagram(sk.database, defaultSchema, groupSchemas)
		builtByKey := make(map[string]ERNode, len(diag.Nodes))
		for _, dn := range diag.Nodes {
			builtByKey[strings.ToLower(dn.ID)] = dn
		}
		groupIDMap := make(map[string]string, len(idxs))
		for _, nodeIdx := range idxs {
			ts, ok := schemaByNodeIdx[nodeIdx]
			if !ok {
				continue
			}
			rawID := makeNodeID(ts.Schema, ts.Name)
			fresh, ok := builtByKey[strings.ToLower(rawID)]
			if !ok {
				continue
			}
			orig := payload.Nodes[nodeIdx]
			if IsExternalRefNode(orig.Entity) {
				fresh.SourceConnID = orig.Entity.SourceConnID
				fresh.SourceConnName = orig.Entity.SourceConnName
				fresh.SourceDriver = orig.Entity.SourceDriver
				fresh.SourceDatabase = orig.Entity.SourceDatabase
				fresh.ID = MakeExternalNodeID(fresh.SourceConnID, fresh.SourceDatabase, fresh.Schema, fresh.Table)
			}
			fetchedByIndex[nodeIdx] = fresh
			groupIDMap[rawID] = fresh.ID
		}
		// 仅保留同源组内两端均存在的外键边，并映射为画布实际节点 ID
		for _, fk := range diag.Edges {
			srcMapped, ok1 := groupIDMap[fk.SourceNodeID]
			tgtMapped, ok2 := groupIDMap[fk.TargetNodeID]
			if !ok1 || !ok2 {
				continue
			}
			fk.SourceNodeID = srcMapped
			fk.TargetNodeID = tgtMapped
			allFKEdges = append(allFKEdges, fk)
		}
	}

	nextNodes := make([]SavedERNode, 0, len(payload.Nodes))
	presentIDs := make(map[string]bool)
	for i, n := range payload.Nodes {
		if fresh, ok := fetchedByIndex[i]; ok {
			oldID := n.ID
			if n.Entity.IsDraft {
				promoted++
			} else {
				updatedReal++
			}
			n.Entity = fresh
			n.ID = fresh.ID
			if oldID != fresh.ID {
				idRemap[oldID] = fresh.ID
			}
			nextNodes = append(nextNodes, n)
			presentIDs[n.ID] = true
			continue
		}
		if n.Entity.IsDraft {
			// 设计态草稿表尚未落库：原地保留！
			keptDraft++
			nextNodes = append(nextNodes, n)
			presentIDs[n.ID] = true
			continue
		}
		// 外部引用表若被跳过或未查到，或实表库中已缺失：保护画布不静默删节点，保留快照并告警
		keptMissing++
		nextNodes = append(nextNodes, n)
		presentIDs[n.ID] = true
		if !IsExternalRefNode(n.Entity) {
			warnings = append(warnings, fmt.Sprintf("表 %s 在数据库中未找到（可能已被删除或重命名），已保留原快照以防手绘连线丢失", n.ID))
		}
	}
	payload.Nodes = nextNodes

	// 若草稿表转正后节点 ID 由裸表名升级为 schema.table，同步重写连线与分组 Members 中的旧 ID，保持零断链
	if len(idRemap) > 0 {
		for i := range payload.Annotations {
			for j, m := range payload.Annotations[i].Data.Members {
				if mapped, ok := idRemap[m]; ok {
					payload.Annotations[i].Data.Members[j] = mapped
				}
			}
		}
	}

	// 保留全部自定义边与批注边（两端节点均存在），并用最新物理外键替换旧 fk 边
	keptCustom := make([]SavedEREdge, 0, len(payload.Edges))
	for _, e := range payload.Edges {
		if e.Data.Origin == "fk" {
			continue
		}
		if mapped, ok := idRemap[e.Source]; ok {
			e.Source = mapped
		}
		if mapped, ok := idRemap[e.Target]; ok {
			e.Target = mapped
		}
		if e.Data.Origin == "annotation" || (presentIDs[e.Source] && presentIDs[e.Target]) {
			keptCustom = append(keptCustom, e)
		}
	}
	payload.Edges = keptCustom
	mergeFKEdgesIntoPayload(payload, allFKEdges)

	msg := fmt.Sprintf("增量回源刷新实库结构：更新 %d 张实表、转正 %d 张草稿表、保留 %d 张未落库草稿表", updatedReal, promoted, keptDraft)
	if keptMissing > 0 {
		msg += fmt.Sprintf("、保护保留 %d 张离线/缺失表快照", keptMissing)
	}
	if skippedExt > 0 {
		msg += fmt.Sprintf("、跳过 %d 张受限外部引用表", skippedExt)
	}
	changes = append(changes, msg)
	return changes, warnings, nil
}

func mergeRealNodesIntoPayload(payload *SavedERPayload, nodes []ERNode, replaceExisting bool) int {
	idxByKey := make(map[string]int, len(payload.Nodes))
	for i, n := range payload.Nodes {
		idxByKey[strings.ToLower(n.ID)] = i
	}
	added := 0
	for _, ent := range nodes {
		key := strings.ToLower(ent.ID)
		if idx, exists := idxByKey[key]; exists {
			if replaceExisting || payload.Nodes[idx].Entity.IsDraft {
				payload.Nodes[idx].Entity = ent
				payload.Nodes[idx].ID = ent.ID
			}
			continue
		}
		payload.Nodes = append(payload.Nodes, SavedERNode{
			ID:     ent.ID,
			Entity: ent,
		})
		idxByKey[key] = len(payload.Nodes) - 1
		added++
	}
	return added
}

func mergeFKEdgesIntoPayload(payload *SavedERPayload, fkEdges []EREdge) int {
	validNodes := make(map[string]ERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		validNodes[n.ID] = n.Entity
	}
	existingFK := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "fk" {
			existingFK[edgeNaturalKey(e.Source, e.Target, EdgeColumnPairs(e.Data))] = true
		}
	}
	added := 0
	for _, fk := range fkEdges {
		if _, ok := validNodes[fk.SourceNodeID]; !ok {
			continue
		}
		if _, ok := validNodes[fk.TargetNodeID]; !ok {
			continue
		}
		pairs := EdgeColumnPairs(SavedEREdgeData{
			SourceColumn: fk.SourceColumn,
			TargetColumn: fk.TargetColumn,
		})
		nk := edgeNaturalKey(fk.SourceNodeID, fk.TargetNodeID, pairs)
		if existingFK[nk] {
			continue
		}
		existingFK[nk] = true
		payload.Edges = append(payload.Edges, SavedEREdge{
			ID:     fk.ID,
			Source: fk.SourceNodeID,
			Target: fk.TargetNodeID,
			Data: SavedEREdgeData{
				Origin:       "fk",
				SourceColumn: fk.SourceColumn,
				TargetColumn: fk.TargetColumn,
				ColumnPairs:  pairs,
				FKName:       fk.Name,
				OnDelete:     fk.OnDelete,
				OnUpdate:     fk.OnUpdate,
				PathType:     "smoothstep",
			},
		})
		added++
	}
	return added
}

func upsertDraftTableIntoPayload(
	payload *SavedERPayload,
	dt ERDraftTableInput,
	defaultSchema string,
	pinnedNodes map[string]bool,
	relPlaceNode map[string]RelativePlacement,
) (string, bool, []string, error) {
	tbl := strings.TrimSpace(dt.Table)
	sch := strings.TrimSpace(dt.Schema)
	if idx := strings.IndexByte(tbl, '.'); idx > 0 && sch == "" {
		sch = strings.TrimSpace(tbl[:idx])
		tbl = strings.TrimSpace(tbl[idx+1:])
	}
	if tbl == "" {
		return "", false, nil, fmt.Errorf("草稿表 table 名称不能为空")
	}
	if sch == "" {
		sch = defaultSchema
	}
	nid := makeNodeID(sch, tbl)

	// 查找是否已存在（兼容大小写和裸表名）
	existIdx := -1
	for i, n := range payload.Nodes {
		if strings.EqualFold(n.ID, nid) || (sch == defaultSchema && strings.EqualFold(n.Entity.Table, tbl) && strings.EqualFold(n.Entity.Schema, sch)) {
			existIdx = i
			nid = n.ID
			break
		}
	}

	var warns []string
	toERCols := func(in []ERDraftColumnInput) []ERColumn {
		out := make([]ERColumn, 0, len(in))
		for _, c := range in {
			cn := strings.TrimSpace(c.Name)
			if cn == "" {
				continue
			}
			ct := strings.TrimSpace(c.DataType)
			if ct == "" {
				ct = "varchar(255)"
			}
			nullable := true
			if c.Nullable != nil {
				nullable = *c.Nullable
			}
			if c.IsPrimaryKey {
				nullable = false
			}
			out = append(out, ERColumn{
				Name:          cn,
				DataType:      ct,
				Nullable:      nullable,
				IsPrimaryKey:  c.IsPrimaryKey,
				IsForeignKey:  c.IsForeignKey,
				DefaultExpr:   strings.TrimSpace(c.DefaultExpr),
				AutoIncrement: c.AutoIncrement,
				Unique:        c.Unique,
				Comment:       strings.TrimSpace(c.Comment),
			})
		}
		return out
	}

	created := existIdx < 0
	if created {
		cols := toERCols(dt.Columns)
		if len(cols) == 0 && len(dt.UpsertColumns) > 0 {
			cols = toERCols(dt.UpsertColumns)
		}
		if len(cols) == 0 {
			warns = append(warns, fmt.Sprintf("草稿表 %s 未提供列定义，已自动补充默认主键列 id", nid))
			cols = []ERColumn{{Name: "id", DataType: "bigint", Nullable: false, IsPrimaryKey: true, AutoIncrement: true, Comment: "主键"}}
		}
		node := SavedERNode{
			ID:    nid,
			Width: dt.Width,
			Entity: ERNode{
				ID:      nid,
				Schema:  sch,
				Table:   tbl,
				Comment: strings.TrimSpace(dt.Comment),
				IsDraft: true,
				Engine:  strings.TrimSpace(dt.Engine),
				Charset: strings.TrimSpace(dt.Charset),
				Columns: cols,
				Indexes: dt.Indexes,
				Checks:  dt.Checks,
			},
		}
		if dt.Collapsed != nil {
			node.Collapsed = *dt.Collapsed
		}
		if ac := normalizeAccentColor(dt.AccentColor); ac != "" {
			node.AccentColor = ac
		}
		if dt.Position != nil {
			node.Position = *dt.Position
			pinnedNodes[nid] = true
		} else if dt.Place != nil {
			relPlaceNode[nid] = *dt.Place
			pinnedNodes[nid] = true
		}
		payload.Nodes = append(payload.Nodes, node)
		return nid, true, warns, nil
	}

	// 更新已有表
	node := &payload.Nodes[existIdx]
	if !node.Entity.IsDraft {
		warns = append(warns, fmt.Sprintf("表 %s 原为数据库自省真实表，已保留其结构并在本地草稿中叠加你的设计改动", nid))
	}
	if strings.TrimSpace(dt.Comment) != "" {
		node.Entity.Comment = strings.TrimSpace(dt.Comment)
	}
	if strings.TrimSpace(dt.Engine) != "" {
		node.Entity.Engine = strings.TrimSpace(dt.Engine)
	}
	if strings.TrimSpace(dt.Charset) != "" {
		node.Entity.Charset = strings.TrimSpace(dt.Charset)
	}
	if len(dt.Columns) > 0 {
		node.Entity.Columns = toERCols(dt.Columns)
	}
	if len(dt.UpsertColumns) > 0 {
		for _, up := range toERCols(dt.UpsertColumns) {
			replaced := false
			for j := range node.Entity.Columns {
				if strings.EqualFold(node.Entity.Columns[j].Name, up.Name) {
					node.Entity.Columns[j] = up
					replaced = true
					break
				}
			}
			if !replaced {
				node.Entity.Columns = append(node.Entity.Columns, up)
			}
		}
	}
	if len(dt.RemoveColumns) > 0 {
		rm := make(map[string]bool)
		for _, c := range dt.RemoveColumns {
			rm[strings.ToLower(strings.TrimSpace(c))] = true
		}
		kept := make([]ERColumn, 0, len(node.Entity.Columns))
		for _, c := range node.Entity.Columns {
			if !rm[strings.ToLower(c.Name)] {
				kept = append(kept, c)
			}
		}
		node.Entity.Columns = kept
	}
	if len(dt.Indexes) > 0 {
		node.Entity.Indexes = dt.Indexes
	}
	if len(dt.Checks) > 0 {
		node.Entity.Checks = dt.Checks
	}
	if dt.Width >= 180 {
		node.Width = dt.Width
	}
	if dt.Collapsed != nil {
		node.Collapsed = *dt.Collapsed
	}
	if ac := normalizeAccentColor(dt.AccentColor); ac != "" {
		node.AccentColor = ac
	}
	if dt.Position != nil {
		node.Position = *dt.Position
		pinnedNodes[nid] = true
	} else if dt.Place != nil {
		relPlaceNode[nid] = *dt.Place
		pinnedNodes[nid] = true
	}
	return nid, false, warns, nil
}

func applyNodeStyle(
	payload *SavedERPayload,
	st ERNodeStyleInput,
	defaultSchema string,
	pinnedNodes map[string]bool,
	relPlaceNode map[string]RelativePlacement,
) bool {
	nid := resolveTableNodeID(*payload, st.Table, defaultSchema)
	if nid == "" {
		return false
	}
	for i := range payload.Nodes {
		if payload.Nodes[i].ID != nid {
			continue
		}
		if st.Width >= 180 {
			payload.Nodes[i].Width = st.Width
		}
		if st.Collapsed != nil {
			payload.Nodes[i].Collapsed = *st.Collapsed
		}
		if st.AccentColor != nil {
			payload.Nodes[i].AccentColor = normalizeAccentColor(*st.AccentColor)
		}
		if st.Position != nil {
			payload.Nodes[i].Position = *st.Position
			pinnedNodes[nid] = true
		} else if st.Place != nil {
			relPlaceNode[nid] = *st.Place
			pinnedNodes[nid] = true
		}
		return true
	}
	return false
}

func upsertAnnotationIntoPayload(
	payload *SavedERPayload,
	in ERAnnotationInput,
	defaultSchema string,
	pinnedAnnos map[string]bool,
	relPlaceAnno map[string]RelativePlacement,
) (string, bool, *ERRelationInput, []string) {
	aType := strings.TrimSpace(in.Type)
	if aType != "groupZone" && aType != "textNote" && aType != "shapeBadge" && aType != "enumCard" {
		aType = "textNote"
	}
	color := strings.TrimSpace(in.Color)
	if color == "" {
		switch aType {
		case "groupZone":
			color = "blue"
		case "shapeBadge":
			color = "cyan"
		case "enumCard":
			color = "purple"
		default:
			color = "amber"
		}
	}

	var warns []string
	// 解析分组框 members 到真实节点 ID
	var resolvedMembers []string
	if len(in.Members) > 0 {
		seen := make(map[string]bool)
		for _, m := range in.Members {
			tid := resolveAnyElementID(*payload, m, defaultSchema)
			if tid == "" {
				warns = append(warns, fmt.Sprintf("分组 %q 的成员 %q 不存在，已忽略", in.Title, m))
				continue
			}
			if !seen[tid] {
				resolvedMembers = append(resolvedMembers, tid)
				seen[tid] = true
			}
		}
	}

	// 按 id 或 groupZone/enumCard 标题幂等匹配
	existIdx := -1
	aid := strings.TrimSpace(in.ID)
	for i, a := range payload.Annotations {
		if aid != "" && a.ID == aid {
			existIdx = i
			break
		}
		if aid == "" && (aType == "groupZone" || aType == "enumCard") && a.Type == aType && strings.TrimSpace(in.Title) != "" && strings.EqualFold(a.Data.Title, strings.TrimSpace(in.Title)) {
			existIdx = i
			aid = a.ID
			break
		}
	}

	if aid == "" {
		prefix := "note"
		switch aType {
		case "groupZone":
			prefix = "grp"
		case "shapeBadge":
			prefix = "shp"
		case "enumCard":
			prefix = "enum"
		}
		aid = prefix + "-" + uuid.NewString()[:8]
	}

	cleanEnums := make([]EREnumItem, 0, len(in.EnumItems))
	for _, it := range in.EnumItems {
		c := strings.TrimSpace(it.Code)
		l := strings.TrimSpace(it.Label)
		if c == "" && l == "" {
			continue
		}
		cleanEnums = append(cleanEnums, EREnumItem{
			Code:  c,
			Label: l,
			Note:  strings.TrimSpace(it.Note),
		})
	}

	ann := SavedERAnnotation{
		ID:     aid,
		Type:   aType,
		Width:  in.Width,
		Height: in.Height,
		Data: SavedERAnnotationData{
			Title:       strings.TrimSpace(in.Title),
			Description: strings.TrimSpace(in.Description),
			Text:        in.Text,
			Variant:     strings.TrimSpace(in.Variant),
			Shape:       strings.TrimSpace(in.Shape),
			Icon:        normalizeBadgeIcon(in.Icon),
			ZoneStyle:   normalizeZoneStyle(in.ZoneStyle),
			Color:       color,
			BorderStyle: strings.TrimSpace(in.BorderStyle),
			FontSize:    strings.TrimSpace(in.FontSize),
			Align:       strings.TrimSpace(in.Align),
			Members:     resolvedMembers,
			EnumItems:   cleanEnums,
		},
	}
	if aType == "textNote" && ann.Data.Variant == "" {
		ann.Data.Variant = "note"
	}
	if aType == "shapeBadge" && ann.Data.Shape == "" {
		ann.Data.Shape = "rounded"
	}
	if aType == "enumCard" && ann.Data.Title == "" {
		ann.Data.Title = "枚举字典"
	}
	if ann.Data.BorderStyle == "" {
		if aType == "groupZone" {
			ann.Data.BorderStyle = "dashed"
		} else {
			ann.Data.BorderStyle = "solid"
		}
	}
	if ann.Data.FontSize == "" {
		ann.Data.FontSize = "md"
	}
	if ann.Data.Align == "" {
		ann.Data.Align = "left"
	}

	w, h := EstimateAnnotationSize(ann)
	ann.Width = int(math.Round(w))
	ann.Height = int(math.Round(h))

	var attachEdge *ERRelationInput
	if attach := strings.TrimSpace(in.AttachTo); attach != "" {
		targetID, targetCol := resolveAttachTarget(*payload, attach, defaultSchema)
		if targetID != "" {
			if targetCol != "" {
				ann.Data.TargetColumn = targetCol
			}
			if in.Position != nil {
				ann.Position = *in.Position
				pinnedAnnos[aid] = true
			} else if in.Place != nil {
				relPlaceAnno[aid] = *in.Place
				pinnedAnnos[aid] = true
			} else {
				relPlaceAnno[aid] = RelativePlacement{Near: targetID, Side: "right", Gap: 56}
				pinnedAnnos[aid] = true
			}
			attachEdge = &ERRelationInput{
				Source:       aid,
				Target:       targetID,
				TargetColumn: targetCol,
				SourceSide:   "auto",
				TargetSide:   "auto",
				PathType:     "bezier",
			}
		} else {
			warns = append(warns, fmt.Sprintf("标注 %s 的 attach_to 目标 %q 不存在", aid, attach))
		}
	} else if in.Position != nil {
		ann.Position = *in.Position
		pinnedAnnos[aid] = true
	} else if in.Place != nil {
		relPlaceAnno[aid] = *in.Place
		pinnedAnnos[aid] = true
	}

	if existIdx >= 0 {
		prev := payload.Annotations[existIdx]
		if in.Position == nil && in.Place == nil && strings.TrimSpace(in.AttachTo) == "" && len(resolvedMembers) == 0 {
			ann.Position = prev.Position
		}
		if in.Width <= 0 && len(resolvedMembers) == 0 {
			ann.Width = prev.Width
		}
		if in.Height <= 0 && len(resolvedMembers) == 0 {
			ann.Height = prev.Height
		}
		if len(in.Members) == 0 && len(prev.Data.Members) > 0 {
			ann.Data.Members = prev.Data.Members
		}
		payload.Annotations[existIdx] = ann
		return aid, false, attachEdge, warns
	}

	payload.Annotations = append(payload.Annotations, ann)
	return aid, true, attachEdge, warns
}

func upsertRelationIntoPayload(
	payload *SavedERPayload,
	rel ERRelationInput,
	defaultSchema string,
) (edgeID string, changeMsg string, warnings []string, skipReason string) {
	srcID := resolveAnyElementID(*payload, rel.Source, defaultSchema)
	tgtID := resolveAnyElementID(*payload, rel.Target, defaultSchema)
	if srcID == "" {
		return "", "", nil, fmt.Sprintf("跳过连线：源对象 %q 不存在", rel.Source)
	}
	if tgtID == "" {
		return "", "", nil, fmt.Sprintf("跳过连线：目标对象 %q 不存在", rel.Target)
	}

	srcNode, srcIsTable := findTableNode(*payload, srcID)
	tgtNode, tgtIsTable := findTableNode(*payload, tgtID)
	isAnnoEdge := !srcIsTable || !tgtIsTable

	rawPairs := rel.ColumnPairs
	if len(rawPairs) == 0 && (strings.TrimSpace(rel.SourceColumn) != "" || strings.TrimSpace(rel.TargetColumn) != "") {
		rawPairs = EdgeColumnPairs(SavedEREdgeData{
			SourceColumn: rel.SourceColumn,
			TargetColumn: rel.TargetColumn,
		})
	}

	// 表间连线与字段级批注附着连线：对齐列大小写并生成防幻觉提示
	normalizedPairs := make([]ERColumnPair, 0, len(rawPairs))
	if !isAnnoEdge {
		for _, p := range rawPairs {
			sc := strings.TrimSpace(p.SourceColumn)
			tc := strings.TrimSpace(p.TargetColumn)
			if sc != "" {
				if exact, ok := matchColumnExact(srcNode.Entity.Columns, sc); ok {
					sc = exact
				} else {
					hint := suggestClosestColumn(srcNode.Entity.Columns, sc)
					warnings = append(warnings, fmt.Sprintf("连线 %s -> %s 引用了源表不存在的列 %q%s（已降级保留以便设计态审阅）", srcID, tgtID, sc, hint))
				}
			}
			if tc != "" {
				if exact, ok := matchColumnExact(tgtNode.Entity.Columns, tc); ok {
					tc = exact
				} else {
					hint := suggestClosestColumn(tgtNode.Entity.Columns, tc)
					warnings = append(warnings, fmt.Sprintf("连线 %s -> %s 引用了目标表不存在的列 %q%s（已降级保留以便设计态审阅）", srcID, tgtID, tc, hint))
				}
			}
			if sc != "" || tc != "" {
				normalizedPairs = append(normalizedPairs, ERColumnPair{SourceColumn: sc, TargetColumn: tc})
			}
		}
	} else if len(rawPairs) > 0 {
		// 支持 enumCard / textNote 通过 TargetColumn/SourceColumn 精准锚定到表的具体字段行
		for _, p := range rawPairs {
			sc := strings.TrimSpace(p.SourceColumn)
			tc := strings.TrimSpace(p.TargetColumn)
			if srcIsTable && sc != "" {
				if exact, ok := matchColumnExact(srcNode.Entity.Columns, sc); ok {
					sc = exact
				}
			}
			if tgtIsTable && tc != "" {
				if exact, ok := matchColumnExact(tgtNode.Entity.Columns, tc); ok {
					tc = exact
				}
			}
			if sc != "" || tc != "" {
				normalizedPairs = append(normalizedPairs, ERColumnPair{SourceColumn: sc, TargetColumn: tc})
			}
		}
	}

	nk := edgeNaturalKey(srcID, tgtID, normalizedPairs)
	// 检查是否与已有物理外键重复
	if !isAnnoEdge {
		for _, existing := range payload.Edges {
			if existing.Data.Origin == "fk" && edgeNaturalKey(existing.Source, existing.Target, EdgeColumnPairs(existing.Data)) == nk {
				return "", "", nil, fmt.Sprintf("跳过连线 %s -> %s：与已有物理外键 %s 重复", srcID, tgtID, existing.Data.FKName)
			}
		}
	}

	// 按 id 或自然键幂等匹配已有自定义/批注边
	existIdx := -1
	eid := strings.TrimSpace(rel.ID)
	for i, existing := range payload.Edges {
		if existing.Data.Origin == "fk" {
			continue
		}
		if eid != "" && existing.ID == eid {
			existIdx = i
			break
		}
		if eid == "" && edgeNaturalKey(existing.Source, existing.Target, EdgeColumnPairs(existing.Data)) == nk {
			existIdx = i
			eid = existing.ID
			break
		}
	}

	origin := "custom"
	if isAnnoEdge {
		origin = "annotation"
	}
	relKind := strings.ToLower(strings.TrimSpace(rel.RelationKind))
	if origin == "custom" {
		if relKind != "planned_fk" {
			relKind = "logical"
		} else if !CanHavePhysicalFKBetween(srcNode.Entity, tgtNode.Entity, "", "", "") &&
			(IsExternalRefNode(srcNode.Entity) || IsExternalRefNode(tgtNode.Entity)) {
			relKind = "logical"
			warnings = append(warnings, fmt.Sprintf("连线 %s -> %s 跨越不同连接或数据库，已自动降级为业务弱关联（logical）", srcID, tgtID))
		}
	} else {
		relKind = ""
	}
	card := strings.TrimSpace(rel.Cardinality)
	if origin == "custom" && card == "" {
		card = "N:1"
	}
	pathType := strings.ToLower(strings.TrimSpace(rel.PathType))
	if pathType != "bezier" && pathType != "smoothstep" {
		if isAnnoEdge {
			pathType = "bezier"
		} else {
			pathType = "smoothstep"
		}
	}

	var srcCols, tgtCols []string
	for _, p := range normalizedPairs {
		if p.SourceColumn != "" {
			srcCols = append(srcCols, p.SourceColumn)
		}
		if p.TargetColumn != "" {
			tgtCols = append(tgtCols, p.TargetColumn)
		}
	}

	if eid == "" {
		prefix := "custom"
		if isAnnoEdge {
			prefix = "anno-edge"
		}
		eid = prefix + "-" + uuid.NewString()[:8]
	}

	edgeData := SavedEREdgeData{
		Origin:        origin,
		RelationKind:  relKind,
		SourceColumn:  strings.Join(srcCols, ", "),
		TargetColumn:  strings.Join(tgtCols, ", "),
		ColumnPairs:   normalizedPairs,
		Cardinality:   card,
		Note:          strings.TrimSpace(rel.Note),
		FKName:        strings.TrimSpace(rel.FKName),
		OnDelete:      strings.TrimSpace(rel.OnDelete),
		OnUpdate:      strings.TrimSpace(rel.OnUpdate),
		PathType:      pathType,
		Bidirectional: isAnnoEdge && rel.Bidirectional,
		Animated:      isAnnoEdge && rel.Animated,
	}
	if rel.BendOffset != nil {
		b := *rel.BendOffset
		if b < -0.35 {
			b = -0.35
		}
		if b > 0.35 {
			b = 0.35
		}
		edgeData.BendOffset = b
	}

	edge := SavedEREdge{
		ID:     eid,
		Source: srcID,
		Target: tgtID,
		Data:   edgeData,
	}

	if existIdx >= 0 {
		payload.Edges[existIdx] = edge
		return eid, fmt.Sprintf("更新连线 %s -> %s (%s)", srcID, tgtID, eid), warnings, ""
	}
	payload.Edges = append(payload.Edges, edge)
	return eid, fmt.Sprintf("新增连线 %s -> %s (%s)", srcID, tgtID, origin), warnings, ""
}

func placeNewlyAddedNodes(payload *SavedERPayload, pinnedNodes map[string]bool) {
	maxRight := 40.0
	for _, n := range payload.Nodes {
		if !pinnedNodes[n.ID] {
			continue
		}
		w := float64(n.Width)
		if w < 180 {
			w = defaultCardWidthComments
		}
		if n.Position.X+w+72 > maxRight {
			maxRight = n.Position.X + w + 72
		}
	}
	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	curY := 48.0
	for i := range payload.Nodes {
		n := &payload.Nodes[i]
		if pinnedNodes[n.ID] {
			continue
		}
		if n.Width < 180 {
			if payload.Options.ShowComments {
				n.Width = defaultCardWidthComments
			} else {
				n.Width = defaultCardWidthCompact
			}
		}
		_, h, _ := EstimateERCardSize(*n, payload.Options, linkedByNode[n.ID])
		n.Position = ERPosition{X: math.Round(maxRight), Y: math.Round(curY)}
		curY += h + 48.0
	}
}

func applyRelativePlacements(
	payload *SavedERPayload,
	relPlaceNode map[string]RelativePlacement,
	relPlaceAnno map[string]RelativePlacement,
	defaultSchema string,
) {
	if len(relPlaceNode) == 0 && len(relPlaceAnno) == 0 {
		return
	}
	resolver := func(raw string) string {
		return resolveAnyElementID(*payload, raw, defaultSchema)
	}
	// 先解析表节点相对位置，再解析标注节点相对位置（便签经常挂在表旁）
	rectByID := BuildElementRectMap(*payload)
	for i := range payload.Nodes {
		n := &payload.Nodes[i]
		place, ok := relPlaceNode[n.ID]
		if !ok {
			continue
		}
		selfR := rectByID[n.ID]
		if pos, okPos := ResolveRelativePosition(place, selfR.Width, selfR.Height, rectByID, resolver); okPos {
			n.Position = pos
			rectByID[n.ID] = ERRect{ID: n.ID, Kind: "table", Label: n.Entity.Table, X: pos.X, Y: pos.Y, Width: selfR.Width, Height: selfR.Height}
		}
	}
	rectByID = BuildElementRectMap(*payload)
	for i := range payload.Annotations {
		a := &payload.Annotations[i]
		place, ok := relPlaceAnno[a.ID]
		if !ok {
			continue
		}
		selfR := rectByID[a.ID]
		if pos, okPos := ResolveRelativePosition(place, selfR.Width, selfR.Height, rectByID, resolver); okPos {
			a.Position = pos
			rectByID[a.ID] = ERRect{ID: a.ID, Kind: a.Type, Label: selfR.Label, X: pos.X, Y: pos.Y, Width: selfR.Width, Height: selfR.Height}
		}
	}
}

func optimizeAllEdgeHandles(payload *SavedERPayload, edgeSides map[string][2]string) {
	for i := range payload.Edges {
		e := &payload.Edges[i]
		sides := edgeSides[e.ID]
		// 仅对新建/更新/无 Handle 的边重新计算最优锚点，保留既有人工设定
		if sides[0] != "" || sides[1] != "" || e.SourceHandle == "" || e.TargetHandle == "" {
			OptimizeEdgeHandles(e, *payload, sides[0], sides[1])
		}
	}
}

func resolveTableNodeID(payload SavedERPayload, raw, defaultSchema string) string {
	key := strings.TrimSpace(raw)
	if key == "" {
		return ""
	}
	for _, n := range payload.Nodes {
		if strings.EqualFold(n.ID, key) {
			return n.ID
		}
	}
	if defaultSchema != "" && !strings.Contains(key, ".") {
		withSch := defaultSchema + "." + key
		for _, n := range payload.Nodes {
			if strings.EqualFold(n.ID, withSch) {
				return n.ID
			}
		}
	}
	// 支持跨库外来表自然键：<source_database>.<table> 或 <source_database>.<schema>.<table>
	for _, n := range payload.Nodes {
		db := strings.TrimSpace(n.Entity.SourceDatabase)
		if db == "" {
			continue
		}
		if strings.EqualFold(db+"."+n.Entity.Table, key) {
			return n.ID
		}
		if n.Entity.Schema != "" && strings.EqualFold(db+"."+n.Entity.Schema+"."+n.Entity.Table, key) {
			return n.ID
		}
	}
	// 最后回退按裸表名匹配（唯一命中时返回）
	var matched string
	for _, n := range payload.Nodes {
		if strings.EqualFold(n.Entity.Table, key) {
			if matched != "" {
				return matched
			}
			matched = n.ID
		}
	}
	return matched
}

func resolveAnyElementID(payload SavedERPayload, raw, defaultSchema string) string {
	if tid := resolveTableNodeID(payload, raw, defaultSchema); tid != "" {
		return tid
	}
	key := strings.TrimSpace(raw)
	for _, a := range payload.Annotations {
		if strings.EqualFold(a.ID, key) || (a.Data.Title != "" && strings.EqualFold(a.Data.Title, key)) {
			return a.ID
		}
	}
	return ""
}

func findTableNode(payload SavedERPayload, nodeID string) (SavedERNode, bool) {
	for _, n := range payload.Nodes {
		if n.ID == nodeID {
			return n, true
		}
	}
	return SavedERNode{}, false
}

func matchColumnExact(cols []ERColumn, name string) (string, bool) {
	for _, c := range cols {
		if strings.EqualFold(c.Name, name) {
			return c.Name, true
		}
	}
	return "", false
}

func suggestClosestColumn(cols []ERColumn, want string) string {
	w := strings.ToLower(strings.TrimSpace(want))
	if w == "" || len(cols) == 0 {
		return ""
	}
	type cand struct {
		name string
		dist int
	}
	cands := make([]cand, 0, len(cols))
	for _, c := range cols {
		cn := strings.ToLower(c.Name)
		d := levenshtein(w, cn)
		if strings.Contains(cn, w) || strings.Contains(w, cn) {
			d = max(0, d-2)
		}
		cands = append(cands, cand{name: c.Name, dist: d})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].dist < cands[j].dist })
	if len(cands) > 0 && cands[0].dist <= max(3, len(w)/2) {
		return fmt.Sprintf("（最接近列名: %s）", cands[0].name)
	}
	return ""
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func edgeNaturalKey(src, tgt string, pairs []ERColumnPair) string {
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, strings.ToLower(strings.TrimSpace(p.SourceColumn))+":"+strings.ToLower(strings.TrimSpace(p.TargetColumn)))
	}
	return strings.ToLower(strings.TrimSpace(src)) + "->" + strings.ToLower(strings.TrimSpace(tgt)) + "|" + strings.Join(parts, ",")
}

func normalizeAccentColor(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "blue", "emerald", "purple", "amber", "rose", "cyan", "slate":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizeBadgeIcon(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "service", "user", "clock", "cloud":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "none"
	}
}

func normalizeZoneStyle(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "lane") {
		return "lane"
	}
	return "box"
}

// resolveAttachTarget 支持表级（如 orders / public.orders）与字段级（如 orders.status / public.orders.status）附着解析
func resolveAttachTarget(payload SavedERPayload, attach, defaultSchema string) (targetID string, targetCol string) {
	trimmed := strings.TrimSpace(attach)
	if trimmed == "" {
		return "", ""
	}
	if id := resolveAnyElementID(payload, trimmed, defaultSchema); id != "" {
		return id, ""
	}
	if idx := strings.LastIndex(trimmed, "."); idx > 0 && idx < len(trimmed)-1 {
		tblPart := strings.TrimSpace(trimmed[:idx])
		colPart := strings.TrimSpace(trimmed[idx+1:])
		if id := resolveTableNodeID(payload, tblPart, defaultSchema); id != "" {
			if node, ok := findTableNode(payload, id); ok {
				if exact, exists := matchColumnExact(node.Entity.Columns, colPart); exists {
					return id, exact
				}
			}
			return id, colPart
		}
	}
	return "", ""
}
