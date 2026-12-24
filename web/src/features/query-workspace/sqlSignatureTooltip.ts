import { StateField, type Extension } from '@codemirror/state';
import { showTooltip, type Tooltip } from '@codemirror/view';
import {
  findActiveCallAtCursor,
  lookupCallableDoc,
  type EditorContextSnapshot,
  type EvaluatedDialectPack,
  type FuncOverload,
} from './dialectKnowledge';

export interface SignatureHelpSource {
  getPack: () => EvaluatedDialectPack | null;
  getEditorContext: () => EditorContextSnapshot | null;
}

/** 选出与当前已输入参数个数最贴合的函数重载 */
function pickBestOverload(overloads: FuncOverload[], argIndex: number): FuncOverload | null {
  if (!overloads || overloads.length === 0) return null;
  const exact = overloads.find((o) => (o.params?.length ?? 0) > argIndex);
  return exact ?? overloads[0];
}

/**
 * 构建 0ms 本地驱动的 CodeMirror 6 函数/存储过程参数签名浮窗扩展：
 * 当光标处于 `FUNC(a, |)` 或 `CALL sp_demo(x, |)` 括号内时，
 * 实时在光标上方展示签名并高亮当前正在输入的第 N 个参数及其中文说明。
 */
export function buildSqlSignatureTooltip(source: SignatureHelpSource): Extension {
  const computeTooltip = (state: { doc: { sliceString: (from: number, to: number) => string } }, head: number): Tooltip | null => {
    // 仅切片光标前 2000 字符，避免大脚本文档每次移动光标/敲字执行全量 doc.toString()
    const windowStart = Math.max(0, head - 2000);
    const slice = state.doc.sliceString(windowStart, head);
    const call = findActiveCallAtCursor(slice, slice.length);
    if (!call) return null;

    const doc = lookupCallableDoc(source.getPack(), source.getEditorContext(), call.funcName);
    if (!doc || doc.overloads.length === 0) return null;

    const activeOverload = pickBestOverload(doc.overloads, call.argIndex);
    if (!activeOverload) return null;

    return {
      pos: windowStart + call.openParenPos,
      above: true,
      strictSide: false,
      arrow: true,
      create: () => {
        const dom = document.createElement('div');
        dom.className = 'db-sig-tooltip';

        // 1. 签名行（优先逐参数渲染并高亮当前活动参数）
        const sigLine = document.createElement('div');
        sigLine.className = 'db-sig-line';
        const params = activeOverload.params ?? [];

        if (params.length > 0 && activeOverload.signature.includes('(')) {
          const fnPrefix = activeOverload.signature.slice(0, activeOverload.signature.indexOf('('));
          sigLine.appendChild(document.createTextNode(`${fnPrefix}(`));
          params.forEach((p, idx) => {
            if (idx > 0) sigLine.appendChild(document.createTextNode(', '));
            const span = document.createElement('span');
            if (idx === call.argIndex || (call.argIndex >= params.length && idx === params.length - 1)) {
              span.className = 'db-sig-active-param';
            }
            span.textContent = p.optional ? `[${p.name}]` : p.name;
            sigLine.appendChild(span);
          });
          sigLine.appendChild(document.createTextNode(')'));
        } else {
          sigLine.textContent = activeOverload.signature;
        }
        if (activeOverload.returns) {
          const ret = document.createElement('span');
          ret.style.opacity = '0.68';
          ret.textContent = `  →  ${activeOverload.returns}`;
          sigLine.appendChild(ret);
        }
        dom.appendChild(sigLine);

        // 2. 当前活动参数的详细说明
        const activeParam = params[Math.min(call.argIndex, Math.max(0, params.length - 1))];
        if (activeParam && activeParam.desc) {
          const pDoc = document.createElement('div');
          pDoc.className = 'db-sig-param-doc';
          const code = document.createElement('code');
          code.className = 'db-doc-card-param-name';
          code.textContent = activeParam.name;
          pDoc.appendChild(code);
          pDoc.appendChild(document.createTextNode(`: ${activeParam.desc}`));
          dom.appendChild(pDoc);
        }

        // 3. 函数简述 + 版本警示
        if (doc.summary) {
          const sum = document.createElement('div');
          sum.className = 'db-sig-param-doc';
          sum.textContent = doc.summary;
          dom.appendChild(sum);
        }
        if (doc.versionNote) {
          const warn = document.createElement('div');
          warn.className = 'db-doc-card-version-warn';
          warn.style.marginTop = '5px';
          warn.style.marginBottom = '0';
          warn.textContent = `⚠ ${doc.versionNote}`;
          dom.appendChild(warn);
        }
        return { dom };
      },
    };
  };

  return StateField.define<Tooltip | null>({
    create(state) {
      if (!state.selection.main.empty) return null;
      return computeTooltip(state, state.selection.main.head);
    },
    update(prev, tr) {
      if (!tr.docChanged && !tr.selection) return prev;
      if (!tr.state.selection.main.empty) return null;
      return computeTooltip(tr.state, tr.state.selection.main.head);
    },
    provide: (f) => showTooltip.from(f),
  });
}
