package routine

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/session"
)

// NoticeCallback 试跑/编译期间实时回调服务端输出日志（可直连 WS 推送给前端）
type NoticeCallback func(notice driver.ServerNotice)

// DBMSOutputConn Oracle / 达梦驱动可选接口：启用与读取 DBMS_OUTPUT 缓冲区
type DBMSOutputConn interface {
	EnableDBMSOutput(ctx context.Context) error
	DrainDBMSOutput(ctx context.Context, maxLines int) ([]string, error)
}

// Service 存储过程与函数领域服务（完全脱离 HTTP/WS，可直接单测与 CLI 调用）
type Service struct {
	sessions  *session.Manager
	catalog   *catalog.Service
	completer *query.Completer
}

// NewService 构造存储过程/函数领域服务
func NewService(sessions *session.Manager, cat *catalog.Service, comp *query.Completer) *Service {
	return &Service{
		sessions:  sessions,
		catalog:   cat,
		completer: comp,
	}
}

// GenerateTemplate 按当前会话的方言与服务端版本生成程序体模板
func (s *Service) GenerateTemplate(ctx context.Context, req TemplateRequest) (TemplateResult, error) {
	if req.SessionID == "" {
		return TemplateResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id", nil)
	}
	var res TemplateResult
	err := s.sessions.WithConn(ctx, req.SessionID, func(_ driver.Conn, meta session.SessionSummary) error {
		kind := req.Kind
		if kind == "" {
			kind = catalog.KindFunction
		}
		res = BuildTemplate(meta.Dialect, meta.ServerVersion, kind, req.Schema, req.Name)
		return nil
	})
	return res, err
}

// GetDetail 获取单个存储过程/函数/触发器的权威元数据、可编辑源码与版本差异提示
func (s *Service) GetDetail(ctx context.Context, sessionID string, kind catalog.RoutineKind, schema, name, oid string) (RoutineDetail, error) {
	if sessionID == "" || strings.TrimSpace(name) == "" {
		return RoutineDetail{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或对象名称", nil)
	}
	if kind == "" {
		kind = catalog.KindFunction
	}

	var detail RoutineDetail
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		prov, err := catalog.ProviderFor(meta.Dialect)
		if err != nil {
			return err
		}

		// 查找匹配的 RoutineInfo（优先按 OID 精确匹配，解决 PG 函数重载）
		var matched *catalog.RoutineInfo
		if routines, lErr := prov.ListRoutines(ctx, conn, schema); lErr == nil {
			for i := range routines {
				rt := &routines[i]
				if oid != "" && rt.OID == oid {
					matched = rt
					break
				}
				if rt.Kind == kind && strings.EqualFold(rt.Name, name) && (schema == "" || strings.EqualFold(rt.Schema, schema)) {
					if matched == nil {
						matched = rt
					}
				}
			}
		}

		info := catalog.RoutineInfo{
			Schema: schema,
			Name:   name,
			Kind:   kind,
			OID:    oid,
		}
		if matched != nil {
			info = *matched
		}

		objKind := routineToObjectKind(info.Kind)
		lookupName := info.Name
		if meta.Dialect.Family() == core.FamilyPGLike && info.OID != "" && (info.Kind == catalog.KindFunction || info.Kind == catalog.KindProcedure) {
			lookupName = "oid:" + info.OID
		}
		src, srcErr := prov.GetObjectSource(ctx, conn, objKind, info.Schema, lookupName)
		if srcErr != nil && lookupName != info.Name {
			src, srcErr = prov.GetObjectSource(ctx, conn, objKind, info.Schema, info.Name)
		}
		if srcErr != nil {
			return srcErr
		}

		// 为 MySQL/MariaDB 已有过程/函数自动包裹标准可重复编译的 DROP + DELIMITER 骨架，开箱即可修改保存
		if meta.Dialect.Family() == core.FamilyMySQLLike && (info.Kind == catalog.KindFunction || info.Kind == catalog.KindProcedure) {
			src = wrapMySQLEditableSource(meta.Dialect, info, src)
		}

		detail = RoutineDetail{
			Info:          info,
			Source:        src,
			Dialect:       meta.Dialect,
			ServerVersion: meta.ServerVersion,
			Capabilities:  conn.Capabilities(),
			VersionNotes:  BuildVersionNotes(meta.Dialect, meta.ServerVersion),
		}
		return nil
	})
	return detail, err
}

