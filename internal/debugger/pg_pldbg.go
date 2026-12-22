package debugger

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
)

// probePGDebugger 探测 PostgreSQL / KingbaseES / openGauss 服务端调试插件就绪状态
func probePGDebugger(ctx context.Context, conn driver.Conn, id core.DialectId, serverVersion string) ProbeResult {
	// 1. 探测标准 pldbgapi（PostgreSQL / KingbaseES）
	if rows, err := queryStrings(ctx, conn, `
		SELECT n.nspname
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE p.proname = 'pldbg_create_listener'
		LIMIT 1
	`); err == nil && len(rows) > 0 {
		return ProbeResult{
			Supported: true,
			Mode:      "native",
			Ready:     true,
			Backend:   "pldbgapi",
			Message:   fmt.Sprintf("已检测到原生 PL/pgSQL 调试扩展 pldbgapi（schema: %s），支持断点、单步步过/步入、调用栈与变量修改。", rows[0][0]),
			Warnings:  []string{"支持勾选「调试结束后自动 ROLLBACK」，防止调试期间误改业务表数据。"},
		}
	}

	// 2. 探测 openGauss dbe_pldebugger
	if rows, err := queryStrings(ctx, conn, `
		SELECT n.nspname
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'dbe_pldebugger' AND p.proname = 'turn_on'
		LIMIT 1
	`); err == nil && len(rows) > 0 {
		return ProbeResult{
			Supported: true,
			Mode:      "native",
			Ready:     true,
			Backend:   "dbe_pldebugger",
			Message:   "已检测到 openGauss 原生 dbe_pldebugger 调试内核，支持单步断点调试。",
		}
	}

	// 3. 未安装或未加载，精确诊断缺失环节并给出可执行开启指引
	hints := []string{}
	preloaded := false
	if rows, err := queryStrings(ctx, conn, "SHOW shared_preload_libraries"); err == nil && len(rows) > 0 {
		val := strings.ToLower(rows[0][0])
		if strings.Contains(val, "plugin_debugger") {
			preloaded = true
		}
	}
	extAvailable := false
	if rows, err := queryStrings(ctx, conn, "SELECT name FROM pg_catalog.pg_available_extensions WHERE name = 'pldbgapi'"); err == nil && len(rows) > 0 {
		extAvailable = true
	}

	if !extAvailable {
		hints = append(hints, "服务端尚未安装 pldebugger 扩展包（如 Debian/Ubuntu: apt-get install postgresql-<ver>-pldebugger）。")
	}
	if !preloaded {
		hints = append(hints, "在 postgresql.conf 中配置 shared_preload_libraries = 'plugin_debugger' 并重启数据库服务。")
	}
	hints = append(hints, "在当前数据库执行：CREATE EXTENSION IF NOT EXISTS pldbgapi;")
	if id == core.DialectOpenGauss || id == core.DialectVastbase || id == core.DialectMogDB || strings.Contains(strings.ToLower(serverVersion), "opengauss") {
		hints = append(hints, "openGauss 系请确认已授予当前用户 GRANT USAGE ON SCHEMA dbe_pldebugger TO <user>。")
	}

	return ProbeResult{
		Supported:  true,
		Mode:       "native",
		Ready:      false,
		Backend:    "pldbgapi",
		Message:    "当前数据库支持原生 PL/pgSQL 断点调试，但服务端尚未启用 pldbgapi 扩展。",
		SetupHints: hints,
	}
}

type pgPldbgAdapter struct {
	debugID   string
	req       StartRequest
	meta      session.SessionSummary
	ctrlConn  driver.Conn
	tgtConn   driver.Conn
	pldbgSch  string // pldbgapi 所在 schema（默认 public）
	dbgSessID int
	funcOID   string
	targetPID int
	isTableFn bool

	onNotice func(driver.ServerNotice)
	onState  func(DebugState)

	mu            sync.Mutex
	state         DebugState
	bodyOffset    int
	activeBodyBPs map[int]bool // 已在服务端生效的 body 1-based 行断点
	targetDone    chan struct{}
	targetErr     *core.DbError
	targetOutputs []routine.ParamOutput
	targetSets    []routine.ResultSetPayload
	targetRolled  bool
	closed        bool
}

