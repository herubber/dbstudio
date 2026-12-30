package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// ERColumnTemplateColumn 标准列组模板中的单列定义（支持 {prefix}/{label} 占位符展开与安全语义徽标）
type ERColumnTemplateColumn struct {
	Name          string   `json:"name"`
	DataType      string   `json:"data_type"`
	Nullable      bool     `json:"nullable"`
	IsPrimaryKey  bool     `json:"is_primary_key,omitempty"`
	Unique        bool     `json:"unique,omitempty"`
	AutoIncrement bool     `json:"auto_increment,omitempty"`
	DefaultExpr   string   `json:"default_expr,omitempty"`
	Comment       string   `json:"comment,omitempty"`
	SemanticTags  []string `json:"semantic_tags,omitempty"`
	AddIndex      bool     `json:"add_index,omitempty"` // 展开插入时是否顺带为该列追加普通二级索引（如国密盲索引）
}

// ERColumnTemplate 全局字段域与公共列组模板（内置只读 builtin: 模板 + 用户自定义多账号隔离模板）
type ERColumnTemplate struct {
	ID             string                   `json:"id"`
	Name           string                   `json:"name"`
	Category       string                   `json:"category"` // pk | audit | governance | security | custom
	Description    string                   `json:"description,omitempty"`
	Builtin        bool                     `json:"builtin"`
	SupportsPrefix bool                     `json:"supports_prefix,omitempty"`
	Columns        []ERColumnTemplateColumn `json:"columns" nullable:"false"`
	OwnerUserID    string                   `json:"owner_user_id,omitempty"`
	OwnerUsername  string                   `json:"owner_username,omitempty"`
	CreatedAtMs    int64                    `json:"created_at_ms,omitempty"`
	UpdatedAtMs    int64                    `json:"updated_at_ms,omitempty"`
}

// BuiltinERColumnTemplates 返回 5 套高实用价值只读内置列组模板（内存虚拟提供，绝不污染用户自定义表）
func BuiltinERColumnTemplates() []ERColumnTemplate {
	return []ERColumnTemplate{
		{
			ID:          "builtin:snowflake-pk",
			Name:        "雪花主键 ID",
			Category:    "pk",
			Description: "64 位分布式雪花/自增主键列",
			Builtin:     true,
			Columns: []ERColumnTemplateColumn{
				{Name: "id", DataType: "bigint", Nullable: false, IsPrimaryKey: true, Comment: "主键ID（64位雪花ID）"},
			},
		},
		{
			ID:          "builtin:audit-timestamps",
			Name:        "标准审计四件套",
			Category:    "audit",
			Description: "创建时间、更新时间、创建人、更新人标准审计列",
			Builtin:     true,
			Columns: []ERColumnTemplateColumn{
				{Name: "insert_time", DataType: "timestamp", Nullable: false, DefaultExpr: "CURRENT_TIMESTAMP", Comment: "记录创建时间"},
				{Name: "update_time", DataType: "timestamp", Nullable: false, DefaultExpr: "CURRENT_TIMESTAMP", Comment: "记录最后更新时间"},
				{Name: "create_by", DataType: "bigint", Nullable: true, Comment: "创建人用户ID"},
				{Name: "update_by", DataType: "bigint", Nullable: true, Comment: "最后更新人用户ID"},
			},
		},
		{
			ID:          "builtin:soft-delete-version",
			Name:        "逻辑删除与乐观锁",
			Category:    "audit",
			Description: "标准软删除标记 is_del 与并发乐观锁版本号 version",
			Builtin:     true,
			Columns: []ERColumnTemplateColumn{
				{Name: "is_del", DataType: "smallint", Nullable: false, DefaultExpr: "0", Comment: "逻辑删除标记（0=正常，1=已删除）"},
				{Name: "version", DataType: "integer", Nullable: false, DefaultExpr: "0", Comment: "乐观锁版本号"},
			},
		},
		{
			ID:          "builtin:tenant-org-scope",
			Name:        "多租户与组织归属",
			Category:    "governance",
			Description: "多租户隔离 tenant_org_id 与业务归属组织 org_id",
			Builtin:     true,
			Columns: []ERColumnTemplateColumn{
				{Name: "tenant_org_id", DataType: "bigint", Nullable: false, Comment: "所属企业/机构租户组织ID", AddIndex: true},
				{Name: "org_id", DataType: "bigint", Nullable: false, Comment: "业务归属组织节点ID", AddIndex: true},
			},
		},
		{
			ID:             "builtin:gm-sensitive-triplet",
			Name:           "国密敏感字段三件套",
			Category:       "security",
			Description:    "密评合规三列组合：SM4 密文 + 脱敏展示 + SM3 盲索引（支持自定义英文前缀与中文名并自动建盲索引）",
			Builtin:        true,
			SupportsPrefix: true,
			Columns: []ERColumnTemplateColumn{
				{Name: "{prefix}_cipher", DataType: "varchar(512)", Nullable: true, Comment: "{label}国密密文（SM4存储）", SemanticTags: []string{"encrypted"}},
				{Name: "{prefix}_mask", DataType: "varchar(128)", Nullable: true, Comment: "{label}脱敏展示值", SemanticTags: []string{"masked"}},
				{Name: "{prefix}_blind_idx", DataType: "varchar(64)", Nullable: true, Comment: "{label}检索盲索引（SM3加盐摘要）", SemanticTags: []string{"blind_index"}, AddIndex: true},
			},
		},
	}
}

