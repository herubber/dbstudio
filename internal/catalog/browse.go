package catalog

import (
	"context"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

const (
	browseCacheTTL      = 30 * time.Second
	browseCacheMaxItems = 256
)

// BrowseRequest 轻量免交互会话的目录速查请求（用于数据搬运/比对/定时任务下拉联动）
type BrowseRequest struct {
	ConnID   string `json:"conn_id" doc:"连接配置 ID"`
	Database string `json:"database,omitempty" doc:"可选数据库名（留空时仅返回库列表或默认库元数据）"`
	Schema   string `json:"schema,omitempty" doc:"可选模式名（PG/Kingbase/MSSQL/Oracle 等）"`
	Table    string `json:"table,omitempty" doc:"可选表名（填写时一并返回权威列元数据）"`
	Refresh  bool   `json:"refresh,omitempty" doc:"是否跳过缓存强制刷新"`
}

// BrowseResult 目录速查结果（一次性返回联动下拉所需的全部层级元数据）
type BrowseResult struct {
	Dialect         core.DialectId `json:"dialect"`
	SupportsSchema  bool           `json:"supports_schema"`
	DefaultDatabase string         `json:"default_database,omitempty"`
	DefaultSchema   string         `json:"default_schema,omitempty"`
	Databases       []DatabaseInfo `json:"databases" nullable:"false"`
	Schemas         []SchemaInfo   `json:"schemas" nullable:"false"`
	Tables          []TableSummary `json:"tables" nullable:"false"`
	Columns         []ColumnDef    `json:"columns" nullable:"false"`
}

type browseCacheEntry struct {
	result    BrowseResult
	expiresAt time.Time
}

func cloneBrowseResult(src BrowseResult) BrowseResult {
	out := src
	out.Databases = append([]DatabaseInfo{}, src.Databases...)
	out.Schemas = append([]SchemaInfo{}, src.Schemas...)
	out.Tables = append([]TableSummary{}, src.Tables...)
	out.Columns = append([]ColumnDef{}, src.Columns...)
	return out
}

// Browse 按 conn_id 快速拉取数据库/模式/表/列联动元数据；使用独立短命连接并带短 TTL 缓存，绝不阻塞交互页签
func (s *Service) Browse(ctx context.Context, req BrowseRequest) (BrowseResult, error) {
	connID := strings.TrimSpace(req.ConnID)
	if connID == "" {
		return BrowseResult{}, core.NewError(core.CodeBadRequest, "目录速查必须指定 conn_id", nil)
	}
	dbName := strings.TrimSpace(req.Database)
	schemaName := strings.TrimSpace(req.Schema)
	tableName := strings.TrimSpace(req.Table)

	cacheKey := connID + "\x00" + dbName + "\x00" + schemaName + "\x00" + tableName
	if !req.Refresh {
		if cached, ok := s.getBrowseCache(cacheKey); ok {
			return cached, nil
		}
	}

	mode := session.ModeEphemeral
	if dbName == "" {
		mode = session.ModeMaintenance
	}

	sess, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: dbName,
		Mode:     mode,
	})
	if err != nil && mode == session.ModeMaintenance {
		// 部分未配置默认维护库的实例退回 ephemeral 重试
		sess, err = s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   connID,
			Database: dbName,
			Mode:     session.ModeEphemeral,
		})
	}
	if err != nil {
		return BrowseResult{}, err
	}
	defer s.sessions.Close(context.Background(), sess.SessionID)

	spec := dialect.SpecFor(sess.Dialect)
	supportsSchema := spec.SupportsSchema

	res := BrowseResult{
		Dialect:         sess.Dialect,
		SupportsSchema:  supportsSchema,
		DefaultDatabase: sess.Database,
		Databases:       []DatabaseInfo{},
		Schemas:         []SchemaInfo{},
		Tables:          []TableSummary{},
		Columns:         []ColumnDef{},
	}

	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, pErr := ProviderFor(meta.Dialect)
		if pErr != nil {
			return pErr
		}

		if dbs, dErr := p.ListDatabases(ctx, conn); dErr == nil && dbs != nil {
			res.Databases = dbs
		}

		// 若未显式指定库，且属于单库/文件型（SQLite/Oracle/DM）或维护连接已连到业务库，则顺带列模式和表
		shouldInspectInside := dbName != "" ||
			meta.Dialect.Family() == core.FamilySQLite ||
			meta.Dialect.Family() == core.FamilyOracleLike ||
			meta.Database != ""

		if !shouldInspectInside {
			return nil
		}

		effectiveSchema := schemaName
		if supportsSchema {
			if schs, sErr := p.ListSchemas(ctx, conn); sErr == nil && schs != nil {
				res.Schemas = schs
				if len(schs) > 0 {
					res.DefaultSchema = pickDefaultSchema(schs)
				}
			}
			if effectiveSchema == "" {
				effectiveSchema = res.DefaultSchema
			}
		}

		// 列出表/视图（若指定了库或模式明确）
		if dbName != "" || meta.Dialect.Family() == core.FamilySQLite || meta.Database != "" {
			if tbls, tErr := p.ListTables(ctx, conn, effectiveSchema); tErr == nil && tbls != nil {
				res.Tables = tbls
			}
		}

		// 若指定了表名，自省该表的完整权威列清单（含类型/可空/主键/自增/默认值）
		if tableName != "" {
			if ts, iErr := p.IntrospectTable(ctx, conn, effectiveSchema, tableName); iErr == nil && ts != nil {
				res.Columns = ts.Columns
			}
		}
		return nil
	})
	if err != nil {
		return BrowseResult{}, err
	}

	if res.Databases == nil {
		res.Databases = []DatabaseInfo{}
	}
	if res.Schemas == nil {
		res.Schemas = []SchemaInfo{}
	}
	if res.Tables == nil {
		res.Tables = []TableSummary{}
	}
	if res.Columns == nil {
		res.Columns = []ColumnDef{}
	}

	s.putBrowseCache(cacheKey, res)
	return cloneBrowseResult(res), nil
}

func pickDefaultSchema(schemas []SchemaInfo) string {
	for _, pref := range []string{"public", "dbo", "main"} {
		for _, sc := range schemas {
			if strings.EqualFold(sc.Name, pref) {
				return sc.Name
			}
		}
	}
	if len(schemas) > 0 {
		return schemas[0].Name
	}
	return ""
}

func (s *Service) getBrowseCache(key string) (BrowseResult, bool) {
	s.browseMu.RLock()
	defer s.browseMu.RUnlock()
	if s.browseCache == nil {
		return BrowseResult{}, false
	}
	ent, ok := s.browseCache[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return BrowseResult{}, false
	}
	return cloneBrowseResult(ent.result), true
}

func (s *Service) putBrowseCache(key string, res BrowseResult) {
	s.browseMu.Lock()
	defer s.browseMu.Unlock()
	if s.browseCache == nil {
		s.browseCache = make(map[string]browseCacheEntry)
	}
	now := time.Now()
	if len(s.browseCache) >= browseCacheMaxItems {
		for k, v := range s.browseCache {
			if now.After(v.expiresAt) {
				delete(s.browseCache, k)
			}
		}
		if len(s.browseCache) >= browseCacheMaxItems {
			s.browseCache = make(map[string]browseCacheEntry)
		}
	}
	s.browseCache[key] = browseCacheEntry{
		result:    cloneBrowseResult(res),
		expiresAt: now.Add(browseCacheTTL),
	}
}
