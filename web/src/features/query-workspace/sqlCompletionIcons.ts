import type { Completion } from '@codemirror/autocomplete';

/** SQL 智能提示左侧语义图标类别 */
export type CompletionIconKind =
  | 'pk'
  | 'column'
  | 'table'
  | 'view'
  | 'schema'
  | 'function'
  | 'routine'
  | 'keyword'
  | 'type'
  | 'snippet'
  | 'text';

const SVG_NS = 'http://www.w3.org/2000/svg';

/** 主键 detail 片段匹配（后端约定为 "PK · <type>" 或 "<alias> · PK · <type>"） */
const PK_DETAIL_RE = /(?:^|·\s*)PK(?:\s*·|$)/;

type SvgElementSpec = [tag: 'path' | 'rect' | 'circle' | 'line', attrs: Record<string, string>];

interface CompletionIconMeta {
  title: string;
  elements: SvgElementSpec[];
}

/**
 * 与 NavigationTree.tsx 同源的 24×24 Lucide 矢量路径（100% 本地内联，零外网依赖）
 */
const ICON_META: Record<CompletionIconKind, CompletionIconMeta> = {
  // 主键字段：KeyRound
  pk: {
    title: '主键字段',
    elements: [
      [
        'path',
        {
          d: 'M2.586 17.414A2 2 0 0 0 2 18.828V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.172a2 2 0 0 0 1.414-.586l.814-.814a6.5 6.5 0 1 0-4-4z',
        },
      ],
      ['circle', { cx: '16.5', cy: '7.5', r: '.5', fill: 'currentColor' }],
    ],
  },
  // 普通字段：Columns3
  column: {
    title: '字段',
    elements: [
      ['rect', { width: '18', height: '18', x: '3', y: '3', rx: '2' }],
      ['path', { d: 'M9 3v18' }],
      ['path', { d: 'M15 3v18' }],
    ],
  },
  // 数据表：Table2
  table: {
    title: '表',
    elements: [
      [
        'path',
        {
          d: 'M9 3H5a2 2 0 0 0-2 2v4m6-6h10a2 2 0 0 1 2 2v4M9 3v18m0 0h10a2 2 0 0 0 2-2V9M9 21H5a2 2 0 0 1-2-2V9m0 0h18',
        },
      ],
    ],
  },
  // 视图 / CTE：Eye
  view: {
    title: '视图 / CTE',
    elements: [
      [
        'path',
        {
          d: 'M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0',
        },
      ],
      ['circle', { cx: '12', cy: '12', r: '3' }],
    ],
  },
  // 模式 / 数据库：Folder
  schema: {
    title: '模式 / 数据库',
    elements: [
      [
        'path',
        {
          d: 'M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z',
        },
      ],
    ],
  },
  // 内置/扩展函数：简洁矢量 ƒ
  function: {
    title: '函数',
    elements: [
      ['path', { d: 'M7.5 19.5c2.4 0 3.5-1.3 3.5-3.8V9.2c0-2.7 1.3-4.7 4.2-4.7 1 0 1.6.2 2 .5' }],
      ['path', { d: 'M7.5 11.5h7.8' }],
    ],
  },
  // 存储过程 / 例程：Code2
  routine: {
    title: '存储过程 / 例程',
    elements: [
      ['path', { d: 'm18 16 4-4-4-4' }],
      ['path', { d: 'm6 8-4 4 4 4' }],
      ['path', { d: 'm14.5 4-5 16' }],
    ],
  },
  // SQL 关键字：Tag
  keyword: {
    title: 'SQL 关键字',
    elements: [
      [
        'path',
        {
          d: 'M12.586 2.586A2 2 0 0 0 11.172 2H4a2 2 0 0 0-2 2v7.172a2 2 0 0 0 .586 1.414l8.704 8.704a2.426 2.426 0 0 0 3.42 0l6.58-6.58a2.426 2.426 0 0 0 0-3.42z',
        },
      ],
      ['circle', { cx: '7.5', cy: '7.5', r: '.5', fill: 'currentColor' }],
    ],
  },
  // 数据类型：Type
  type: {
    title: '数据类型',
    elements: [
      ['path', { d: 'M12 4v16' }],
      ['path', { d: 'M4 7V5a1 1 0 0 1 1-1h14a1 1 0 0 1 1 1v2' }],
      ['path', { d: 'M9 20h6' }],
    ],
  },
  // 语法模板 / 代码片段：Zap
  snippet: {
    title: '语法模板',
    elements: [
      [
        'path',
        {
          d: 'M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z',
        },
      ],
    ],
  },
  // 通用文本兜底
  text: {
    title: '文本',
    elements: [
      ['path', { d: 'M15 18H3' }],
      ['path', { d: 'M17 6H3' }],
      ['path', { d: 'M21 12H3' }],
    ],
  },
};

/** 后端 CompletionItem.kind 与 detail 转为编辑器语义补全类型（自动识别主键字段） */
export function mapCompletionType(kind: string, detail?: string): CompletionIconKind {
  switch (kind) {
    case 'table':
      return 'table';
    case 'view':
      return 'view';
    case 'column':
      return detail && PK_DETAIL_RE.test(detail) ? 'pk' : 'column';
    case 'function':
      return 'function';
    case 'routine':
      return 'routine';
    case 'schema':
      return 'schema';
    case 'type':
      return 'type';
    case 'snippet':
      return 'snippet';
    case 'keyword':
      return 'keyword';
    default:
      return 'text';
  }
}

/** 兼容语义类型名与 CodeMirror 标准 type 名，统一解析为图标类别 */
export function resolveCompletionIconKind(type?: string): CompletionIconKind {
  if (!type) return 'text';
  const primary = type.trim().split(/\s+/)[0];
  switch (primary) {
    case 'pk':
      return 'pk';
    case 'column':
    case 'property':
    case 'variable':
      return 'column';
    case 'table':
    case 'class':
      return 'table';
    case 'view':
    case 'interface':
      return 'view';
    case 'schema':
    case 'namespace':
      return 'schema';
    case 'function':
    case 'method':
      return 'function';
    case 'routine':
      return 'routine';
    case 'keyword':
      return 'keyword';
    case 'type':
    case 'enum':
      return 'type';
    case 'snippet':
    case 'constant':
      return 'snippet';
    default:
      return 'text';
  }
}

/** 按类别缓存图标原型节点，弹窗滚动/过滤时仅执行轻量 cloneNode，避免重复构造 SVG */
const iconPrototypeCache = new Map<CompletionIconKind, HTMLSpanElement>();

function getOrBuildIconPrototype(kind: CompletionIconKind): HTMLSpanElement {
  const cached = iconPrototypeCache.get(kind);
  if (cached) return cached;

  const meta = ICON_META[kind];
  const wrapper = document.createElement('span');
  wrapper.className = `cm-db-completion-icon cm-db-icon-${kind}`;
  wrapper.setAttribute('aria-hidden', 'true');
  wrapper.title = meta.title;

  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('width', '12');
  svg.setAttribute('height', '12');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '2.1');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');

  for (const [tag, attrs] of meta.elements) {
    const el = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) {
      el.setAttribute(k, v);
    }
    svg.appendChild(el);
  }

  wrapper.appendChild(svg);
  iconPrototypeCache.set(kind, wrapper);
  return wrapper;
}

/** 供 CodeMirror `autocompletion({ icons: false, addToOptions })` 使用的图标节点渲染函数 */
export function renderCompletionIcon(completion: Completion): HTMLElement {
  const kind = resolveCompletionIconKind(completion.type);
  return getOrBuildIconPrototype(kind).cloneNode(true) as HTMLElement;
}