func newPGPldbgAdapter(
	ctx context.Context,
	sessions *session.Manager,
	debugID string,
	req StartRequest,
	meta session.SessionSummary,
	onNotice func(driver.ServerNotice),
	onState func(DebugState),
) (*pgPldbgAdapter, error) {
	// 派生两条隔离的物理连接：Controller + Target
	ctrlConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "创建调试控制连接失败: "+err.Error(), err)
	}
	tgtConn, _, err := sessions.DialAuxiliary(ctx, req.SessionID)
	if err != nil {
		_ = ctrlConn.Close()
		return nil, core.NewError(core.CodeConnFailed, "创建调试目标连接失败: "+err.Error(), err)
	}

	// 确认 pldbgapi 所在 schema
	rows, err := queryStrings(ctx, ctrlConn, `
		SELECT n.nspname
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE p.proname = 'pldbg_create_listener'
		LIMIT 1
	`)
	if err != nil || len(rows) == 0 {
		_ = ctrlConn.Close()
		_ = tgtConn.Close()
		return nil, core.NewError(core.CodeUnsupported,
			"当前 PostgreSQL/国产 PG 实例尚未启用 pldbgapi 调试扩展，请先执行 CREATE EXTENSION pldbgapi 并确保 shared_preload_libraries 包含 plugin_debugger", err)
	}
	pldbgSch := rows[0][0]

	// 解析目标函数/过程 OID
	funcOID := strings.TrimSpace(req.OID)
	if funcOID == "" {
		schCond := "n.nspname = current_schema()"
		if strings.TrimSpace(req.Schema) != "" {
			schCond = fmt.Sprintf("n.nspname = '%s'", escSingle(req.Schema))
		}
		oRows, oErr := queryStrings(ctx, ctrlConn, fmt.Sprintf(`
			SELECT p.oid::text
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE %s AND p.proname = '%s'
			ORDER BY p.oid
			LIMIT 1
		`, schCond, escSingle(req.Name)))
		if oErr != nil || len(oRows) == 0 {
			_ = ctrlConn.Close()
			_ = tgtConn.Close()
			return nil, core.NewError(core.CodeNotFound, "未找到待调试函数或存储过程: "+req.Name, oErr)
		}
		funcOID = oRows[0][0]
	}

	// 获取 Target 连接后端 PID，实现精准按连接拦截（严禁误拦其他用户会话）
	pidRows, err := queryStrings(ctx, tgtConn, "SELECT pg_backend_pid()::text")
	if err != nil || len(pidRows) == 0 {
		_ = ctrlConn.Close()
		_ = tgtConn.Close()
		return nil, core.NewError(core.CodeInternal, "获取目标会话后端 PID 失败", err)
	}
	targetPID := atoiSafe(pidRows[0][0])

	// 若未传完整源码，从数据库拉取一份用于行号偏移计算
	if strings.TrimSpace(req.Source) == "" {
		if sRows, sErr := queryStrings(ctx, ctrlConn, fmt.Sprintf("SELECT pg_catalog.pg_get_functiondef(%s::oid)", escSingle(funcOID))); sErr == nil && len(sRows) > 0 {
			req.Source = sRows[0][0]
		}
	}

	callSQL, isTableFn := buildPGCallSQL(meta.Dialect, req)

	a := &pgPldbgAdapter{
		debugID:       debugID,
		req:           req,
		meta:          meta,
		ctrlConn:      ctrlConn,
		tgtConn:       tgtConn,
		pldbgSch:      pldbgSch,
		funcOID:       funcOID,
		targetPID:     targetPID,
		isTableFn:     isTableFn,
		onNotice:      onNotice,
		onState:       onState,
		bodyOffset:    1,
		activeBodyBPs: make(map[int]bool),
		targetDone:    make(chan struct{}),
		state: DebugState{
			DebugID:        debugID,
			SessionID:      req.SessionID,
			Status:         StatusStarting,
			Mode:           "native",
			Backend:        "pldbgapi",
			GeneratedSQL:   callSQL,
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

func (a *pgPldbgAdapter) fn(name string) string {
	return fmt.Sprintf(`"%s".%s`, strings.ReplaceAll(a.pldbgSch, `"`, `""`), name)
}

func (a *pgPldbgAdapter) Start(ctx context.Context) (DebugState, error) {
	// 1. 创建调试监听器
	lRows, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf("SELECT %s()::text", a.fn("pldbg_create_listener")))
	if err != nil || len(lRows) == 0 {
		return a.failAndCleanup(asDbErr(err)), err
	}
	a.dbgSessID = atoiSafe(lRows[0][0])

	// 2. 在目标函数入口设置仅拦截 targetPID 的全局断点（linenumber=-1）
	if _, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
		"SELECT %s(%d, %s::oid, -1, %d)",
		a.fn("pldbg_set_global_breakpoint"), a.dbgSessID, escSingle(a.funcOID), a.targetPID,
	)); err != nil {
		return a.failAndCleanup(asDbErr(err)), err
	}

	// 3. 在后台 goroutine 启动 Target 调用
	go a.runTarget()

	// 4. 在 Controller 阻塞等待目标命中入口（若 Target 提前报错退出，runTarget 会自动 Cancel ctrlConn 解除阻塞）
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, waitErr := queryStrings(waitCtx, a.ctrlConn, fmt.Sprintf("SELECT %s(%d)", a.fn("pldbg_wait_for_target"), a.dbgSessID))
	if waitErr != nil {
		// 等待目标 goroutine 收尾（很可能是目标函数参数错误或未进入 PL/pgSQL 体）
		select {
		case <-a.targetDone:
		case <-time.After(3 * time.Second):
		}
		return a.finalizeTargetOutcome(), nil
	}

	// 5. 获取 pldbg 视角的函数体源码，精准计算 body -> 编辑器行号偏移
	if srcRows, sErr := queryStrings(ctx, a.ctrlConn, fmt.Sprintf("SELECT %s(%d, %s::oid)", a.fn("pldbg_get_source"), a.dbgSessID, escSingle(a.funcOID))); sErr == nil && len(srcRows) > 0 {
		a.bodyOffset = computePGBodyOffset(a.req.Source, srcRows[0][0])
	} else {
		a.bodyOffset = computePGBodyOffset(a.req.Source, "")
	}
	a.mu.Lock()
	a.state.BodyLineOffset = a.bodyOffset
	a.mu.Unlock()

	// 6. 读取当前入口停住的位置、栈帧与变量
	if err := a.refreshPausedState(ctx); err != nil {
		return a.finalizeTargetOutcome(), nil
	}

	// 7. 同步用户初始断点；若用户设置了具体断点且当前入口行不在断点列表里，则直接 Continue 到第一个命中的断点！
	if len(a.req.Breakpoints) > 0 {
		_, _ = a.SetBreakpoints(ctx, a.req.Breakpoints)
		a.mu.Lock()
		curLine := a.state.CurrentLine
		bps := append([]int(nil), a.state.Breakpoints...)
		a.mu.Unlock()

		atBP := false
		for _, b := range bps {
			if b == curLine {
				atBP = true
				break
			}
		}
		if !atBP {
			return a.Step(ctx, ActionContinue)
		}
	}

	return a.State(), nil
}

