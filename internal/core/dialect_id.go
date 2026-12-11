package core

// DialectId 全部受支持数据库方言标识（47 种，kebab-case，覆盖主流与国产全矩阵）
type DialectId string

const (
	// Tier 1：主流原生基准库
	DialectMySQL      DialectId = "mysql"
	DialectMariaDB    DialectId = "mariadb"
	DialectPostgres   DialectId = "postgres"
	DialectSQLServer  DialectId = "sqlserver"
	DialectOracle     DialectId = "oracle"
	DialectSQLite     DialectId = "sqlite"
	DialectClickHouse DialectId = "clickhouse"

	// Tier 2：MySQL 协议族与国产分布式/分析型
	DialectTiDB            DialectId = "tidb"
	DialectOceanBaseMySQL  DialectId = "oceanbase-mysql"
	DialectOceanBaseOracle DialectId = "oceanbase-oracle"
	DialectPolarDBMySQL    DialectId = "polardb-mysql"
	DialectPolarDBPG       DialectId = "polardb-pg"
	DialectPolarDBO        DialectId = "polardb-o"
	DialectTDSQLMySQL      DialectId = "tdsql-mysql"
	DialectTDSQLPG         DialectId = "tdsql-pg"
	DialectGoldenDB        DialectId = "goldendb"
	DialectHotDB           DialectId = "hotdb"
	DialectDoris           DialectId = "doris"
	DialectStarRocks       DialectId = "starrocks"
	DialectSelectDB        DialectId = "selectdb"
	DialectADBMySQL        DialectId = "adb-mysql"
	DialectGBase8a         DialectId = "gbase8a"
	DialectGBase8s         DialectId = "gbase8s"
	DialectGBase8c         DialectId = "gbase8c"
	DialectKunDB           DialectId = "kundb"
	DialectSequoiaDB       DialectId = "sequoiadb"

	// Tier 2：PostgreSQL 协议族与国产信创库
	DialectKingbase       DialectId = "kingbase"
	DialectKingbaseOracle DialectId = "kingbase-oracle"
	DialectOpenGauss      DialectId = "opengauss"
	DialectGaussDB        DialectId = "gaussdb"
	DialectMogDB          DialectId = "mogdb"
	DialectVastbase       DialectId = "vastbase"
	DialectHighGo         DialectId = "highgo"
	DialectUXDB           DialectId = "uxdb"
	DialectAntDB          DialectId = "antdb"
	DialectIvorySQL       DialectId = "ivorysql"

	// Tier 3：国产专有 / 传统商业 / 通用 ODBC
	DialectDM          DialectId = "dm"
	DialectOscar       DialectId = "oscar"
	DialectDB2         DialectId = "db2"
	DialectSybase      DialectId = "sybase"
	DialectHANA        DialectId = "hana"
	DialectInformix    DialectId = "informix"
	DialectTeradata    DialectId = "teradata"
	DialectHive        DialectId = "hive"
	DialectSnowflake   DialectId = "snowflake"
	DialectTrino       DialectId = "trino"
	DialectGenericODBC DialectId = "generic-odbc"
)

// DialectFamily 方言血缘树（8 大基础族）
type DialectFamily string

const (
	FamilyMySQLLike    DialectFamily = "mysql-like"
	FamilyPGLike       DialectFamily = "pg-like"
	FamilyOracleLike   DialectFamily = "oracle-like"
	FamilyTSQL         DialectFamily = "tsql"
	FamilySQLite       DialectFamily = "sqlite"
	FamilyClickHouse   DialectFamily = "clickhouse"
	FamilyInformixLike DialectFamily = "informix-like"
	FamilyANSI         DialectFamily = "ansi"
)

// AllDialects 全量 47 方言稳定清单（供向导、测试穷举与方言校验使用）
var AllDialects = []DialectId{
	DialectMySQL, DialectMariaDB, DialectPostgres, DialectSQLServer, DialectOracle, DialectSQLite, DialectClickHouse,
	DialectTiDB, DialectOceanBaseMySQL, DialectOceanBaseOracle, DialectPolarDBMySQL, DialectPolarDBPG, DialectPolarDBO,
	DialectTDSQLMySQL, DialectTDSQLPG, DialectGoldenDB, DialectHotDB, DialectDoris, DialectStarRocks, DialectSelectDB,
	DialectADBMySQL, DialectGBase8a, DialectGBase8s, DialectGBase8c, DialectKunDB, DialectSequoiaDB,
	DialectKingbase, DialectKingbaseOracle, DialectOpenGauss, DialectGaussDB, DialectMogDB, DialectVastbase,
	DialectHighGo, DialectUXDB, DialectAntDB, DialectIvorySQL,
	DialectDM, DialectOscar, DialectDB2, DialectSybase, DialectHANA, DialectInformix,
	DialectTeradata, DialectHive, DialectSnowflake, DialectTrino, DialectGenericODBC,
}

var dialectSet = func() map[DialectId]struct{} {
	m := make(map[DialectId]struct{}, len(AllDialects))
	for _, d := range AllDialects {
		m[d] = struct{}{}
	}
	return m
}()

// IsValid 判断方言标识是否已注册
func (d DialectId) IsValid() bool {
	_, ok := dialectSet[d]
	return ok
}

// Family 返回该方言所属血缘族
func (d DialectId) Family() DialectFamily {
	switch d {
	case DialectMySQL, DialectMariaDB, DialectTiDB, DialectOceanBaseMySQL,
		DialectPolarDBMySQL, DialectTDSQLMySQL, DialectGoldenDB, DialectHotDB,
		DialectDoris, DialectStarRocks, DialectSelectDB, DialectADBMySQL,
		DialectGBase8a, DialectKunDB, DialectSequoiaDB:
		return FamilyMySQLLike

	case DialectPostgres, DialectKingbase, DialectOpenGauss, DialectGaussDB,
		DialectMogDB, DialectVastbase, DialectHighGo, DialectUXDB,
		DialectAntDB, DialectPolarDBPG, DialectTDSQLPG, DialectGBase8c,
		DialectIvorySQL:
		return FamilyPGLike

	case DialectOracle, DialectDM, DialectKingbaseOracle, DialectOceanBaseOracle,
		DialectPolarDBO, DialectOscar:
		return FamilyOracleLike

	case DialectSQLServer, DialectSybase:
		return FamilyTSQL

	case DialectSQLite:
		return FamilySQLite

	case DialectClickHouse:
		return FamilyClickHouse

	case DialectGBase8s, DialectInformix:
		return FamilyInformixLike

	default:
		return FamilyANSI
	}
}
