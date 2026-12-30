package query

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

var dangerousReadOnlyFuncs = map[string]bool{
	"PG_TERMINATE_BACKEND": true,
	"PG_CANCEL_BACKEND":    true,
	"PG_RELOAD_CONF":       true,
	"PG_ROTATE_LOGFILE":    true,
	"SET_CONFIG":           true,
	"DBLINK_EXEC":          true,
	"DBLINK_CONNECT":       true,
	"LO_IMPORT":            true,
	"LO_EXPORT":            true,
	"LO_UNLINK":            true,
	"LO_CREAT":             true,
	"LO_CREATE":            true,
	"PG_READ_FILE":         true,
	"PG_READ_BINARY_FILE":  true,
	"PG_LS_DIR":            true,
	"PG_STAT_FILE":         true,
	"PG_COPY_FILE":         true,
	"XP_CMDSHELL":          true,
	"SP_OACREATE":          true,
	"DBMS_SCHEDULER":       true,
	"UTL_FILE":             true,
	"UTL_HTTP":             true,
}

func isQuotedLexTok(t lexTok) bool {
	if !t.isWord || len(t.text) < 2 {
		return false
	}
	c := t.text[0]
	return c == '"' || c == '`' || c == '['
}

// ValidateReadOnlySQL 词法级严格只读安全闸门（零字面量误杀，彻底拦截多语句、SELECT INTO、行级写锁与高危管理函数）
func ValidateReadOnlySQL(id core.DialectId, raw string) (bool, string) {
	if id == "" {
		id = core.DialectPostgres
	}
	spans := SplitSQL(id, raw)
	if len(spans) == 0 {
		return false, "SQL 为空"
	}
	if len(spans) > 1 {
		return false, "只读工具仅允许单条查询语句，已拦截含分号的多语句请求"
	}

	toks := lexSQLTokens(spans[0].SQL, id.Family() == core.FamilyMySQLLike)
	var bareIdx []int
	for i, t := range toks {
		if t.isWord && !isQuotedLexTok(t) {
			bareIdx = append(bareIdx, i)
		}
	}
	if len(bareIdx) == 0 {
		return false, "SQL 为空"
	}

	first := strings.ToUpper(toks[bareIdx[0]].text)
	switch first {
	case "SELECT", "WITH", "SHOW", "EXPLAIN", "PRAGMA", "DESCRIBE", "DESC", "VALUES", "TABLE":
	default:
		return false, fmt.Sprintf("安全闸门拦截：禁止通过只读工具执行 %s 写操作，请改用受控写工具或人工审批执行", first)
	}

	// PRAGMA 仅允许查询类调用，严禁 PRAGMA key = value 改写引擎状态
	if first == "PRAGMA" {
		for _, t := range toks[bareIdx[0]+1:] {
			if !t.isWord && t.text == "=" {
				return false, "安全闸门拦截：只读模式下禁止通过 PRAGMA 赋值修改数据库运行状态"
			}
		}
	}

	for pos, idx := range bareIdx {
		u := strings.ToUpper(toks[idx].text)

		// 1. 拦截一切写/DDL/过程/事务关键字（因单引号字符串与双引号列名均已剥离，WHERE action = 'delete' 不会误杀）
		switch u {
		case "INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "TRUNCATE", "CREATE", "RENAME",
			"GRANT", "REVOKE", "MERGE", "REPLACE", "CALL", "EXEC", "EXECUTE", "DO",
			"COMMIT", "ROLLBACK", "LOCK", "UNLOCK", "VACUUM", "COPY", "LOAD":
			return false, fmt.Sprintf("安全闸门拦截：检测到写或状态变更关键字 %s，禁止在只读模式下执行", u)
		case "INTO":
			// 拦截 SELECT ... INTO new_table 与 SELECT ... INTO OUTFILE/DUMPFILE
			return false, "安全闸门拦截：只读模式下禁止执行 SELECT ... INTO 写表或导出文件操作"
		case "FOR":
			// 拦截 SELECT ... FOR UPDATE / FOR NO KEY UPDATE / FOR SHARE / FOR KEY SHARE
			if pos+1 < len(bareIdx) {
				nextWord := strings.ToUpper(toks[bareIdx[pos+1]].text)
				if nextWord == "UPDATE" || nextWord == "SHARE" || nextWord == "NO" || nextWord == "KEY" {
					return false, "安全闸门拦截：只读查询禁止申请行级锁 (FOR UPDATE / FOR SHARE)"
				}
			}
		}

		// 2. 拦截高危系统管理/外部进程函数调用（词后紧跟左括号）
		if dangerousReadOnlyFuncs[u] && idx+1 < len(toks) && toks[idx+1].text == "(" {
			return false, fmt.Sprintf("安全闸门拦截：只读工具禁止调用系统管理或外部副作用函数 %s()", toks[idx].text)
		}
	}

	return true, ""
}

// SupportsTransactionalDDL 返回指定方言是否在数据库引擎层面支持常规 DDL 的事务内安全回滚
func SupportsTransactionalDDL(id core.DialectId) bool {
	switch strings.ToLower(string(id)) {
	case "cockroachdb", "redshift":
		return false
	}
	switch id.Family() {
	case core.FamilyPGLike, core.FamilySQLite, core.FamilyTSQL:
		return true
	default:
		return false
	}
}

