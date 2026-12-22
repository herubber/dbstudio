package debugger

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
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

// probeMySQLDebugger 探测 MySQL / MariaDB / OceanBase MySQL 沙箱插桩调试能力
func probeMySQLDebugger(ctx context.Context, conn driver.Conn, id core.DialectId, serverVersion string) ProbeResult {
	if id == core.DialectTiDB {
		return ProbeResult{
			Supported: false,
			Mode:      "none",
			Ready:     false,
			Backend:   "none",
			Message:   "TiDB 当前不支持 MySQL 存储过程与自定义函数调试。",
		}
	}
	spec := dialect.SpecFor(id)
	if spec.AnalysisOnly {
		return ProbeResult{
			Supported: false,
			Mode:      "none",
			Ready:     false,
			Backend:   "none",
			Message:   "分析型数据库不支持存储过程断点调试。",
		}
	}
	_ = ctx
	_ = conn
	_ = serverVersion
	return ProbeResult{
		Supported: true,
		Mode:      "instrumented",
		Ready:     true,
		Backend:   "mysql_instrumented",
		Message:   "MySQL 内核无原生单步断点协议，DBStudio 提供沙箱插桩单步模式：可在临时副本上真实打断点、单步执行并查看每步局部变量快照。",
		Warnings: []string{
			"会在当前库创建 __dbstudio_dbg_* 前缀的临时 MEMORY 控制表与副本过程，不会修改原过程，调试结束或断连时自动清理。",
			"建议仅在开发/测试库使用；请确保当前账号具备 CREATE ROUTINE / CREATE TABLE 权限。",
		},
	}
}

type mysqlTraceAdapter struct {
	debugID  string
	token    string // 短纯字母数字后缀，构造 __dbstudio_dbg_* 唯一对象名
	req      StartRequest
	meta     session.SessionSummary
	ctrlConn driver.Conn
	tgtConn  driver.Conn

	ctrlTable string
	bpTable   string
	stepProc  string
	cloneProc string

	schema       string
	isFuncWrap   bool
	declaredVars []mysqlVarDecl

	onNotice func(driver.ServerNotice)
	onState  func(DebugState)

	mu            sync.Mutex
	state         DebugState
	targetDone    chan struct{}
	targetErr     *core.DbError
	targetOutputs []routine.ParamOutput
	targetSets    []routine.ResultSetPayload
	targetRolled  bool
	cleaned       bool
	closed        bool
}

type mysqlVarDecl struct {
	Name  string
	Type  string
	Class string // A=参数, L=局部变量
}

func newMySQLTraceAdapter(
	ctx context.Context,
	sessions *session.Manager,
	debugID string,
	req StartRequest,
	meta session.SessionSummary,
	onNotice func(driver.ServerNotice),
	onState func(DebugState),
) (*mysqlTraceAdapter, error) {
	ctrlConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "创建 MySQL 调试控制连接失败: "+err.Error(), err)
	}
	tgtConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		_ = ctrlConn.Close()
		return nil, core.NewError(core.CodeConnFailed, "创建 MySQL 调试目标连接失败: "+err.Error(), err)
	}

	schema := strings.TrimSpace(req.Schema)
	if schema == "" {
		schema = strings.TrimSpace(meta.Database)
	}

	// 若前端未传源码则从库内读取 SHOW CREATE
	if strings.TrimSpace(req.Source) == "" {
		if prov, pErr := catalog.ProviderFor(meta.Dialect); pErr == nil {
			okind := catalog.ObjectProcedure
			if req.Kind == catalog.KindFunction {
				okind = catalog.ObjectFunction
			}
			if src, sErr := prov.GetObjectSource(ctx, ctrlConn, okind, schema, req.Name); sErr == nil {
				req.Source = src
			}
		}
	}
	if strings.TrimSpace(req.Source) == "" {
		_ = ctrlConn.Close()
		_ = tgtConn.Close()
		return nil, core.NewError(core.CodeNotFound, "未能获取 MySQL 过程源码，请先保存或打开源码后再启动调试", nil)
	}

	token := strings.ReplaceAll(strings.TrimPrefix(debugID, "dbg-"), "-", "")
	if len(token) > 10 {
		token = token[:10]
	}

	a := &mysqlTraceAdapter{
		debugID:    debugID,
		token:      token,
		req:        req,
		meta:       meta,
		ctrlConn:   ctrlConn,
		tgtConn:    tgtConn,
		schema:     schema,
		isFuncWrap: req.Kind == catalog.KindFunction,
		ctrlTable:  "__dbstudio_dbg_ctrl_" + token,
		bpTable:    "__dbstudio_dbg_bp_" + token,
		stepProc:   "__dbstudio_dbg_step_" + token,
		cloneProc:  "__dbstudio_dbg_run_" + token,
		onNotice:   onNotice,
		onState:    onState,
		targetDone: make(chan struct{}),
		state: DebugState{
			DebugID:        debugID,
			SessionID:      req.SessionID,
			Status:         StatusStarting,
			Mode:           "instrumented",
			Backend:        "mysql_instrumented",
			Breakpoints:    normalizeBreakpoints(req.Breakpoints),
			Frames:         []StackFrame{},
			Variables:      []Variable{},
			Outputs:        []routine.ParamOutput{},
			ResultSets:     []routine.ResultSetPayload{},
			Notices:        []driver.ServerNotice{},
			CanSetVariable: false,
		},
	}
	return a, nil
}