// Compile 编译并部署存储过程/函数/触发器，采集精确行列诊断与对象有效性状态
func (s *Service) Compile(ctx context.Context, req CompileRequest, onNotice NoticeCallback) (CompileResult, error) {
	if req.SessionID == "" || strings.TrimSpace(req.Source) == "" {
		return CompileResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或待编译源码", nil)
	}
	started := time.Now()
	result := CompileResult{
		Diagnostics: []core.CompileDiagnostic{},
		Notices:     []driver.ServerNotice{},
	}

	err := s.sessions.WithConn(ctx, req.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		// 绑定实时日志捕获
		if nc, ok := conn.(driver.NoticeConn); ok {
			nc.SetNoticeHandler(func(n driver.ServerNotice) {
				result.Notices = append(result.Notices, n)
				if onNotice != nil {
					onNotice(n)
				}
			})
			defer nc.SetNoticeHandler(nil)
		}

		// 按方言程序体规则切分编译语句（保护 Oracle/DM/MSSQL/SQLite 的 BEGIN...END 内部 ; 不被切碎）
		spans := splitRoutineCompileStatements(meta.Dialect, req.Source)

		var totalAffected int64
		for _, sp := range spans {
			stmt := strings.TrimSpace(sp.SQL)
			if stmt == "" {
				continue
			}
			// Oracle/DM 源码结尾如果带有独立 "/" 已经在 SplitSQL 被切掉；单条 PL/SQL 末尾需保留 ";"
			execRes, execErr := conn.ExecPlain(ctx, stmt)
			if execErr != nil {
				dbErr := asDbError(execErr)
				diags := extractCompileDiagnostics(meta.Dialect, req.Source, sp, dbErr)
				result.Success = false
				result.Status = "ERROR"
				result.Diagnostics = append(result.Diagnostics, diags...)
				dbErr.CompileErrors = result.Diagnostics
				if dbErr.Line == 0 && len(diags) > 0 && diags[0].Line > 0 {
					dbErr.Line = diags[0].Line
					dbErr.ColNum = diags[0].Column
				}
				result.Error = dbErr
				return nil
			}
			totalAffected += execRes.AffectedRows
		}
		result.AffectedRows = totalAffected

		// 编译后按方言做精准状态与警告诊断回查
		objSchema, objName, objKind := resolveRoutineIdentity(req)
		switch meta.Dialect.Family() {
		case core.FamilyOracleLike:
			// Oracle/DM 编出语法错误的过程也会返回成功但状态为 INVALID，必须查 ALL_ERRORS 与 ALL_OBJECTS
			diags, status := fetchOracleDMCompileErrors(ctx, conn, objSchema, objName, objKind)
			result.Diagnostics = append(result.Diagnostics, diags...)
			if status == "" {
				status = "VALID"
			}
			result.Status = status
			hasErr := status == "INVALID"
			for _, d := range diags {
				if d.Severity == "error" {
					hasErr = true
				}
			}
			if hasErr {
				result.Success = false
				msg := "编译存在错误（对象状态为 INVALID）"
				if len(diags) > 0 {
					msg = fmt.Sprintf("第 %d 行编译错误: %s", diags[0].Line, diags[0].Message)
				}
				result.Error = &core.DbError{
					Code:          core.CodeDBServer,
					Message:       msg,
					Line:          firstDiagLine(diags),
					ColNum:        firstDiagCol(diags),
					CompileErrors: diags,
				}
				return nil
			}
			// 可选：启用 Oracle/DM 原生调试信息
			if req.CompileDebug && objName != "" && (objKind == catalog.KindProcedure || objKind == catalog.KindFunction) {
				qName := dialect.QuoteQualified(objSchema, objName, "", meta.Dialect, core.QuoteAuto)
				_, _ = conn.ExecPlain(ctx, fmt.Sprintf("ALTER %s %s COMPILE DEBUG", strings.ToUpper(string(objKind)), qName))
			}

		case core.FamilyMySQLLike:
			// 采集 SHOW WARNINGS 警告
			if warns := fetchMySQLWarnings(ctx, conn); len(warns) > 0 {
				result.Diagnostics = append(result.Diagnostics, warns...)
			}
			result.Status = "VALID"

		default:
			result.Status = "VALID"
		}

		result.Success = true

		// 刷新元数据快照，供前端立即更新参数表单与 OID
		if objName != "" {
			if prov, pErr := catalog.ProviderFor(meta.Dialect); pErr == nil {
				if list, lErr := prov.ListRoutines(ctx, conn, objSchema); lErr == nil {
					for i := range list {
						rt := &list[i]
						if strings.EqualFold(rt.Name, objName) && (objKind == "" || rt.Kind == objKind) {
							cp := *rt
							result.RefreshedInfo = &cp
							break
						}
					}
				}
			}
		}
		return nil
	})
	result.DurationMs = time.Since(started).Milliseconds()
	if err != nil {
		return result, err
	}

	if result.Success && s.completer != nil {
		s.completer.InvalidateSession(req.SessionID)
	}
	return result, nil
}

// Execute 参数化试跑存储过程或函数（支持 IN/OUT/INOUT、多结果集、实时日志与事务自动回滚沙箱）
func (s *Service) Execute(ctx context.Context, req ExecuteRequest, onNotice NoticeCallback) (ExecuteResult, error) {
	if req.SessionID == "" || strings.TrimSpace(req.Name) == "" {
		return ExecuteResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或对象名称", nil)
	}
	maxRows := req.MaxRows
	if maxRows <= 0 {
		maxRows = 500
	}
	if maxRows > 5000 {
		maxRows = 5000
	}

	started := time.Now()
	res := ExecuteResult{
		Outputs:     []ParamOutput{},
		ResultSets:  []ResultSetPayload{},
		Notices:     []driver.ServerNotice{},
		Diagnostics: []core.CompileDiagnostic{},
	}

	err := s.sessions.WithConn(ctx, req.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		if nc, ok := conn.(driver.NoticeConn); ok {
			nc.SetNoticeHandler(func(n driver.ServerNotice) {
				res.Notices = append(res.Notices, n)
				if onNotice != nil {
					onNotice(n)
				}
			})
			defer nc.SetNoticeHandler(nil)
		}

		// 若启用事务回滚沙箱且当前未在显式事务中，则包裹独立事务并在结束时 ROLLBACK
		managedTx := false
		if req.RollbackAfter && conn.Capabilities().Transactions && meta.Tx.State == session.TxIdle {
			beginSQL := beginTxSQL(meta.Dialect)
			if beginSQL != "" {
				if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
					managedTx = true
				}
			} else if meta.Dialect.Family() == core.FamilyOracleLike {
				// Oracle/DM 默认 DML 即开启隐式事务，末尾直接 ROLLBACK
				managedTx = true
			}
		}
		if managedTx {
			defer func() {
				_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
				res.RolledBack = true
				if meta.Dialect.Family() == core.FamilyMySQLLike {
					res.RollbackNote = "已执行沙箱自动回滚（注意：MySQL 过程中若包含 DDL 语句会触发隐式提交，DDL 变更不可回滚）"
				} else {
					res.RollbackNote = "已在事务沙箱中自动 ROLLBACK，业务表数据未被修改"
				}
			}()
		}

		switch meta.Dialect.Family() {
		case core.FamilyPGLike:
			return s.execPG(ctx, conn, meta.Dialect, req, maxRows, &res)
		case core.FamilyMySQLLike:
			return s.execMySQL(ctx, conn, meta.Dialect, req, maxRows, &res)
		case core.FamilyOracleLike:
			return s.execOracleDM(ctx, conn, meta.Dialect, req, maxRows, onNotice, &res)
		case core.FamilyTSQL:
			return s.execMSSQL(ctx, conn, meta.Dialect, req, maxRows, &res)
		default:
			return s.execGenericFunction(ctx, conn, meta.Dialect, req, maxRows, &res)
		}
	})

	res.DurationMs = time.Since(started).Milliseconds()
	if err != nil {
		return res, err
	}
	return res, nil
}

// ---- 各方言试跑执行器 ----

