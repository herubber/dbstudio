import { useCallback, useEffect, useRef, useState } from 'react';
import {
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Clock,
  Copy,
  EyeOff,
  FlaskConical,
  Loader2,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  Sparkles,
  Wand2,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type CellRuleTestResult,
  type ColumnTransformRule,
  type CompareOptions,
  type TemporalColumnRule,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { QuickHelpButton } from '@/features/help/QuickHelpDrawer';
import { formatCellText } from '@/features/result-grid/cellFormat';
import { safeCopyText } from '@/shared/lib/clipboard';

export interface CellEditContext {
  table: string;
  rowIdx: number;
  rowKind: 'insert' | 'update' | 'delete';
  colName: string;
  colIdx: number;
  isPK: boolean;
  /** 原始源端值（insert/update） */
  originalSourceValue: unknown;
  /** 目标端当前值（update/delete） */
  targetValue: unknown;
  /** 当前最终将要写入目标库的值（含手工修改） */
  currentValue: unknown;
  /** 对于 UPDATE 行，当前该列是否包含在待更新列表中 */
  isColumnApplied: boolean;
}

interface Props {
  target: CellEditContext | null;
  onClose: () => void;
  /** 将该单元格设置为指定最终值，并决定 UPDATE 行中该列是否纳入 SET 子句 */
  onCommit: (nextValue: unknown, applyColumnInUpdate: boolean) => void;
  /** 恢复该单元格为默认比对结果 */
  onResetCell: () => void;
  /** 当前比对选项与列变换（用于实时试算与保存规则） */
  compareOpts?: CompareOptions;
  transforms?: ColumnTransformRule[];
  onSaveTemporalOverride?: (rule: TemporalColumnRule, hint: string, rerunTable?: string) => void;
  onPatchCompareOptions?: (patch: Partial<CompareOptions>, hint: string, rerunTable?: string) => void;
  onAddTransformRule?: (
    rule: ColumnTransformRule,
    enableBeforeCompare: boolean,
    hint: string,
    rerunTable?: string,
  ) => void;
  onIgnoreColumn?: (tableName: string, colName: string, rerunTable?: string) => void;
}

type SandboxMode = 'temporal' | 'transform' | 'text';
type RuleScope = 'table_col' | 'all_tables_col' | 'global';

const TRANSFORM_OPS: Array<{
  op: ColumnTransformRule['op'];
  label: string;
  needFrom: boolean;
  needTo: boolean;
  fromPlaceholder?: string;
  toPlaceholder?: string;
}> = [
  { op: 'replace', label: '文本替换 (replace)', needFrom: true, needTo: true, fromPlaceholder: '查找文本，如 \\', toPlaceholder: '替换为，如 /' },
  { op: 'regex_replace', label: '正则替换 (regex)', needFrom: true, needTo: true, fromPlaceholder: '正则表达式', toPlaceholder: '替换内容' },
  { op: 'trim', label: '去首尾空白 (trim)', needFrom: false, needTo: false },
  { op: 'empty_to_null', label: '空串转 NULL', needFrom: false, needTo: false },
  { op: 'prefix', label: '补前缀 (prefix)', needFrom: false, needTo: true, toPlaceholder: '前缀文本' },
  { op: 'suffix', label: '补后缀 (suffix)', needFrom: false, needTo: true, toPlaceholder: '后缀文本' },
  { op: 'time_shift', label: '时间平移 (time_shift)', needFrom: false, needTo: true, toPlaceholder: '如 -8h / +8h / -480m' },
];

/**
 * 差异网格单元格级三向裁决、在线编辑与「所见即所得规则实时试算」弹窗：
 * - 支持标题栏拖动、边缘缩放、最大化与非模态浮窗切换；
 * - 完整展示源端与目标端原值，支持三向裁决（用源值 / 保目标值 / 手工改值 / 置 NULL）；
 * - 内置后端同源规则试算沙箱（调用 /api/v1/compare/test-cell-rule）：现场测试时间偏移/兼容0偏移/容差、
 *   字符串替换/正则/time_shift 或文本开关是否判等成功，满意后一键沉淀到单列/跨表同名列/全局规则并可选立即重跑本表。
 */
export function CellDiffEditorModal({
  target,
  onClose,
  onCommit,
  onResetCell,
  compareOpts,
  transforms = [],
  onSaveTemporalOverride,
  onPatchCompareOptions,
  onAddTransformRule,
  onIgnoreColumn,
}: Props) {
  const [draftText, setDraftText] = useState('');
  const [isNullDraft, setIsNullDraft] = useState(false);

  // ---- 所见即所得规则试算沙箱状态 ----
  const [sandboxOpen, setSandboxOpen] = useState(true);
  const [sandboxMode, setSandboxMode] = useState<SandboxMode>('temporal');
  const [scope, setScope] = useState<RuleScope>('table_col');

  // 当前规则基线诊断 + 实时试算结果
  const [baselineRes, setBaselineRes] = useState<CellRuleTestResult | null>(null);
  const [trialRes, setTrialRes] = useState<CellRuleTestResult | null>(null);
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState('');

  // 时间试算草稿
  const [tPrecision, setTPrecision] = useState<NonNullable<CompareOptions['temporal_precision']>>('microsecond');
  const [tTzMode, setTTzMode] = useState<NonNullable<CompareOptions['temporal_tz_mode']>>('utc_instant');
  const [tNaiveTz, setTNaiveTz] = useState('+08:00');
  const [tOffsetMin, setTOffsetMin] = useState(0);
  const [tAllowZero, setTAllowZero] = useState(false);
  const [tTolSec, setTTolSec] = useState(0);
  const [tSentinels, setTSentinels] = useState<string[]>([]);

  // 列变换试算草稿
  const [txOp, setTxOp] = useState<ColumnTransformRule['op']>('replace');
  const [txFrom, setTxFrom] = useState('');
  const [txTo, setTxTo] = useState('');

  // 文本语义开关草稿
  const [txtEmptyNull, setTxtEmptyNull] = useState(false);
  const [txtLineEnd, setTxtLineEnd] = useState(false);
  const [txtTrimTrail, setTxtTrimTrail] = useState(false);

  const reqSeqRef = useRef(0);

  const canUseSandbox =
    Boolean(target) &&
    target!.rowKind === 'update' &&
    Boolean(onSaveTemporalOverride || onPatchCompareOptions || onAddTransformRule);

  // 打开新单元格时重置编辑草稿与基线诊断
  useEffect(() => {
    if (!target) return;
    if (target.currentValue === null || target.currentValue === undefined) {
      setIsNullDraft(true);
      setDraftText('');
    } else {
      setIsNullDraft(false);
      setDraftText(typeof target.currentValue === 'string' ? target.currentValue : formatCellText(target.currentValue));
    }

    setBaselineRes(null);
    setTrialRes(null);
    setTestError('');
    setScope('table_col');

    const baseOpts = compareOpts ?? {};
    setTPrecision(baseOpts.temporal_precision || 'microsecond');
    setTTzMode(baseOpts.temporal_tz_mode || 'utc_instant');
    setTNaiveTz(baseOpts.naive_timezone || '+08:00');
    setTOffsetMin(baseOpts.temporal_offset_minutes ?? 0);
    setTAllowZero(Boolean(baseOpts.temporal_allow_zero_offset));
    setTTolSec(baseOpts.temporal_tolerance_seconds ?? 0);
    setTSentinels(baseOpts.temporal_null_sentinels ?? []);
    setTxtEmptyNull(Boolean(baseOpts.treat_empty_as_null));
    setTxtLineEnd(Boolean(baseOpts.normalize_line_endings));
    setTxtTrimTrail(Boolean(baseOpts.trim_trailing_spaces));
    setTxOp('replace');
    setTxFrom('');
    setTxTo('');

    if (target.rowKind !== 'update') return;

    // 首次拉取当前生效规则诊断，并按真实特征智能选中默认试算面板
    const seq = ++reqSeqRef.current;
    setTesting(true);
    void apiClient
      .POST('/api/v1/compare/test-cell-rule', {
        body: {
          table: target.table,
          column: target.colName,
          source_value: target.originalSourceValue,
          target_value: target.targetValue,
          options: baseOpts,
          transforms,
        },
      })
      .then(({ data, error }) => {
        if (reqSeqRef.current !== seq) return;
        setTesting(false);
        if (error || !data) {
          setTestError(extractApiError(error, '规则诊断失败'));
          return;
        }
        setBaselineRes(data);
        setTrialRes(data);

        // 同步该列真实生效的时间配置作为试算起点
        const eff = data.effective_options;
        setTPrecision(eff.temporal_precision || 'microsecond');
        setTTzMode(eff.temporal_tz_mode || 'utc_instant');
        setTNaiveTz(eff.naive_timezone || '+08:00');
        setTOffsetMin(eff.temporal_offset_minutes ?? 0);
        setTAllowZero(Boolean(eff.temporal_allow_zero_offset));
        setTTolSec(eff.temporal_tolerance_seconds ?? 0);
        setTSentinels(eff.temporal_null_sentinels ?? []);

        if (data.detected_temporal || data.reason === 'temporal_sentinel_null') {
          setSandboxMode('temporal');
        } else if (data.detected_separator_diff || data.reason === 'separator_diff' || data.reason === 'whitespace_diff') {
          setSandboxMode('transform');
          if (data.detected_separator_diff || data.reason === 'separator_diff') {
            setTxOp('replace');
            setTxFrom('\\');
            setTxTo('/');
          } else if (data.reason === 'whitespace_diff') {
            setTxOp('trim');
          }
        } else if (
          data.reason === 'empty_vs_null' ||
          data.reason === 'line_endings' ||
          data.reason === 'trailing_spaces'
        ) {
          setSandboxMode('text');
        } else {
          setSandboxMode('transform');
        }
      });
  }, [target, compareOpts, transforms]);

  // 构造试算提交的 CompareOptions 与 Transforms
  const buildTrialPayload = useCallback(() => {
    if (!target) return null;
    const baseOpts: CompareOptions = { ...(compareOpts ?? {}) };
    let nextTransforms = [...transforms];

    if (sandboxMode === 'temporal') {
      const ovRule: TemporalColumnRule = {
        table: scope === 'table_col' ? target.table : '*',
        column: target.colName,
        precision: tPrecision,
        tz_mode: tTzMode,
        naive_timezone: tNaiveTz.trim() || '+08:00',
        offset_minutes: tOffsetMin,
        allow_zero_offset: tAllowZero,
        tolerance_seconds: Math.max(0, tTolSec),
        null_sentinels: tSentinels.length > 0 ? tSentinels : undefined,
      };
      if (scope === 'global') {
        baseOpts.temporal_semantic_equal = true;
        baseOpts.temporal_precision = tPrecision;
        baseOpts.temporal_tz_mode = tTzMode;
        baseOpts.naive_timezone = tNaiveTz.trim() || '+08:00';
        baseOpts.temporal_offset_minutes = tOffsetMin;
        baseOpts.temporal_allow_zero_offset = tAllowZero;
        baseOpts.temporal_tolerance_seconds = Math.max(0, tTolSec);
        baseOpts.temporal_null_sentinels = tSentinels.length > 0 ? tSentinels : undefined;
      } else {
        const filtered = (baseOpts.temporal_overrides ?? []).filter(
          (r) =>
            !(
              (r.table || '*').toLowerCase() === (ovRule.table || '*').toLowerCase() &&
              r.column.toLowerCase() === ovRule.column.toLowerCase()
            ),
        );
        baseOpts.temporal_semantic_equal = true;
        baseOpts.temporal_overrides = [...filtered, ovRule];
      }
    } else if (sandboxMode === 'transform') {
      const opMeta = TRANSFORM_OPS.find((x) => x.op === txOp) ?? TRANSFORM_OPS[0]!;
      const ready = (!opMeta.needFrom || txFrom.length > 0) && (!opMeta.needTo || txTo.length > 0 || txOp === 'replace' || txOp === 'regex_replace');
      if (ready) {
        baseOpts.apply_transforms_before_compare = true;
        nextTransforms = [
          ...nextTransforms,
          {
            table: scope === 'table_col' ? target.table : '*',
            column: target.colName,
            op: txOp,
            from: opMeta.needFrom ? txFrom : undefined,
            to: opMeta.needTo ? txTo : undefined,
          },
        ];
      }
    } else if (sandboxMode === 'text') {
      baseOpts.treat_empty_as_null = txtEmptyNull;
      baseOpts.normalize_line_endings = txtLineEnd;
      baseOpts.trim_trailing_spaces = txtTrimTrail;
    }

    return { options: baseOpts, transforms: nextTransforms };
  }, [
    target,
    compareOpts,
    transforms,
    sandboxMode,
    scope,
    tPrecision,
    tTzMode,
    tNaiveTz,
    tOffsetMin,
    tAllowZero,
    tTolSec,
    tSentinels,
    txOp,
    txFrom,
    txTo,
    txtEmptyNull,
    txtLineEnd,
    txtTrimTrail,
  ]);

  const runTrialNow = useCallback(async () => {
    if (!target || target.rowKind !== 'update') return;
    const payload = buildTrialPayload();
    if (!payload) return;
    const seq = ++reqSeqRef.current;
    setTesting(true);
    setTestError('');
    const { data, error } = await apiClient.POST('/api/v1/compare/test-cell-rule', {
      body: {
        table: target.table,
        column: target.colName,
        source_value: target.originalSourceValue,
        target_value: target.targetValue,
        options: payload.options,
        transforms: payload.transforms,
      },
    });
    if (reqSeqRef.current !== seq) return;
    setTesting(false);
    if (error || !data) {
      setTestError(extractApiError(error, '规则试算失败'));
      return;
    }
    setTrialRes(data);
  }, [target, buildTrialPayload]);

  // 当用户在沙箱调整任意参数时，防抖 180ms 自动试算，真正所见即所得
  useEffect(() => {
    if (!target || target.rowKind !== 'update' || !sandboxOpen || !baselineRes) return;
    const timer = window.setTimeout(() => {
      void runTrialNow();
    }, 180);
    return () => window.clearTimeout(timer);
  }, [
    target,
    sandboxOpen,
    baselineRes,
    sandboxMode,
    scope,
    tPrecision,
    tTzMode,
    tNaiveTz,
    tOffsetMin,
    tAllowZero,
    tTolSec,
    tSentinels,
    txOp,
    txFrom,
    txTo,
    txtEmptyNull,
    txtLineEnd,
    txtTrimTrail,
    runTrialNow,
  ]);

  if (!target) return null;

  const isReadOnly = target.rowKind === 'delete' || (target.rowKind === 'update' && target.isPK);
  const srcDisplay = target.originalSourceValue === undefined ? '—' : formatCellText(target.originalSourceValue);
  const dstDisplay = target.targetValue === undefined ? '—' : formatCellText(target.targetValue);

  const handleCopy = async (label: string, val: unknown) => {
    const txt = val === null || val === undefined ? '' : typeof val === 'string' ? val : formatCellText(val);
    await safeCopyText(txt);
    toast.success(`已复制${label}`);
  };

  const handleApplyTrialRule = (rerunTable: boolean) => {
    const rerunTarget = rerunTable ? target.table : undefined;
    if (sandboxMode === 'temporal') {
      if (scope === 'global') {
        onPatchCompareOptions?.(
          {
            temporal_semantic_equal: true,
            temporal_precision: tPrecision,
            temporal_tz_mode: tTzMode,
            naive_timezone: tNaiveTz.trim() || '+08:00',
            temporal_offset_minutes: tOffsetMin,
            temporal_allow_zero_offset: tAllowZero,
            temporal_tolerance_seconds: Math.max(0, tTolSec),
            temporal_null_sentinels: tSentinels.length > 0 ? tSentinels : undefined,
          },
          `已更新全局时间规则（偏移 ${tOffsetMin}m${tAllowZero ? '·兼0h' : ''} / 误差 ±${tTolSec}s${tSentinels.length > 0 ? ' / 哨兵=NULL' : ''}）`,
          rerunTarget,
        );
      } else {
        const tbl = scope === 'table_col' ? target.table : '*';
        onSaveTemporalOverride?.(
          {
            table: tbl,
            column: target.colName,
            precision: tPrecision,
            tz_mode: tTzMode,
            naive_timezone: tNaiveTz.trim() || '+08:00',
            offset_minutes: tOffsetMin,
            allow_zero_offset: tAllowZero,
            tolerance_seconds: Math.max(0, tTolSec),
            null_sentinels: tSentinels.length > 0 ? tSentinels : undefined,
          },
          `已添加时间规则覆盖 ${tbl}.${target.colName}（偏移 ${tOffsetMin}m${tAllowZero ? '·兼0h' : ''} / 误差 ±${tTolSec}s${tSentinels.length > 0 ? ' / 哨兵=NULL' : ''}）`,
          rerunTarget,
        );
      }
      if (rerunTable) onClose();
      return;
    }

    if (sandboxMode === 'transform') {
      const opMeta = TRANSFORM_OPS.find((x) => x.op === txOp) ?? TRANSFORM_OPS[0]!;
      if (opMeta.needFrom && !txFrom) {
        toast.warning('请填写匹配查找文本或正则表达式');
        return;
      }
      if (txOp === 'time_shift' && !txTo.trim()) {
        toast.warning('请填写时间偏移量，如 -8h 或 +30m');
        return;
      }
      const tbl = scope === 'table_col' ? target.table : '*';
      onAddTransformRule?.(
        {
          table: tbl,
          column: target.colName,
          op: txOp,
          from: opMeta.needFrom ? txFrom : undefined,
          to: opMeta.needTo ? txTo : undefined,
        },
        true,
        `已添加列变换规则 ${tbl}.${target.colName} (${txOp}) 并启用比对前应用`,
        rerunTarget,
      );
      if (rerunTable) onClose();
      return;
    }

    if (sandboxMode === 'text') {
      onPatchCompareOptions?.(
        {
          treat_empty_as_null: txtEmptyNull,
          normalize_line_endings: txtLineEnd,
          trim_trailing_spaces: txtTrimTrail,
        },
        '已更新全局文本语义比对开关',
        rerunTarget,
      );
      if (rerunTable) onClose();
    }
  };

  const opMeta = TRANSFORM_OPS.find((x) => x.op === txOp) ?? TRANSFORM_OPS[0]!;
  const activeResult = trialRes ?? baselineRes;

  return (
    <Modal
      open={Boolean(target)}
      onOpenChange={(v) => {
        if (!v) onClose();
      }}
      title={`单元格裁决与规则试算 · ${target.table}.${target.colName}`}
      description={
        target.rowKind === 'update'
          ? '完整对比新旧值；可直接在线试算时间/列变换/文本规则是否判等并一键沉淀为规则，或进行字段级三向裁决'
          : target.rowKind === 'insert'
            ? '预览并可直接微调即将 INSERT 到目标库的字段值'
            : '只读预览目标端即将删除或保留的原始字段内容'
      }
      widthClass="max-w-3xl"
      allowNonModal
    >
      <div className="space-y-3 text-xs">
        {/* 顶部双端完整值对比区 */}
        <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
          {target.rowKind !== 'insert' && (
            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-1">
              <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                <span className="font-semibold text-sky-400">目标库当前值 (Target)</span>
                <button
                  type="button"
                  onClick={() => void handleCopy('目标库值', target.targetValue)}
                  className="inline-flex items-center gap-1 text-[10px] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="m-0 max-h-36 overflow-auto whitespace-pre-wrap break-all font-mono-code text-[11px] text-[var(--text-primary)] bg-[var(--bg-surface)] p-2 rounded border border-[var(--border-subtle)]/70">
                {dstDisplay}
              </pre>
            </div>
          )}

          {target.rowKind !== 'delete' && (
            <div
              className={`rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-1 ${
                target.rowKind === 'insert' ? 'md:col-span-2' : ''
              }`}
            >
              <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                <span className="font-semibold text-emerald-400">源端原始值 (Source)</span>
                <button
                  type="button"
                  onClick={() => void handleCopy('源端值', target.originalSourceValue)}
                  className="inline-flex items-center gap-1 text-[10px] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="m-0 max-h-36 overflow-auto whitespace-pre-wrap break-all font-mono-code text-[11px] text-[var(--text-primary)] bg-[var(--bg-surface)] p-2 rounded border border-[var(--border-subtle)]/70">
                {srcDisplay}
              </pre>
            </div>
          )}
        </div>

        {/* 所见即所得：规则实时试算与一键添加沙箱（复用后端正式引擎） */}
        {canUseSandbox && (
          <div className="rounded-lg border border-[var(--accent-primary)]/40 bg-[var(--bg-canvas)] overflow-hidden">
            <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-[var(--bg-elevated)]/65 border-b border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={() => setSandboxOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 font-semibold text-[var(--text-primary)] cursor-pointer"
              >
                <FlaskConical className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                规则实时试算与快速添加
                {sandboxOpen ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
              </button>

              {/* 实时判等指示灯 */}
              <div className="flex items-center gap-2 text-[11px]">
                {testing ? (
                  <span className="inline-flex items-center gap-1 text-[var(--text-muted)]">
                    <Loader2 className="w-3 h-3 animate-spin" /> 试算中...
                  </span>
                ) : testError ? (
                  <span className="inline-flex items-center gap-1 text-red-400">
                    <XCircle className="w-3.5 h-3.5" /> {testError}
                  </span>
                ) : activeResult?.equal ? (
                  <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-emerald-500/20 text-emerald-300 font-medium">
                    <CheckCircle2 className="w-3.5 h-3.5" /> 判等通过 (相等)
                  </span>
                ) : activeResult ? (
                  <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-amber-500/20 text-amber-300">
                    <XCircle className="w-3.5 h-3.5" /> 当前仍不相等
                  </span>
                ) : null}
              </div>
            </div>

            {sandboxOpen && (
              <div className="p-3 space-y-2.5 text-[11px]">
                {/* 后端真实诊断人话提示 + 快捷预填 */}
                {activeResult?.explanation && (
                  <div
                    className={`flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded border ${
                      activeResult.equal
                        ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-200'
                        : 'border-amber-500/35 bg-amber-500/10 text-amber-200'
                    }`}
                  >
                    <span>{activeResult.explanation}</span>
                    <div className="flex flex-wrap items-center gap-1 shrink-0">
                      {baselineRes?.reason === 'offset_over_shifted' && !tAllowZero && (
                        <button
                          type="button"
                          onClick={() => {
                            setSandboxMode('temporal');
                            setTAllowZero(true);
                          }}
                          className="px-2 py-0.5 rounded bg-orange-500/25 hover:bg-orange-500/40 text-orange-100 text-[10px] cursor-pointer"
                        >
                          一键勾选「兼容 0 偏移」试算
                        </button>
                      )}
                      {baselineRes?.reason === 'tz_shifted' && baselineRes.suggested_offset_minutes && (
                        <button
                          type="button"
                          onClick={() => {
                            setSandboxMode('temporal');
                            setTOffsetMin(baselineRes.suggested_offset_minutes!);
                            setTAllowZero(true);
                          }}
                          className="px-2 py-0.5 rounded bg-rose-500/25 hover:bg-rose-500/40 text-rose-100 text-[10px] cursor-pointer"
                        >
                          一键预填 {baselineRes.suggested_offset_minutes}m (兼0h)
                        </button>
                      )}
                      {baselineRes?.reason === 'temporal_drift' && baselineRes.suggested_tolerance_seconds && (
                        <button
                          type="button"
                          onClick={() => {
                            setSandboxMode('temporal');
                            setTTolSec(baselineRes.suggested_tolerance_seconds!);
                          }}
                          className="px-2 py-0.5 rounded bg-indigo-500/25 hover:bg-indigo-500/40 text-indigo-100 text-[10px] cursor-pointer"
                        >
                          一键预填 ±{baselineRes.suggested_tolerance_seconds}s 容差
                        </button>
                      )}
                      {baselineRes?.reason === 'temporal_sentinel_null' && (
                        <button
                          type="button"
                          onClick={() => {
                            setSandboxMode('temporal');
                            const rawSample = String(target.originalSourceValue ?? target.targetValue ?? '');
                            const dt = rawSample.startsWith('1900-01-01')
                              ? '1900-01-01'
                              : rawSample.startsWith('1970-01-01')
                                ? '1970-01-01'
                                : '0001-01-01';
                            setTSentinels((prev) => (prev.includes(dt) ? prev : [...prev, dt]));
                          }}
                          className="px-2 py-0.5 rounded bg-teal-500/25 hover:bg-teal-500/40 text-teal-100 text-[10px] cursor-pointer"
                        >
                          一键启用哨兵空时间 = NULL 试算
                        </button>
                      )}
                      {baselineRes?.detected_separator_diff && (
                        <button
                          type="button"
                          onClick={() => {
                            setSandboxMode('transform');
                            setTxOp('replace');
                            setTxFrom('\\');
                            setTxTo('/');
                          }}
                          className="px-2 py-0.5 rounded bg-cyan-500/25 hover:bg-cyan-500/40 text-cyan-100 text-[10px] cursor-pointer"
                        >
                          一键预填 \ → / 替换试算
                        </button>
                      )}
                    </div>
                  </div>
                )}

                {/* 模式切换标签 */}
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="inline-flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-surface)] p-0.5">
                    <button
                      type="button"
                      onClick={() => setSandboxMode('temporal')}
                      className={`inline-flex items-center gap-1 px-2.5 py-1 rounded text-[11px] cursor-pointer ${
                        sandboxMode === 'temporal'
                          ? 'bg-[var(--accent-primary)] text-white font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Clock className="w-3 h-3" /> 时间比对规则
                    </button>
                    <button
                      type="button"
                      onClick={() => setSandboxMode('transform')}
                      className={`inline-flex items-center gap-1 px-2.5 py-1 rounded text-[11px] cursor-pointer ${
                        sandboxMode === 'transform'
                          ? 'bg-[var(--accent-primary)] text-white font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Wand2 className="w-3 h-3" /> 列值变换规则
                    </button>
                    <button
                      type="button"
                      onClick={() => setSandboxMode('text')}
                      className={`inline-flex items-center gap-1 px-2.5 py-1 rounded text-[11px] cursor-pointer ${
                        sandboxMode === 'text'
                          ? 'bg-[var(--accent-primary)] text-white font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Sparkles className="w-3 h-3" /> 文本开关 / 忽略列
                    </button>
                  </div>

                  {sandboxMode !== 'text' && (
                    <div className="flex items-center gap-1.5 text-[10px]">
                      <span className="text-[var(--text-muted)]">应用范围:</span>
                      <select
                        aria-label="试算规则应用范围"
                        value={scope}
                        onChange={(e) => setScope(e.target.value as RuleScope)}
                        className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                      >
                        <option value="table_col">仅当前表此列 ({target.table}.{target.colName})</option>
                        <option value="all_tables_col">全库所有表的同名列 (*.{target.colName})</option>
                        {sandboxMode === 'temporal' && <option value="global">更新为全局默认时间规则</option>}
                      </select>
                    </div>
                  )}
                </div>

                {/* 模式 1：时间规则试算 */}
                {sandboxMode === 'temporal' && (
                  <div className="space-y-2 p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                      <label className="space-y-0.5">
                        <span className="text-[10px] text-[var(--text-muted)]">截断精度</span>
                        <select
                          value={tPrecision}
                          onChange={(e) =>
                            setTPrecision(e.target.value as NonNullable<CompareOptions['temporal_precision']>)
                          }
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                        >
                          <option value="microsecond">微秒 6 位 (默认)</option>
                          <option value="millisecond">毫秒 3 位</option>
                          <option value="second">秒级</option>
                          <option value="exact">严格精确</option>
                        </select>
                      </label>
                      <label className="space-y-0.5">
                        <span className="flex items-center justify-between text-[10px] text-[var(--text-muted)]">
                          <span>时区策略</span>
                          <QuickHelpButton topicId="compare-temporal-tz" title="查看三种时区比对模式真值对比表" />
                        </span>
                        <select
                          value={tTzMode}
                          onChange={(e) =>
                            setTTzMode(e.target.value as NonNullable<CompareOptions['temporal_tz_mode']>)
                          }
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                        >
                          <option value="utc_instant">UTC 绝对瞬间</option>
                          <option value="assume_tz">无时区按指定时区</option>
                          <option value="wall_clock">仅比本地墙钟</option>
                        </select>
                      </label>
                      <label className="space-y-0.5">
                        <span className="text-[10px] text-[var(--text-muted)]">无时区假定时区</span>
                        <input
                          disabled={tTzMode !== 'assume_tz'}
                          value={tNaiveTz}
                          onChange={(e) => setTNaiveTz(e.target.value)}
                          placeholder="+08:00"
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code disabled:opacity-45"
                        />
                      </label>
                    </div>

                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-1">
                      <div className="space-y-1">
                        <div className="flex items-center justify-between text-[10px] text-[var(--text-muted)]">
                          <span className="inline-flex items-center gap-1">
                            固定偏移 (分钟)
                            <QuickHelpButton
                              topicId="compare-offset-vs-transform"
                              label="改写入吗?"
                              title="固定偏移仅判等不改写入值，列变换 time_shift 才改写入值"
                            />
                          </span>
                          <div className="flex gap-1">
                            {[
                              [0, '0'],
                              [-480, '-8h'],
                              [480, '+8h'],
                            ].map(([m, lb]) => (
                              <button
                                key={lb}
                                type="button"
                                onClick={() => setTOffsetMin(Number(m))}
                                className={`px-1.5 py-0.2 rounded border cursor-pointer ${
                                  tOffsetMin === m
                                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)]'
                                }`}
                              >
                                {lb}
                              </button>
                            ))}
                          </div>
                        </div>
                        <input
                          type="number"
                          step={30}
                          value={tOffsetMin}
                          onChange={(e) => setTOffsetMin(Number(e.target.value) || 0)}
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                        <label className="inline-flex items-center gap-1.5 text-[10px] text-[var(--text-secondary)] cursor-pointer">
                          <input
                            type="checkbox"
                            disabled={tOffsetMin === 0}
                            checked={tAllowZero}
                            onChange={(e) => setTAllowZero(e.target.checked)}
                          />
                          同时兼容 0 偏移（混合历史偏移行与正常行）
                        </label>
                      </div>

                      <div className="space-y-1">
                        <div className="flex items-center justify-between text-[10px] text-[var(--text-muted)]">
                          <span>允许误差范围 (秒)</span>
                          <div className="flex gap-1">
                            {[
                              [0, '0s'],
                              [1, '±1s'],
                              [5, '±5s'],
                              [60, '±60s'],
                            ].map(([s, lb]) => (
                              <button
                                key={lb}
                                type="button"
                                onClick={() => setTTolSec(Number(s))}
                                className={`px-1.5 py-0.2 rounded border cursor-pointer ${
                                  tTolSec === s
                                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)]'
                                }`}
                              >
                                {lb}
                              </button>
                            ))}
                          </div>
                        </div>
                        <input
                          type="number"
                          min={0}
                          step={1}
                          value={tTolSec}
                          onChange={(e) => setTTolSec(Math.max(0, Math.floor(Number(e.target.value) || 0)))}
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                      </div>
                    </div>

                    <div className="pt-1 border-t border-[var(--border-subtle)]/60 flex flex-wrap items-center gap-1.5 text-[10px]">
                      <span className="text-[var(--text-muted)]">哨兵默认时间等价 NULL：</span>
                      {['0001-01-01', '1900-01-01', '1970-01-01'].map((dt) => {
                        const on = tSentinels.includes(dt);
                        return (
                          <button
                            key={dt}
                            type="button"
                            onClick={() =>
                              setTSentinels((prev) => (on ? prev.filter((x) => x !== dt) : [...prev, dt]))
                            }
                            className={`px-1.5 py-0.2 rounded border font-mono-code cursor-pointer ${
                              on
                                ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                            }`}
                          >
                            {on ? '✓ ' : '+ '}
                            {dt}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                )}

                {/* 模式 2：列值变换试算 */}
                {sandboxMode === 'transform' && (
                  <div className="space-y-2 p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                    <div className="grid grid-cols-1 sm:grid-cols-12 gap-2 items-center">
                      <select
                        value={txOp}
                        onChange={(e) => setTxOp(e.target.value as ColumnTransformRule['op'])}
                        className="sm:col-span-4 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                      >
                        {TRANSFORM_OPS.map((o) => (
                          <option key={o.op} value={o.op}>
                            {o.label}
                          </option>
                        ))}
                      </select>
                      <input
                        disabled={!opMeta.needFrom}
                        value={txFrom}
                        onChange={(e) => setTxFrom(e.target.value)}
                        placeholder={opMeta.fromPlaceholder || '无需填写'}
                        className="sm:col-span-4 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code disabled:opacity-40"
                      />
                      <input
                        disabled={!opMeta.needTo}
                        value={txTo}
                        onChange={(e) => setTxTo(e.target.value)}
                        placeholder={opMeta.toPlaceholder || '无需填写'}
                        className="sm:col-span-4 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code disabled:opacity-40"
                      />
                    </div>

                    {/* 变换后的实时预览值 */}
                    {trialRes && (
                      <div className="px-2 py-1.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)]/70 space-y-0.5">
                        <div className="text-[10px] text-[var(--text-muted)]">
                          源端变换后预览值 {trialRes.transform_applied ? '(已命中变换)' : '(未变化)'}：
                        </div>
                        <div className="font-mono-code text-[11px] break-all text-emerald-300">
                          {formatCellText(trialRes.transformed_source)}
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {/* 模式 3：文本语义开关 & 一键忽略列 */}
                {sandboxMode === 'text' && (
                  <div className="flex flex-wrap items-center justify-between gap-2 p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                    <div className="flex flex-wrap items-center gap-3">
                      <label className="inline-flex items-center gap-1.5 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={txtEmptyNull}
                          onChange={(e) => setTxtEmptyNull(e.target.checked)}
                        />
                        空串 &apos;&apos; = NULL
                      </label>
                      <label className="inline-flex items-center gap-1.5 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={txtLineEnd}
                          onChange={(e) => setTxtLineEnd(e.target.checked)}
                        />
                        忽略 CRLF/LF 换行符
                      </label>
                      <label className="inline-flex items-center gap-1.5 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={txtTrimTrail}
                          onChange={(e) => setTxtTrimTrail(e.target.checked)}
                        />
                        忽略末尾空格
                      </label>
                    </div>
                    {!target.isPK && onIgnoreColumn && (
                      <button
                        type="button"
                        onClick={() => {
                          onIgnoreColumn(target.table, target.colName, target.table);
                          onClose();
                        }}
                        className="inline-flex items-center gap-1 px-2 py-1 rounded border border-red-500/40 bg-red-500/12 text-red-300 hover:bg-red-500/22 cursor-pointer"
                      >
                        <EyeOff className="w-3 h-3" /> 忽略此列并重跑本表
                      </button>
                    )}
                  </div>
                )}

                {/* 沙箱底部操作按钮：立刻试算 + 添加到规则 + 添加并单表重跑 */}
                <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-[var(--border-subtle)]/70">
                  <button
                    type="button"
                    disabled={testing}
                    onClick={() => void runTrialNow()}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer disabled:opacity-45"
                  >
                    {testing ? <Loader2 className="w-3 h-3 animate-spin" /> : <FlaskConical className="w-3 h-3" />}
                    重新试算
                  </button>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => handleApplyTrialRule(false)}
                      className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--accent-primary)]/50 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 font-medium cursor-pointer"
                    >
                      <Check className="w-3 h-3" /> 添加到规则
                    </button>
                    <button
                      type="button"
                      onClick={() => handleApplyTrialRule(true)}
                      className={`inline-flex items-center gap-1 px-3 py-1 rounded text-white font-medium cursor-pointer ${
                        activeResult?.equal
                          ? 'bg-emerald-600 hover:bg-emerald-500'
                          : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
                      }`}
                    >
                      <RefreshCw className="w-3 h-3" /> 添加规则并重跑本表
                    </button>
                  </div>
                </div>
              </div>
            )}
          </div>
        )}

        {/* 快捷三向裁决按钮（仅非只读单元格可见） */}
        {!isReadOnly ? (
          <div className="space-y-2 pt-1">
            {target.rowKind === 'update' && (
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[11px] text-[var(--text-muted)]">单格裁决：</span>
                <button
                  type="button"
                  onClick={() => {
                    onCommit(target.originalSourceValue, true);
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-emerald-500/40 bg-emerald-500/12 text-emerald-300 hover:bg-emerald-500/20 cursor-pointer"
                >
                  <ArrowRight className="w-3 h-3" /> 采用源值覆盖
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onCommit(target.targetValue, false);
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-sky-500/40 bg-sky-500/12 text-sky-300 hover:bg-sky-500/20 cursor-pointer"
                >
                  <ShieldCheck className="w-3 h-3" /> 保留目标值（本列不更新）
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onResetCell();
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <RotateCcw className="w-3 h-3" /> 恢复默认
                </button>
              </div>
            )}

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <label className="text-[11px] font-medium text-[var(--text-secondary)]">
                  手工编辑待写入值 {isNullDraft && <span className="ml-1 px-1.5 py-0.2 rounded bg-amber-500/20 text-amber-300 text-[10px]">NULL</span>}
                </label>
                <div className="flex items-center gap-2">
                  <label className="inline-flex items-center gap-1 text-[11px] cursor-pointer text-[var(--text-secondary)]">
                    <input
                      type="checkbox"
                      checked={isNullDraft}
                      onChange={(e) => setIsNullDraft(e.target.checked)}
                    />
                    设为 NULL
                  </label>
                  {target.rowKind === 'insert' && (
                    <button
                      type="button"
                      onClick={() => {
                        onResetCell();
                        onClose();
                      }}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      <RotateCcw className="w-3 h-3" /> 还原源值
                    </button>
                  )}
                </div>
              </div>
              <textarea
                rows={3}
                disabled={isNullDraft}
                value={draftText}
                onChange={(e) => setDraftText(e.target.value)}
                placeholder="输入新的字段值（支持多行文本/JSON/日期/数值）..."
                className="w-full p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)] disabled:opacity-45"
              />
            </div>

            <div className="flex items-center justify-end gap-2 pt-1 border-t border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={onClose}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={() => {
                  const nextVal = isNullDraft ? null : draftText;
                  onCommit(nextVal, true);
                  onClose();
                }}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                <Check className="w-3.5 h-3.5" /> 应用单格改值
              </button>
            </div>
          </div>
        ) : (
          <div className="flex items-center justify-between pt-2 border-t border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
            <span>
              {target.rowKind === 'delete'
                ? '目标独有行仅支持查看完整值或勾选/取消删除'
                : 'UPDATE 行的主键/匹配键列不可直接修改（防定位偏移）'}
            </span>
            <button
              type="button"
              onClick={onClose}
              className="px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
            >
              关闭
            </button>
          </div>
        )}
      </div>
    </Modal>
  );
}
