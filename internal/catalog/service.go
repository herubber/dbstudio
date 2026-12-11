package catalog

import (
	"context"
	"sync"

	"dbstudio/internal/driver"
	"dbstudio/internal/session"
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
