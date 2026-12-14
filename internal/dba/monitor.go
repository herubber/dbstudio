package dba

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

// ActivitySession 单条活跃数据库会话快照
type ActivitySession struct {
	PID         string `json:"pid"`
	User        string `json:"user"`
	Database    string `json:"database"`
	ClientAddr  string `json:"client_addr"`
	State       string `json:"state"`
	WaitEvent   string `json:"wait_event,omitempty"`
	BlockedBy   string `json:"blocked_by,omitempty"`
	DurationSec int64  `json:"duration_sec"`
	Query       string `json:"query"`
}

// LockEntry 锁等待或持锁关系条目
type LockEntry struct {
	BlockedPID  string `json:"blocked_pid"`
	BlockingPID string `json:"blocking_pid"`
	LockType    string `json:"lock_type"`
	Relation    string `json:"relation,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Granted     bool   `json:"granted"`
}

// ActivitySnapshot 实时会话与锁监控快照
type ActivitySnapshot struct {
	Dialect       string            `json:"dialect"`
	Sessions      []ActivitySession `json:"sessions" nullable:"false"`
	Locks         []LockEntry       `json:"locks" nullable:"false"`
	Note          string            `json:"note,omitempty"`
	CollectedAtMs int64             `json:"collected_at_ms"`
}

// UserRoleEntry 用户/角色与权限矩阵条目
type UserRoleEntry struct {
	Name        string            `json:"name"`
	Host        string            `json:"host,omitempty"`
	Superuser   bool              `json:"superuser"`
	CanLogin    bool              `json:"can_login"`
	CreateDB    bool              `json:"create_db"`
	CreateRole  bool              `json:"create_role"`
	Locked      bool              `json:"locked"`
	ConnLimit   int               `json:"conn_limit"`
	Privileges  string            `json:"privileges,omitempty"`
	Extra       map[string]string `json:"extra,omitempty"`
}

// UserPrivilegeMatrix 用户与权限矩阵结果
type UserPrivilegeMatrix struct {
	Dialect string          `json:"dialect"`
	Users   []UserRoleEntry `json:"users" nullable:"false"`
	Note    string          `json:"note,omitempty"`
}

// ServerVariable 服务器运行参数条目
type ServerVariable struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Category    string `json:"category,omitempty"`
	Description string `json:"description,omitempty"`
}

// ServerVariablesResult 服务器参数与变量查询结果
type ServerVariablesResult struct {
	Dialect   string           `json:"dialect"`
	Variables []ServerVariable `json:"variables" nullable:"false"`
}

// ListActivity 实时查询当前数据库活跃会话与锁等待链
func (s *Service) ListActivity(ctx context.Context, connID, database string) (*ActivitySnapshot, error) {
	sess, closeSess, err := s.openEphemeral(ctx, connID, database)
	if err != nil {
		return nil, err
	}
	defer closeSess()

	snap := &ActivitySnapshot{
		Dialect:       string(sess.Dialect),
		Sessions:      []ActivitySession{},
		Locks:         []LockEntry{},
		CollectedAtMs: time.Now().UnixMilli(),
	}

	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		switch sess.Dialect.Family() {
		case core.FamilyPGLike:
			return collectPGActivity(ctx, conn, snap)
		case core.FamilyMySQLLike:
			return collectMySQLActivity(ctx, conn, snap)
		case core.FamilyTSQL:
			return collectMSSQLActivity(ctx, conn, snap)
		case core.FamilyClickHouse:
			return collectClickHouseActivity(ctx, conn, snap)
		case core.FamilyOracleLike:
			return collectOracleDMActivity(ctx, conn, snap)
		case core.FamilySQLite:
			return collectSQLiteActivity(ctx, conn, snap)
		default:
			snap.Note = "当前方言暂未提供原生会话视图"
			return nil
		}
	})
	return snap, err
}

// TerminateSession 取消指定会话正在执行的查询或强杀阻塞会话
func (s *Service) TerminateSession(ctx context.Context, connID, database, pid, mode string) error {
	pidNum, err := strconv.ParseInt(strings.TrimSpace(pid), 10, 64)
	if err != nil || pidNum <= 0 {
		return core.NewError(core.CodeBadRequest, "无效的会话 PID: "+pid, err)
	}
	sess, closeSess, err := s.openEphemeral(ctx, connID, database)
	if err != nil {
		return err
	}
	defer closeSess()

	cancelOnly := strings.EqualFold(mode, "cancel")
	return s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		switch sess.Dialect.Family() {
		case core.FamilyPGLike:
			fn := "pg_terminate_backend"
			if cancelOnly {
				fn = "pg_cancel_backend"
			}
			_, e := conn.ExecPlain(ctx, fmt.Sprintf("SELECT %s(%d)", fn, pidNum))
			return e
		case core.FamilyMySQLLike:
			stmt := fmt.Sprintf("KILL %d", pidNum)
			if cancelOnly {
				stmt = fmt.Sprintf("KILL QUERY %d", pidNum)
			}
			_, e := conn.ExecPlain(ctx, stmt)
			return e
		case core.FamilyTSQL:
			_, e := conn.ExecPlain(ctx, fmt.Sprintf("KILL %d", pidNum))
			return e
		default:
			return core.NewError(core.CodeUnsupported, "当前方言不支持终止远程会话", nil)
		}
	})
}

// ListUsers 查询数据库用户/角色与权限矩阵
func (s *Service) ListUsers(ctx context.Context, connID, database string) (*UserPrivilegeMatrix, error) {
	sess, closeSess, err := s.openEphemeral(ctx, connID, database)
	if err != nil {
		return nil, err
	}
	defer closeSess()

	res := &UserPrivilegeMatrix{
		Dialect: string(sess.Dialect),
		Users:   []UserRoleEntry{},
	}
	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		switch sess.Dialect.Family() {
		case core.FamilyPGLike:
			rows, _, qErr := queryAllRows(ctx, conn, `
				SELECT rolname, rolsuper, rolcanlogin, rolcreatedb, rolcreaterole, rolconnlimit
				FROM pg_roles ORDER BY rolsuper DESC, rolname ASC`, 500)
			if qErr != nil {
				return qErr
			}
			for _, r := range rows {
				if len(r) < 6 {
					continue
				}
				lim, _ := strconv.Atoi(pipeline.FormatValuePlainText(r[5]))
				res.Users = append(res.Users, UserRoleEntry{
					Name:       pipeline.FormatValuePlainText(r[0]),
					Superuser:  asBool(r[1]),
					CanLogin:   asBool(r[2]),
					CreateDB:   asBool(r[3]),
					CreateRole: asBool(r[4]),
					ConnLimit:  lim,
				})
			}
			return nil

		case core.FamilyMySQLLike:
			rows, _, qErr := queryAllRows(ctx, conn, `
				SELECT User, Host, Super_priv, Create_priv, Grant_priv, account_locked
				FROM mysql.user ORDER BY User, Host`, 500)
			if qErr != nil {
				// 权限不足时优雅回退当前登录用户与授权列表
				res.Note = "无权访问 mysql.user 系统表（" + qErr.Error() + "），仅展示当前会话账号"
				if curRows, _, cErr := queryAllRows(ctx, conn, "SELECT CURRENT_USER()", 1); cErr == nil && len(curRows) > 0 {
					res.Users = append(res.Users, UserRoleEntry{
						Name:     pipeline.FormatValuePlainText(curRows[0][0]),
						CanLogin: true,
					})
				}
				return nil
			}
			for _, r := range rows {
				if len(r) < 6 {
					continue
				}
				res.Users = append(res.Users, UserRoleEntry{
					Name:       pipeline.FormatValuePlainText(r[0]),
					Host:       pipeline.FormatValuePlainText(r[1]),
					Superuser:  strings.EqualFold(pipeline.FormatValuePlainText(r[2]), "Y"),
					CanLogin:   true,
					CreateDB:   strings.EqualFold(pipeline.FormatValuePlainText(r[3]), "Y"),
					CreateRole: strings.EqualFold(pipeline.FormatValuePlainText(r[4]), "Y"),
					Locked:     strings.EqualFold(pipeline.FormatValuePlainText(r[5]), "Y"),
				})
			}
			return nil

		case core.FamilyTSQL:
			rows, _, qErr := queryAllRows(ctx, conn, `
				SELECT name, type_desc, is_disabled
				FROM sys.server_principals
				WHERE type IN ('S','U','G') ORDER BY name`, 500)
			if qErr != nil {
				return qErr
			}
			for _, r := range rows {
				if len(r) < 3 {
					continue
				}
				res.Users = append(res.Users, UserRoleEntry{
					Name:       pipeline.FormatValuePlainText(r[0]),
					Privileges: pipeline.FormatValuePlainText(r[1]),
					CanLogin:   !asBool(r[2]),
					Locked:     asBool(r[2]),
				})
			}
			return nil

		case core.FamilySQLite:
			res.Note = "SQLite 为嵌入式单文件数据库，权限由操作系统文件系统 ACL 控制，无独立数据库多用户表。"
			res.Users = append(res.Users, UserRoleEntry{
				Name:       "local-file-owner",
				Superuser:  true,
				CanLogin:   true,
				CreateDB:   true,
				Privileges: "OS File Read/Write",
			})
			return nil
		case core.FamilyClickHouse:
			if rows, _, qErr := queryAllRows(ctx, conn, "SELECT name, storage FROM system.users ORDER BY name", 300); qErr == nil {
				for _, r := range rows {
					res.Users = append(res.Users, UserRoleEntry{
						Name:       pipeline.FormatValuePlainText(r[0]),
						CanLogin:   true,
						Privileges: pipeline.FormatValuePlainText(r[1]),
					})
				}
			} else {
				res.Note = "无权访问 system.users: " + qErr.Error()
			}
			return nil
		case core.FamilyOracleLike:
			if rows, _, qErr := queryAllRows(ctx, conn, "SELECT USERNAME FROM ALL_USERS ORDER BY USERNAME", 300); qErr == nil {
				for _, r := range rows {
					res.Users = append(res.Users, UserRoleEntry{
						Name:     pipeline.FormatValuePlainText(r[0]),
						CanLogin: true,
					})
				}
			}
			return nil
		default:
			res.Note = "当前方言暂不支持用户权限矩阵查询"
			return nil
		}
	})
	return res, err
}

// ListVariables 查询服务器运行参数/系统变量，支持按关键词过滤
func (s *Service) ListVariables(ctx context.Context, connID, database, search string) (*ServerVariablesResult, error) {
	sess, closeSess, err := s.openEphemeral(ctx, connID, database)
	if err != nil {
		return nil, err
	}
	defer closeSess()

	res := &ServerVariablesResult{
		Dialect:   string(sess.Dialect),
		Variables: []ServerVariable{},
	}
	q := strings.ToLower(strings.TrimSpace(search))
	match := func(name, desc string) bool {
		if q == "" {
			return true
		}
		return strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(desc), q)
	}

	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		switch sess.Dialect.Family() {
		case core.FamilyPGLike:
			rows, _, qErr := queryAllRows(ctx, conn, "SHOW ALL", 2000)
			if qErr != nil {
				return qErr
			}
			for _, r := range rows {
				if len(r) < 2 {
					continue
				}
				name := pipeline.FormatValuePlainText(r[0])
				val := pipeline.FormatValuePlainText(r[1])
				desc := ""
				if len(r) >= 3 {
					desc = pipeline.FormatValuePlainText(r[2])
				}
				if match(name, desc) {
					res.Variables = append(res.Variables, ServerVariable{Name: name, Value: val, Description: desc})
				}
			}
			return nil

		case core.FamilyMySQLLike:
			rows, _, qErr := queryAllRows(ctx, conn, "SHOW GLOBAL VARIABLES", 2000)
			if qErr != nil {
				return qErr
			}
			for _, r := range rows {
				if len(r) < 2 {
					continue
				}
				name := pipeline.FormatValuePlainText(r[0])
				val := pipeline.FormatValuePlainText(r[1])
				if match(name, "") {
					res.Variables = append(res.Variables, ServerVariable{Name: name, Value: val})
				}
			}
			return nil

		case core.FamilyTSQL:
			rows, _, qErr := queryAllRows(ctx, conn, "SELECT name, CAST(value_in_use AS NVARCHAR(256)), description FROM sys.configurations ORDER BY name", 500)
			if qErr != nil {
				return qErr
			}
			for _, r := range rows {
				if len(r) < 3 {
					continue
				}
				name := pipeline.FormatValuePlainText(r[0])
				val := pipeline.FormatValuePlainText(r[1])
				desc := pipeline.FormatValuePlainText(r[2])
				if match(name, desc) {
					res.Variables = append(res.Variables, ServerVariable{Name: name, Value: val, Description: desc})
				}
			}
			return nil

		case core.FamilySQLite:
			pragmas := []struct {
				name string
				sql  string
				desc string
			}{
				{"sqlite_version", "SELECT sqlite_version()", "SQLite 引擎版本"},
				{"journal_mode", "PRAGMA journal_mode", "日志模式（WAL / DELETE / MEMORY）"},
				{"synchronous", "PRAGMA synchronous", "磁盘同步刷盘级别（0=OFF, 1=NORMAL, 2=FULL）"},
				{"foreign_keys", "PRAGMA foreign_keys", "外键约束强制开关"},
				{"cache_size", "PRAGMA cache_size", "页缓存大小（负数为 KiB）"},
				{"page_size", "PRAGMA page_size", "数据库页字节大小"},
				{"busy_timeout", "PRAGMA busy_timeout", "写锁冲突等待超时（ms）"},
				{"encoding", "PRAGMA encoding", "数据库文本字符编码"},
				{"temp_store", "PRAGMA temp_store", "临时表存储位置（0=DEFAULT, 1=FILE, 2=MEMORY）"},
				{"auto_vacuum", "PRAGMA auto_vacuum", "自动空间回收策略"},
			}
			for _, p := range pragmas {
				if !match(p.name, p.desc) {
					continue
				}
				val := "-"
				if rows, _, qErr := queryAllRows(ctx, conn, p.sql, 1); qErr == nil && len(rows) > 0 && len(rows[0]) > 0 {
					val = pipeline.FormatValuePlainText(rows[0][0])
				}
				res.Variables = append(res.Variables, ServerVariable{
					Name:        p.name,
					Value:       val,
					Category:    "PRAGMA",
					Description: p.desc,
				})
			}
			return nil
		case core.FamilyClickHouse:
			if rows, _, qErr := queryAllRows(ctx, conn, "SELECT name, value, description FROM system.settings ORDER BY name", 1500); qErr == nil {
				for _, r := range rows {
					if len(r) < 3 {
						continue
					}
					name := pipeline.FormatValuePlainText(r[0])
					val := pipeline.FormatValuePlainText(r[1])
					desc := pipeline.FormatValuePlainText(r[2])
					if match(name, desc) {
						res.Variables = append(res.Variables, ServerVariable{Name: name, Value: val, Category: "ClickHouse", Description: desc})
					}
				}
			}
			return nil
		case core.FamilyOracleLike:
			if rows, _, qErr := queryAllRows(ctx, conn, "SELECT NAME, VALUE, DESCRIPTION FROM V$PARAMETER ORDER BY NAME", 1000); qErr == nil {
				for _, r := range rows {
					if len(r) < 3 {
						continue
					}
					name := pipeline.FormatValuePlainText(r[0])
					val := pipeline.FormatValuePlainText(r[1])
					desc := pipeline.FormatValuePlainText(r[2])
					if match(name, desc) {
						res.Variables = append(res.Variables, ServerVariable{Name: name, Value: val, Description: desc})
					}
				}
			}
			return nil
		default:
			return nil
		}
	})
	return res, err
}

func collectPGActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	rows, _, err := queryAllRows(ctx, conn, `
		SELECT pid::text,
		       COALESCE(usename, ''),
		       COALESCE(datname, ''),
		       COALESCE(client_addr::text, 'local'),
		       COALESCE(state, ''),
		       COALESCE(wait_event, ''),
		       COALESCE(EXTRACT(EPOCH FROM (now() - COALESCE(query_start, backend_start)))::bigint, 0),
		       COALESCE(query, '')
		FROM pg_stat_activity
		ORDER BY query_start DESC NULLS LAST`, 500)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 8 {
			continue
		}
		dur, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[6]), 10, 64)
		snap.Sessions = append(snap.Sessions, ActivitySession{
			PID:         pipeline.FormatValuePlainText(r[0]),
			User:        pipeline.FormatValuePlainText(r[1]),
			Database:    pipeline.FormatValuePlainText(r[2]),
			ClientAddr:  pipeline.FormatValuePlainText(r[3]),
			State:       pipeline.FormatValuePlainText(r[4]),
			WaitEvent:   pipeline.FormatValuePlainText(r[5]),
			DurationSec: max(0, dur),
			Query:       pipeline.FormatValuePlainText(r[7]),
		})
	}

	// 尝试采集锁等待链（pg_blocking_pids 在 PG 9.6+ 与 Kingbase V8/V9 均可用；低版本静默忽略）
	if lockRows, _, lErr := queryAllRows(ctx, conn, `
		SELECT l.pid::text,
		       COALESCE(array_to_string(pg_blocking_pids(l.pid), ','), ''),
		       COALESCE(l.locktype, ''),
		       COALESCE(l.relation::regclass::text, ''),
		       COALESCE(l.mode, ''),
		       l.granted
		FROM pg_locks l
		WHERE NOT l.granted
		LIMIT 200`, 200); lErr == nil {
		blockedMap := make(map[string]string)
		for _, r := range lockRows {
			if len(r) < 6 {
				continue
			}
			bpid := pipeline.FormatValuePlainText(r[0])
			blkr := pipeline.FormatValuePlainText(r[1])
			if blkr != "" {
				blockedMap[bpid] = blkr
			}
			snap.Locks = append(snap.Locks, LockEntry{
				BlockedPID:  bpid,
				BlockingPID: blkr,
				LockType:    pipeline.FormatValuePlainText(r[2]),
				Relation:    pipeline.FormatValuePlainText(r[3]),
				Mode:        pipeline.FormatValuePlainText(r[4]),
				Granted:     asBool(r[5]),
			})
		}
		for i := range snap.Sessions {
			if blkr, ok := blockedMap[snap.Sessions[i].PID]; ok {
				snap.Sessions[i].BlockedBy = blkr
			}
		}
	}
	return nil
}

func collectMySQLActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	rows, _, err := queryAllRows(ctx, conn, `
		SELECT ID, COALESCE(USER,''), COALESCE(DB,''), COALESCE(HOST,''),
		       COALESCE(COMMAND,''), COALESCE(STATE,''), COALESCE(TIME,0), COALESCE(INFO,'')
		FROM information_schema.PROCESSLIST ORDER BY TIME DESC`, 500)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 8 {
			continue
		}
		dur, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[6]), 10, 64)
		snap.Sessions = append(snap.Sessions, ActivitySession{
			PID:         pipeline.FormatValuePlainText(r[0]),
			User:        pipeline.FormatValuePlainText(r[1]),
			Database:    pipeline.FormatValuePlainText(r[2]),
			ClientAddr:  pipeline.FormatValuePlainText(r[3]),
			State:       pipeline.FormatValuePlainText(r[4]),
			WaitEvent:   pipeline.FormatValuePlainText(r[5]),
			DurationSec: max(0, dur),
			Query:       pipeline.FormatValuePlainText(r[7]),
		})
	}
	// MySQL 8.0+ 锁等待视图（无权限或旧版本自动静默降级）
	if lRows, _, lErr := queryAllRows(ctx, conn, `
		SELECT REQUESTING_ENGINE_TRANSACTION_ID, BLOCKING_ENGINE_TRANSACTION_ID, 'INNODB_ROW_LOCK', '', 'WAIT', 0
		FROM performance_schema.data_lock_waits LIMIT 100`, 100); lErr == nil {
		for _, r := range lRows {
			if len(r) < 6 {
				continue
			}
			snap.Locks = append(snap.Locks, LockEntry{
				BlockedPID:  pipeline.FormatValuePlainText(r[0]),
				BlockingPID: pipeline.FormatValuePlainText(r[1]),
				LockType:    pipeline.FormatValuePlainText(r[2]),
				Mode:        pipeline.FormatValuePlainText(r[4]),
				Granted:     false,
			})
		}
	}
	return nil
}

func collectMSSQLActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	rows, _, err := queryAllRows(ctx, conn, `
		SELECT CAST(s.session_id AS VARCHAR(16)),
		       COALESCE(s.login_name, ''),
		       COALESCE(DB_NAME(s.database_id), ''),
		       COALESCE(s.host_name, ''),
		       COALESCE(s.status, ''),
		       COALESCE(r.wait_type, ''),
		       COALESCE(CAST(r.blocking_session_id AS VARCHAR(16)), ''),
		       COALESCE(r.total_elapsed_time / 1000, 0),
		       COALESCE(t.text, '')
		FROM sys.dm_exec_sessions s
		LEFT JOIN sys.dm_exec_requests r ON s.session_id = r.session_id
		OUTER APPLY sys.dm_exec_sql_text(r.sql_handle) t
		WHERE s.is_user_process = 1
		ORDER BY r.total_elapsed_time DESC`, 300)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 9 {
			continue
		}
		dur, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[7]), 10, 64)
		blk := pipeline.FormatValuePlainText(r[6])
		if blk == "0" {
			blk = ""
		}
		snap.Sessions = append(snap.Sessions, ActivitySession{
			PID:         pipeline.FormatValuePlainText(r[0]),
			User:        pipeline.FormatValuePlainText(r[1]),
			Database:    pipeline.FormatValuePlainText(r[2]),
			ClientAddr:  pipeline.FormatValuePlainText(r[3]),
			State:       pipeline.FormatValuePlainText(r[4]),
			WaitEvent:   pipeline.FormatValuePlainText(r[5]),
			BlockedBy:   blk,
			DurationSec: max(0, dur),
			Query:       pipeline.FormatValuePlainText(r[8]),
		})
	}
	return nil
}

func collectClickHouseActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	rows, _, err := queryAllRows(ctx, conn, `
		SELECT query_id, user, current_database, address, 'running', '', toInt64(elapsed), query
		FROM system.processes
		ORDER BY elapsed DESC`, 300)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) < 8 {
			continue
		}
		dur, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[6]), 10, 64)
		snap.Sessions = append(snap.Sessions, ActivitySession{
			PID:         pipeline.FormatValuePlainText(r[0]),
			User:        pipeline.FormatValuePlainText(r[1]),
			Database:    pipeline.FormatValuePlainText(r[2]),
			ClientAddr:  pipeline.FormatValuePlainText(r[3]),
			State:       pipeline.FormatValuePlainText(r[4]),
			DurationSec: max(0, dur),
			Query:       pipeline.FormatValuePlainText(r[7]),
		})
	}
	return nil
}

func collectOracleDMActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	sqlText := `SELECT CAST(SID AS VARCHAR(20)), COALESCE(USERNAME,''), '', COALESCE(MACHINE,''), COALESCE(STATUS,''), COALESCE(EVENT,''), 0, '' FROM V$SESSION WHERE TYPE = 'USER'`
	if conn.Dialect() == core.DialectDM {
		sqlText = `SELECT CAST(SESS_ID AS VARCHAR(32)), COALESCE(USER_NAME,''), COALESCE(CURR_SCH,''), COALESCE(CLNT_IP,''), COALESCE(STATE,''), '', 0, COALESCE(SQL_TEXT,'') FROM V$SESSIONS`
	}
	rows, _, err := queryAllRows(ctx, conn, sqlText, 300)
	if err != nil {
		snap.Note = "无权访问 V$SESSION/V$SESSIONS 视图: " + err.Error()
		return nil
	}
	for _, r := range rows {
		if len(r) < 8 {
			continue
		}
		snap.Sessions = append(snap.Sessions, ActivitySession{
			PID:        pipeline.FormatValuePlainText(r[0]),
			User:       pipeline.FormatValuePlainText(r[1]),
			Database:   pipeline.FormatValuePlainText(r[2]),
			ClientAddr: pipeline.FormatValuePlainText(r[3]),
			State:      pipeline.FormatValuePlainText(r[4]),
			WaitEvent:  pipeline.FormatValuePlainText(r[5]),
			Query:      pipeline.FormatValuePlainText(r[7]),
		})
	}
	return nil
}

func collectSQLiteActivity(ctx context.Context, conn driver.Conn, snap *ActivitySnapshot) error {
	jm := "unknown"
	if rows, _, err := queryAllRows(ctx, conn, "PRAGMA journal_mode", 1); err == nil && len(rows) > 0 && len(rows[0]) > 0 {
		jm = pipeline.FormatValuePlainText(rows[0][0])
	}
	snap.Note = fmt.Sprintf("SQLite 为嵌入式文件引擎（当前日志模式：%s），无多客户端网络会话表。", jm)
	snap.Sessions = append(snap.Sessions, ActivitySession{
		PID:        "local",
		User:       "dbstudio",
		Database:   "main",
		ClientAddr: "in-process",
		State:      "active",
		Query:      "PRAGMA journal_mode = " + jm,
	})
	return nil
}

func asBool(v core.Value) bool {
	if v.Kind == core.KindBool {
		return v.Bool
	}
	if v.Kind == core.KindInt64 {
		return v.I64 != 0
	}
	s := strings.ToLower(strings.TrimSpace(pipeline.FormatValuePlainText(v)))
	return s == "true" || s == "t" || s == "1" || s == "y" || s == "yes"
}
