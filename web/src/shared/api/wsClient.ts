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
  private disposed = false;
  private statusListeners = new Set<StatusListener>();
  private messageListeners = new Set<MessageListener>();

  public getClientID(): string | null {
    return this.clientID;
  }

  public connect(): void {
    if (this.disposed) return;
    if (this.ws && (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)) {
      return;
    }
    this.setStatus('connecting');
    const url = buildWebSocketURL('/ws/v1');
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.reconnectDelay = 1000;
      this.setStatus('open');
      this.send('system.hello', { protocol_version: 1, client: 'web' }, 'hello-1');
    };

    ws.onmessage = (ev) => {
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
      this.ws = null;
      this.clientID = null;
      this.setStatus('closed');
      if (!this.disposed) {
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