func (a *mysqlTraceAdapter) qObj(name string) string {
	return dialect.QuoteQualified(a.schema, name, "", a.meta.Dialect, core.QuoteAlways)
}

func (a *mysqlTraceAdapter) Start(ctx context.Context) (DebugState, error) {
	// 1. 创建非事务 MEMORY 控制表与断点表（保证跨双会话瞬时可见且不受业务事务 ROLLBACK 影响）
	ctrlDDL := fmt.Sprintf(`CREATE TABLE %s (
		id INT PRIMARY KEY,
		status VARCHAR(16) NOT NULL,
		cmd VARCHAR(16) NOT NULL,
		cur_line INT NOT NULL DEFAULT 0,
		step_seq INT NOT NULL DEFAULT 0,
		vars_json VARCHAR(8000) NOT NULL DEFAULT '{}'
	) ENGINE=MEMORY DEFAULT CHARSET=utf8mb4`, a.qObj(a.ctrlTable))
	if _, err := a.ctrlConn.ExecPlain(ctx, ctrlDDL); err != nil {
		// 若服务端禁用 MEMORY，则优雅降级为默认引擎
		ctrlDDL = strings.Replace(ctrlDDL, "ENGINE=MEMORY ", "", 1)
		if _, err2 := a.ctrlConn.ExecPlain(ctx, ctrlDDL); err2 != nil {
			return a.failAndCleanup(asDbErr(err2)), err2
		}
	}

	bpDDL := fmt.Sprintf(`CREATE TABLE %s (
		line_no INT PRIMARY KEY
	) ENGINE=MEMORY`, a.qObj(a.bpTable))
	if _, err := a.ctrlConn.ExecPlain(ctx, bpDDL); err != nil {
		bpDDL = strings.Replace(bpDDL, "ENGINE=MEMORY", "", 1)
		if _, err2 := a.ctrlConn.ExecPlain(ctx, bpDDL); err2 != nil {
			return a.failAndCleanup(asDbErr(err2)), err2
		}
	}

	// 初始化控制状态：若用户设置了断点则先 CONTINUE 到首个断点，否则首行即 STEP 暂停
	initCmd := "STEP"
	if len(a.req.Breakpoints) > 0 {
		initCmd = "CONTINUE"
	}
	if _, err := a.ctrlConn.ExecPlain(ctx, fmt.Sprintf(
		"INSERT INTO %s (id, status, cmd, cur_line, step_seq, vars_json) VALUES (1, 'RUNNING', '%s', 0, 0, '{}')",
		a.qObj(a.ctrlTable), initCmd,
	)); err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}

	// 写入初始断点
	if len(a.req.Breakpoints) > 0 {
		if _, err := a.SetBreakpoints(ctx, a.req.Breakpoints); err != nil {
			return a.failAndCleanup(asDbErr(err)), err
		}
	}

	// 2. 创建轻量探针存储过程（检查断点或单步信号、记录局部变量 JSON、阻塞等待控制指令）
	stepProcDDL := fmt.Sprintf(`CREATE PROCEDURE %s(IN p_line INT, IN p_vars VARCHAR(8000))
BEGIN
    DECLARE v_cmd VARCHAR(16);
    DECLARE v_bp INT DEFAULT 0;
    DECLARE v_waited INT DEFAULT 0;

    SELECT cmd INTO v_cmd FROM %s WHERE id = 1;
    IF v_cmd = 'ABORT' THEN
        SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = '__DBSTUDIO_DBG_ABORT__';
    END IF;

    IF v_cmd = 'CONTINUE' THEN
        SELECT COUNT(*) INTO v_bp FROM %s WHERE line_no = p_line;
    END IF;

    IF v_cmd = 'STEP' OR v_bp > 0 THEN
        UPDATE %s
        SET status = 'PAUSED', cmd = 'WAIT', cur_line = p_line, step_seq = step_seq + 1, vars_json = IFNULL(p_vars, '{}')
        WHERE id = 1;

        dbg_wait_loop: LOOP
            SELECT cmd INTO v_cmd FROM %s WHERE id = 1;
            IF v_cmd = 'STEP' OR v_cmd = 'CONTINUE' THEN
                UPDATE %s SET status = 'RUNNING' WHERE id = 1;
                LEAVE dbg_wait_loop;
            END IF;
            IF v_cmd = 'ABORT' OR v_waited >= 6000 THEN
                SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = '__DBSTUDIO_DBG_ABORT__';
            END IF;
            DO SLEEP(0.05);
            SET v_waited = v_waited + 1;
        END LOOP dbg_wait_loop;
    END IF;
END`, a.qObj(a.stepProc), a.qObj(a.ctrlTable), a.qObj(a.bpTable), a.qObj(a.ctrlTable), a.qObj(a.ctrlTable), a.qObj(a.ctrlTable))

	if _, err := a.ctrlConn.ExecPlain(ctx, stepProcDDL); err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}

	// 3. 将原过程/函数源码插桩为临时调试副本过程（绝不修改原过程）
	instrumentedDDL, declVars, err := instrumentMySQLRoutine(
		a.req.Source,
		a.qObj(a.cloneProc),
		a.qObj(a.stepProc),
		a.isFuncWrap,
		a.req.Params,
		a.req.ReturnType,
	)
	if err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}
	a.declaredVars = declVars

	if _, err := a.ctrlConn.ExecPlain(ctx, instrumentedDDL); err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}

	// 4. 异步在 Target 连接上执行插桩后的临时副本过程
	go a.runTarget()

	// 5. 等待首次暂停或执行完毕
	return a.waitForPauseOrFinish(ctx, 0)
}

