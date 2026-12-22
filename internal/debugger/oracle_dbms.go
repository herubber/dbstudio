package debugger

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
)

// probeOracleDMDebugger 探测 Oracle / 达梦 DM8 的 DBMS_DEBUG 权限与对象 DEBUG 编译状态
func probeOracleDMDebugger(ctx context.Context, conn driver.Conn, id core.DialectId, schema, name, kind string) ProbeResult {
	hints := []string{}
	hasPkg := false
	if rows, err := queryStrings(ctx, conn, `
		SELECT OBJECT_NAME FROM ALL_OBJECTS
		WHERE OBJECT_NAME = 'DBMS_DEBUG' AND OBJECT_TYPE IN ('PACKAGE', 'SYNONYM')
		AND ROWNUM <= 1
	`); err == nil && len(rows) > 0 {
		hasPkg = true
	}

	if !hasPkg {
		hints = append(hints, "当前账号无权访问 SYS.DBMS_DEBUG 系统包，请联系 DBA 授予：GRANT EXECUTE ON DBMS_DEBUG TO <user>;")
		if id != core.DialectDM {
			hints = append(hints, "授予调试会话权限：GRANT DEBUG CONNECT SESSION, DEBUG ANY PROCEDURE TO <user>;")
		}
		return ProbeResult{
			Supported:  true,
			Mode:       "native",
			Ready:      false,
			Backend:    "dbms_debug",
			Message:    "检测到 Oracle/达梦 方言，但当前账号尚未具备 DBMS_DEBUG 权限。",
			SetupHints: hints,
		}
	}

	warnings := []string{
		"采用纯 SQL 双会话 DBMS_DEBUG 协议，无需反向端口映射，原生穿透 SSH 隧道。",
		"启动调试时将自动确保目标对象以 COMPILE DEBUG 编译。",
	}
	if strings.TrimSpace(name) != "" {
		ownerCond := "OWNER = USER"
		if strings.TrimSpace(schema) != "" {
			ownerCond = fmt.Sprintf("UPPER(OWNER) = UPPER('%s')", escSingle(schema))
		}
		objType := strings.ToUpper(strings.TrimSpace(kind))
		if objType == "" {
			objType = "PROCEDURE"
		}
		if rows, err := queryStrings(ctx, conn, fmt.Sprintf(`
			SELECT PLSQL_DEBUG FROM ALL_PLSQL_OBJECT_SETTINGS
			WHERE %s AND UPPER(NAME) = UPPER('%s') AND UPPER(TYPE) = '%s'
		`, ownerCond, escSingle(name), objType)); err == nil && len(rows) > 0 {
			if strings.EqualFold(strings.TrimSpace(rows[0][0]), "FALSE") {
				warnings = append(warnings, fmt.Sprintf("对象 %s 当前未开启 DEBUG 符号，启动调试将自动执行 ALTER %s ... COMPILE DEBUG。", name, objType))
			}
		}
	}

	return ProbeResult{
		Supported: true,
		Mode:      "native",
		Ready:     true,
		Backend:   "dbms_debug",
		Message:   "已检测到原生 DBMS_DEBUG 系统调试包，支持断点、步过/步入/步出、调用栈与变量监视。",
		Warnings:  warnings,
	}
}

type oracleDBMSAdapter struct {
	debugID   string
	req       StartRequest
	meta      session.SessionSummary
	ctrlConn  driver.Conn
	tgtConn   driver.Conn
	oraDbgID  string
	owner     string
	objName   string
	objType   string
	varNames  []string // 源码提取的局部变量与参数名列表（DBMS_DEBUG 需按名 GET_VALUE）

	onNotice func(driver.ServerNotice)
	onState  func(DebugState)

	mu            sync.Mutex
	state         DebugState
	bpMap         map[int]int // editorLine -> DBMS_DEBUG breakpoint#
	targetDone    chan struct{}
	targetErr     *core.DbError
	targetOutputs []routine.ParamOutput
	targetRolled  bool
	closed        bool
}

