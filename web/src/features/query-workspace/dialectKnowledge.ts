import { apiClient } from '@/shared/api/client';
import type { components } from '@/shared/api/schema';

export type EvaluatedDialectPack = components['schemas']['EvaluatedDialectPack'];
export type EvaluatedFunctionDoc = components['schemas']['EvaluatedFunctionDoc'];
export type FuncOverload = components['schemas']['FuncOverload'];
export type FuncParamDoc = components['schemas']['FuncParamDoc'];
export type DialectSnippet = components['schemas']['DialectSnippet'];
export type EditorContextSnapshot = components['schemas']['EditorContextSnapshot'];
export type HoverResponse = components['schemas']['HoverResponse'];
export type DiagnosticItem = components['schemas']['DiagnosticItem'];
export type CompletionItemDTO = components['schemas']['CompletionItem'];

const utf8Encoder = new TextEncoder();

/** JS UTF-16 偏移 -> UTF-8 字节偏移（兼容中文注释/标识符） */
export function utf16ToUtf8Bytes(text: string, utf16Pos: number): number {
  return utf8Encoder.encode(text.slice(0, Math.max(0, Math.min(text.length, utf16Pos)))).length;
}

/** UTF-8 字节偏移 -> JS UTF-16 字符偏移（确保诊断波浪线与 SELECT * 替换区间对中文完全精准） */
export function utf8BytesToUtf16(text: string, byteOffset: number): number {
  if (byteOffset <= 0) return 0;
  let bytes = 0;
  let i = 0;
  while (i < text.length) {
    if (bytes >= byteOffset) return i;
    const cp = text.codePointAt(i)!;
    const step = cp > 0xffff ? 2 : 1;
    const bLen = cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4;
    if (bytes + bLen > byteOffset) return i;
    bytes += bLen;
    i += step;
  }
  return text.length;
}

/** 静态方言知识包前端缓存（按 driver|version 缓存，切页签 0ms 命中） */
const packCache = new Map<string, EvaluatedDialectPack>();
const packInFlight = new Map<string, Promise<EvaluatedDialectPack | null>>();

export function getCachedDialectKnowledge(driver: string, version = ''): EvaluatedDialectPack | null {
  if (!driver) return null;
  const key = `${driver.toLowerCase()}|${version.trim()}`;
  return packCache.get(key) ?? packCache.get(`${driver.toLowerCase()}|`) ?? null;
}

export async function fetchDialectKnowledge(driver: string, version = ''): Promise<EvaluatedDialectPack | null> {
  if (!driver) return null;
  const key = `${driver.toLowerCase()}|${version.trim()}`;
  const cached = packCache.get(key);
  if (cached) return cached;

  const pending = packInFlight.get(key);
  if (pending) return pending;

  const task = (async () => {
    try {
      const { data, error } = await apiClient.GET('/api/v1/dialects/{dialect}/knowledge', {
        params: {
          path: { dialect: driver },
          query: version.trim() ? { version: version.trim() } : {},
        },
      });
      if (error || !data) return null;
      packCache.set(key, data);
      return data;
    } catch {
      return null;
    } finally {
      packInFlight.delete(key);
    }
  })();

  packInFlight.set(key, task);
  return task;
}

/** 会话运行时编辑器上下文缓存（活体自省函数、存储过程签名、外键边） */
const ctxCache = new Map<string, EditorContextSnapshot>();
const ctxInFlight = new Map<string, Promise<EditorContextSnapshot | null>>();

export function getCachedEditorContext(sessionId: string, schema = ''): EditorContextSnapshot | null {
  if (!sessionId) return null;
  return ctxCache.get(`${sessionId}|${schema}`) ?? null;
}

