package debugger

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

// defaultSessionTimeout 防止调试会话被前端遗忘导致数据库会话长期悬挂（默认 15 分钟）
const defaultSessionTimeout = 15 * time.Minute

// debugAdapter 方言调试适配器统一接口
type debugAdapter interface {
	// Start 初始化并运行到首个断点/首行（或直接完成），返回初始状态快照
	Start(ctx context.Context) (DebugState, error)
	// Step 执行 continue / step_over / step_into / step_out 并返回最新状态快照
	Step(ctx context.Context, action StepAction) (DebugState, error)
	// SetBreakpoints 全量同步编辑器行号断点列表
	SetBreakpoints(ctx context.Context, lines []int) ([]int, error)
	// SetVariable 在暂停态修改局部变量值并返回更新后的变量快照
	SetVariable(ctx context.Context, name, value string) ([]Variable, error)
	// State 返回最新状态快照
	State() DebugState
	// Abort 强制中止调试并立即清理双物理连接与任何临时对象
	Abort(ctx context.Context) DebugState
}

// EventSink 调试事件订阅器（用于 WS 广播或单测断言）
type EventSink struct {
	OnState  func(state DebugState)
	OnOutput func(ev DebugOutputEvent)
}

type managedSession struct {
	id            string
	sessionID     string
	ownerClientID string
	adapter       debugAdapter
	lastActive    time.Time
	mu            sync.Mutex
}

// Service 统一存储过程/函数调试器服务（管理双连接生命周期、防悬挂回收与方言分派）
type Service struct {
	sessions *session.Manager

	mu       sync.RWMutex
	active   map[string]*managedSession
	subMu    sync.RWMutex
	sinks    map[string]EventSink
	timeout  time.Duration
}

// NewService 构造调试器服务
func NewService(sessions *session.Manager) *Service {
	return &Service{
		sessions: sessions,
		active:   make(map[string]*managedSession),
		sinks:    make(map[string]EventSink),
		timeout:  defaultSessionTimeout,
	}
}

// Subscribe 注册全局调试事件监听（返回取消订阅函数）
func (s *Service) Subscribe(sink EventSink) func() {
	id := uuid.NewString()
	s.subMu.Lock()
	s.sinks[id] = sink
	s.subMu.Unlock()
	return func() {
		s.subMu.Lock()
		delete(s.sinks, id)
		s.subMu.Unlock()
	}
}

func (s *Service) emitState(st DebugState) {
	s.subMu.RLock()
	fns := make([]func(DebugState), 0, len(s.sinks))
	for _, sk := range s.sinks {
		if sk.OnState != nil {
			fns = append(fns, sk.OnState)
		}
	}
	s.subMu.RUnlock()
	for _, fn := range fns {
		fn(st)
	}
}

func (s *Service) emitOutput(debugID string, n driver.ServerNotice) {
	ev := DebugOutputEvent{DebugID: debugID, Notice: n}
	s.subMu.RLock()
	fns := make([]func(DebugOutputEvent), 0, len(s.sinks))
	for _, sk := range s.sinks {
		if sk.OnOutput != nil {
			fns = append(fns, sk.OnOutput)
		}
	}
	s.subMu.RUnlock()
	for _, fn := range fns {
		fn(ev)
	}
}

// StartSweeper 启动后台空闲调试会话自动回收，彻底杜绝数据库锁与会话泄漏
func (s *Service) StartSweeper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				s.CloseAll(context.Background())
				return
			case <-ticker.C:
				s.sweepExpired(context.Background())
			}
		}
	}()
}