func (a *mysqlTraceAdapter) runTarget() {
	defer close(a.targetDone)
	ctx := context.Background()

	managedTx := false
	if a.req.RollbackAfter {
		if _, err := a.tgtConn.ExecPlain(ctx, "START TRANSACTION"); err == nil {
			managedTx = true
		}
	}
	if managedTx {
		defer func() {
			_, _ = a.tgtConn.ExecPlain(context.Background(), "ROLLBACK")
			a.mu.Lock()
			a.targetRolled = true
			a.mu.Unlock()
		}()
	}

	// 准备 OUT / INOUT / 函数返回值会话变量
	type outBind struct {
		varName string
		name    string
		mode    string
		typ     string
	}
	outBinds := make([]outBind, 0)
	callArgs := make([]string, 0, len(a.req.Params)+1)

	for i, p := range a.req.Params {
		mode := strings.ToUpper(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "IN"
		}
		switch mode {
		case "OUT":
			vn := fmt.Sprintf("@_dbg_out_%d", i+1)
			_, _ = a.tgtConn.ExecPlain(ctx, fmt.Sprintf("SET %s = NULL", vn))
			callArgs = append(callArgs, vn)
			outBinds = append(outBinds, outBind{varName: vn, name: p.Name, mode: "OUT", typ: p.Type})
		case "INOUT":
			vn := fmt.Sprintf("@_dbg_out_%d", i+1)
			_, _ = a.tgtConn.ExecPlain(ctx, fmt.Sprintf("SET %s = %s", vn, formatLiteral(a.meta.Dialect, p)))
			callArgs = append(callArgs, vn)
			outBinds = append(outBinds, outBind{varName: vn, name: p.Name, mode: "INOUT", typ: p.Type})
		default:
			callArgs = append(callArgs, formatLiteral(a.meta.Dialect, p))
		}
	}
	if a.isFuncWrap {
		vn := "@_dbg_ret"
		_, _ = a.tgtConn.ExecPlain(ctx, "SET @_dbg_ret = NULL")
		callArgs = append(callArgs, vn)
		outBinds = append(outBinds, outBind{varName: vn, name: "return_value", mode: "RETURN", typ: a.req.ReturnType})
	}

	callSQL := fmt.Sprintf("CALL %s(%s)", a.qObj(a.cloneProc), strings.Join(callArgs, ", "))
	a.mu.Lock()
	a.state.GeneratedSQL = callSQL
	a.mu.Unlock()

	var sets []routine.ResultSetPayload
	if mc, ok := a.tgtConn.(driver.MultiQueryConn); ok {
		rawSets, _, _, mErr := mc.QueryMulti(ctx, callSQL, 500)
		if mErr != nil {
			if !strings.Contains(mErr.Error(), "__DBSTUDIO_DBG_ABORT__") {
				a.mu.Lock()
				a.targetErr = asDbErr(mErr)
				a.mu.Unlock()
			}
			return
		}
		for _, rs := range rawSets {
			cols := rs.Columns
			if cols == nil {
				cols = []driver.ColumnMeta{}
			}
			wRows := make([][]any, 0, len(rs.Rows))
			for _, r := range rs.Rows {
				wr := make([]any, len(r))
				for i, v := range r {
					wr[i] = v.ToWireJSON()
				}
				wRows = append(wRows, wr)
			}
			sets = append(sets, routine.ResultSetPayload{Columns: cols, Rows: wRows, Truncated: rs.Truncated})
		}
	} else {
		rs, qErr := queryOneResultSet(ctx, a.tgtConn, callSQL, 500)
		if qErr != nil {
			if !strings.Contains(qErr.Error(), "__DBSTUDIO_DBG_ABORT__") {
				a.mu.Lock()
				a.targetErr = asDbErr(qErr)
				a.mu.Unlock()
			}
			return
		}
		if len(rs.Columns) > 0 {
			sets = append(sets, rs)
		}
	}

	// 回读 OUT / INOUT / RETURN 变量
	outputs := make([]routine.ParamOutput, 0, len(outBinds))
	if len(outBinds) > 0 {
		selects := make([]string, 0, len(outBinds))
		for _, ob := range outBinds {
			selects = append(selects, fmt.Sprintf("%s AS `%s`", ob.varName, strings.ReplaceAll(ob.name, "`", "``")))
		}
		if rs, rErr := queryOneResultSet(ctx, a.tgtConn, "SELECT "+strings.Join(selects, ", "), 1); rErr == nil && len(rs.Rows) > 0 {
			for i, ob := range outBinds {
				if i < len(rs.Rows[0]) {
					outputs = append(outputs, routine.ParamOutput{
						Name:  ob.name,
						Mode:  ob.mode,
						Type:  ob.typ,
						Value: rs.Rows[0][i],
					})
				}
			}
		}
	}

	a.mu.Lock()
	a.targetSets = sets
	a.targetOutputs = outputs
	a.mu.Unlock()
}