export async function fetchEditorContext(
  sessionId: string,
  schema = '',
  refresh = false,
): Promise<EditorContextSnapshot | null> {
  if (!sessionId) return null;
  const key = `${sessionId}|${schema}`;
  if (!refresh) {
    const cached = ctxCache.get(key);
    if (cached) return cached;
    const pending = ctxInFlight.get(key);
    if (pending) return pending;
  }

  const task = (async () => {
    try {
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/editor-context', {
        params: {
          path: { session_id: sessionId },
          query: {
            schema: schema || undefined,
            refresh: refresh || undefined,
          },
        },
      });
      if (error || !data) return null;
      ctxCache.set(key, data);
      return data;
    } catch {
      return null;
    } finally {
      ctxInFlight.delete(key);
    }
  })();

  ctxInFlight.set(key, task);
  return task;
}

/** 可调用符号的统一签名视图（供 0ms SignatureHelp 与 Hover 共用） */
export interface CallableDocView {
  name: string;
  subtitle: string;
  summary?: string;
  overloads: FuncOverload[];
  example?: string;
  pitfall?: string;
  versionNote?: string;
  deprecated?: boolean;
  badges?: string[];
}

/** 从知识包 + 活体自省上下文中 O(n) 查找函数或存储过程文档（支持忽略大小写） */
export function lookupCallableDoc(
  pack: EvaluatedDialectPack | null,
  editorCtx: EditorContextSnapshot | null,
  rawName: string,
): CallableDocView | null {
  const upper = rawName.trim().toUpperCase();
  if (!upper) return null;

  // 1. 优先匹配用户存储过程 / 自定义函数（带真实参数定义）
  if (editorCtx?.routines) {
    const rt = editorCtx.routines.find((r) => r.name.toUpperCase() === upper && r.kind !== 'trigger');
    if (rt) {
      const params: FuncParamDoc[] = (rt.params ?? []).map((p) => ({
        name: p.name,
        desc: [p.mode && p.mode !== 'IN' ? p.mode : '', p.type].filter(Boolean).join(' '),
      }));
      return {
        name: rt.name,
        subtitle: rt.kind === 'procedure' ? '用户存储过程' : '用户自定义函数',
        summary: rt.comment || undefined,
        overloads: [
          {
            signature: rt.signature || `${rt.name}()`,
            insert_text: `${rt.name}()`,
            returns: rt.return_type || undefined,
            params,
          },
        ],
        badges: [rt.kind.toUpperCase(), rt.schema || ''].filter(Boolean),
      };
    }
  }

  // 2. 匹配离线方言知识包内置函数（含中文用法、重载、版本门控、示例、避坑）
  if (pack?.functions) {
    const fn = pack.functions.find((f) => f.name.toUpperCase() === upper);
    if (fn) {
      const badges: string[] = [];
      if (fn.category) badges.push(fn.category);
      if (fn.since) badges.push(`${pack.dialect_name} ${fn.since}+`);
      return {
        name: fn.name,
        subtitle: `${pack.dialect_name} 内置函数`,
        summary: fn.summary,
        overloads: fn.overloads ?? [],
        example: fn.example,
        pitfall: fn.pitfall,
        versionNote: fn.version_note,
        deprecated: fn.is_deprecated_or_unsupported,
        badges,
      };
    }
  }

  // 3. 匹配活体自省扩展函数（PostGIS / pgcrypto / 系统存储过程等）
  if (editorCtx?.live_functions) {
    const lf = editorCtx.live_functions.find((f) => f.name.toUpperCase() === upper);
    if (lf) {
      return {
        name: lf.name,
        subtitle: lf.schema ? `活体自省函数 · ${lf.schema}` : '活体自省函数',
        summary: lf.description,
        overloads: [
          {
            signature: lf.signature || `${lf.name}(...)`,
            insert_text: `${lf.name}()`,
            returns: lf.return_type || undefined,
            params: [],
          },
        ],
        badges: ['LIVE', lf.category || ''].filter(Boolean),
      };
    }
  }

  return null;
}

export interface ActiveCallContext {
  funcName: string;
  argIndex: number;
  openParenPos: number;
}

const NON_FUNC_PAREN_KEYWORDS = new Set([
  'SELECT', 'FROM', 'WHERE', 'IN', 'EXISTS', 'VALUES', 'AS', 'OVER', 'AND', 'OR', 'NOT',
  'ON', 'USING', 'CASE', 'WHEN', 'THEN', 'ELSE', 'INTO', 'SET', 'HAVING', 'UNION',
]);