func (a *pgPldbgAdapter) runTarget() {
	defer close(a.targetDone)

	if nc, ok := a.tgtConn.(driver.NoticeConn); ok {
		nc.SetNoticeHandler(func(n driver.ServerNotice) {
			a.mu.Lock()
			a.state.Notices = append(a.state.Notices, n)
			a.mu.Unlock()
			if a.onNotice != nil {
				a.onNotice(n)
			}
		})
		defer nc.SetNoticeHandler(nil)
	}

	tgtCtx := context.Background()
	managedTx := false
	if a.req.RollbackAfter {
		if _, err := a.tgtConn.ExecPlain(tgtCtx, "BEGIN"); err == nil {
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

	rs, err := queryOneResultSet(tgtCtx, a.tgtConn, a.state.GeneratedSQL, 500)
	if err != nil {
		a.mu.Lock()
		a.targetErr = asDbErr(err)
		a.mu.Unlock()
		// 若 Controller 仍在 wait_for_target，立即取消防死锁
		_ = a.ctrlConn.Cancel(context.Background())
		return
	}

	outputs := make([]routine.ParamOutput, 0)
	sets := make([]routine.ResultSetPayload, 0)
	if len(rs.Columns) > 0 {
		sets = append(sets, rs)
		if len(rs.Rows) > 0 && !a.isTableFn {
			if a.req.Kind == catalog.KindFunction && !hasOutParam(a.req.Params) && len(rs.Rows[0]) > 0 {
				outputs = append(outputs, routine.ParamOutput{
					Name:  "return_value",
					Mode:  "RETURN",
					Type:  a.req.ReturnType,
					Value: rs.Rows[0][0],
				})
			} else {
				for idx, col := range rs.Columns {
					if idx < len(rs.Rows[0]) {
						outputs = append(outputs, routine.ParamOutput{
							Name:  col.Name,
							Mode:  "OUT",
							Type:  col.NativeType,
							Value: rs.Rows[0][idx],
						})
					}
				}
			}
		}
	}

	a.mu.Lock()
	a.targetSets = sets
	a.targetOutputs = outputs
	a.mu.Unlock()
}

func (a *pgPldbgAdapter) Step(ctx context.Context, action StepAction) (DebugState, error) {
	a.mu.Lock()
	if a.closed || isTerminalStatus(a.state.Status) {
		st := a.cloneStateLocked()
		a.mu.Unlock()
		return st, nil
	}
	prevDepth := len(a.state.Frames)
	a.state.Status = StatusRunning
	a.mu.Unlock()

	var cmdSQL string
	switch action {
	case ActionStepInto:
		cmdSQL = fmt.Sprintf("SELECT func::text, linenumber::text, targetname FROM %s(%d)", a.fn("pldbg_step_into"), a.dbgSessID)
	case ActionStepOver:
		cmdSQL = fmt.Sprintf("SELECT func::text, linenumber::text, targetname FROM %s(%d)", a.fn("pldbg_step_over"), a.dbgSessID)
	case ActionStepOut:
		// 优先尝试 pldbg_step_out，若当前版本无此函数则优雅回退为循环 step_over 直到退出当前栈帧
		return a.stepOut(ctx, prevDepth)
	default:
		cmdSQL = fmt.Sprintf("SELECT func::text, linenumber::text, targetname FROM %s(%d)", a.fn("pldbg_continue"), a.dbgSessID)
	}

	// 部分国产 PG 发行版（如 KingbaseES V9R1 pldbgapi 1.3）在 Target 正常结束后，
	// Controller 的 pldbg_continue / pldbg_step_over 不会主动返回 (0,0,'') 而会持续阻塞；
	// 监听 targetDone，若 Target 已自然结束且短时间后 Controller 仍未返回，则安全取消 Controller 解除阻塞。
	stepDone := make(chan struct{})
	go func() {
		select {
		case <-stepDone:
			return
		case <-a.targetDone:
			select {
			case <-stepDone:
				return
			case <-time.After(150 * time.Millisecond):
				_ = a.ctrlConn.Cancel(context.Background())
			}
		}
	}()

	rows, err := queryStrings(ctx, a.ctrlConn, cmdSQL)
	close(stepDone)
	if err != nil || len(rows) == 0 || isPGTargetExited(rows[0]) {
		return a.waitTargetAndFinish(), nil
	}

	if err := a.refreshPausedState(ctx); err != nil {
		return a.waitTargetAndFinish(), nil
	}
	return a.State(), nil
}

func (a *pgPldbgAdapter) stepOut(ctx context.Context, prevDepth int) (DebugState, error) {
	rows, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf("SELECT func::text, linenumber::text, targetname FROM %s(%d)", a.fn("pldbg_step_out"), a.dbgSessID))
	if err == nil {
		if len(rows) == 0 || isPGTargetExited(rows[0]) {
			return a.waitTargetAndFinish(), nil
		}
		if rErr := a.refreshPausedState(ctx); rErr != nil {
			return a.waitTargetAndFinish(), nil
		}
		return a.State(), nil
	}
	// 兼容没有 pldbg_step_out 的版本：若在顶层则直接 Continue，否则循环 step_over 直到栈深缩小
	if prevDepth <= 1 {
		return a.Step(ctx, ActionContinue)
	}
	for guard := 0; guard < 2000; guard++ {
		r2, e2 := queryStrings(ctx, a.ctrlConn, fmt.Sprintf("SELECT func::text, linenumber::text, targetname FROM %s(%d)", a.fn("pldbg_step_over"), a.dbgSessID))
		if e2 != nil || len(r2) == 0 || isPGTargetExited(r2[0]) {
			return a.waitTargetAndFinish(), nil
		}
		if rErr := a.refreshPausedState(ctx); rErr != nil {
			return a.waitTargetAndFinish(), nil
		}
		a.mu.Lock()
		curDepth := len(a.state.Frames)
		a.mu.Unlock()
		if curDepth < prevDepth {
			return a.State(), nil
		}
	}
	return a.State(), nil
}

func (a *pgPldbgAdapter) SetBreakpoints(ctx context.Context, editorLines []int) ([]int, error) {
	editorLines = normalizeBreakpoints(editorLines)
	desiredBody := make(map[int]bool, len(editorLines))
	for _, edLine := range editorLines {
		bl := a.editorToBodyLine(edLine)
		if bl > 0 {
			desiredBody[bl] = true
		}
	}

	a.mu.Lock()
	existing := make(map[int]bool, len(a.activeBodyBPs))
	for k, v := range a.activeBodyBPs {
		existing[k] = v
	}
	a.mu.Unlock()

	// 删除不再需要的断点
	for bl := range existing {
		if !desiredBody[bl] {
			_, _ = queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
				"SELECT %s(%d, %s::oid, %d)",
				a.fn("pldbg_drop_breakpoint"), a.dbgSessID, escSingle(a.funcOID), bl,
			))
			delete(existing, bl)
		}
	}
	// 设置新增断点
	for bl := range desiredBody {
		if !existing[bl] {
			if _, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
				"SELECT %s(%d, %s::oid, %d)",
				a.fn("pldbg_set_breakpoint"), a.dbgSessID, escSingle(a.funcOID), bl,
			)); err == nil {
				existing[bl] = true
			}
		}
	}

	a.mu.Lock()
	a.activeBodyBPs = existing
	a.state.Breakpoints = editorLines
	a.mu.Unlock()
	return editorLines, nil
}

