package driver

import (
	"context"

	"github.com/herubber/dbstudio/internal/core"
)

// ColumnMeta 查询结果列元信息
type ColumnMeta struct {
	Name       string `json:"name"`
	NativeType string `json:"native_type"`
	Nullable   bool   `json:"nullable"`
	Length     int64  `json:"length,omitempty"`
	Precision  int64  `json:"precision,omitempty"`
	Scale      int64  `json:"scale,omitempty"`
}

// ConversionWarning 驱动层解码值时收集的非致命告警（禁止静默丢数据）
type ConversionWarning struct {
	Column  string `json:"column"`
	Row     int    `json:"row,omitempty"`
	Message string `json:"message"`
}

// ExecResult 非查询语句执行结果
type ExecResult struct {
	AffectedRows int64 `json:"affected_rows"`
	LastInsertID int64 `json:"last_insert_id,omitempty"`
}

// Cursor 流式查询游标：分块产出强语义 9 态行值块
type Cursor interface {
	Columns() []ColumnMeta
	// NextChunk 拉取最多 maxRows 行；当 hasMore=false 时表示流已自然结束
	NextChunk(ctx context.Context, maxRows int) (rows [][]core.Value, hasMore bool, err error)
	// Warnings 返回流读取期间累积的值转换告警
	Warnings() []ConversionWarning
	Close() error
}

// Conn 单条独占物理数据库连接（严禁跨会话池化混用，确保 SET/USE/临时表/事务亲和）
type Conn interface {
	Dialect() core.DialectId
	ServerVersion(ctx context.Context) (string, error)
	Capabilities() core.Capabilities
	Ping(ctx context.Context) error
	// Query 流式执行可能返回结果集的语句（SELECT / SHOW / EXPLAIN / EXEC / CALL 等）
	Query(ctx context.Context, sql string, args ...any) (Cursor, error)
	// Exec 执行参数化非查询语句（DML / DDL）
	Exec(ctx context.Context, sql string, args ...any) (ExecResult, error)
	// ExecPlain 强制使用非预处理文本协议执行（用于 MySQL/MSSQL 事务控制、本地临时表、程序体 DDL 等）
	ExecPlain(ctx context.Context, sql string) (ExecResult, error)
	// SwitchDatabase 在当前物理连接内切换数据库（PG 系不支持连接内切库，返回 UNSUPPORTED 由会话层重连切换）
	SwitchDatabase(ctx context.Context, database string) error
	// Cancel 并发安全地取消当前物理连接上正在运行的长查询（不阻塞于会话执行锁）
	Cancel(ctx context.Context) error
	Close() error
}

// ServerNotice 服务端运行期推送的非致命诊断消息（如 PG RAISE NOTICE、Oracle DBMS_OUTPUT、MSSQL PRINT）
type ServerNotice struct {
	Severity string `json:"severity,omitempty"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
	Where    string `json:"where,omitempty"`
	Line     int    `json:"line,omitempty"`
}

// NoticeHandler 服务端诊断消息实时回调
type NoticeHandler func(notice ServerNotice)

// NoticeConn 支持实时捕获服务端消息的物理连接扩展接口
type NoticeConn interface {
	SetNoticeHandler(fn NoticeHandler)
}

// ResultSetData 多结果集语句中的单个完整结果集快照（供存储过程 CALL / EXEC 试跑使用）
type ResultSetData struct {
	Columns   []ColumnMeta   `json:"columns"`
	Rows      [][]core.Value `json:"rows"`
	Truncated bool           `json:"truncated,omitempty"`
}

// MultiQueryConn 支持单次执行拉取全部多结果集及过程消息的物理连接扩展接口
type MultiQueryConn interface {
	QueryMulti(ctx context.Context, sql string, maxRowsPerSet int) (sets []ResultSetData, affected int64, notices []ServerNotice, err error)
}

// Factory 按连接配置构造独占物理连接的驱动工厂函数
type Factory func(ctx context.Context, profile core.ConnectionProfile) (Conn, error)
