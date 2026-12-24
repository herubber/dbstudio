import { buildWebSocketURL } from './basePath';

export interface WSEnvelope<T = unknown> {
  type: string;
  id?: string;
  ts: number;
  payload?: T;
}

export type WSStatus = 'connecting' | 'open' | 'closed';

type StatusListener = (status: WSStatus) => void;
type MessageListener = (env: WSEnvelope) => void;

/**
 * 单一实时流 WebSocket 客户端：指数退避自动重连 + 握手 + 心跳延迟探测
 */
export class StreamWSClient {
  private ws: WebSocket | null = null;
  private status: WSStatus = 'closed';
  private clientID: string | null = null;
  private reconnectDelay = 1000;
  private timer: number | null = null;
  private lastMessageAt = 0;
  private disposed = false;
  private paused = false;
  private statusListeners = new Set<StatusListener>();
  private messageListeners = new Set<MessageListener>();

  public getClientID(): string | null {
    return this.clientID;
  }

  public getLastMessageAt(): number {
    return this.lastMessageAt;
  }

  public isOpen(): boolean {
    return Boolean(this.ws && this.ws.readyState === WebSocket.OPEN);
  }

  /** 暂停 WS 连接与自动重连（用于未通过单密码验证或主动锁屏时） */
  public pause(): void {
    this.paused = true;
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    if (this.ws) {
      try {
        this.ws.close();
      } catch {
        // 忽略关闭异常
      }
      this.ws = null;
    }
    this.clientID = null;
    this.setStatus('closed');
  }

  /** 解除暂停并立即建立实时连接（用于单密码登录成功后恢复） */
  public resume(): void {
    this.paused = false;
    this.reconnectDelay = 1000;
    this.connect();
  }

  /** 主动关闭当前可能已僵死的底层连接并立即重连（用于心跳超时或切回前台唤醒） */
  public forceReconnect(): void {
    if (this.disposed || this.paused) return;
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    this.reconnectDelay = 1000;
    if (this.ws) {
      try {
        this.ws.close();
      } catch {
        // 忽略关闭异常
      }
      this.ws = null;
    }
    this.clientID = null;
    this.connect();
  }

  public connect(): void {
    if (this.disposed || this.paused) return;
    if (this.ws && (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)) {
      return;
    }
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    this.setStatus('connecting');
    const url = buildWebSocketURL('/ws/v1');
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.reconnectDelay = 1000;
      this.lastMessageAt = Date.now();
      this.setStatus('open');
      this.send('system.hello', { protocol_version: 1, client: 'web' }, 'hello-1');
    };

    ws.onmessage = (ev) => {
      this.lastMessageAt = Date.now();
      try {
        const parsed = JSON.parse(String(ev.data)) as WSEnvelope;
        if (parsed.type === 'system.hello.ok') {
          const ack = parsed.payload as { client_id?: string } | undefined;
          if (ack?.client_id) {
            this.clientID = ack.client_id;
          }
        }
        this.messageListeners.forEach((fn) => fn(parsed));
      } catch {
        // 忽略非 JSON 帧
      }
    };

    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.clientID = null;
      this.setStatus('closed');
      if (!this.disposed && !this.paused) {
        this.scheduleReconnect();
      }
    };

    ws.onerror = () => {
      ws.close();
    };
  }

  public send(type: string, payload?: unknown, id?: string): boolean {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    const env: WSEnvelope = {
      type,
      id,
      ts: Date.now(),
      payload,
    };
    this.ws.send(JSON.stringify(env));
    return true;
  }

  public onStatus(fn: StatusListener): () => void {
    this.statusListeners.add(fn);
    fn(this.status);
    return () => this.statusListeners.delete(fn);
  }

  public onMessage(fn: MessageListener): () => void {
    this.messageListeners.add(fn);
    return () => this.messageListeners.delete(fn);
  }

  public dispose(): void {
    this.disposed = true;
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    this.ws?.close();
    this.ws = null;
  }

  private setStatus(next: WSStatus): void {
    this.status = next;
    this.statusListeners.forEach((fn) => fn(next));
  }

  private scheduleReconnect(): void {
    if (this.timer !== null) return;
    const delay = this.reconnectDelay;
    this.reconnectDelay = Math.min(this.reconnectDelay * 2, 30000);
    this.timer = window.setTimeout(() => {
      this.timer = null;
      this.connect();
    }, delay);
  }
}

export const streamWS = new StreamWSClient();