func (a *mysqlTraceAdapter) waitForPauseOrFinish(ctx context.Context, lastSeq int) (DebugState, error) {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-a.targetDone:
			return a.finalizeOutcome(), nil
		case <-ctx.Done():
			return a.Abort(context.Background()), ctx.Err()
		case <-ticker.C:
			rows, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
				"SELECT status, cur_line, step_seq, vars_json FROM %s WHERE id = 1", a.qObj(a.ctrlTable),
			))
			if err != nil || len(rows) == 0 || len(rows[0]) < 4 {
				continue
			}
			status := strings.ToUpper(strings.TrimSpace(rows[0][0]))
			curLine := atoiSafe(rows[0][1])
			seq := atoiSafe(rows[0][2])
			varsJSON := rows[0][3]
			if status == "PAUSED" && seq > lastSeq {
				vars := parseMySQLVarsJSON(varsJSON, a.declaredVars)
				a.mu.Lock()
				a.state.Status = StatusPaused
				a.state.CurrentLine = curLine
				a.state.CurrentTarget = a.req.Name
				a.state.Frames = []StackFrame{{
					Level:      0,
					TargetName: a.req.Name,
					Line:       curLine,
				}}
				a.state.Variables = vars
				st := a.cloneStateLocked()
				a.mu.Unlock()
				return st, nil
			}
		}
	}
}

