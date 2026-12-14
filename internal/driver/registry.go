package driver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// Registry 驱动注册与统一建连入口，支持按方言或方言族路由，方便 Phase 9 零侵入注册 Oracle/达梦/ClickHouse/ODBC
type Registry struct {
	mu        sync.RWMutex
	byDialect map[core.DialectId]Factory
	byFamily  map[core.DialectFamily]Factory
}

// NewDefaultRegistry 构建全量 47 方言纯 Go 驱动注册表（MySQL族 / PG·Kingbase·openGauss族 / Oracle·OB-Oracle / 达梦DM8 / MSSQL / SQLite / ClickHouse / 零CGO purego ODBC桥）
func NewDefaultRegistry() *Registry {
	r := &Registry{
		byDialect: make(map[core.DialectId]Factory),
		byFamily:  make(map[core.DialectFamily]Factory),
	}
	// 1. 主流与国产原生纯 Go 驱动族
	r.RegisterFamily(core.FamilyMySQLLike, openMySQL)
	r.RegisterFamily(core.FamilyPGLike, openPostgres)
	r.RegisterFamily(core.FamilyClickHouse, openClickHouse)

	// 2. Oracle 系与国产专有协议精确分流（按真实网络线协议，不按 SQL 语法误判）
	r.RegisterDialect(core.DialectOracle, openOracle)
	r.RegisterDialect(core.DialectOceanBaseOracle, openOracle)
	r.RegisterDialect(core.DialectDM, openDM)
	// 人大金仓 Oracle 模式与 PolarDB-O 底层均为 PG 线协议，直走 pgx 原生驱动
	r.RegisterDialect(core.DialectKingbaseOracle, openPostgres)
	r.RegisterDialect(core.DialectPolarDBO, openPostgres)

	// 3. MSSQL / SQLite
	r.RegisterDialect(core.DialectSQLServer, openMSSQL)
	r.RegisterDialect(core.DialectSQLite, openSQLite)

	// 4. 其余所有传统商业与专有库（神通/GBase8s/DB2/Sybase/HANA/Informix/Teradata/Hive/Snowflake/Trino/Generic-ODBC）
	// 统一交由纯 Go purego 动态弱加载 ODBC 桥兜底（零 CGO，未装 unixODBC 时零启动开销）
	r.RegisterDialect(core.DialectOscar, openODBC)
	r.RegisterDialect(core.DialectSybase, openODBC)
	r.RegisterFamily(core.FamilyInformixLike, openODBC)
	r.RegisterFamily(core.FamilyANSI, openODBC)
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
			fmt.Sprintf("方言 %s 未匹配到已注册驱动", profile.Driver),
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