func newOracleDBMSAdapter(
	ctx context.Context,
	sessions *session.Manager,
	debugID string,
	req StartRequest,
	meta session.SessionSummary,
	onNotice func(driver.ServerNotice),
	onState func(DebugState),
) (*oracleDBMSAdapter, error) {
	ctrlConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "创建 Oracle/DM 调试控制连接失败: "+err.Error(), err)
	}
	tgtConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		_ = ctrlConn.Close()
		return nil, core.NewError(core.CodeConnFailed, "创建 Oracle/DM 调试目标连接失败: "+err.Error(), err)
	}

	owner := strings.ToUpper(strings.TrimSpace(req.Schema))
	if owner == "" {
		if r, e := queryStrings(ctx, ctrlConn, "SELECT USER FROM DUAL"); e == nil && len(r) > 0 {
			owner = strings.ToUpper(strings.TrimSpace(r[0][0]))
		}
	}
	objName := strings.ToUpper(strings.TrimSpace(req.Name))
	objType := "PROCEDURE"
	if req.Kind == catalog.KindFunction {
		objType = "FUNCTION"
	}

	// 自动确保对象以 COMPILE DEBUG 编译
	qName := dialect.QuoteQualified(owner, objName, "", meta.Dialect, core.QuoteAuto)
	_, _ = ctrlConn.ExecPlain(ctx, fmt.Sprintf("ALTER %s %s COMPILE DEBUG", objType, qName))

	// 收集参数名 + 源码声明变量名，用于暂停时自动拉取变量值
	varNames := extractOracleVarNames(req.Source, req.Params)

	a := &oracleDBMSAdapter{
		debugID:    debugID,
		req:        req,
		meta:       meta,
		ctrlConn:   ctrlConn,
		tgtConn:    tgtConn,
		owner:      owner,
		objName:    objName,
		objType:    objType,
		varNames:   varNames,
		onNotice:   onNotice,
		onState:    onState,
		bpMap:      make(map[int]int),
		targetDone: make(chan struct{}),
		state: DebugState{
			DebugID:        debugID,
			SessionID:      req.SessionID,
			Status:         StatusStarting,
			Mode:           "native",
			Backend:        "dbms_debug",
			Breakpoints:    normalizeBreakpoints(req.Breakpoints),
			Frames:         []StackFrame{},
			Variables:      []Variable{},
			Outputs:        []routine.ParamOutput{},
			ResultSets:     []routine.ResultSetPayload{},
			Notices:        []driver.ServerNotice{},
			CanSetVariable: true,
		},
	}
	return a, nil
}

func (a *oracleDBMSAdapter) Start(ctx context.Context) (DebugState, error) {
	// 1. 在 Target 会话初始化 DBMS_DEBUG 并获取唯一调试会话 ID
	idRows, err := queryStrings(ctx, a.tgtConn, "SELECT DBMS_DEBUG.INITIALIZE() FROM DUAL")
	if err != nil || len(idRows) == 0 || strings.TrimSpace(idRows[0][0]) == "" {
		return a.failAndCleanup(asDbErr(err)), err
	}
	a.oraDbgID = strings.TrimSpace(idRows[0][0])

	// 2. 在 Target 会话启用 DEBUG_ON
	if _, err := a.tgtConn.ExecPlain(ctx, "BEGIN DBMS_DEBUG.DEBUG_ON(no_client_side_plsql_engine => TRUE); END;"); err != nil {
		// 兼容精简签名（达梦/老版本）
		if _, err2 := a.tgtConn.ExecPlain(ctx, "BEGIN DBMS_DEBUG.DEBUG_ON; END;"); err2 != nil {
			return a.failAndCleanup(asDbErr(err2)), err2
		}
	}

	// 3. 在 Controller 会话挂载到 Target 的 oraDbgID
	if _, err := a.ctrlConn.ExecPlain(ctx, fmt.Sprintf("BEGIN DBMS_DEBUG.ATTACH_SESSION('%s'); END;", escSingle(a.oraDbgID))); err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}

	// 4. 开启 Controller DBMS_OUTPUT 用于结构化回传栈/行号/变量结果
	if dc, ok := a.ctrlConn.(routine.DBMSOutputConn); ok {
		_ = dc.EnableDBMSOutput(ctx)
	}

	// 5. 异步启动 Target 匿名块执行
	go a.runTarget()

	// 6. Controller 调用 SYNCHRONIZE 捕获 Target 挂起
	reason, line, err := a.ctrlSynchronize(ctx)
	if err != nil || reason == 17 { // 17 = reason_exit
		return a.waitTargetAndFinish(), nil
	}

	// 7. 同步初始断点
	if len(a.req.Breakpoints) > 0 {
		_, _ = a.SetBreakpoints(ctx, a.req.Breakpoints)
		return a.Step(ctx, ActionContinue)
	}

	// 若未设置断点，先步入目标过程体首行停住
	if line == 0 {
		return a.Step(ctx, ActionStepInto)
	}
	a.refreshPaused(ctx, line)
	return a.State(), nil
}