func (a *mysqlTraceAdapter) Step(ctx context.Context, action StepAction) (DebugState, error) {
	a.mu.Lock()
	if a.closed || isTerminalStatus(a.state.Status) {
		st := a.cloneStateLocked()
		a.mu.Unlock()
		return st, nil
	}
	a.state.Status = StatusRunning
	a.mu.Unlock()

	rows, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf("SELECT step_seq FROM %s WHERE id = 1", a.qObj(a.ctrlTable)))
	lastSeq := 0
	if err == nil && len(rows) > 0 {
		lastSeq = atoiSafe(rows[0][0])
	}

	cmd := "STEP"
	if action == ActionContinue || action == ActionStepOut {
		cmd = "CONTINUE"
	}
	if _, err := a.ctrlConn.ExecPlain(ctx, fmt.Sprintf("UPDATE %s SET cmd = '%s' WHERE id = 1", a.qObj(a.ctrlTable), cmd)); err != nil {
		return a.finalizeOutcome(), nil
	}
	return a.waitForPauseOrFinish(ctx, lastSeq)
}

func (a *mysqlTraceAdapter) SetBreakpoints(ctx context.Context, lines []int) ([]int, error) {
	lines = normalizeBreakpoints(lines)
	if _, err := a.ctrlConn.ExecPlain(ctx, fmt.Sprintf("DELETE FROM %s", a.qObj(a.bpTable))); err != nil {
		return nil, asDbErr(err)
	}
	for _, ln := range lines {
		_, _ = a.ctrlConn.ExecPlain(ctx, fmt.Sprintf("INSERT IGNORE INTO %s (line_no) VALUES (%d)", a.qObj(a.bpTable), ln))
	}
	a.mu.Lock()
	a.state.Breakpoints = lines
	a.mu.Unlock()
	return lines, nil
}

func (a *mysqlTraceAdapter) SetVariable(_ context.Context, _, _ string) ([]Variable, error) {
	return nil, core.NewError(core.CodeUnsupported, "MySQL 沙箱插桩模式暂不支持运行时改写局部变量，仅支持只读监视", nil)
}

func (a *mysqlTraceAdapter) State() DebugState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cloneStateLocked()
}

func (a *mysqlTraceAdapter) finalizeOutcome() DebugState {
	a.cleanupObjects()
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.CurrentLine = 0
	a.state.Frames = []StackFrame{}
	a.state.RolledBack = a.targetRolled
	if a.targetOutputs != nil {
		a.state.Outputs = a.targetOutputs
	}
	if a.targetSets != nil {
		a.state.ResultSets = a.targetSets
	}
	if a.targetErr != nil {
		a.state.Status = StatusError
		a.state.Error = a.targetErr
	} else {
		a.state.Status = StatusFinished
	}
	return a.cloneStateLocked()
}

func (a *mysqlTraceAdapter) failAndCleanup(dbErr *core.DbError) DebugState {
	a.cleanupObjects()
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Status = StatusError
	a.state.Error = dbErr
	return a.cloneStateLocked()
}

