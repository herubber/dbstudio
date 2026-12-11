package driver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"dbstudio/internal/core"
)

// Registry 驱动注册与统一建连入口，支持按方言或方言族路由，方便 Phase 9 零侵入注册 Oracle/达梦/ClickHouse/ODBC
type Registry struct {
	mu        sync.RWMutex
	byDialect map[core.DialectId]Factory
	byFamily  map[core.DialectFamily]Factory
}

// NewDefaultRegistry 构建内置四基准纯 Go 驱动注册表（MySQL族 / PG·Kingbase族 / MSSQL / SQLite）
func NewDefaultRegistry() *Registry {
	r := &Registry{
		byDialect: make(map[core.DialectId]Factory),
		byFamily:  make(map[core.DialectFamily]Factory),
	}
	r.RegisterFamily(core.FamilyMySQLLike, openMySQL)
	r.RegisterFamily(core.FamilyPGLike, openPostgres)
	r.RegisterDialect(core.DialectSQLServer, openMSSQL)
	r.RegisterDialect(core.DialectSQLite, openSQLite)
	return r
}

func (r *Registry) RegisterDialect(id core.DialectId, fn Factory) {
	r.mu.Lock()
	r.byDialect[id] = fn
	r.mu.Unlock()
}

func (r *Registry) RegisterFamily(family core.DialectFamily, fn Factory) {
	r.mu.Lock()
	r.byFamily[family] = fn
	r.mu.Unlock()
}

// Open 按 ConnectionProfile 路由至对应驱动并建立单条独占物理连接
func (r *Registry) Open(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	if !profile.Driver.IsValid() {
		return nil, core.NewError(core.CodeBadRequest, "未知数据库方言: "+string(profile.Driver), nil)
	}

	r.mu.RLock()
	fn, ok := r.byDialect[profile.Driver]
	if !ok {
		fn, ok = r.byFamily[profile.Driver.Family()]
	}
	r.mu.RUnlock()

	if !ok {
		return nil, core.NewError(
			core.CodeUnsupported,
			fmt.Sprintf("方言 %s 对应驱动尚未启用（Oracle/达梦/ClickHouse/ODBC 桥将在 Phase 9 接入）", profile.Driver),
			nil,
		)
	}
	return fn(ctx, profile)
}

// Test 测试连接连通性，探测版本串、能力清单与延迟，随后立即释放物理连接
func (r *Registry) Test(ctx context.Context, profile core.ConnectionProfile) (*core.ConnTestResult, error) {
	start := time.Now()
	conn, err := r.Open(ctx, profile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	ver, err := conn.ServerVersion(ctx)
	if err != nil {
		return nil, err
	}
	return &core.ConnTestResult{
		ServerVersion: ver,
		Dialect:       conn.Dialect(),
		Capabilities:  conn.Capabilities(),
		LatencyMs:     time.Since(start).Milliseconds(),
	}, nil
}