func (s *Service) execPG(ctx context.Context, conn driver.Conn, id core.DialectId, req ExecuteRequest, maxRows int, res *ExecuteResult) error {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAuto)
	argExprs := make([]string, 0, len(req.Params))
	outParams := make([]ParamInput, 0)
	for _, p := range req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		if mode == "OUT" || mode == "INOUT" {
			outParams = append(outParams, p)
		}
		if req.Kind == catalog.KindFunction && mode == "OUT" {
			// PG 函数调用时不向纯 OUT 参数传实参
			continue
		}
		if mode == "OUT" {
			// PG 14+ 存储过程 CALL 的纯 OUT 参数传 NULL 占位
			argExprs = append(argExprs, "NULL")
			continue
		}
		argExprs = append(argExprs, formatParamLiteral(id, p))
	}

	var callSQL string
	isTableFn := strings.EqualFold(req.SubKind, "table") ||
		strings.HasPrefix(strings.ToUpper(strings.TrimSpace(req.ReturnType)), "TABLE(") ||
		strings.HasPrefix(strings.ToUpper(strings.TrimSpace(req.ReturnType)), "SETOF ")

	if req.Kind == catalog.KindProcedure {
		callSQL = fmt.Sprintf("CALL %s(%s)", qualified, strings.Join(argExprs, ", "))
	} else if isTableFn || len(outParams) > 0 {
		callSQL = fmt.Sprintf("SELECT * FROM %s(%s)", qualified, strings.Join(argExprs, ", "))
	} else {
		callSQL = fmt.Sprintf("SELECT %s(%s) AS result", qualified, strings.Join(argExprs, ", "))
	}
	res.GeneratedSQL = callSQL

	// PG 存储过程含 OUT/INOUT 或函数均通过 Query 拉取结果；无出参的 CALL 若无列则正常完成
	rs, affected, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
	if qErr != nil {
		attachExecError(id, callSQL, qErr, res)
		return nil
	}
	res.AffectedRows = affected
	if len(rs.Columns) > 0 {
		res.ResultSets = append(res.ResultSets, rs)
		// 抽取返回值或 OUT/INOUT 输出列
		if len(rs.Rows) > 0 && !isTableFn {
			if req.Kind == catalog.KindFunction && len(outParams) == 0 && len(rs.Rows[0]) > 0 {
				res.Outputs = append(res.Outputs, ParamOutput{
					Name:  "return_value",
					Mode:  "RETURN",
					Type:  req.ReturnType,
					Value: rs.Rows[0][0],
				})
			} else {
				for idx, col := range rs.Columns {
					if idx < len(rs.Rows[0]) {
						mode := "OUT"
						typ := col.NativeType
						for _, op := range outParams {
							if strings.EqualFold(op.Name, col.Name) {
								mode = strings.ToUpper(op.Mode)
								if op.Type != "" {
									typ = op.Type
								}
								break
							}
						}
						res.Outputs = append(res.Outputs, ParamOutput{
							Name:  col.Name,
							Mode:  mode,
							Type:  typ,
							Value: rs.Rows[0][idx],
						})
					}
				}
			}
		}
	}
	res.Success = true
	return nil
}

func (s *Service) execMySQL(ctx context.Context, conn driver.Conn, id core.DialectId, req ExecuteRequest, maxRows int, res *ExecuteResult) error {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAlways)
	var scriptLines []string

	if req.Kind == catalog.KindFunction {
		args := make([]string, 0, len(req.Params))
		for _, p := range req.Params {
			args = append(args, formatParamLiteral(id, p))
		}
		callSQL := fmt.Sprintf("SELECT %s(%s) AS result", qualified, strings.Join(args, ", "))
		res.GeneratedSQL = callSQL
		rs, _, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
		if qErr != nil {
			attachExecError(id, callSQL, qErr, res)
			return nil
		}
		res.ResultSets = append(res.ResultSets, rs)
		if len(rs.Rows) > 0 && len(rs.Rows[0]) > 0 {
			res.Outputs = append(res.Outputs, ParamOutput{
				Name:  "return_value",
				Mode:  "RETURN",
				Type:  req.ReturnType,
				Value: rs.Rows[0][0],
			})
		}
		res.Success = true
		return nil
	}

	// 存储过程：为 OUT/INOUT 参数准备会话用户变量，CALL 支持多结果集，随后回读出参
	type outBind struct {
		varName string
		param   ParamInput
	}
	outBinds := make([]outBind, 0)
	args := make([]string, 0, len(req.Params))
	for i, p := range req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		switch mode {
		case "OUT":
			vn := fmt.Sprintf("@_dbstudio_out_%d", i+1)
			setSQL := fmt.Sprintf("SET %s = NULL", vn)
			scriptLines = append(scriptLines, setSQL+";")
			if _, err := conn.ExecPlain(ctx, setSQL); err != nil {
				attachExecError(id, setSQL, err, res)
				return nil
			}
			args = append(args, vn)
			outBinds = append(outBinds, outBind{varName: vn, param: p})
		case "INOUT":
			vn := fmt.Sprintf("@_dbstudio_out_%d", i+1)
			setSQL := fmt.Sprintf("SET %s = %s", vn, formatParamLiteral(id, p))
			scriptLines = append(scriptLines, setSQL+";")
			if _, err := conn.ExecPlain(ctx, setSQL); err != nil {
				attachExecError(id, setSQL, err, res)
				return nil
			}
			args = append(args, vn)
			outBinds = append(outBinds, outBind{varName: vn, param: p})
		default:
			args = append(args, formatParamLiteral(id, p))
		}
	}

	callSQL := fmt.Sprintf("CALL %s(%s)", qualified, strings.Join(args, ", "))
	scriptLines = append(scriptLines, callSQL+";")
	if len(outBinds) > 0 {
		selects := make([]string, 0, len(outBinds))
		for _, ob := range outBinds {
			selects = append(selects, fmt.Sprintf("%s AS `%s`", ob.varName, strings.ReplaceAll(ob.param.Name, "`", "``")))
		}
		scriptLines = append(scriptLines, "SELECT "+strings.Join(selects, ", ")+";")
	}
	res.GeneratedSQL = strings.Join(scriptLines, "\n")

	if mc, ok := conn.(driver.MultiQueryConn); ok {
		sets, affected, notices, mErr := mc.QueryMulti(ctx, callSQL, maxRows)
		if mErr != nil {
			attachExecError(id, callSQL, mErr, res)
			return nil
		}
		res.AffectedRows = affected
		res.Notices = append(res.Notices, notices...)
		for _, s := range sets {
			res.ResultSets = append(res.ResultSets, toResultSetPayload(s))
		}
	} else {
		rs, affected, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
		if qErr != nil {
			attachExecError(id, callSQL, qErr, res)
			return nil
		}
		res.AffectedRows = affected
		if len(rs.Columns) > 0 {
			res.ResultSets = append(res.ResultSets, rs)
		}
	}

	// 回读 OUT / INOUT 会话变量
	if len(outBinds) > 0 {
		selects := make([]string, 0, len(outBinds))
		for _, ob := range outBinds {
			selects = append(selects, fmt.Sprintf("%s AS `%s`", ob.varName, strings.ReplaceAll(ob.param.Name, "`", "``")))
		}
		readSQL := "SELECT " + strings.Join(selects, ", ")
		if rs, _, rErr := querySingleResultSet(ctx, conn, readSQL, 1); rErr == nil && len(rs.Rows) > 0 {
			for i, ob := range outBinds {
				if i < len(rs.Rows[0]) {
					res.Outputs = append(res.Outputs, ParamOutput{
						Name:  ob.param.Name,
						Mode:  strings.ToUpper(ob.param.Mode),
						Type:  ob.param.Type,
						Value: rs.Rows[0][i],
					})
				}
			}
		}
	}

	if warns := fetchMySQLWarnings(ctx, conn); len(warns) > 0 {
		res.Diagnostics = append(res.Diagnostics, warns...)
	}
	res.Success = true
	return nil
}