func (a *mysqlTraceAdapter) Abort(ctx context.Context) DebugState {
	a.mu.Lock()
	alreadyClosed := a.closed
	a.mu.Unlock()

	if !alreadyClosed {
		abortCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		_, _ = a.ctrlConn.ExecPlain(abortCtx, fmt.Sprintf("UPDATE %s SET cmd = 'ABORT' WHERE id = 1", a.qObj(a.ctrlTable)))
		select {
		case <-a.targetDone:
		case <-time.After(2 * time.Second):
			_ = a.tgtConn.Cancel(abortCtx)
			select {
			case <-a.targetDone:
			case <-time.After(1 * time.Second):
			}
		}
		a.cleanupObjects()
		a.closeConns()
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

// cleanupObjects 确保所有 __dbstudio_dbg_* 临时对象 100% 清理，绝不残留垃圾对象
func (a *mysqlTraceAdapter) cleanupObjects() {
	a.mu.Lock()
	if a.cleaned {
		a.mu.Unlock()
		return
	}
	a.cleaned = true
	a.mu.Unlock()

	if a.ctrlConn == nil {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = a.ctrlConn.ExecPlain(cleanCtx, "DROP PROCEDURE IF EXISTS "+a.qObj(a.cloneProc))
	_, _ = a.ctrlConn.ExecPlain(cleanCtx, "DROP PROCEDURE IF EXISTS "+a.qObj(a.stepProc))
	_, _ = a.ctrlConn.ExecPlain(cleanCtx, "DROP TABLE IF EXISTS "+a.qObj(a.bpTable))
	_, _ = a.ctrlConn.ExecPlain(cleanCtx, "DROP TABLE IF EXISTS "+a.qObj(a.ctrlTable))
}

func (a *mysqlTraceAdapter) closeConns() {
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

func (a *mysqlTraceAdapter) cloneStateLocked() DebugState {
	cp := a.state
	cp.Breakpoints = append([]int(nil), a.state.Breakpoints...)
	cp.Frames = append([]StackFrame(nil), a.state.Frames...)
	cp.Variables = append([]Variable(nil), a.state.Variables...)
	cp.Outputs = append([]routine.ParamOutput(nil), a.state.Outputs...)
	cp.ResultSets = append([]routine.ResultSetPayload(nil), a.state.ResultSets...)
	cp.Notices = append([]driver.ServerNotice(nil), a.state.Notices...)
	return cp
}

// ---- MySQL 源码插桩编译器（保留原行号映射，严格遵守 DECLARE 顶部约束与 FUNCTION 包装） ----

var (
	reMySQLCreateProc = regexp.MustCompile(`(?is)CREATE\s+(?:DEFINER\s*=\s*\S+\s+)?(?:PROCEDURE|FUNCTION)\s+[^\(\r\n]+\(([\s\S]*?)\)`)
	reMySQLDeclareVar = regexp.MustCompile(`(?i)^\s*DECLARE\s+([A-Za-z_][A-Za-z0-9_]*(?:\s*,\s*[A-Za-z_][A-Za-z0-9_]*)*)\s+([A-Za-z][A-Za-z0-9_()\s,]*)`)
	reMySQLReturnStmt = regexp.MustCompile(`(?is)^(\s*)RETURN\s+([\s\S]+?);\s*$`)
)

// instrumentMySQLRoutine 将 MySQL 存储过程或函数源码改写为带逐行探针的沙箱临时存储过程
func instrumentMySQLRoutine(
	rawSource string,
	cloneProcQualified string,
	stepProcQualified string,
	isFunction bool,
	params []routine.ParamInput,
	returnType string,
) (string, []mysqlVarDecl, error) {
	norm := strings.ReplaceAll(rawSource, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	// 找到 CREATE PROCEDURE / CREATE FUNCTION 起始行（跳过外层 DROP / DELIMITER）
	createIdx := -1
	for i, ln := range lines {
		up := strings.ToUpper(strings.TrimSpace(ln))
		if strings.HasPrefix(up, "CREATE ") && (strings.Contains(up, " PROCEDURE ") || strings.Contains(up, " FUNCTION ")) {
			createIdx = i
			break
		}
	}
	if createIdx < 0 {
		return "", nil, core.NewError(core.CodeBadRequest, "未在源码中找到 CREATE PROCEDURE / FUNCTION 定义", nil)
	}

	// 去掉末尾 DELIMITER 与自定义分隔符（如 END$$）
	endIdx := len(lines)
	for i := len(lines) - 1; i > createIdx; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(strings.ToUpper(t), "DELIMITER ") {
			endIdx = i
			continue
		}
		break
	}
	procLines := append([]string(nil), lines[createIdx:endIdx]...)
	if len(procLines) > 0 {
		last := strings.TrimSpace(procLines[len(procLines)-1])
		last = strings.TrimRight(last, "$/;")
		procLines[len(procLines)-1] = last
	}

	// 找到首个顶层 BEGIN 所在行
	beginLocalIdx := -1
	for i, ln := range procLines {
		t := strings.TrimSpace(ln)
		up := strings.ToUpper(t)
		if up == "BEGIN" || strings.HasPrefix(up, "BEGIN ") || strings.HasSuffix(up, " BEGIN") || strings.Contains(up, ": BEGIN") {
			beginLocalIdx = i
			break
		}
	}
	if beginLocalIdx < 0 {
		return "", nil, core.NewError(core.CodeBadRequest, "仅支持包含 BEGIN ... END 复合块的 MySQL 过程/函数插桩调试", nil)
	}

	// 收集参数与局部变量清单（用于构造 JSON_OBJECT 快照）
	decls := make([]mysqlVarDecl, 0, len(params)+4)
	seen := make(map[string]bool)
	for _, p := range params {
		nm := strings.TrimSpace(p.Name)
		if nm == "" || seen[strings.ToLower(nm)] {
			continue
		}
		seen[strings.ToLower(nm)] = true
		decls = append(decls, mysqlVarDecl{Name: nm, Type: p.Type, Class: "A"})
	}

	// 识别 BEGIN 之后顶部所有 DECLARE（含 CONDITION/CURSOR/HANDLER，记录变量声明，绝不在其之前插桩）
	bodyLines := procLines[beginLocalIdx+1:]
	lastDeclareIdx := -1
	for i, ln := range bodyLines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "--") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "/*") {
			continue
		}
		up := strings.ToUpper(t)
		if strings.HasPrefix(up, "DECLARE ") {
			lastDeclareIdx = i
			// 排除 CONDITION / CURSOR / HANDLER，仅收集普通变量
			if !strings.Contains(up, " HANDLER ") && !strings.Contains(up, " CURSOR ") && !strings.Contains(up, " CONDITION") {
				if m := reMySQLDeclareVar.FindStringSubmatch(t); len(m) == 3 {
					varNames := strings.Split(m[1], ",")
					vType := strings.TrimSpace(strings.Split(strings.ToUpper(m[2]), " DEFAULT ")[0])
					vType = strings.TrimRight(vType, "; ")
					for _, vn := range varNames {
						vn = strings.TrimSpace(vn)
						if vn != "" && !seen[strings.ToLower(vn)] {
							seen[strings.ToLower(vn)] = true
							decls = append(decls, mysqlVarDecl{Name: vn, Type: vType, Class: "L"})
						}
					}
				}
			}
			continue
		}
		break
	}

	// 构造局部变量 JSON_OBJECT(...) 表达式
	var jsonExpr string
	if len(decls) == 0 {
		jsonExpr = "'{}'"
	} else {
		pairs := make([]string, 0, len(decls)*2)
		for _, d := range decls {
			pairs = append(pairs, fmt.Sprintf("'%s', `%s`", escSingle(d.Name), strings.ReplaceAll(d.Name, "`", "``")))
		}
		jsonExpr = fmt.Sprintf("LEFT(CAST(JSON_OBJECT(%s) AS CHAR(8000)), 8000)", strings.Join(pairs, ", "))
	}

	// 构造新头部：CREATE PROCEDURE <cloneProc>(<params> [, OUT __dbstudio_ret <retType>])
	headerText := strings.Join(procLines[:beginLocalIdx], "\n")
	rawParamList := ""
	if m := reMySQLCreateProc.FindStringSubmatch(headerText); len(m) == 2 {
		rawParamList = strings.TrimSpace(m[1])
	}
	if isFunction {
		rt := strings.TrimSpace(returnType)
		if rt == "" {
			rt = "VARCHAR(4000)"
		}
		if rawParamList != "" {
			rawParamList += ", OUT __dbstudio_ret " + rt
		} else {
			rawParamList = "OUT __dbstudio_ret " + rt
		}
	}

	var out strings.Builder
	out.WriteString(fmt.Sprintf("CREATE PROCEDURE %s(%s)\n", cloneProcQualified, rawParamList))
	if isFunction {
		out.WriteString("__dbstudio_fn_body: BEGIN\n")
	} else {
		out.WriteString("BEGIN\n")
	}

	// 逐行输出函数体并在可执行语句前插入 CALL stepProc(editorLineNo, jsonExpr)
	for i, ln := range bodyLines {
		editorLineNo := createIdx + beginLocalIdx + 1 + i + 1 // 1-based 原始编辑器行号
		trimmed := strings.TrimSpace(ln)
		up := strings.ToUpper(trimmed)

		// 顶部 DECLARE 区域原样输出
		if i <= lastDeclareIdx {
			out.WriteString(ln)
			out.WriteString("\n")
			continue
		}

		// 若是最后一行 END，对函数包装改写为 END __dbstudio_fn_body
		if i == len(bodyLines)-1 && strings.HasPrefix(up, "END") {
			if isFunction {
				out.WriteString("END __dbstudio_fn_body\n")
			} else {
				out.WriteString("END\n")
			}
			continue
		}

		if shouldInstrumentMySQLLine(trimmed) {
			out.WriteString(fmt.Sprintf("    CALL %s(%d, %s);\n", stepProcQualified, editorLineNo, jsonExpr))
		}

		// 若是函数包装，把 RETURN expr; 改写为 SET __dbstudio_ret = expr; LEAVE __dbstudio_fn_body;
		if isFunction {
			if rm := reMySQLReturnStmt.FindStringSubmatch(ln); len(rm) == 3 {
				out.WriteString(fmt.Sprintf("%sSET __dbstudio_ret = %s;\n%sLEAVE __dbstudio_fn_body;\n", rm[1], rm[2], rm[1]))
				continue
			}
		}

		out.WriteString(ln)
		out.WriteString("\n")
	}

	return out.String(), decls, nil
}

// shouldInstrumentMySQLLine 判断某一行是否是安全可插桩的 MySQL 语句起始行
func shouldInstrumentMySQLLine(trimmed string) bool {
	if trimmed == "" || strings.HasPrefix(trimmed, "--") || strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
		return false
	}
	up := strings.ToUpper(trimmed)
	// 严禁在块结束或分支连接关键字前插入语句，以免破坏 IF/CASE/LOOP 语法结构
	for _, skip := range []string{
		"DECLARE ", "ELSE", "ELSEIF ", "WHEN ", "END", "UNTIL ", "BEGIN",
	} {
		if up == strings.TrimSpace(skip) || strings.HasPrefix(up, skip) {
			return false
		}
	}
	// 仅在已知完整语句起始关键字处插桩（避免多行 SELECT/UPDATE 续行被错误拆断）
	for _, stmtKw := range []string{
		"SET ", "SELECT ", "INSERT ", "UPDATE ", "DELETE ", "REPLACE ",
		"CALL ", "IF ", "WHILE ", "REPEAT", "LOOP", "CASE ",
		"OPEN ", "FETCH ", "CLOSE ", "RETURN ", "LEAVE ", "ITERATE ", "SIGNAL ", "DO ",
	} {
		if strings.HasPrefix(up, stmtKw) || up == strings.TrimSpace(stmtKw) {
			return true
		}
	}
	return false
}

func parseMySQLVarsJSON(raw string, decls []mysqlVarDecl) []Variable {
	if strings.TrimSpace(raw) == "" {
		return []Variable{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return []Variable{}
	}
	metaMap := make(map[string]mysqlVarDecl, len(decls))
	for _, d := range decls {
		metaMap[strings.ToLower(d.Name)] = d
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]Variable, 0, len(keys))
	for _, k := range keys {
		v := m[k]
		d := metaMap[strings.ToLower(k)]
		cls := d.Class
		if cls == "" {
			cls = "L"
		}
		if v == nil {
			out = append(out, Variable{Name: k, Type: d.Type, Class: cls, IsNull: true, Value: "NULL"})
		} else {
			var strVal string
			switch tv := v.(type) {
			case string:
				strVal = tv
			case float64:
				strVal = strconv.FormatFloat(tv, 'f', -1, 64)
			case bool:
				strVal = strconv.FormatBool(tv)
			default:
				b, _ := json.Marshal(tv)
				strVal = string(b)
			}
			out = append(out, Variable{Name: k, Type: d.Type, Class: cls, Value: strVal})
		}
	}
	return out
}
