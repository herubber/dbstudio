package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/storage"
)

// WSProtocolVersion WebSocket 流式协议版本
const WSProtocolVersion = 1

// WSEnvelope WebSocket 统一消息信封（契约见 docs/01-接口契约与协议规范.md）
type WSEnvelope struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	TS      int64           `json:"ts"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// WSHelloPayload 握手请求体
type WSHelloPayload struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client,omitempty"`
}

// WSHelloAck 握手成功响应体
type WSHelloAck struct {
	ProtocolVersion int            `json:"protocol_version"`
	ClientID        string         `json:"client_id"`
	Server          core.BuildInfo `json:"server"`
}

// WSPongPayload 心跳响应体
type WSPongPayload struct {
	ClientTS int64 `json:"client_ts,omitempty"`
	ServerTS int64 `json:"server_ts"`
}

type wsHubClient struct {
	userID  string
	isAdmin bool
	send    func(msgType, id string, payload any)
}

// wsBroadcastHub 轻量 WS 全局事件广播中心（支持按多账号身份与私有连接可见性定向推送，防止越权可见）
type wsBroadcastHub struct {
	mu              sync.RWMutex
	clients         map[string]wsHubClient
	connOwnerLookup func(connID string) (isPrivate bool, ownerUserID string)
}

func newWSBroadcastHub() *wsBroadcastHub {
	return &wsBroadcastHub{clients: make(map[string]wsHubClient)}
}

func (h *wsBroadcastHub) register(clientID, userID string, isAdmin bool, send func(msgType, id string, payload any)) {
	h.mu.Lock()
	h.clients[clientID] = wsHubClient{userID: userID, isAdmin: isAdmin, send: send}
	h.mu.Unlock()
}

func (h *wsBroadcastHub) unregister(clientID string) {
	h.mu.Lock()
	delete(h.clients, clientID)
	h.mu.Unlock()
}

func (h *wsBroadcastHub) broadcast(msgType string, payload any) {
	h.mu.RLock()
	fns := make([]func(msgType, id string, payload any), 0, len(h.clients))
	for _, cl := range h.clients {
		fns = append(fns, cl.send)
	}
	h.mu.RUnlock()
	for _, fn := range fns {
		fn(msgType, "", payload)
	}
}

// broadcastJob 按任务归属定向推送：管理员接收全员任务，普通成员仅接收本人任务
func (h *wsBroadcastHub) broadcastJob(rec job.Record) {
	h.mu.RLock()
	fns := make([]func(msgType, id string, payload any), 0, len(h.clients))
	for _, cl := range h.clients {
		if cl.isAdmin || rec.OwnerUserID == "" || cl.userID == rec.OwnerUserID {
			fns = append(fns, cl.send)
		}
	}
	h.mu.RUnlock()
	for _, fn := range fns {
		fn("job.update", "", rec)
	}
}