func (s *Service) execOracleDM(ctx context.Context, conn driver.Conn, id core.DialectId, req ExecuteRequest, maxRows int, onNotice NoticeCallback, res *ExecuteResult) error {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAuto)

	// 尝试开启 DBMS_OUTPUT 缓冲（兼容 Oracle 11g~23c 与达梦 DM8）
	if dc, ok := conn.(DBMSOutputConn); ok {
		_ = dc.EnableDBMSOutput(ctx)
	} else {
		_, _ = conn.ExecPlain(ctx, "BEGIN DBMS_OUTPUT.ENABLE(1000000); END;")
	}

	hasOut := false
	for _, p := range req.Params {
		m := strings.ToUpper(strings.TrimSpace(p.Mode))
		if m == "OUT" || m == "INOUT" {
			hasOut = true
			break
		}
	}

	// 纯入参函数直接 SELECT FROM DUAL
	if req.Kind == catalog.KindFunction && !hasOut {
		args := make([]string, 0, len(req.Params))
		for _, p := range req.Params {
			args = append(args, formatParamLiteral(id, p))
		}
		callSQL := fmt.Sprintf("SELECT %s(%s) AS RESULT FROM DUAL", qualified, strings.Join(args, ", "))
		res.GeneratedSQL = callSQL
		rs, _, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
		drainOracleDMOutput(ctx, conn, onNotice, res)
		if qErr != nil {
			attachExecError(id, callSQL, qErr, res)
			return nil
		}
		res.ResultSets = append(res.ResultSets, rs)
		if len(rs.Rows) > 0 && len(rs.Rows[0]) > 0 {
			res.Outputs = append(res.Outputs, ParamOutput{
				Name:  "return_value",
				Mode:  "RETURN",
				Type:  req.ReturnType,
				Value: rs.Rows[0][0],
			})
		}
		res.Success = true
		return nil
	}

	// 存储过程或带 OUT/INOUT 的函数：生成标准 PL/SQL 匿名块并通过结构化标记从 DBMS_OUTPUT 回读出参
	const outTagPrefix = "__DBSTUDIO_OUT__|"
	var decls, assigns, callArgs, prints []string
	var retVar string
	if req.Kind == catalog.KindFunction {
		retType := strings.TrimSpace(req.ReturnType)
		if retType == "" {
			retType = "VARCHAR2(4000)"
		}
		retVar = "v__ret"
		decls = append(decls, fmt.Sprintf("  %s %s;", retVar, normalizeOracleDeclType(retType)))
	}
	for i, p := range req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		if mode == "OUT" || mode == "INOUT" {
			vn := fmt.Sprintf("v__p_%d", i+1)
			decls = append(decls, fmt.Sprintf("  %s %s;", vn, normalizeOracleDeclType(p.Type)))
			if mode == "INOUT" {
				assigns = append(assigns, fmt.Sprintf("  %s := %s;", vn, formatParamLiteral(id, p)))
			}
			callArgs = append(callArgs, vn)
			prints = append(prints, fmt.Sprintf("  DBMS_OUTPUT.PUT_LINE('%s%s|%s|' || TO_CHAR(%s));",
				outTagPrefix, escSingle(p.Name), mode, vn))
		} else {
			callArgs = append(callArgs, formatParamLiteral(id, p))
		}
	}

	var body strings.Builder
	if len(decls) > 0 {
		body.WriteString("DECLARE\n")
		body.WriteString(strings.Join(decls, "\n"))
		body.WriteString("\n")
	}
	body.WriteString("BEGIN\n")
	if len(assigns) > 0 {
		body.WriteString(strings.Join(assigns, "\n"))
		body.WriteString("\n")
	}
	if req.Kind == catalog.KindFunction {
		body.WriteString(fmt.Sprintf("  %s := %s(%s);\n", retVar, qualified, strings.Join(callArgs, ", ")))
		body.WriteString(fmt.Sprintf("  DBMS_OUTPUT.PUT_LINE('%sreturn_value|RETURN|' || TO_CHAR(%s));\n", outTagPrefix, retVar))
	} else {
		body.WriteString(fmt.Sprintf("  %s(%s);\n", qualified, strings.Join(callArgs, ", ")))
	}
	if len(prints) > 0 {
		body.WriteString(strings.Join(prints, "\n"))
		body.WriteString("\n")
	}
	body.WriteString("END;")

	blockSQL := body.String()
	res.GeneratedSQL = blockSQL
	execRes, execErr := conn.ExecPlain(ctx, blockSQL)
	res.AffectedRows = execRes.AffectedRows

	// 拉取 DBMS_OUTPUT，并把带 outTagPrefix 的行拆为结构化 ParamOutput，其余作为过程日志
	if dc, ok := conn.(DBMSOutputConn); ok {
		if lines, dErr := dc.DrainDBMSOutput(ctx, 2000); dErr == nil {
			for _, ln := range lines {
				if strings.HasPrefix(ln, outTagPrefix) {
					parts := strings.SplitN(strings.TrimPrefix(ln, outTagPrefix), "|", 3)
					if len(parts) == 3 {
						res.Outputs = append(res.Outputs, ParamOutput{
							Name:  parts[0],
							Mode:  parts[1],
							Value: core.TextValue(parts[2]).ToWireJSON(),
						})
						continue
					}
				}
				n := driver.ServerNotice{Severity: "OUTPUT", Message: ln}
				res.Notices = append(res.Notices, n)
				if onNotice != nil {
					onNotice(n)
				}
			}
		}
	}

	if execErr != nil {
		attachExecError(id, blockSQL, execErr, res)
		return nil
	}
	res.Success = true
	return nil
}