// ListERColumnTemplates 列出全部可见的内置模板 + 当前用户（或全局共享）自定义列组模板
func (s *Store) ListERColumnTemplates(ctx context.Context, access ERDiagramAccessContext) ([]ERColumnTemplate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := BuiltinERColumnTemplates()

	var (
		rows *sql.Rows
		err  error
	)
	uid := strings.TrimSpace(access.UserID)
	if access.IncludeAll || access.IsAdmin || uid == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, name, category, description, supports_prefix, columns_json, owner_user_id, owner_username, created_at, updated_at
			FROM er_column_templates
			ORDER BY updated_at DESC, name ASC
		`)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, name, category, description, supports_prefix, columns_json, owner_user_id, owner_username, created_at, updated_at
			FROM er_column_templates
			WHERE owner_user_id = '' OR owner_user_id = ?
			ORDER BY updated_at DESC, name ASC
		`, uid)
	}
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询标准列组模板失败", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			tpl            ERColumnTemplate
			supportsPrefix int
			colsJSON       string
		)
		if scanErr := rows.Scan(
			&tpl.ID, &tpl.Name, &tpl.Category, &tpl.Description,
			&supportsPrefix, &colsJSON, &tpl.OwnerUserID, &tpl.OwnerUsername,
			&tpl.CreatedAtMs, &tpl.UpdatedAtMs,
		); scanErr != nil {
			continue
		}
		tpl.Builtin = false
		tpl.SupportsPrefix = supportsPrefix != 0
		_ = json.Unmarshal([]byte(colsJSON), &tpl.Columns)
		if tpl.Columns == nil {
			tpl.Columns = []ERColumnTemplateColumn{}
		}
		out = append(out, tpl)
	}
	return out, nil
}