// ERUpdatedWSEvent ER 图创建/修改/删除/回滚/场景更新后的 WebSocket 实时刷新载荷
type ERUpdatedWSEvent struct {
	Action      string `json:"action"`          // created | updated | deleted | rolled_back
	Scope       string `json:"scope,omitempty"` // canvas(默认) | scenarios | all
	DiagramID   string `json:"diagram_id"`
	Name        string `json:"name,omitempty"`
	ConnID      string `json:"conn_id,omitempty"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
	ConnPrivate bool   `json:"-"` // 内部隐私过滤标记：若绑定的是个人 private 连接，仅推送给拥有者本人
}

// broadcastERChanged 按多账号归属与连接可见性定向推送 ER 图刷新事件（保护私有草稿图与私有连接关联图不泄漏给其他成员）
func (h *wsBroadcastHub) broadcastERChanged(ev ERUpdatedWSEvent) {
	isPriv := ev.ConnPrivate
	privOwner := ev.OwnerUserID
	if ev.ConnID != "" && !isPriv && h.connOwnerLookup != nil {
		if p, owner := h.connOwnerLookup(ev.ConnID); p {
			isPriv = true
			if owner != "" {
				privOwner = owner
			}
		}
	}

	h.mu.RLock()
	fns := make([]func(msgType, id string, payload any), 0, len(h.clients))
	for _, cl := range h.clients {
		var allow bool
		if isPriv {
			allow = privOwner != "" && cl.userID == privOwner
		} else if ev.ConnID != "" {
			allow = true
		} else {
			allow = cl.isAdmin || ev.OwnerUserID == "" || cl.userID == ev.OwnerUserID
		}
		if allow {
			fns = append(fns, cl.send)
		}
	}
	h.mu.RUnlock()
	for _, fn := range fns {
		fn("er.updated", "", ev)
	}
}

// isAllowedWSOrigin 同源 Origin 校验（封堵跨站 WebSocket 劫持 CSWSH；兼容反代 X-Forwarded-Host 与本地开发代理）
func isAllowedWSOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// CLI / 非浏览器客户端无 Origin 头，放行
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	origHost := strings.ToLower(u.Host)
	origHostname := strings.ToLower(u.Hostname())

	// 比对请求 Host 与反代透传的 X-Forwarded-Host
	candidates := []string{r.Host}
	if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
		if idx := strings.IndexByte(xfh, ','); idx >= 0 {
			xfh = xfh[:idx]
		}
		candidates = append(candidates, strings.TrimSpace(xfh))
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if strings.EqualFold(origHost, cand) {
			return true
		}
		candHost := cand
		if h, _, splitErr := net.SplitHostPort(cand); splitErr == nil {
			candHost = h
		}
		// 仅本机环回开发模式（如 Vite 5173 -> 8520）允许同环回不同端口
		if isLoopbackHostname(origHostname) && isLoopbackHostname(strings.ToLower(candHost)) {
			return true
		}
	}
	return false
}

func isLoopbackHostname(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "[::1]"
}

// handleWS 处理 /ws/v1 实时流连接，负责同源校验、握手、心跳与后续流式订阅分发
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !isAllowedWSOrigin(r) {
		slog.Warn("拦截跨站 WebSocket 握手请求", "origin", r.Header.Get("Origin"), "host", r.Host)
		http.Error(w, "Forbidden Origin", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// 上方已执行严格同源与反代 X-Forwarded-Host 校验，此处关闭库内重复校验避免与反代端口不匹配
		InsecureSkipVerify: true,
	})
	if err != nil {
		slog.Warn("WS 升级失败", "error", err)
		return
	}
	defer func() {
		_ = conn.CloseNow()
	}()

	conn.SetReadLimit(16 << 20) // 单帧上限 16 MiB
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	clientID := "ws-" + uuid.NewString()
	defer func() {
		if s.debugger != nil {
			if aborted := s.debugger.OnClientDisconnect(context.Background(), clientID); aborted > 0 {
				slog.Info("WS 断开已自动中止活跃调试会话", "client_id", clientID, "aborted", aborted)
			}
		}
		if s.sessions != nil {
			closed, orphaned := s.sessions.OnClientDisconnect(context.Background(), clientID)
			if closed > 0 || orphaned > 0 {
				slog.Info("WS 断开会话分流清理完成", "client_id", clientID, "ephemeral_closed", closed, "orphaned", orphaned)
			}
		}
	}()

	// 单写 goroutine 串行化发送帧，消除并发写冲突
	outCh := make(chan WSEnvelope, 128)
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for {
			select {
			case <-ctx.Done():
				return
			case env, ok := <-outCh:
				if !ok {
					return
				}
				data, marshalErr := json.Marshal(env)
				if marshalErr != nil {
					slog.Warn("WS 消息编码失败", "type", env.Type, "error", marshalErr)
					continue
				}
				writeCtx, writeCancel := context.WithTimeout(ctx, 15*time.Second)
				err := conn.Write(writeCtx, websocket.MessageText, data)
				writeCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	send := func(msgType, id string, payload any) {
		var raw json.RawMessage
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				slog.Warn("WS 载荷序列化失败", "type", msgType, "error", err)
				return
			}
			raw = b
		}
		env := WSEnvelope{
			Type:    msgType,
			ID:      id,
			TS:      time.Now().UnixMilli(),
			Payload: raw,
		}
		select {
		case outCh <- env:
		case <-ctx.Done():
		}
	}

	principal := principalFromContext(r.Context())
	if s.wsHub != nil {
		s.wsHub.register(clientID, principal.UserID, principal.IsAdmin(), send)
		defer s.wsHub.unregister(clientID)
	}

	// 服务端 RFC 6455 协议级心跳（每 30s）：由浏览器底层网络栈直接回 Pong，
	// 即使标签页在后台被浏览器节流 JS 定时器，也能持续保活穿透 Nginx/反代 60s 空闲超时。
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pingCtx, pingCancel := context.WithTimeout(ctx, 15*time.Second)
				err := conn.Ping(pingCtx)
				pingCancel()
				if err != nil {
					slog.Info("WS 服务端协议心跳超时，主动回收死链", "client_id", clientID, "error", err)
					cancel()
					return
				}
			}
		}
	}()

	for {
		msgType, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if msgType != websocket.MessageText {
			continue
		}
		var req WSEnvelope
		if err := json.Unmarshal(data, &req); err != nil {
			send("system.error", "", core.NewError(core.CodeBadRequest, "无效的 WS JSON 信封", err))
			continue
		}

		// 每条消息独立 goroutine 分发，防单条慢消息阻塞主接收循环
		go s.dispatchWSMessage(ctx, clientID, req, send)
	}

	cancel()
	<-writeDone
}

func (s *Server) dispatchWSMessage(ctx context.Context, clientID string, req WSEnvelope, send func(msgType, id string, payload any)) {
	switch req.Type {
	case "system.hello":
		var hello WSHelloPayload
		if len(req.Payload) > 0 {
			_ = json.Unmarshal(req.Payload, &hello)
		}
		if hello.ProtocolVersion != 0 && hello.ProtocolVersion != WSProtocolVersion {
			send("system.error", req.ID, core.NewError(
				core.CodeBadRequest,
				"WS 协议版本不匹配",
				nil,
			))
			return
		}
		send("system.hello.ok", req.ID, WSHelloAck{
			ProtocolVersion: WSProtocolVersion,
			ClientID:        clientID,
			Server:          core.GetBuildInfo(),
		})

	case "system.ping":
		send("system.pong", req.ID, WSPongPayload{
			ClientTS: req.TS,
			ServerTS: time.Now().UnixMilli(),
		})

	case "query.start":
		s.handleWSQueryStart(ctx, req, send)

	case "query.cancel":
		s.handleWSQueryCancel(ctx, req, send)

	default:
		send("system.error", req.ID, core.NewError(
			core.CodeBadRequest,
			"未知 WS 消息类型: "+req.Type,
			nil,
		))
	}
}

type wsQuerySink struct {
	server    *Server
	sessionID string
	principal auth.Principal
	send      func(msgType, id string, payload any)
}

func (w wsQuerySink) recordHistory(summary query.ExecSummary) {
	if w.server == nil || w.server.store == nil || summary.SQL == "" {
		return
	}
	var connID, connName, dialectStr, dbName string
	if w.server.sessions != nil {
		for _, snap := range w.server.sessions.ListSessions() {
			if snap.SessionID == w.sessionID {
				connID = snap.ConnID
				dialectStr = string(snap.Dialect)
				dbName = snap.Database
				break
			}
		}
	}
	if connID != "" {
		if profile, err := w.server.store.GetConnection(context.Background(), connID); err == nil {
			connName = profile.Name
		}
	}
	rowsCount := summary.RowsFetched
	if !summary.HasResult {
		rowsCount = summary.AffectedRows
	}
	_ = w.server.store.AppendSQLHistory(context.Background(), storage.SQLHistoryEntry{
		ConnID:        connID,
		ConnName:      connName,
		Dialect:       dialectStr,
		Database:      dbName,
		SQL:           summary.SQL,
		Status:        summary.Status,
		DurationMs:    summary.TotalMs,
		RowsAffected:  rowsCount,
		ErrorMessage:  summary.ErrorMessage,
		OwnerUserID:   w.principal.UserID,
		OwnerUsername: w.principal.Username,
	})
}

func (w wsQuerySink) OnMeta(queryID string, cols []driver.ColumnMeta, queryMs int64) {
	w.send("query.meta", "", map[string]any{
		"query_id": queryID,
		"columns":  cols,
		"query_ms": queryMs,
	})
}

func (w wsQuerySink) OnChunk(queryID string, rows [][]any, totalFetched int64) {
	w.send("query.chunk", "", map[string]any{
		"query_id":      queryID,
		"rows":          rows,
		"total_fetched": totalFetched,
	})
}

func (w wsQuerySink) OnDone(summary query.ExecSummary) {
	w.send("query.done", "", summary)
	if summary.TxChanged && summary.Tx != nil {
		w.send("session.tx_changed", "", map[string]any{
			"session_id": w.sessionID,
			"tx":         summary.Tx,
		})
	}
	go w.recordHistory(summary)
}

func (w wsQuerySink) OnError(queryID string, err *core.DbError) {
	w.send("query.error", "", map[string]any{
		"query_id": queryID,
		"error":    err,
	})
}

func (s *Server) handleWSQueryStart(ctx context.Context, req WSEnvelope, send func(msgType, id string, payload any)) {
	if s.runner == nil {
		send("system.error", req.ID, core.NewError(core.CodeInternal, "查询执行器未初始化", nil))
		return
	}
	var payload query.StreamRequest
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		send("system.error", req.ID, core.NewError(core.CodeBadRequest, "无效的 query.start 参数", err))
		return
	}
	if payload.SessionID == "" || payload.SQL == "" {
		send("system.error", req.ID, core.NewError(core.CodeBadRequest, "query.start 缺少 session_id 或 sql", nil))
		return
	}
	if payload.QueryID == "" {
		payload.QueryID = "q-" + uuid.NewString()
	}

	// 严格遵循契约：所有请求型 WS 消息先回 ok 确认 query_id，再异步持续推送流式事件
	send("query.start.ok", req.ID, map[string]any{
		"query_id": payload.QueryID,
	})

	s.runner.ExecuteStream(ctx, payload, wsQuerySink{
		server:    s,
		sessionID: payload.SessionID,
		principal: principalFromContext(ctx),
		send:      send,
	})
}

func (s *Server) handleWSQueryCancel(ctx context.Context, req WSEnvelope, send func(msgType, id string, payload any)) {
	if s.runner == nil {
		send("system.error", req.ID, core.NewError(core.CodeInternal, "查询执行器未初始化", nil))
		return
	}
	var payload struct {
		QueryID string `json:"query_id"`
	}
	if err := json.Unmarshal(req.Payload, &payload); err != nil || payload.QueryID == "" {
		send("system.error", req.ID, core.NewError(core.CodeBadRequest, "query.cancel 缺少 query_id", err))
		return
	}
	cancelled := s.runner.CancelQuery(ctx, payload.QueryID)
	send("query.cancel.ok", req.ID, map[string]any{
		"query_id":  payload.QueryID,
		"cancelled": cancelled,
	})
}