func (s *Service) execMSSQL(ctx context.Context, conn driver.Conn, id core.DialectId, req ExecuteRequest, maxRows int, res *ExecuteResult) error {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAuto)
	if req.Kind == catalog.KindFunction {
		args := make([]string, 0, len(req.Params))
		for _, p := range req.Params {
			args = append(args, formatParamLiteral(id, p))
		}
		var callSQL string
		if strings.EqualFold(req.SubKind, "table") {
			callSQL = fmt.Sprintf("SELECT * FROM %s(%s)", qualified, strings.Join(args, ", "))
		} else {
			callSQL = fmt.Sprintf("SELECT %s(%s) AS [result]", qualified, strings.Join(args, ", "))
		}
		res.GeneratedSQL = callSQL
		rs, _, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
		if qErr != nil {
			attachExecError(id, callSQL, qErr, res)
			return nil
		}
		res.ResultSets = append(res.ResultSets, rs)
		if !strings.EqualFold(req.SubKind, "table") && len(rs.Rows) > 0 && len(rs.Rows[0]) > 0 {
			res.Outputs = append(res.Outputs, ParamOutput{
				Name:  "return_value",
				Mode:  "RETURN",
				Type:  req.ReturnType,
				Value: rs.Rows[0][0],
			})
		}
		res.Success = true
		return nil
	}

	// T-SQL 存储过程：声明 @__ret 与所有 OUTPUT 参数，一次批处理收集 PRINT + 全结果集 + 出参表
	var decls []string
	var execArgs []string
	var outSelects []string
	type outMeta struct {
		name string
		typ  string
		mode string
	}
	outMetas := []outMeta{{name: "return_value", typ: "INT", mode: "RETURN"}}
	decls = append(decls, "DECLARE @__dbstudio_ret INT;")
	outSelects = append(outSelects, "@__dbstudio_ret AS [__dbstudio_ret]")

	for i, p := range req.Params {
		pName := strings.TrimSpace(p.Name)
		if !strings.HasPrefix(pName, "@") {
			pName = "@" + pName
		}
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		if mode == "OUT" || mode == "INOUT" {
			vName := fmt.Sprintf("@__dbstudio_p_%d", i+1)
			tDecl := normalizeMSSQLDeclType(p.Type)
			if mode == "INOUT" && !p.IsNull && strings.TrimSpace(p.Value) != "" {
				decls = append(decls, fmt.Sprintf("DECLARE %s %s = %s;", vName, tDecl, formatParamLiteral(id, p)))
			} else {
				decls = append(decls, fmt.Sprintf("DECLARE %s %s = NULL;", vName, tDecl))
			}
			execArgs = append(execArgs, fmt.Sprintf("%s = %s OUTPUT", pName, vName))
			outSelects = append(outSelects, fmt.Sprintf("%s AS [%s]", vName, strings.TrimPrefix(pName, "@")))
			outMetas = append(outMetas, outMeta{name: strings.TrimPrefix(pName, "@"), typ: p.Type, mode: mode})
		} else {
			execArgs = append(execArgs, fmt.Sprintf("%s = %s", pName, formatParamLiteral(id, p)))
		}
	}

	var sb strings.Builder
	sb.WriteString(strings.Join(decls, "\n"))
	sb.WriteString("\nEXEC @__dbstudio_ret = ")
	sb.WriteString(qualified)
	if len(execArgs) > 0 {
		sb.WriteString(" ")
		sb.WriteString(strings.Join(execArgs, ", "))
	}
	sb.WriteString(";\nSELECT ")
	sb.WriteString(strings.Join(outSelects, ", "))
	sb.WriteString(";")

	batchSQL := sb.String()
	res.GeneratedSQL = batchSQL

	if mc, ok := conn.(driver.MultiQueryConn); ok {
		sets, affected, notices, mErr := mc.QueryMulti(ctx, batchSQL, maxRows)
		res.AffectedRows = affected
		res.Notices = append(res.Notices, notices...)
		if mErr != nil {
			attachExecError(id, batchSQL, mErr, res)
			return nil
		}
		// 最后一个结果集是我们追加的出参回读 SELECT（首列名为 __dbstudio_ret）
		if len(sets) > 0 {
			last := sets[len(sets)-1]
			if len(last.Columns) > 0 && last.Columns[0].Name == "__dbstudio_ret" && len(last.Rows) > 0 {
				sets = sets[:len(sets)-1]
				for idx, om := range outMetas {
					if idx < len(last.Rows[0]) {
						res.Outputs = append(res.Outputs, ParamOutput{
							Name:  om.name,
							Mode:  om.mode,
							Type:  om.typ,
							Value: last.Rows[0][idx].ToWireJSON(),
						})
					}
				}
			}
		}
		for _, s := range sets {
			res.ResultSets = append(res.ResultSets, toResultSetPayload(s))
		}
		res.Success = true
		return nil
	}

	rs, affected, qErr := querySingleResultSet(ctx, conn, batchSQL, maxRows)
	res.AffectedRows = affected
	if qErr != nil {
		attachExecError(id, batchSQL, qErr, res)
		return nil
	}
	if len(rs.Columns) > 0 {
		res.ResultSets = append(res.ResultSets, rs)
	}
	res.Success = true
	return nil
}