/**
 * 0ms 本地扫描光标所在的活跃函数调用（支持任意多层嵌套括号，正确跳过字符串字面量与注释）。
 * 例：`COALESCE(DATE_FORMAT(created_at, |), '')` -> `{ funcName: 'DATE_FORMAT', argIndex: 1 }`
 */
export function findActiveCallAtCursor(docText: string, cursorPos: number): ActiveCallContext | null {
  const startScan = Math.max(0, cursorPos - 2000);
  const slice = docText.slice(startScan, cursorPos);

  interface Frame {
    parenIdx: number;
    commas: number;
  }
  const stack: Frame[] = [];
  let inSingle = false;
  let inDouble = false;
  let inBacktick = false;
  let inLineComment = false;
  let inBlockComment = false;

  for (let i = 0; i < slice.length; i++) {
    const ch = slice[i];
    const next = i + 1 < slice.length ? slice[i + 1] : '';

    if (inLineComment) {
      if (ch === '\n') inLineComment = false;
      continue;
    }
    if (inBlockComment) {
      if (ch === '*' && next === '/') {
        inBlockComment = false;
        i++;
      }
      continue;
    }
    if (inSingle) {
      if (ch === "'" && next === "'") {
        i++;
      } else if (ch === "'") {
        inSingle = false;
      }
      continue;
    }
    if (inDouble) {
      if (ch === '"') inDouble = false;
      continue;
    }
    if (inBacktick) {
      if (ch === '`') inBacktick = false;
      continue;
    }

    if (ch === '-' && next === '-') {
      inLineComment = true;
      i++;
      continue;
    }
    if (ch === '/' && next === '*') {
      inBlockComment = true;
      i++;
      continue;
    }
    if (ch === "'") {
      inSingle = true;
      continue;
    }
    if (ch === '"') {
      inDouble = true;
      continue;
    }
    if (ch === '`') {
      inBacktick = true;
      continue;
    }

    if (ch === '(') {
      stack.push({ parenIdx: i, commas: 0 });
    } else if (ch === ')') {
      stack.pop();
    } else if (ch === ',' && stack.length > 0) {
      stack[stack.length - 1].commas++;
    }
  }

  // 从最内层未闭合括号向外寻找合法函数名
  for (let s = stack.length - 1; s >= 0; s--) {
    const frame = stack[s];
    let p = frame.parenIdx - 1;
    while (p >= 0 && /\s/.test(slice[p])) p--;
    const end = p + 1;
    while (p >= 0 && /[A-Za-z0-9_.$@]/.test(slice[p])) p--;
    const ident = slice.slice(p + 1, end);
    if (!ident || !/^[A-Za-z_@]/.test(ident)) continue;
    const bare = ident.includes('.') ? ident.slice(ident.lastIndexOf('.') + 1) : ident;
    if (NON_FUNC_PAREN_KEYWORDS.has(bare.toUpperCase())) continue;

    return {
      funcName: ident,
      argIndex: frame.commas,
      openParenPos: startScan + frame.parenIdx,
    };
  }
  return null;
}

/** 将 `${1:expr}` / `${3|DAY,MONTH|}` 风格的 VSCode/Monaco Snippet 转换为 CodeMirror 6 占位模板 `${expr}` */
export function convertToCMSnippetTemplate(raw: string): string {
  // 1) 选择项 `${3|DAY,MONTH,YEAR|}` -> `${DAY}`
  let out = raw.replace(/\$\{\d+\|([^|}]+)[^}]*\}/g, (_m, firstOpt: string) => `\${${firstOpt}}`);
  // 2) 带默认值占位 `${1:expr}` -> `${expr}`
  out = out.replace(/\$\{\d+:([^}]+)\}/g, (_m, label: string) => `\${${label}}`);
  // 3) 裸游标位 `$0` / `$1` -> `${}`
  out = out.replace(/\$\d+/g, '${}');
  return out;
}