func (a *pgPldbgAdapter) SetVariable(ctx context.Context, name, value string) ([]Variable, error) {
	if strings.TrimSpace(name) == "" {
		return nil, core.NewError(core.CodeBadRequest, "缺少变量名", nil)
	}
	a.mu.Lock()
	line := 0
	for _, v := range a.state.Variables {
		if strings.EqualFold(v.Name, name) {
			line = v.Line
			break
		}
	}
	a.mu.Unlock()

	if _, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
		"SELECT %s(%d, '%s', %d, '%s')",
		a.fn("pldbg_deposit_value"), a.dbgSessID, escSingle(name), line, escSingle(value),
	)); err != nil {
		return nil, asDbErr(err)
	}
	if err := a.refreshPausedState(ctx); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Variable(nil), a.state.Variables...), nil
}

func (a *pgPldbgAdapter) refreshPausedState(ctx context.Context) error {
	// 1. 拉取调用栈：使用 SELECT * 按列序读取（标准 PG 首列名为 level，KingbaseES 为避让 Oracle LEVEL 关键字改名为 levels）
	sRows, err := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(
		"SELECT * FROM %s(%d)",
		a.fn("pldbg_get_stack"), a.dbgSessID,
	))
	if err != nil {
		return err
	}
	frames := make([]StackFrame, 0, len(sRows))
	for _, r := range sRows {
		if len(r) < 5 {
			continue
		}
		fOID := strings.TrimSpace(r[2])
		ln := atoiSafe(r[3])
		if fOID == a.funcOID && ln > 0 {
			ln = a.bodyToEditorLine(ln)
		}
		frames = append(frames, StackFrame{
			Level:      atoiSafe(r[0]),
			TargetName: r[1],
			FuncOID:    fOID,
			Line:       ln,
			Args:       r[4],
		})
	}

	// 2. 拉取局部变量与参数（关联 format_type 展示易读类型）
	vRows, _ := queryStrings(ctx, a.ctrlConn, fmt.Sprintf(`
		SELECT name,
		       COALESCE(varclass::text, 'L'),
		       linenumber::text,
		       isconst::text,
		       COALESCE(pg_catalog.format_type(dtype, NULL), dtype::text),
		       COALESCE(value, ''),
		       (value IS NULL)::text
		FROM %s(%d)
	`, a.fn("pldbg_get_variables"), a.dbgSessID))
	vars := make([]Variable, 0, len(vRows))
	for _, r := range vRows {
		if len(r) < 7 {
			continue
		}
		vars = append(vars, Variable{
			Name:    r[0],
			Class:   strings.TrimSpace(r[1]),
			Line:    atoiSafe(r[2]),
			IsConst: strings.EqualFold(r[3], "true") || r[3] == "t",
			Type:    r[4],
			Value:   r[5],
			IsNull:  strings.EqualFold(r[6], "true") || r[6] == "t",
		})
	}

	a.mu.Lock()
	a.state.Status = StatusPaused
	a.state.Frames = frames
	a.state.Variables = vars
	if len(frames) > 0 {
		a.state.CurrentLine = frames[0].Line
		a.state.CurrentTarget = frames[0].TargetName
	}
	a.mu.Unlock()
	return nil
}