// ValidateRollbackSandboxSQL 对事务回滚沙盒待试跑的 SQL 脚本进行逐句词法安检：
// 1. 全方言硬拦截事务逃逸指令（COMMIT / 顶层 END / 顶层无 TO 的 ROLLBACK / BEGIN / START / SET AUTOCOMMIT / LOCK）；
// 2. 全方言硬拦截不可回滚或外部副作用语句（DATABASE / TABLESPACE / CONCURRENTLY / VACUUM / GRANT / CALL / EXEC / DO / COPY / INTO OUTFILE）；
// 3. 对 DDL 隐式提交方言（MySQL/MariaDB/TiDB/OceanBase/Oracle/达梦等）硬拦截一切 DDL，仅放行纯 DML 与查询。
func ValidateRollbackSandboxSQL(id core.DialectId, raw string) ([]StatementSpan, error) {
	spans := SplitSQL(id, raw)
	if len(spans) == 0 {
		return nil, core.NewError(core.CodeBadRequest, "未解析到有效的 SQL 语句", nil)
	}
	txDDL := SupportsTransactionalDDL(id)

	for i, sp := range spans {
		toks := lexSQLTokens(sp.SQL, id.Family() == core.FamilyMySQLLike)
		var bare []string
		for idx, t := range toks {
			if t.isWord && !isQuotedLexTok(t) {
				u := strings.ToUpper(t.text)
				bare = append(bare, u)
				if dangerousReadOnlyFuncs[u] && idx+1 < len(toks) && toks[idx+1].text == "(" {
					return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）包含禁止在沙盒调用的高危系统函数 %s()", i+1, sp.StartLine, t.text), nil)
				}
			}
		}
		if len(bare) == 0 {
			continue
		}

		first := bare[0]
		second := ""
		if len(bare) > 1 {
			second = bare[1]
		}

		// 1. 顶层事务控制逃逸硬拦截
		switch first {
		case "COMMIT", "END":
			return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）包含显式提交指令 %s，沙盒严禁突破外层回滚保护（请移除脚本中的 BEGIN/COMMIT）", i+1, sp.StartLine, first), nil)
		case "BEGIN", "START":
			return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 句（第 %d 行）包含 %s：沙盒会自动开启外层保护事务（MySQL 内嵌 BEGIN 会触发隐式提交），请移除脚本中的事务开启/提交语句", i+1, sp.StartLine, first), nil)
		case "ROLLBACK":
			if second != "TO" {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 句（第 %d 行）包含顶层 ROLLBACK（非 ROLLBACK TO SAVEPOINT），会提前终止外层保护事务使后续语句裸跑落盘，请移除", i+1, sp.StartLine), nil)
			}
		case "LOCK", "UNLOCK":
			return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）包含 %s，会破坏事务隔离或触发隐式提交，沙盒禁止执行", i+1, sp.StartLine, first), nil)
		case "VACUUM", "GRANT", "REVOKE", "CALL", "EXEC", "EXECUTE", "DO", "COPY", "LOAD", "BACKUP", "RESTORE", "SHUTDOWN":
			return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）包含过程/权限/外部 I/O 语句 %s，可能包含不可回滚副作用，沙盒禁止执行", i+1, sp.StartLine, first), nil)
		case "SET":
			for _, w := range bare[1:] {
				if w == "AUTOCOMMIT" || w == "TRANSACTION" {
					return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）禁止在沙盒内修改 %s 状态", i+1, sp.StartLine, w), nil)
				}
			}
		}

		// 2. 全方言不可在事务内执行或外部导出的子句硬拦截
		for k, w := range bare {
			if w == "CONCURRENTLY" {
				return nil, core.NewError(core.CodeUnsupported, fmt.Sprintf("第 %d 句（第 %d 行）包含 CONCURRENTLY（数据库内核禁止在事务块内执行并发索引操作）", i+1, sp.StartLine), nil)
			}
			if (w == "DATABASE" || w == "TABLESPACE" || w == "SYSTEM") && (first == "CREATE" || first == "DROP" || first == "ALTER") {
				return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）涉及实例级 %s %s，不支持事务回滚，沙盒硬性拦截", i+1, sp.StartLine, first, w), nil)
			}
			if w == "INTO" && k+1 < len(bare) && (bare[k+1] == "OUTFILE" || bare[k+1] == "DUMPFILE") {
				return nil, core.NewError(core.CodeForbidden, fmt.Sprintf("第 %d 句（第 %d 行）包含 INTO %s 写磁盘操作，沙盒硬性拦截", i+1, sp.StartLine, bare[k+1]), nil)
			}
		}

		// 3. Tier-2 方言（MySQL / Oracle / 达梦等）硬拦截一切 DDL 与 SELECT INTO 建表
		isDDL := first == "CREATE" || first == "ALTER" || first == "DROP" || first == "TRUNCATE" || first == "RENAME" || first == "COMMENT"
		if !isDDL && (first == "SELECT" || first == "WITH") {
			for _, w := range bare[1:] {
				if w == "INTO" {
					isDDL = true
					break
				}
			}
		}
		if isDDL && !txDDL {
			e := core.NewError(core.CodeUnsupported, fmt.Sprintf("方言 %s 执行 DDL (%s，第 %d 行) 会触发数据库引擎强制隐式提交 (Implicit Commit)，无法回滚", id, first, sp.StartLine), nil)
			e.Hint = fmt.Sprintf("在 %s 上，test_sql_in_rollback_tx 仅支持零破坏试跑纯 DML (INSERT/UPDATE/DELETE) 与断言 SELECT 查询；DDL 语法校验请使用 diagnose_sql", id)
			return nil, e
		}
	}

	return spans, nil
}