func (a *oracleDBMSAdapter) runTarget() {
	defer close(a.targetDone)
	ctx := context.Background()

	if dc, ok := a.tgtConn.(routine.DBMSOutputConn); ok {
		_ = dc.EnableDBMSOutput(ctx)
	}

	qualified := dialect.QuoteQualified(a.owner, a.objName, "", a.meta.Dialect, core.QuoteAuto)
	const outTag = "__DBSTUDIO_OUT__|"
	var decls, assigns, callArgs, prints []string
	var retVar string
	if a.req.Kind == catalog.KindFunction {
		rt := strings.TrimSpace(a.req.ReturnType)
		if rt == "" {
			rt = "VARCHAR2(4000)"
		}
		retVar = "v__ret"
		decls = append(decls, fmt.Sprintf("  %s %s;", retVar, rt))
	}
	for i, p := range a.req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		if mode == "OUT" || mode == "INOUT" {
			vn := fmt.Sprintf("v__p_%d", i+1)
			t := strings.TrimSpace(p.Type)
			if t == "" || strings.EqualFold(t, "VARCHAR2") {
				t = "VARCHAR2(4000)"
			}
			decls = append(decls, fmt.Sprintf("  %s %s;", vn, t))
			if mode == "INOUT" {
				assigns = append(assigns, fmt.Sprintf("  %s := %s;", vn, formatLiteral(a.meta.Dialect, p)))
			}
			callArgs = append(callArgs, vn)
			prints = append(prints, fmt.Sprintf("  DBMS_OUTPUT.PUT_LINE('%s%s|%s|' || TO_CHAR(%s));",
				outTag, escSingle(p.Name), mode, vn))
		} else {
			callArgs = append(callArgs, formatLiteral(a.meta.Dialect, p))
		}
	}

	var sb strings.Builder
	if len(decls) > 0 {
		sb.WriteString("DECLARE\n")
		sb.WriteString(strings.Join(decls, "\n"))
		sb.WriteString("\n")
	}
	sb.WriteString("BEGIN\n")
	if len(assigns) > 0 {
		sb.WriteString(strings.Join(assigns, "\n"))
		sb.WriteString("\n")
	}
	if a.req.Kind == catalog.KindFunction {
		sb.WriteString(fmt.Sprintf("  %s := %s(%s);\n", retVar, qualified, strings.Join(callArgs, ", ")))
		sb.WriteString(fmt.Sprintf("  DBMS_OUTPUT.PUT_LINE('%sreturn_value|RETURN|' || TO_CHAR(%s));\n", outTag, retVar))
	} else {
		sb.WriteString(fmt.Sprintf("  %s(%s);\n", qualified, strings.Join(callArgs, ", ")))
	}
	if len(prints) > 0 {
		sb.WriteString(strings.Join(prints, "\n"))
		sb.WriteString("\n")
	}
	sb.WriteString("END;")

	blockSQL := sb.String()
	a.mu.Lock()
	a.state.GeneratedSQL = blockSQL
	a.mu.Unlock()

	_, execErr := a.tgtConn.ExecPlain(ctx, blockSQL)
	_, _ = a.tgtConn.ExecPlain(ctx, "BEGIN DBMS_DEBUG.DEBUG_OFF; END;")

	if dc, ok := a.tgtConn.(routine.DBMSOutputConn); ok {
		if lines, dErr := dc.DrainDBMSOutput(ctx, 2000); dErr == nil {
			outputs := make([]routine.ParamOutput, 0)
			for _, ln := range lines {
				if strings.HasPrefix(ln, outTag) {
					parts := strings.SplitN(strings.TrimPrefix(ln, outTag), "|", 3)
					if len(parts) == 3 {
						outputs = append(outputs, routine.ParamOutput{
							Name:  parts[0],
							Mode:  parts[1],
							Value: core.TextValue(parts[2]).ToWireJSON(),
						})
						continue
					}
				}
				n := driver.ServerNotice{Severity: "OUTPUT", Message: ln}
				a.mu.Lock()
				a.state.Notices = append(a.state.Notices, n)
				a.mu.Unlock()
				if a.onNotice != nil {
					a.onNotice(n)
				}
			}
			a.mu.Lock()
			a.targetOutputs = outputs
			a.mu.Unlock()
		}
	}

	if a.req.RollbackAfter {
		_, _ = a.tgtConn.ExecPlain(context.Background(), "ROLLBACK")
		a.mu.Lock()
		a.targetRolled = true
		a.mu.Unlock()
	}

	if execErr != nil {
		a.mu.Lock()
		a.targetErr = asDbErr(execErr)
		a.mu.Unlock()
	}
}