// Probe 探测指定会话的数据库调试器支持程度、服务端插件/权限就绪度与配置指引
func (s *Service) Probe(ctx context.Context, sessionID, schema, name string, kind string) (ProbeResult, error) {
	if sessionID == "" {
		return ProbeResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id", nil)
	}
	var out ProbeResult
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		switch meta.Dialect.Family() {
		case core.FamilyPGLike:
			out = probePGDebugger(ctx, conn, meta.Dialect, meta.ServerVersion)
		case core.FamilyOracleLike:
			out = probeOracleDMDebugger(ctx, conn, meta.Dialect, schema, name, kind)
		case core.FamilyMySQLLike:
			out = probeMySQLDebugger(ctx, conn, meta.Dialect, meta.ServerVersion)
		case core.FamilyTSQL:
			out = ProbeResult{
				Supported: false,
				Mode:      "none",
				Ready:     false,
				Backend:   "none",
				Message:   "SQL Server 官方自 SSMS 18 起已移除 T-SQL 远程断点调试协议，建议使用「沙箱回滚试跑 + PRINT 实时日志输出」进行排查。",
			}
		default:
			out = ProbeResult{
				Supported: false,
				Mode:      "none",
				Ready:     false,
				Backend:   "none",
				Message:   fmt.Sprintf("当前方言 %s 不支持存储过程断点调试。", meta.Dialect),
			}
		}
		return nil
	})
	return out, err
}