func (s *Service) execGenericFunction(ctx context.Context, conn driver.Conn, id core.DialectId, req ExecuteRequest, maxRows int, res *ExecuteResult) error {
	qualified := dialect.QuoteQualified(req.Schema, req.Name, "", id, core.QuoteAuto)
	args := make([]string, 0, len(req.Params))
	for _, p := range req.Params {
		args = append(args, formatParamLiteral(id, p))
	}
	callSQL := fmt.Sprintf("SELECT %s(%s) AS result", qualified, strings.Join(args, ", "))
	res.GeneratedSQL = callSQL
	rs, _, qErr := querySingleResultSet(ctx, conn, callSQL, maxRows)
	if qErr != nil {
		attachExecError(id, callSQL, qErr, res)
		return nil
	}
	res.ResultSets = append(res.ResultSets, rs)
	if len(rs.Rows) > 0 && len(rs.Rows[0]) > 0 {
		res.Outputs = append(res.Outputs, ParamOutput{
			Name:  "return_value",
			Mode:  "RETURN",
			Type:  req.ReturnType,
			Value: rs.Rows[0][0],
		})
	}
	res.Success = true
	return nil
}

// ---- 内部辅助函数 ----

func drainOracleDMOutput(ctx context.Context, conn driver.Conn, onNotice NoticeCallback, res *ExecuteResult) {
	dc, ok := conn.(DBMSOutputConn)
	if !ok {
		return
	}
	lines, err := dc.DrainDBMSOutput(ctx, 2000)
	if err != nil {
		return
	}
	for _, ln := range lines {
		n := driver.ServerNotice{Severity: "OUTPUT", Message: ln}
		res.Notices = append(res.Notices, n)
		if onNotice != nil {
			onNotice(n)
		}
	}
}

func querySingleResultSet(ctx context.Context, conn driver.Conn, sqlStr string, maxRows int) (ResultSetPayload, int64, error) {
	cur, err := conn.Query(ctx, sqlStr)
	if err != nil {
		return ResultSetPayload{}, 0, err
	}
	defer func() { _ = cur.Close() }()

	cols := cur.Columns()
	if cols == nil {
		cols = []driver.ColumnMeta{}
	}
	wireRows := make([][]any, 0)
	truncated := false
	for {
		chunk, hasMore, cErr := cur.NextChunk(ctx, 500)
		if cErr != nil {
			return ResultSetPayload{Columns: cols, Rows: wireRows}, 0, cErr
		}
		for _, row := range chunk {
			if len(wireRows) >= maxRows {
				truncated = true
				break
			}
			wr := make([]any, len(row))
			for i, v := range row {
				wr[i] = v.ToWireJSON()
			}
			wireRows = append(wireRows, wr)
		}
		if !hasMore || truncated {
			break
		}
	}
	return ResultSetPayload{
		Columns:   cols,
		Rows:      wireRows,
		Truncated: truncated,
	}, 0, nil
}

func toResultSetPayload(rs driver.ResultSetData) ResultSetPayload {
	cols := rs.Columns
	if cols == nil {
		cols = []driver.ColumnMeta{}
	}
	rows := make([][]any, 0, len(rs.Rows))
	for _, r := range rs.Rows {
		wr := make([]any, len(r))
		for i, v := range r {
			wr[i] = v.ToWireJSON()
		}
		rows = append(rows, wr)
	}
	return ResultSetPayload{
		Columns:   cols,
		Rows:      rows,
		Truncated: rs.Truncated,
	}
}

func attachExecError(id core.DialectId, sqlText string, err error, res *ExecuteResult) {
	dbErr := asDbError(err)
	res.Success = false
	res.Error = dbErr
	diags := extractCompileDiagnostics(id, sqlText, query.StatementSpan{SQL: sqlText, StartLine: 1}, dbErr)
	res.Diagnostics = append(res.Diagnostics, diags...)
}

func extractCompileDiagnostics(id core.DialectId, fullSource string, span query.StatementSpan, dbErr *core.DbError) []core.CompileDiagnostic {
	if dbErr == nil {
		return nil
	}
	if len(dbErr.CompileErrors) > 0 {
		return dbErr.CompileErrors
	}
	line := dbErr.Line
	col := dbErr.ColNum

	// PG/国产 PG 系：优先用字符偏移 Position 精确反算 (line, col)；若 Where 报 PL/pgSQL 体相对行号，则加上 AS $$ 起始行偏移
	if id.Family() == core.FamilyPGLike {
		if dbErr.Position > 0 {
			pLine, pCol := positionToLineCol(span.SQL, dbErr.Position)
			if pLine > 0 {
				line = span.StartLine + pLine - 1
				col = pCol
			}
		} else if line > 0 && strings.Contains(strings.ToLower(dbErr.Where), "pl/pgsql") {
			if bodyLine := findPGDollarBodyStartLine(fullSource); bodyLine > 0 {
				line = bodyLine + line - 1
			}
		}
	} else if line > 0 && span.StartLine > 1 {
		line = span.StartLine + line - 1
	}

	code := dbErr.SQLState
	if code == "" && dbErr.VendorCode != 0 {
		code = strconv.Itoa(dbErr.VendorCode)
	}
	msg := dbErr.Message
	if dbErr.Detail != "" {
		msg += " (" + dbErr.Detail + ")"
	}
	if dbErr.Hint != "" {
		msg += " | 提示: " + dbErr.Hint
	}
	return []core.CompileDiagnostic{{
		Line:     line,
		Column:   col,
		Severity: "error",
		Code:     code,
		Message:  msg,
	}}
}