func (a *oracleDBMSAdapter) ctrlSynchronize(ctx context.Context) (reason int, line int, err error) {
	block := `DECLARE
  v_info DBMS_DEBUG.RUNTIME_INFO;
  v_rc   BINARY_INTEGER;
BEGIN
  v_rc := DBMS_DEBUG.SYNCHRONIZE(v_info, DBMS_DEBUG.INFO_GETSTACKDEPTH + DBMS_DEBUG.INFO_GETLINEINFO);
  DBMS_OUTPUT.PUT_LINE('SYNC|' || v_rc || '|' || NVL(v_info.reason, 0) || '|' || NVL(v_info.line#, 0));
END;`
	if _, err = a.ctrlConn.ExecPlain(ctx, block); err != nil {
		return 0, 0, err
	}
	lines := a.drainCtrlOutput(ctx)
	for _, ln := range lines {
		if strings.HasPrefix(ln, "SYNC|") {
			p := strings.Split(ln, "|")
			if len(p) >= 4 {
				return atoiSafe(p[2]), atoiSafe(p[3]), nil
			}
		}
	}
	return 0, 0, nil
}

func (a *oracleDBMSAdapter) Step(ctx context.Context, action StepAction) (DebugState, error) {
	a.mu.Lock()
	if a.closed || isTerminalStatus(a.state.Status) {
		st := a.cloneStateLocked()
		a.mu.Unlock()
		return st, nil
	}
	a.state.Status = StatusRunning
	a.mu.Unlock()

	flags := "0"
	switch action {
	case ActionStepOver:
		flags = "DBMS_DEBUG.BREAK_NEXT_LINE"
	case ActionStepInto:
		flags = "DBMS_DEBUG.BREAK_ANY_CALL + DBMS_DEBUG.BREAK_NEXT_LINE"
	case ActionStepOut:
		flags = "DBMS_DEBUG.BREAK_ANY_RETURN"
	default:
		flags = "0"
	}

	block := fmt.Sprintf(`DECLARE
  v_info DBMS_DEBUG.RUNTIME_INFO;
  v_rc   BINARY_INTEGER;
BEGIN
  v_rc := DBMS_DEBUG.CONTINUE(v_info, %s, DBMS_DEBUG.INFO_GETSTACKDEPTH + DBMS_DEBUG.INFO_GETLINEINFO);
  DBMS_OUTPUT.PUT_LINE('CONT|' || v_rc || '|' || NVL(v_info.reason, 0) || '|' || NVL(v_info.line#, 0));
END;`, flags)

	if _, err := a.ctrlConn.ExecPlain(ctx, block); err != nil {
		return a.waitTargetAndFinish(), nil
	}
	lines := a.drainCtrlOutput(ctx)
	reason, line := 0, 0
	for _, ln := range lines {
		if strings.HasPrefix(ln, "CONT|") {
			p := strings.Split(ln, "|")
			if len(p) >= 4 {
				reason = atoiSafe(p[2])
				line = atoiSafe(p[3])
			}
		}
	}
	// DBMS_DEBUG.reason_exit = 17, reason_knl_exit = 25
	if reason == 17 || reason == 25 || line <= 0 {
		return a.waitTargetAndFinish(), nil
	}

	a.refreshPaused(ctx, line)
	return a.State(), nil
}

