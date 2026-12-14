package session

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// TxState 事务状态枚举
type TxState string

const (
	TxIdle    TxState = "idle"
	TxActive  TxState = "active"
	TxAborted TxState = "aborted"
)

// TxSnapshot 会话事务状态快照（供前端顶部事务条与收养横幅渲染）
type TxSnapshot struct {
	State      TxState  `json:"state" enum:"idle,active,aborted" doc:"事务状态"`
	Autocommit bool     `json:"autocommit" doc:"是否自动提交"`
	PendingOps int      `json:"pending_ops" doc:"当前事务内已执行的写操作次数"`
	Savepoints []string `json:"savepoints" nullable:"false" doc:"当前事务内活跃保存点栈"`
}

func defaultTxSnapshot() TxSnapshot {
	return TxSnapshot{
		State:      TxIdle,
		Autocommit: true,
		PendingOps: 0,
		Savepoints: []string{},
	}
}

func (s TxSnapshot) clone() TxSnapshot {
	cp := s
	cp.Savepoints = make([]string, len(s.Savepoints))
	copy(cp.Savepoints, s.Savepoints)
	return cp
}

// TxEffectKind 语句对事务状态的词法影响类型
type TxEffectKind uint8

const (
	TxEffectNone TxEffectKind = iota
	TxEffectBegin
	TxEffectCommit
	TxEffectRollback
	TxEffectSavepoint
	TxEffectRollbackTo
	TxEffectRelease
	TxEffectDML
)

// TxEffect 语句分类结果
type TxEffect struct {
	Kind TxEffectKind
	Name string // 保存点名（可选）
}

// ClassifyTxStatement 词法判定一条 SQL 对会话事务状态的影响（自动剥离注释与字面量干扰）
func ClassifyTxStatement(dialect core.DialectId, sql string) TxEffect {
	cleaned := stripSQLComments(sql)
	fields := strings.Fields(cleaned)
	if len(fields) == 0 {
		return TxEffect{Kind: TxEffectNone}
	}

	first := strings.ToUpper(fields[0])
	family := dialect.Family()

	switch family {
	case core.FamilyTSQL:
		switch first {
		case "BEGIN":
			return TxEffect{Kind: TxEffectBegin}
		case "COMMIT":
			return TxEffect{Kind: TxEffectCommit}
		case "ROLLBACK":
			if len(fields) >= 3 && (strings.EqualFold(fields[1], "TRAN") || strings.EqualFold(fields[1], "TRANSACTION")) {
				return TxEffect{Kind: TxEffectRollbackTo, Name: strings.Trim(fields[2], "[]")}
			}
			return TxEffect{Kind: TxEffectRollback}
		case "SAVE":
			if len(fields) >= 2 && (strings.EqualFold(fields[1], "TRAN") || strings.EqualFold(fields[1], "TRANSACTION")) {
				name := ""
				if len(fields) >= 3 {
					name = strings.Trim(fields[2], "[]")
				}
				return TxEffect{Kind: TxEffectSavepoint, Name: name}
			}
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			return TxEffect{Kind: TxEffectDML}
		}
		return TxEffect{Kind: TxEffectNone}

	case core.FamilyOracleLike:
		// Oracle 族的 BEGIN ... END; 是 PL/SQL 匿名块，不是事务开始
		switch first {
		case "COMMIT":
			return TxEffect{Kind: TxEffectCommit}
		case "ROLLBACK":
			if len(fields) >= 3 && strings.EqualFold(fields[1], "TO") {
				name := fields[2]
				if strings.EqualFold(name, "SAVEPOINT") && len(fields) >= 4 {
					name = fields[3]
				}
				return TxEffect{Kind: TxEffectRollbackTo, Name: name}
			}
			return TxEffect{Kind: TxEffectRollback}
		case "SAVEPOINT":
			name := ""
			if len(fields) >= 2 {
				name = fields[1]
			}
			return TxEffect{Kind: TxEffectSavepoint, Name: name}
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			return TxEffect{Kind: TxEffectDML}
		}
		return TxEffect{Kind: TxEffectNone}

	default:
		switch first {
		case "BEGIN":
			return TxEffect{Kind: TxEffectBegin}
		case "START":
			if len(fields) >= 2 && strings.EqualFold(fields[1], "TRANSACTION") {
				return TxEffect{Kind: TxEffectBegin}
			}
		case "END":
			if family == core.FamilyPGLike {
				return TxEffect{Kind: TxEffectCommit}
			}
		case "COMMIT":
			return TxEffect{Kind: TxEffectCommit}
		case "ROLLBACK":
			for i := 1; i < len(fields) && i <= 3; i++ {
				if strings.EqualFold(fields[i], "TO") {
					name := ""
					if i+1 < len(fields) {
						if strings.EqualFold(fields[i+1], "SAVEPOINT") && i+2 < len(fields) {
							name = fields[i+2]
						} else {
							name = fields[i+1]
						}
					}
					return TxEffect{Kind: TxEffectRollbackTo, Name: name}
				}
			}
			return TxEffect{Kind: TxEffectRollback}
		case "SAVEPOINT":
			name := ""
			if len(fields) >= 2 {
				name = fields[1]
			}
			return TxEffect{Kind: TxEffectSavepoint, Name: name}
		case "RELEASE":
			name := ""
			if len(fields) >= 3 && strings.EqualFold(fields[1], "SAVEPOINT") {
				name = fields[2]
			} else if len(fields) >= 2 {
				name = fields[1]
			}
			return TxEffect{Kind: TxEffectRelease, Name: name}
		case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE":
			return TxEffect{Kind: TxEffectDML}
		}
		return TxEffect{Kind: TxEffectNone}
	}
}