func positionToLineCol(sqlText string, pos1Based int) (int, int) {
	if pos1Based <= 0 {
		return 0, 0
	}
	line, col := 1, 1
	idx := 0
	for _, r := range sqlText {
		idx++
		if idx >= pos1Based {
			return line, col
		}
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

var rePGDollarStart = regexp.MustCompile(`(?i)\bAS\s+\$[A-Za-z0-9_]*\$`)

func findPGDollarBodyStartLine(src string) int {
	loc := rePGDollarStart.FindStringIndex(src)
	if loc == nil {
		return 0
	}
	after := src[loc[1]:]
	baseLine := 1 + strings.Count(src[:loc[1]], "\n")
	if strings.HasPrefix(after, "\r\n") || strings.HasPrefix(after, "\n") {
		return baseLine + 1
	}
	return baseLine
}

func fetchOracleDMCompileErrors(ctx context.Context, conn driver.Conn, schema, name string, kind catalog.RoutineKind) ([]core.CompileDiagnostic, string) {
	if strings.TrimSpace(name) == "" {
		return nil, "VALID"
	}
	ownerCond := "OWNER = USER"
	if strings.TrimSpace(schema) != "" {
		ownerCond = fmt.Sprintf("UPPER(OWNER) = UPPER('%s')", escSingle(schema))
	}
	typeName := strings.ToUpper(string(kind))
	if typeName == "" {
		typeName = "PROCEDURE"
	}

	diags := make([]core.CompileDiagnostic, 0)
	errSQL := fmt.Sprintf(`
		SELECT LINE, POSITION, TEXT, ATTRIBUTE
		FROM ALL_ERRORS
		WHERE %s AND UPPER(NAME) = UPPER('%s') AND UPPER(TYPE) = '%s'
		ORDER BY SEQUENCE`, ownerCond, escSingle(name), typeName)
	if rows, err := queryRawRows(ctx, conn, errSQL); err == nil {
		for _, r := range rows {
			ln, _ := strconv.Atoi(strings.TrimSpace(r[0]))
			col, _ := strconv.Atoi(strings.TrimSpace(r[1]))
			sev := "error"
			if len(r) > 3 && strings.EqualFold(strings.TrimSpace(r[3]), "WARNING") {
				sev = "warning"
			}
			diags = append(diags, core.CompileDiagnostic{
				Line:     ln,
				Column:   col,
				Severity: sev,
				Message:  strings.TrimSpace(r[2]),
			})
		}
	}

	status := "VALID"
	stSQL := fmt.Sprintf(`
		SELECT STATUS FROM ALL_OBJECTS
		WHERE %s AND UPPER(OBJECT_NAME) = UPPER('%s') AND UPPER(OBJECT_TYPE) = '%s'`,
		ownerCond, escSingle(name), typeName)
	if rows, err := queryRawRows(ctx, conn, stSQL); err == nil && len(rows) > 0 && len(rows[0]) > 0 {
		if st := strings.ToUpper(strings.TrimSpace(rows[0][0])); st != "" {
			status = st
		}
	}
	return diags, status
}

func fetchMySQLWarnings(ctx context.Context, conn driver.Conn) []core.CompileDiagnostic {
	rows, err := queryRawRows(ctx, conn, "SHOW WARNINGS")
	if err != nil || len(rows) == 0 {
		return nil
	}
	out := make([]core.CompileDiagnostic, 0, len(rows))
	for _, r := range rows {
		if len(r) < 3 {
			continue
		}
		sev := "warning"
		switch strings.ToLower(strings.TrimSpace(r[0])) {
		case "error":
			sev = "error"
		case "note":
			sev = "info"
		}
		out = append(out, core.CompileDiagnostic{
			Severity: sev,
			Code:     strings.TrimSpace(r[1]),
			Message:  strings.TrimSpace(r[2]),
		})
	}
	return out
}

func queryRawRows(ctx context.Context, conn driver.Conn, sqlStr string) ([][]string, error) {
	cur, err := conn.Query(ctx, sqlStr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close() }()
	var out [][]string
	for {
		chunk, more, err := cur.NextChunk(ctx, 200)
		if err != nil {
			return out, err
		}
		for _, r := range chunk {
			row := make([]string, len(r))
			for i, v := range r {
				if v.Kind != core.KindNull {
					row[i] = v.DisplayString()
				}
			}
			out = append(out, row)
		}
		if !more {
			break
		}
	}
	return out, nil
}

var reCreateRoutineHeader = regexp.MustCompile(`(?is)CREATE\s+(?:OR\s+(?:REPLACE|ALTER)\s+)?(?:DEFINER\s*=\s*\S+\s+)?(FUNCTION|PROCEDURE|TRIGGER)\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:([` + "`" + `"\[]?[\w$]+[` + "`" + `"\]]?)\.)?([` + "`" + `"\[]?[\w$]+[` + "`" + `"\]]?)`)

func resolveRoutineIdentity(req CompileRequest) (schema, name string, kind catalog.RoutineKind) {
	schema = strings.TrimSpace(req.Schema)
	name = strings.TrimSpace(req.Name)
	kind = req.Kind
	if m := reCreateRoutineHeader.FindStringSubmatch(req.Source); len(m) == 4 {
		switch strings.ToUpper(m[1]) {
		case "FUNCTION":
			kind = catalog.KindFunction
		case "PROCEDURE":
			kind = catalog.KindProcedure
		case "TRIGGER":
			kind = catalog.KindTrigger
		}
		if m[2] != "" {
			schema = trimIdentQuotes(m[2])
		}
		if m[3] != "" {
			name = trimIdentQuotes(m[3])
		}
	}
	return schema, name, kind
}

func trimIdentQuotes(s string) string {
	return strings.Trim(strings.TrimSpace(s), "`\"[]")
}

func wrapMySQLEditableSource(id core.DialectId, info catalog.RoutineInfo, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(strings.ToUpper(trimmed), "DELIMITER ") {
		return trimmed
	}
	qualified := dialect.QuoteQualified(info.Schema, info.Name, "", id, core.QuoteAlways)
	kindKW := "FUNCTION"
	if info.Kind == catalog.KindProcedure {
		kindKW = "PROCEDURE"
	}
	return fmt.Sprintf("DROP %s IF EXISTS %s;\nDELIMITER $$\n%s$$\nDELIMITER ;\n", kindKW, qualified, trimmed)
}

func routineToObjectKind(k catalog.RoutineKind) catalog.ObjectKind {
	switch k {
	case catalog.KindProcedure:
		return catalog.ObjectProcedure
	case catalog.KindTrigger:
		return catalog.ObjectTrigger
	default:
		return catalog.ObjectFunction
	}
}

func beginTxSQL(id core.DialectId) string {
	switch id.Family() {
	case core.FamilyPGLike:
		return "BEGIN"
	case core.FamilyMySQLLike:
		return "START TRANSACTION"
	case core.FamilyTSQL:
		return "BEGIN TRANSACTION"
	default:
		return ""
	}
}

var reNumericLiteral = regexp.MustCompile(`^[+-]?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?$`)

// formatParamLiteral 将用户输入的测试参数安全渲染为对应方言的 SQL 字面量
func formatParamLiteral(id core.DialectId, p ParamInput) string {
	if p.IsNull {
		return "NULL"
	}
	if p.IsRaw {
		v := strings.TrimSpace(p.Value)
		if v == "" {
			return "NULL"
		}
		return v
	}
	val := p.Value
	upperType := strings.ToUpper(strings.TrimSpace(p.Type))
	switch {
	case strings.Contains(upperType, "INT") || strings.Contains(upperType, "NUM") ||
		strings.Contains(upperType, "DEC") || strings.Contains(upperType, "FLOAT") ||
		strings.Contains(upperType, "DOUBLE") || strings.Contains(upperType, "REAL") ||
		strings.Contains(upperType, "MONEY") || upperType == "SERIAL" || upperType == "BIGSERIAL":
		t := strings.TrimSpace(val)
		if t == "" {
			return "NULL"
		}
		if reNumericLiteral.MatchString(t) {
			return t
		}
	case upperType == "BOOL" || upperType == "BOOLEAN" || upperType == "BIT":
		l := strings.ToLower(strings.TrimSpace(val))
		switch l {
		case "true", "1", "t", "yes":
			if id.Family() == core.FamilyTSQL || id.Family() == core.FamilyOracleLike {
				return "1"
			}
			return "TRUE"
		case "false", "0", "f", "no":
			if id.Family() == core.FamilyTSQL || id.Family() == core.FamilyOracleLike {
				return "0"
			}
			return "FALSE"
		}
	}
	quoted := "'" + escSingle(val) + "'"
	// MSSQL Unicode 字符串前缀 N''
	if id.Family() == core.FamilyTSQL && (strings.Contains(upperType, "NVARCHAR") || strings.Contains(upperType, "NCHAR")) {
		return "N" + quoted
	}
	return quoted
}

func normalizeOracleDeclType(t string) string {
	up := strings.ToUpper(strings.TrimSpace(t))
	switch up {
	case "", "VARCHAR2", "VARCHAR", "NVARCHAR2", "CHAR":
		return "VARCHAR2(4000)"
	case "CLOB", "NCLOB":
		return "CLOB"
	default:
		return up
	}
}

func normalizeMSSQLDeclType(t string) string {
	up := strings.ToUpper(strings.TrimSpace(t))
	switch up {
	case "", "NVARCHAR":
		return "NVARCHAR(MAX)"
	case "VARCHAR":
		return "VARCHAR(MAX)"
	case "CHAR":
		return "CHAR(255)"
	case "NCHAR":
		return "NCHAR(255)"
	case "DECIMAL", "NUMERIC":
		return "DECIMAL(38, 10)"
	default:
		return up
	}
}

func escSingle(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func asDbError(err error) *core.DbError {
	if err == nil {
		return nil
	}
	if d, ok := err.(*core.DbError); ok {
		return d
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}

func firstDiagLine(diags []core.CompileDiagnostic) int {
	for _, d := range diags {
		if d.Line > 0 {
			return d.Line
		}
	}
	return 0
}

func firstDiagCol(diags []core.CompileDiagnostic) int {
	for _, d := range diags {
		if d.Column > 0 {
			return d.Column
		}
	}
	return 0
}

var (
	reLineOnlySlash = regexp.MustCompile(`(?m)^[ \t]*/[ \t]*\r?$`)
	reLineOnlyGO    = regexp.MustCompile(`(?im)^[ \t]*GO(?:\s+\d+)?[ \t]*\r?$`)
)

// splitRoutineCompileStatements 专为存储过程/函数/触发器编译定制的语句切分器：
// 避免把 Oracle/DM/MSSQL/SQLite 及无 DELIMITER 的 MySQL 复合块 BEGIN...END 内部的分号错误切碎。
func splitRoutineCompileStatements(id core.DialectId, src string) []query.StatementSpan {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return nil
	}
	switch id.Family() {
	case core.FamilyPGLike:
		// PG 过程体使用美元引号 $$...$$ 包裹，SplitSQL 可安全保留整个函数体
		spans := query.SplitSQL(id, src)
		if len(spans) > 0 {
			return spans
		}
		return []query.StatementSpan{{SQL: trimmed, StartLine: 1}}

	case core.FamilyMySQLLike:
		// 含 DELIMITER 指令时由 SplitSQL 精确切分（如 DROP + DELIMITER $$ + CREATE ... END$$）
		if strings.Contains(strings.ToUpper(src), "DELIMITER ") {
			if spans := query.SplitSQL(id, src); len(spans) > 0 {
				return spans
			}
		}
		// 不含 DELIMITER 时整段提交（保护 BEGIN...END 内部分号）
		return []query.StatementSpan{{SQL: trimmed, StartLine: 1}}

	case core.FamilyOracleLike:
		// Oracle/DM PL/SQL 仅按独行 "/" 批切分，严禁按 ";" 切分
		return splitByLineSeparator(src, reLineOnlySlash)

	case core.FamilyTSQL:
		// T-SQL 仅按独行 "GO" 批切分，严禁按 ";" 切分
		return splitByLineSeparator(src, reLineOnlyGO)

	default:
		// SQLite 触发器等含 BEGIN...END 内部分号，直接整段执行
		return []query.StatementSpan{{SQL: trimmed, StartLine: 1}}
	}
}

func splitByLineSeparator(src string, sep *regexp.Regexp) []query.StatementSpan {
	locs := sep.FindAllStringIndex(src, -1)
	if len(locs) == 0 {
		t := strings.TrimSpace(src)
		if t == "" {
			return nil
		}
		return []query.StatementSpan{{SQL: t, StartLine: 1}}
	}
	var out []query.StatementSpan
	prev := 0
	for _, loc := range locs {
		seg := src[prev:loc[0]]
		if t := strings.TrimSpace(seg); t != "" {
			startLine := 1 + strings.Count(src[:prev], "\n")
			out = append(out, query.StatementSpan{SQL: t, StartLine: startLine})
		}
		prev = loc[1]
	}
	if prev < len(src) {
		if t := strings.TrimSpace(src[prev:]); t != "" {
			startLine := 1 + strings.Count(src[:prev], "\n")
			out = append(out, query.StatementSpan{SQL: t, StartLine: startLine})
		}
	}
	return out
}