func (a *oracleDBMSAdapter) refreshPaused(ctx context.Context, currentLine int) {
	// 拉取调用栈
	btBlock := `DECLARE
  v_bt VARCHAR2(32000);
BEGIN
  DBMS_DEBUG.PRINT_BACKTRACE(v_bt);
  DBMS_OUTPUT.PUT_LINE('BT_START');
  DBMS_OUTPUT.PUT_LINE(v_bt);
  DBMS_OUTPUT.PUT_LINE('BT_END');
END;`
	frames := make([]StackFrame, 0)
	if _, err := a.ctrlConn.ExecPlain(ctx, btBlock); err == nil {
		lines := a.drainCtrlOutput(ctx)
		inBT := false
		lvl := 0
		for _, ln := range lines {
			if ln == "BT_START" {
				inBT = true
				continue
			}
			if ln == "BT_END" {
				break
			}
			if inBT && strings.TrimSpace(ln) != "" {
				frames = append(frames, StackFrame{
					Level:      lvl,
					TargetName: strings.TrimSpace(ln),
					Line:       currentLine,
				})
				lvl++
			}
		}
	}
	if len(frames) == 0 {
		frames = append(frames, StackFrame{Level: 0, TargetName: a.objName, Line: currentLine})
	}

	// 按源码已知变量名通过 DBMS_DEBUG.GET_VALUE 拉取当前值
	vars := make([]Variable, 0, len(a.varNames))
	for _, vn := range a.varNames {
		vBlock := fmt.Sprintf(`DECLARE
  v_val VARCHAR2(4000);
  v_rc  BINARY_INTEGER;
BEGIN
  v_rc := DBMS_DEBUG.GET_VALUE('%s', 0, v_val);
  IF v_rc = 0 THEN
    DBMS_OUTPUT.PUT_LINE('VAR|OK|' || NVL(v_val, '__NULL__'));
  END IF;
END;`, escSingle(vn))
		if _, err := a.ctrlConn.ExecPlain(ctx, vBlock); err == nil {
			for _, ln := range a.drainCtrlOutput(ctx) {
				if strings.HasPrefix(ln, "VAR|OK|") {
					val := strings.TrimPrefix(ln, "VAR|OK|")
					isNull := val == "__NULL__"
					if isNull {
						val = "NULL"
					}
					vars = append(vars, Variable{Name: vn, Value: val, IsNull: isNull, Class: "L"})
				}
			}
		}
	}

	a.mu.Lock()
	a.state.Status = StatusPaused
	a.state.CurrentLine = currentLine
	a.state.CurrentTarget = a.objName
	a.state.Frames = frames
	a.state.Variables = vars
	a.mu.Unlock()
}