// TxControlSQL 生成事务工具栏按钮对应的目标方言控制语句
func TxControlSQL(dialect core.DialectId, action, savepointName string) (string, bool) {
	family := dialect.Family()
	switch strings.ToUpper(action) {
	case "BEGIN":
		if family == core.FamilyTSQL {
			return "BEGIN TRANSACTION", true
		}
		if family == core.FamilyOracleLike {
			// Oracle 默认隐式事务，无需显式 BEGIN 语句
			return "", false
		}
		return "BEGIN", true
	case "COMMIT":
		return "COMMIT", true
	case "ROLLBACK":
		return "ROLLBACK", true
	case "SAVEPOINT":
		if savepointName == "" {
			return "", false
		}
		if family == core.FamilyTSQL {
			return fmt.Sprintf("SAVE TRANSACTION %s", savepointName), true
		}
		return fmt.Sprintf("SAVEPOINT %s", savepointName), true
	case "ROLLBACK_TO":
		if savepointName == "" {
			return "", false
		}
		if family == core.FamilyTSQL {
			return fmt.Sprintf("ROLLBACK TRANSACTION %s", savepointName), true
		}
		return fmt.Sprintf("ROLLBACK TO SAVEPOINT %s", savepointName), true
	case "RELEASE":
		if savepointName == "" || family == core.FamilyTSQL {
			return "", false
		}
		return fmt.Sprintf("RELEASE SAVEPOINT %s", savepointName), true
	case "AUTOCOMMIT_ON":
		switch family {
		case core.FamilyMySQLLike:
			return "SET autocommit = 1", true
		case core.FamilyTSQL:
			return "SET IMPLICIT_TRANSACTIONS OFF", true
		default:
			return "", false
		}
	case "AUTOCOMMIT_OFF":
		switch family {
		case core.FamilyMySQLLike:
			return "SET autocommit = 0", true
		case core.FamilyTSQL:
			return "SET IMPLICIT_TRANSACTIONS ON", true
		default:
			return "", false
		}
	default:
		return "", false
	}
}

// SanitizeSavepointName 清洗保存点名（仅允许 ASCII 字母/数字/下划线，截断 63 字节兼容 PG）
func SanitizeSavepointName(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw) && b.Len() < 63; i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// stripSQLComments 剥离行注释与块注释，同时避开单/双引号内的注释字面量
func stripSQLComments(sql string) string {
	var out strings.Builder
	out.Grow(len(sql))
	n := len(sql)
	inSingle := false
	inDouble := false

	for i := 0; i < n; i++ {
		c := sql[i]
		var next byte
		if i+1 < n {
			next = sql[i+1]
		}
		if inSingle {
			out.WriteByte(c)
			if c == '\'' {
				if next == '\'' {
					out.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			out.WriteByte(c)
			if c == '"' {
				if next == '"' {
					out.WriteByte(next)
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}
		if c == '-' && next == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			out.WriteByte(' ')
			continue
		}
		if c == '/' && next == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			i++ // 跳过 '/'
			out.WriteByte(' ')
			continue
		}
		if c == '\'' {
			inSingle = true
		} else if c == '"' {
			inDouble = true
		}
		out.WriteByte(c)
	}
	return out.String()
}
