package catalog

import (
	"context"
	"sync"

	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

// Service 面向会话层的统一系统目录服务，统一经 SessionManager.WithConn 借出连接直查，绝不另建连接池
type Service struct {
	sessions *session.Manager

	browseMu    sync.RWMutex
	browseCache map[string]browseCacheEntry
}

func NewService(sessions *session.Manager) *Service {
	return &Service{
		sessions:    sessions,
		browseCache: make(map[string]browseCacheEntry),
	}
}

func (s *Service) ListDatabases(ctx context.Context, sessionID string) ([]DatabaseInfo, error) {
	var out []DatabaseInfo
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.ListDatabases(ctx, conn)
		return err
	})
	if out == nil {
		out = []DatabaseInfo{}
	}
	return out, err
}

func (s *Service) ListSchemas(ctx context.Context, sessionID string) ([]SchemaInfo, error) {
	var out []SchemaInfo
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.ListSchemas(ctx, conn)
		return err
	})
	if out == nil {
		out = []SchemaInfo{}
	}
	return out, err
}

// ListTablespaces 列出当前实例可用表空间（仅 PG / Kingbase / Oracle / 达梦 / MySQL 等支持方言返回非空列表）
func (s *Service) ListTablespaces(ctx context.Context, sessionID string) ([]TablespaceInfo, error) {
	var out []TablespaceInfo
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		tp, ok := p.(TablespaceProvider)
		if !ok {
			return nil
		}
		out, err = tp.ListTablespaces(ctx, conn)
		return err
	})
	if out == nil {
		out = []TablespaceInfo{}
	}
	return out, err
}

func (s *Service) ListTables(ctx context.Context, sessionID, schema string) ([]TableSummary, error) {
	var out []TableSummary
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.ListTables(ctx, conn, schema)
		return err
	})
	if out == nil {
		out = []TableSummary{}
	}
	return out, err
}

func (s *Service) IntrospectTable(ctx context.Context, sessionID, schema, table string) (*TableSchema, error) {
	var out *TableSchema
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.IntrospectTable(ctx, conn, schema, table)
		return err
	})
	return out, err
}

// IntrospectTablesBatch 在单次会话借出锁内批量自省多张表结构（PG/Kingbase/MySQL 自动启用 6-SQL 批量集合加速）
func (s *Service) IntrospectTablesBatch(ctx context.Context, sessionID, schema string, tables []string) ([]TableSchema, error) {
	if len(tables) == 0 {
		return []TableSchema{}, nil
	}
	var out []TableSchema
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		if bp, ok := p.(BatchTableProvider); ok {
			out, err = bp.IntrospectTablesBatch(ctx, conn, schema, tables)
			return err
		}
		out = fallbackIntrospectSequential(ctx, p, conn, schema, tables)
		return nil
	})
	if out == nil {
		out = []TableSchema{}
	}
	return out, err
}

func (s *Service) ListRoutines(ctx context.Context, sessionID, schema string) ([]RoutineInfo, error) {
	var out []RoutineInfo
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.ListRoutines(ctx, conn, schema)
		return err
	})
	if out == nil {
		out = []RoutineInfo{}
	}
	return out, err
}

func (s *Service) GetObjectSource(ctx context.Context, sessionID string, kind ObjectKind, schema, name string) (string, error) {
	var out string
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		p, err := ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}
		out, err = p.GetObjectSource(ctx, conn, kind, schema, name)
		return err
	})
	return out, err
}

// IntrospectLiveCatalog 借出会话连接对当前实例执行轻量级活体自省（精准关键字与已装扩展函数）
func (s *Service) IntrospectLiveCatalog(ctx context.Context, sessionID string) (LiveCatalogSnapshot, error) {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		out = IntrospectLiveCatalog(ctx, conn, meta.Dialect)
		return nil
	})
	return out, err
}

// ListForeignKeyEdges 借出会话连接批量采集当前 schema 下表间外键关系边
func (s *Service) ListForeignKeyEdges(ctx context.Context, sessionID, schema string) ([]ForeignKeyEdge, error) {
	out := []ForeignKeyEdge{}
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		out = ListForeignKeyEdges(ctx, conn, meta.Dialect, schema)
		return nil
	})
	return out, err
}

// DetectFeatures 运行时活体探测会话支持的向量扩展、GIS 空间能力、索引访问方法与操作符类
func (s *Service) DetectFeatures(ctx context.Context, sessionID string) (SessionFeatures, error) {
	out := SessionFeatures{
		VectorTypes:        []string{},
		VectorIndexMethods: []string{},
		VectorOpClasses:    []string{},
		GISTypes:           []string{},
		IndexMethods:       []string{},
		Extensions:         []ExtensionInfo{},
	}
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		out = DetectSessionFeatures(ctx, conn, meta.Dialect)
		return nil
	})
	return out, err
}