func (a *oracleDBMSAdapter) SetBreakpoints(ctx context.Context, lines []int) ([]int, error) {
	lines = normalizeBreakpoints(lines)
	desired := make(map[int]bool, len(lines))
	for _, ln := range lines {
		desired[ln] = true
	}

	a.mu.Lock()
	existing := make(map[int]int, len(a.bpMap))
	for k, v := range a.bpMap {
		existing[k] = v
	}
	a.mu.Unlock()

	for ln, bpNum := range existing {
		if !desired[ln] {
			_, _ = a.ctrlConn.ExecPlain(ctx, fmt.Sprintf("DECLARE v_rc BINARY_INTEGER; BEGIN v_rc := DBMS_DEBUG.DELETE_BREAKPOINT(%d); END;", bpNum))
			delete(existing, ln)
		}
	}
	ns := "DBMS_DEBUG.NAMESPACE_PKGSPEC_OR_TOPLEVEL"
	for ln := range desired {
		if _, ok := existing[ln]; !ok {
			block := fmt.Sprintf(`DECLARE
  v_prog DBMS_DEBUG.PROGRAM_INFO;
  v_bp   BINARY_INTEGER;
  v_rc   BINARY_INTEGER;
BEGIN
  v_prog.namespace := %s;
  v_prog.name := '%s';
  v_prog.owner := '%s';
  v_prog.dblink := NULL;
  v_rc := DBMS_DEBUG.SET_BREAKPOINT(v_prog, %d, v_bp);
  DBMS_OUTPUT.PUT_LINE('BP|' || v_rc || '|' || NVL(v_bp, 0));
END;`, ns, escSingle(a.objName), escSingle(a.owner), ln)
			if _, err := a.ctrlConn.ExecPlain(ctx, block); err == nil {
				for _, out := range a.drainCtrlOutput(ctx) {
					if strings.HasPrefix(out, "BP|0|") {
						existing[ln] = atoiSafe(strings.TrimPrefix(out, "BP|0|"))
					}
				}
			}
		}
	}

	a.mu.Lock()
	a.bpMap = existing
	a.state.Breakpoints = lines
	a.mu.Unlock()
	return lines, nil
}

func (a *oracleDBMSAdapter) SetVariable(ctx context.Context, name, value string) ([]Variable, error) {
	if strings.TrimSpace(name) == "" {
		return nil, core.NewError(core.CodeBadRequest, "缺少变量名", nil)
	}
	assignStmt := fmt.Sprintf("%s := %s;", name, value)
	block := fmt.Sprintf(`DECLARE
  v_rc BINARY_INTEGER;
BEGIN
  v_rc := DBMS_DEBUG.SET_VALUE(0, '%s');
  DBMS_OUTPUT.PUT_LINE('SETVAR|' || v_rc);
END;`, escSingle(assignStmt))
	if _, err := a.ctrlConn.ExecPlain(ctx, block); err != nil {
		return nil, asDbErr(err)
	}
	a.refreshPaused(ctx, a.state.CurrentLine)
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Variable(nil), a.state.Variables...), nil
}

func (a *oracleDBMSAdapter) drainCtrlOutput(ctx context.Context) []string {
	if dc, ok := a.ctrlConn.(routine.DBMSOutputConn); ok {
		if lines, err := dc.DrainDBMSOutput(ctx, 500); err == nil {
			return lines
		}
	}
	return nil
}

func (a *oracleDBMSAdapter) waitTargetAndFinish() DebugState {
	_, _ = a.ctrlConn.ExecPlain(context.Background(), "BEGIN DBMS_DEBUG.DETACH_SESSION; END;")
	select {
	case <-a.targetDone:
	case <-time.After(10 * time.Second):
	}
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.CurrentLine = 0
	a.state.Frames = []StackFrame{}
	a.state.RolledBack = a.targetRolled
	if a.targetOutputs != nil {
		a.state.Outputs = a.targetOutputs
	}
	if a.targetErr != nil {
		a.state.Status = StatusError
		a.state.Error = a.targetErr
	} else {
		a.state.Status = StatusFinished
	}
	return a.cloneStateLocked()
}