/** 构造统一精致的富文本 DOM 卡片（供补全详情面板、Hover 浮窗复用，防 XSS 纯 DOM API 构建） */
export function renderRichDocCard(opts: {
  title: string;
  subtitle?: string;
  signature?: string;
  returns?: string;
  summary?: string;
  badges?: string[] | null;
  params?: FuncParamDoc[] | null;
  details?: string[] | null;
  example?: string;
  pitfall?: string;
  versionNote?: string;
  deprecated?: boolean;
}): HTMLElement {
  const root = document.createElement('div');
  root.className = 'db-doc-card';

  const header = document.createElement('div');
  header.className = 'db-doc-card-header';
  const titleEl = document.createElement('span');
  titleEl.className = 'db-doc-card-title';
  titleEl.textContent = opts.title;
  header.appendChild(titleEl);

  if (opts.subtitle) {
    const sub = document.createElement('span');
    sub.className = 'db-doc-card-sub';
    sub.textContent = opts.subtitle;
    header.appendChild(sub);
  }
  root.appendChild(header);

  if (opts.versionNote) {
    const warn = document.createElement('div');
    warn.className = opts.deprecated ? 'db-doc-card-version-warn' : 'db-doc-card-version-info';
    warn.textContent = `⚠ ${opts.versionNote}`;
    root.appendChild(warn);
  }

  if (opts.signature) {
    const sigBox = document.createElement('pre');
    sigBox.className = 'db-doc-card-sig';
    sigBox.textContent = opts.returns ? `${opts.signature}  →  ${opts.returns}` : opts.signature;
    root.appendChild(sigBox);
  }

  if (opts.badges && opts.badges.length > 0) {
    const row = document.createElement('div');
    row.className = 'db-doc-card-badges';
    for (const b of opts.badges) {
      const chip = document.createElement('span');
      chip.className = 'db-doc-card-badge';
      chip.textContent = b;
      row.appendChild(chip);
    }
    root.appendChild(row);
  }

  if (opts.summary) {
    const p = document.createElement('div');
    p.className = 'db-doc-card-summary';
    p.textContent = opts.summary;
    root.appendChild(p);
  }

  if (opts.params && opts.params.length > 0) {
    const sec = document.createElement('div');
    sec.className = 'db-doc-card-section';
    const lbl = document.createElement('div');
    lbl.className = 'db-doc-card-label';
    lbl.textContent = '参数说明';
    sec.appendChild(lbl);

    const list = document.createElement('div');
    list.className = 'db-doc-card-params';
    for (const param of opts.params) {
      const row = document.createElement('div');
      row.className = 'db-doc-card-param-row';
      const nameEl = document.createElement('code');
      nameEl.className = 'db-doc-card-param-name';
      nameEl.textContent = param.optional ? `${param.name}?` : param.name;
      row.appendChild(nameEl);
      if (param.desc) {
        const descEl = document.createElement('span');
        descEl.className = 'db-doc-card-param-desc';
        descEl.textContent = param.desc;
        row.appendChild(descEl);
      }
      list.appendChild(row);
    }
    sec.appendChild(list);
    root.appendChild(sec);
  }

  if (opts.details && opts.details.length > 0) {
    const sec = document.createElement('div');
    sec.className = 'db-doc-card-section';
    for (const line of opts.details) {
      const row = document.createElement('div');
      row.className = 'db-doc-card-detail-line';
      row.textContent = line;
      sec.appendChild(row);
    }
    root.appendChild(sec);
  }

  if (opts.example) {
    const sec = document.createElement('div');
    sec.className = 'db-doc-card-section';
    const lbl = document.createElement('div');
    lbl.className = 'db-doc-card-label';
    lbl.textContent = '示例';
    sec.appendChild(lbl);
    const code = document.createElement('pre');
    code.className = 'db-doc-card-example';
    code.textContent = opts.example;
    sec.appendChild(code);
    root.appendChild(sec);
  }

  if (opts.pitfall) {
    const box = document.createElement('div');
    box.className = 'db-doc-card-pitfall';
    box.textContent = `💡 避坑提示：${opts.pitfall}`;
    root.appendChild(box);
  }

  return root;
}