// Start 创建并启动一个新的双连接调试会话
func (s *Service) Start(ctx context.Context, req StartRequest) (DebugState, error) {
	if req.SessionID == "" || req.Name == "" {
		return DebugState{}, core.NewError(core.CodeBadRequest, "启动调试缺少 session_id 或对象名称", nil)
	}

	meta, ok := s.sessions.GetSummary(req.SessionID)
	if !ok {
		return DebugState{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}

	debugID := "dbg-" + uuid.NewString()[:12]
	req.Breakpoints = normalizeBreakpoints(req.Breakpoints)

	onNotice := func(n driver.ServerNotice) {
		s.emitOutput(debugID, n)
	}
	onState := func(st DebugState) {
		s.emitState(st)
	}

	var (
		adapter debugAdapter
		err     error
	)
	switch meta.Dialect.Family() {
	case core.FamilyPGLike:
		adapter, err = newPGPldbgAdapter(ctx, s.sessions, debugID, req, meta, onNotice, onState)
	case core.FamilyOracleLike:
		adapter, err = newOracleDBMSAdapter(ctx, s.sessions, debugID, req, meta, onNotice, onState)
	case core.FamilyMySQLLike:
		if meta.Dialect == core.DialectTiDB {
			return DebugState{}, core.NewError(core.CodeUnsupported, "TiDB 不支持存储过程调试", nil)
		}
		if !req.AllowInstrumented {
			return DebugState{}, core.NewError(core.CodeBadRequest,
				"MySQL 内核无原生断点协议，启用沙箱插桩单步模式需显式确认（allow_instrumented=true）", nil)
		}
		adapter, err = newMySQLTraceAdapter(ctx, s.sessions, debugID, req, meta, onNotice, onState)
	default:
		return DebugState{}, core.NewError(core.CodeUnsupported,
			fmt.Sprintf("方言 %s 不支持断点调试，请使用参数化试跑与实时日志面板", meta.Dialect), nil)
	}
	if err != nil {
		return DebugState{}, err
	}

	ms := &managedSession{
		id:            debugID,
		sessionID:     req.SessionID,
		ownerClientID: req.OwnerClientID,
		adapter:       adapter,
		lastActive:    time.Now(),
	}
	s.mu.Lock()
	s.active[debugID] = ms
	s.mu.Unlock()

	st, startErr := adapter.Start(ctx)
	if startErr != nil {
		_ = adapter.Abort(context.Background())
		s.removeSession(debugID)
		return st, startErr
	}

	s.emitState(st)
	if isTerminalStatus(st.Status) {
		s.removeSession(debugID)
	}
	return st, nil
}

// Step 推进暂停中的调试会话（continue / step_over / step_into / step_out）
func (s *Service) Step(ctx context.Context, debugID string, action StepAction) (DebugState, error) {
	ms, err := s.get(debugID)
	if err != nil {
		return DebugState{}, err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.lastActive = time.Now()

	st, stepErr := ms.adapter.Step(ctx, action)
	if stepErr != nil {
		return st, stepErr
	}
	s.emitState(st)
	if isTerminalStatus(st.Status) {
		s.removeSession(debugID)
	}
	return st, nil
}

// SetBreakpoints 动态更新活跃调试会话的行断点列表
func (s *Service) SetBreakpoints(ctx context.Context, debugID string, lines []int) ([]int, error) {
	ms, err := s.get(debugID)
	if err != nil {
		return nil, err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.lastActive = time.Now()
	return ms.adapter.SetBreakpoints(ctx, normalizeBreakpoints(lines))
}

// SetVariable 在暂停态修改指定局部变量值
func (s *Service) SetVariable(ctx context.Context, debugID, name, value string) ([]Variable, error) {
	ms, err := s.get(debugID)
	if err != nil {
		return nil, err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.lastActive = time.Now()
	vars, err := ms.adapter.SetVariable(ctx, name, value)
	if err == nil {
		s.emitState(ms.adapter.State())
	}
	return vars, err
}

// GetState 查询调试会话当前快照
func (s *Service) GetState(debugID string) (DebugState, error) {
	ms, err := s.get(debugID)
	if err != nil {
		return DebugState{}, err
	}
	return ms.adapter.State(), nil
}

// Stop 中止指定调试会话并释放双物理连接与临时资源
func (s *Service) Stop(ctx context.Context, debugID string) (DebugState, error) {
	ms, err := s.get(debugID)
	if err != nil {
		return DebugState{}, err
	}
	s.removeSession(debugID)
	st := ms.adapter.Abort(ctx)
	s.emitState(st)
	return st, nil
}

// OnClientDisconnect WS 客户端断开时自动中止其名下全部调试会话，严防数据库锁悬挂
func (s *Service) OnClientDisconnect(ctx context.Context, clientID string) int {
	if clientID == "" {
		return 0
	}
	var targets []*managedSession
	s.mu.Lock()
	for id, ms := range s.active {
		if ms.ownerClientID == clientID {
			targets = append(targets, ms)
			delete(s.active, id)
		}
	}
	s.mu.Unlock()

	for _, ms := range targets {
		st := ms.adapter.Abort(ctx)
		s.emitState(st)
	}
	return len(targets)
}

// CloseAll 进程退出时回收所有调试会话
func (s *Service) CloseAll(ctx context.Context) {
	s.mu.Lock()
	all := make([]*managedSession, 0, len(s.active))
	for id, ms := range s.active {
		all = append(all, ms)
		delete(s.active, id)
	}
	s.mu.Unlock()
	for _, ms := range all {
		_ = ms.adapter.Abort(ctx)
	}
}

func (s *Service) sweepExpired(ctx context.Context) {
	cutoff := time.Now().Add(-s.timeout)
	var expired []*managedSession
	s.mu.Lock()
	for id, ms := range s.active {
		if ms.lastActive.Before(cutoff) {
			expired = append(expired, ms)
			delete(s.active, id)
		}
	}
	s.mu.Unlock()
	for _, ms := range expired {
		st := ms.adapter.Abort(ctx)
		s.emitState(st)
	}
}

func (s *Service) get(debugID string) (*managedSession, error) {
	s.mu.RLock()
	ms, ok := s.active[debugID]
	s.mu.RUnlock()
	if !ok {
		return nil, core.NewError(core.CodeNotFound, "调试会话不存在或已结束: "+debugID, nil)
	}
	return ms, nil
}

func (s *Service) removeSession(debugID string) {
	s.mu.Lock()
	delete(s.active, debugID)
	s.mu.Unlock()
}

func isTerminalStatus(st DebugStatus) bool {
	return st == StatusFinished || st == StatusAborted || st == StatusError
}

func normalizeBreakpoints(lines []int) []int {
	if len(lines) == 0 {
		return []int{}
	}
	seen := make(map[int]struct{}, len(lines))
	out := make([]int, 0, len(lines))
	for _, ln := range lines {
		if ln <= 0 {
			continue
		}
		if _, ok := seen[ln]; !ok {
			seen[ln] = struct{}{}
			out = append(out, ln)
		}
	}
	sort.Ints(out)
	return out
}
