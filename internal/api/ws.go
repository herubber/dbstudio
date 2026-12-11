package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"dbstudio/internal/core"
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

// handleWS 处理 /ws/v1 实时流连接，负责握手、心跳与后续流式订阅分发
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// 允许本地 Vite 开发代理及任意反代子路径升级连接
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

func (s *Server) dispatchWSMessage(_ context.Context, clientID string, req WSEnvelope, send func(msgType, id string, payload any)) {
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

	default:
		send("system.error", req.ID, core.NewError(
			core.CodeBadRequest,
			"未知 WS 消息类型: "+req.Type,
			nil,
		))
	}
}