func (a *oracleDBMSAdapter) failAndCleanup(dbErr *core.DbError) DebugState {
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Status = StatusError
	a.state.Error = dbErr
	return a.cloneStateLocked()
}

func (a *oracleDBMSAdapter) State() DebugState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cloneStateLocked()
}

func (a *oracleDBMSAdapter) Abort(ctx context.Context) DebugState {
	a.mu.Lock()
	alreadyClosed := a.closed
	a.mu.Unlock()

	if !alreadyClosed {
		abortCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _ = a.ctrlConn.ExecPlain(abortCtx, `DECLARE v_info DBMS_DEBUG.RUNTIME_INFO; v_rc BINARY_INTEGER; BEGIN v_rc := DBMS_DEBUG.CONTINUE(v_info, DBMS_DEBUG.ABORT_EXECUTION, 0); DBMS_DEBUG.DETACH_SESSION; END;`)
		_ = a.tgtConn.Cancel(abortCtx)
		a.closeConns()
		select {
		case <-a.targetDone:
		case <-time.After(2 * time.Second):
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if !isTerminalStatus(a.state.Status) {
		a.state.Status = StatusAborted
	}
	a.state.CurrentLine = 0
	a.state.Frames = []StackFrame{}
	a.state.RolledBack = a.targetRolled
	return a.cloneStateLocked()
}

func (a *oracleDBMSAdapter) closeConns() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	a.mu.Unlock()
	if a.ctrlConn != nil {
		_ = a.ctrlConn.Close()
	}
	if a.tgtConn != nil {
		_ = a.tgtConn.Close()
	}
}

func (a *oracleDBMSAdapter) cloneStateLocked() DebugState {
	cp := a.state
	cp.Breakpoints = append([]int(nil), a.state.Breakpoints...)
	cp.Frames = append([]StackFrame(nil), a.state.Frames...)
	cp.Variables = append([]Variable(nil), a.state.Variables...)
	cp.Outputs = append([]routine.ParamOutput(nil), a.state.Outputs...)
	cp.ResultSets = append([]routine.ResultSetPayload(nil), a.state.ResultSets...)
	cp.Notices = append([]driver.ServerNotice(nil), a.state.Notices...)
	return cp
}

var reOracleDeclLine = regexp.MustCompile(`(?i)^\s*([A-Za-z_][A-Za-z0-9_$#]*)\s+(?:CONSTANT\s+)?(NUMBER|INTEGER|PLS_INTEGER|BINARY_INTEGER|VARCHAR2|NVARCHAR2|VARCHAR|CHAR|DATE|TIMESTAMP|BOOLEAN|CLOB|FLOAT)`)

func extractOracleVarNames(src string, params []routine.ParamInput) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(params)+4)
	for _, p := range params {
		nm := strings.TrimSpace(p.Name)
		if nm != "" && !seen[strings.ToUpper(nm)] {
			seen[strings.ToUpper(nm)] = true
			out = append(out, nm)
		}
	}
	inDecl := false
	for _, ln := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		up := strings.ToUpper(strings.TrimSpace(ln))
		if strings.HasSuffix(up, " AS") || strings.HasSuffix(up, " IS") || up == "AS" || up == "IS" || up == "DECLARE" {
			inDecl = true
			continue
		}
		if up == "BEGIN" || strings.HasPrefix(up, "BEGIN ") {
			break
		}
		if inDecl {
			if m := reOracleDeclLine.FindStringSubmatch(ln); len(m) >= 2 {
				nm := strings.TrimSpace(m[1])
				if nm != "" && !seen[strings.ToUpper(nm)] {
					seen[strings.ToUpper(nm)] = true
					out = append(out, nm)
				}
			}
		}
	}
	_ = strconv.Itoa
	return out
}