// UpsertERColumnTemplate 新建或更新自定义标准列组模板（严格拦截 builtin: 只读项并校验多账号归属权）
func (s *Store) UpsertERColumnTemplate(ctx context.Context, tpl ERColumnTemplate, access ERDiagramAccessContext) (ERColumnTemplate, error) {
	tpl.Name = strings.TrimSpace(tpl.Name)
	if tpl.Name == "" {
		return ERColumnTemplate{}, core.NewError(core.CodeBadRequest, "模板名称不能为空", nil)
	}
	if len(tpl.Columns) == 0 {
		return ERColumnTemplate{}, core.NewError(core.CodeBadRequest, "模板至少需要包含 1 个字段定义", nil)
	}
	if strings.HasPrefix(strings.TrimSpace(tpl.ID), "builtin:") {
		return ERColumnTemplate{}, core.NewError(core.CodeForbidden, "内置只读标准列组模板不允许修改", nil)
	}
	if strings.TrimSpace(tpl.Category) == "" {
		tpl.Category = "custom"
	}
	for i := range tpl.Columns {
		tpl.Columns[i].Name = strings.TrimSpace(tpl.Columns[i].Name)
		tpl.Columns[i].DataType = strings.TrimSpace(tpl.Columns[i].DataType)
		if tpl.Columns[i].Name == "" {
			return ERColumnTemplate{}, core.NewError(core.CodeBadRequest, "模板中的列名不能为空", nil)
		}
		if tpl.Columns[i].DataType == "" {
			tpl.Columns[i].DataType = "varchar(64)"
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UnixMilli()
	id := strings.TrimSpace(tpl.ID)
	uid := strings.TrimSpace(access.UserID)
	uname := strings.TrimSpace(access.Username)

	if id != "" {
		var existOwner string
		var existCreated int64
		err := s.db.QueryRowContext(ctx, `SELECT owner_user_id, created_at FROM er_column_templates WHERE id = ?`, id).Scan(&existOwner, &existCreated)
		if err == nil {
			if !access.IncludeAll && !access.IsAdmin && existOwner != "" && existOwner != uid {
				return ERColumnTemplate{}, core.NewError(core.CodeForbidden, "无权修改其他用户创建的标准列组模板", nil)
			}
			tpl.CreatedAtMs = existCreated
			tpl.OwnerUserID = existOwner
		} else if err != sql.ErrNoRows {
			return ERColumnTemplate{}, core.NewError(core.CodeInternal, "校验模板归属失败", err)
		}
	} else {
		id = "coltpl-" + uuid.NewString()[:12]
	}

	if tpl.CreatedAtMs == 0 {
		tpl.CreatedAtMs = now
		tpl.OwnerUserID = uid
		tpl.OwnerUsername = uname
	}
	tpl.ID = id
	tpl.Builtin = false
	tpl.UpdatedAtMs = now

	colsBytes, err := json.Marshal(tpl.Columns)
	if err != nil {
		return ERColumnTemplate{}, core.NewError(core.CodeInternal, "序列化模板列定义失败", err)
	}
	supPrefix := 0
	if tpl.SupportsPrefix {
		supPrefix = 1
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO er_column_templates (id, name, category, description, supports_prefix, columns_json, owner_user_id, owner_username, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			category = excluded.category,
			description = excluded.description,
			supports_prefix = excluded.supports_prefix,
			columns_json = excluded.columns_json,
			updated_at = excluded.updated_at
	`, tpl.ID, tpl.Name, tpl.Category, strings.TrimSpace(tpl.Description), supPrefix, string(colsBytes), tpl.OwnerUserID, tpl.OwnerUsername, tpl.CreatedAtMs, tpl.UpdatedAtMs)
	if err != nil {
		return ERColumnTemplate{}, core.NewError(core.CodeInternal, "保存标准列组模板失败", err)
	}
	return tpl, nil
}

// DeleteERColumnTemplate 删除指定自定义标准列组模板（禁止删除 builtin:，仅创建者或管理员可删）
func (s *Store) DeleteERColumnTemplate(ctx context.Context, id string, access ERDiagramAccessContext) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return core.NewError(core.CodeBadRequest, "模板 ID 不能为空", nil)
	}
	if strings.HasPrefix(id, "builtin:") {
		return core.NewError(core.CodeForbidden, "内置只读标准列组模板不允许删除", nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT owner_user_id FROM er_column_templates WHERE id = ?`, id).Scan(&ownerID)
	if err == sql.ErrNoRows {
		return core.NewError(core.CodeNotFound, "标准列组模板不存在", nil)
	}
	if err != nil {
		return core.NewError(core.CodeInternal, "查询标准列组模板失败", err)
	}
	uid := strings.TrimSpace(access.UserID)
	if !access.IncludeAll && !access.IsAdmin && ownerID != "" && ownerID != uid {
		return core.NewError(core.CodeForbidden, "无权删除其他用户创建的标准列组模板", nil)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM er_column_templates WHERE id = ?`, id); err != nil {
		return core.NewError(core.CodeInternal, "删除标准列组模板失败", err)
	}
	return nil
}