func (a *pgPldbgAdapter) waitTargetAndFinish() DebugState {
	select {
	case <-a.targetDone:
	case <-time.After(10 * time.Second):
	}
	return a.finalizeTargetOutcome()
}

func (a *pgPldbgAdapter) finalizeTargetOutcome() DebugState {
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Frames = []StackFrame{}
	a.state.CurrentLine = 0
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

func (a *pgPldbgAdapter) failAndCleanup(dbErr *core.DbError) DebugState {
	a.closeConns()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Status = StatusError
	a.state.Error = dbErr
	return a.cloneStateLocked()
}

func (a *pgPldbgAdapter) State() DebugState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cloneStateLocked()
}

func (a *pgPldbgAdapter) Abort(ctx context.Context) DebugState {
	a.mu.Lock()
	alreadyClosed := a.closed
	dbgSess := a.dbgSessID
	a.mu.Unlock()

	if !alreadyClosed {
		abortCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if dbgSess > 0 {
			_, _ = queryStrings(abortCtx, a.ctrlConn, fmt.Sprintf("SELECT %s(%d)", a.fn("pldbg_abort_target"), dbgSess))
		}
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

func (a *pgPldbgAdapter) closeConns() {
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

func (a *pgPldbgAdapter) bodyToEditorLine(bodyLine int) int {
	if bodyLine <= 0 {
		return 0
	}
	return bodyLine + a.bodyOffset - 1
}

func (a *pgPldbgAdapter) editorToBodyLine(editorLine int) int {
	if editorLine <= 0 {
		return 0
	}
	bl := editorLine - a.bodyOffset + 1
	if bl < 1 {
		return 1
	}
	return bl
}

func (a *pgPldbgAdapter) cloneStateLocked() DebugState {
	cp := a.state
	cp.Breakpoints = append([]int(nil), a.state.Breakpoints...)
	cp.Frames = append([]StackFrame(nil), a.state.Frames...)
	cp.Variables = append([]Variable(nil), a.state.Variables...)
	cp.Outputs = append([]routine.ParamOutput(nil), a.state.Outputs...)
	cp.ResultSets = append([]routine.ResultSetPayload(nil), a.state.ResultSets...)
	cp.Notices = append([]driver.ServerNotice(nil), a.state.Notices...)
	return cp
}

func isPGTargetExited(row []string) bool {
	if len(row) < 2 {
		return true
	}
	funcOID := strings.TrimSpace(row[0])
	ln := atoiSafe(row[1])
	return funcOID == "" || funcOID == "0" || ln <= 0
}

func hasOutParam(params []routine.ParamInput) bool {
	for _, p := range params {
		m := strings.ToUpper(strings.TrimSpace(p.Mode))
		if m == "OUT" || m == "INOUT" {
			return true
		}
	}
	return false
}
