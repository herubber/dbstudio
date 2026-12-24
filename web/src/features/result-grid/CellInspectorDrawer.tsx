import { useEffect, useMemo, useState } from 'react';
import { Ban, Check, Copy, FileCode2, FileText, Hash, MapPin, Sparkles, X } from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { base64ToHexDump, formatByteSize, parseEditedInput, toEditableString, tryFormatJSON } from './cellFormat';
import {
  buildVectorKNNSQL,
  parseSpatialCell,
  parseVectorCell,
  type Coord2D,
  type ParsedGeometry,
} from './spatialVectorUtils';

export interface InspectedCellTarget {
  rowLabel: string;
  colIndex: number;
  column: ColumnMeta;
  value: unknown;
  canEdit: boolean;
  driver?: string;
  tableName?: string;
  onApplyValue: (nextVal: unknown) => void;
  onOpenKNNSQL?: (sql: string) => void;
}

interface CellInspectorDrawerProps {
  target: InspectedCellTarget | null;
  onClose: () => void;
}

type ViewTab = 'text' | 'json' | 'vector' | 'spatial' | 'hex';

/** 100% 离线纯 SVG 几何图形渲染器（零外网地图瓦片，精准绘制 Point / LineString / Polygon / Multi* 与边界框） */
function SpatialSVGPreview({ geom }: { geom: ParsedGeometry }) {
  const W = 380;
  const H = 220;
  const PAD = 24;

  const { toSvgX, toSvgY } = useMemo(() => {
    const bb = geom.bbox;
    if (!bb) {
      return { toSvgX: () => W / 2, toSvgY: () => H / 2 };
    }
    const spanX = bb.maxX - bb.minX;
    const spanY = bb.maxY - bb.minY;
    if (spanX === 0 && spanY === 0) {
      return { toSvgX: () => W / 2, toSvgY: () => H / 2 };
    }
    const drawW = W - PAD * 2;
    const drawH = H - PAD * 2;
    const scale = Math.min(
      spanX > 0 ? drawW / spanX : drawH / spanY,
      spanY > 0 ? drawH / spanY : drawW / spanX,
    );
    const offsetX = PAD + (drawW - spanX * scale) / 2;
    const offsetY = PAD + (drawH - spanY * scale) / 2;
    return {
      toSvgX: (x: number) => offsetX + (x - bb.minX) * scale,
      // SVG Y 轴向下，地理纬度/笛卡尔 Y 向上，翻转映射
      toSvgY: (y: number) => H - (offsetY + (y - bb.minY) * scale),
    };
  }, [geom.bbox]);

  const ringToPath = (ring: Coord2D[]) => {
    if (ring.length === 0) return '';
    return (
      ring
        .map((c, idx) => `${idx === 0 ? 'M' : 'L'}${toSvgX(c[0]).toFixed(2)},${toSvgY(c[1]).toFixed(2)}`)
        .join(' ') + ' Z'
    );
  };

  return (
    <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden">
      <svg viewBox={`0 0 ${W} ${H}`} className="w-full h-[220px] block">
        {/* 背景细网格 */}
        <defs>
          <pattern id="gis-grid-pat" width="24" height="24" patternUnits="userSpaceOnUse">
            <path d="M 24 0 L 0 0 0 24" fill="none" stroke="rgba(148,163,184,0.14)" strokeWidth="0.7" />
          </pattern>
        </defs>
        <rect x={0} y={0} width={W} height={H} fill="url(#gis-grid-pat)" />

        {/* 多边形（含内孔奇偶填充） */}
        {geom.polygons.map((poly, pIdx) => (
          <path
            key={`poly-${pIdx}`}
            d={poly.map(ringToPath).join(' ')}
            fill="rgba(16, 185, 129, 0.24)"
            fillRule="evenodd"
            stroke="#34d399"
            strokeWidth={1.8}
          />
        ))}

        {/* 折线 */}
        {geom.lines.map((line, lIdx) => (
          <polyline
            key={`line-${lIdx}`}
            points={line.map((c) => `${toSvgX(c[0]).toFixed(2)},${toSvgY(c[1]).toFixed(2)}`).join(' ')}
            fill="none"
            stroke="#38bdf8"
            strokeWidth={2}
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        ))}

        {/* 独立点位（带柔和光环） */}
        {geom.points.map((pt, idx) => {
          const cx = toSvgX(pt[0]);
          const cy = toSvgY(pt[1]);
          return (
            <g key={`pt-${idx}`}>
              <circle cx={cx} cy={cy} r={8} fill="rgba(56, 189, 248, 0.22)" />
              <circle cx={cx} cy={cy} r={4} fill="#38bdf8" stroke="#0f172a" strokeWidth={1.2} />
            </g>
          );
        })}

        {/* 边界框角标坐标 */}
        {geom.bbox && (
          <>
            <text x={8} y={14} fill="#94a3b8" fontSize={9.5} fontFamily="monospace">
              Ymax: {Number(geom.bbox.maxY.toFixed(6))}
            </text>
            <text x={8} y={H - 6} fill="#94a3b8" fontSize={9.5} fontFamily="monospace">
              Xmin: {Number(geom.bbox.minX.toFixed(6))}, Ymin: {Number(geom.bbox.minY.toFixed(6))}
            </text>
            <text x={W - 8} y={H - 6} textAnchor="end" fill="#94a3b8" fontSize={9.5} fontFamily="monospace">
              Xmax: {Number(geom.bbox.maxX.toFixed(6))}
            </text>
          </>
        )}
      </svg>
    </div>
  );
}

/** 单元格完整详情抽屉：支持长文本 / JSON / 向量分析与 KNN / 离线 GIS SVG 图形 / Hex 预览与编辑回写 */
export function CellInspectorDrawer({ target, onClose }: CellInspectorDrawerProps) {
  const [viewTab, setViewTab] = useState<ViewTab>('text');
  const [spatialTextMode, setSpatialTextMode] = useState<'wkt' | 'geojson'>('wkt');
  const [draft, setDraft] = useState('');

  const jsonCheck = useMemo(() => (target ? tryFormatJSON(target.value) : { ok: false, formatted: '' }), [target]);
  const parsedVector = useMemo(
    () => (target ? parseVectorCell(target.value, target.column.native_type) : null),
    [target],
  );
  const parsedSpatial = useMemo(
    () => (target ? parseSpatialCell(target.value, target.column.native_type) : null),
    [target],
  );
  const isBlob = target ? isWireBytes(target.value) : false;

  useEffect(() => {
    if (!target) return;
    const sp = parseSpatialCell(target.value, target.column.native_type);
    const vec = parseVectorCell(target.value, target.column.native_type);
    if (sp) {
      setViewTab('spatial');
    } else if (vec) {
      setViewTab('vector');
    } else if (isWireBytes(target.value)) {
      setViewTab('hex');
    } else if (tryFormatJSON(target.value).ok) {
      setViewTab('json');
    } else {
      setViewTab('text');
    }
    setDraft(toEditableString(target.value));
  }, [target]);

  const isNull = target ? target.value === null || target.value === undefined : true;

  const hexContent = useMemo(() => {
    if (!target) return '';
    if (isWireBytes(target.value)) {
      return base64ToHexDump(target.value.$bytes);
    }
    if (typeof target.value === 'string') {
      try {
        const bytes = new TextEncoder().encode(target.value);
        let bin = '';
        for (let i = 0; i < Math.min(bytes.length, 4096); i++) {
          bin += String.fromCharCode(bytes[i]!);
        }
        return base64ToHexDump(btoa(bin));
      } catch {
        return '(无法编码为十六进制)';
      }
    }
    return '(无二进制内容)';
  }, [target]);

  if (!target) return null;

  const handleCopy = async () => {
    const content =
      viewTab === 'spatial' && parsedSpatial
        ? spatialTextMode === 'geojson'
          ? parsedSpatial.geojson
          : parsedSpatial.wkt
        : viewTab === 'vector' && parsedVector
          ? parsedVector.rawLiteral
          : viewTab === 'json' && jsonCheck.ok
            ? jsonCheck.formatted
            : viewTab === 'hex'
              ? hexContent
              : isNull
                ? 'NULL'
                : toEditableString(target.value);
    const ok = await safeCopyText(content);
    if (ok) toast.success('已复制单元格内容');
    else toast.error('浏览器限制写入剪贴板，请直接在框内选中按 Ctrl+C 复制');
  };

  const handleSave = () => {
    if (!target.canEdit) return;
    target.onApplyValue(parseEditedInput(draft, target.column));
    toast.info('已更新单元格草稿（待提交保存）');
    onClose();
  };

  const handleSetNull = () => {
    if (!target.canEdit) return;
    target.onApplyValue(null);
    toast.info('已将该单元格置为 NULL（待提交保存）');
    onClose();
  };

  return (
    <div className="fixed inset-y-0 right-0 z-40 w-[460px] max-w-[94vw] flex flex-col border-l border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl">
      <div className="flex items-center justify-between px-3.5 py-2.5 border-b border-[var(--border-subtle)]">
        <div className="min-w-0">
          <div className="text-xs font-semibold text-[var(--text-primary)] truncate">
            {target.column.name || '(无列名)'}
            <span className="ml-2 font-normal text-[var(--text-muted)]">({target.rowLabel})</span>
          </div>
          <div className="text-[11px] text-[var(--text-secondary)] mt-0.5 flex items-center gap-2 flex-wrap">
            <span className="font-mono-code">{target.column.native_type || 'unknown'}</span>
            {isNull && <span className="px-1 rounded bg-[var(--null-badge-bg)]">NULL</span>}
            {isBlob && isWireBytes(target.value) && (
              <span className="px-1 rounded bg-[var(--blob-badge-bg)] text-[var(--blob-badge-text)]">
                BLOB {formatByteSize(target.value.len)}
              </span>
            )}
            {parsedVector && (
              <span className="px-1.5 rounded bg-cyan-500/15 text-cyan-400 font-mono-code text-[10px]">
                {parsedVector.dims} 维向量
              </span>
            )}
            {parsedSpatial && (
              <span className="px-1.5 rounded bg-emerald-500/15 text-emerald-400 font-mono-code text-[10px]">
                {parsedSpatial.type}
                {parsedSpatial.srid ? ` · SRID ${parsedSpatial.srid}` : ''}
              </span>
            )}
          </div>
        </div>
        <button
          type="button"
          onClick={onClose}
          className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {/* 视图模式切换栏 */}
      <div className="flex items-center justify-between px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 gap-1">
        <div className="inline-flex items-center gap-0.5 flex-wrap">
          <button
            type="button"
            onClick={() => setViewTab('text')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'text' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <FileText className="w-3 h-3" />
            文本
          </button>
          <button
            type="button"
            onClick={() => setViewTab('json')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'json' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <FileCode2 className="w-3 h-3" />
            JSON
          </button>
          {parsedVector && (
            <button
              type="button"
              onClick={() => setViewTab('vector')}
              className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
                viewTab === 'vector' ? 'bg-cyan-500/20 text-cyan-300 font-medium' : 'text-cyan-400/80 hover:bg-[var(--bg-hover)]'
              }`}
            >
              <Sparkles className="w-3 h-3" />
              向量
            </button>
          )}
          {parsedSpatial && (
            <button
              type="button"
              onClick={() => setViewTab('spatial')}
              className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
                viewTab === 'spatial' ? 'bg-emerald-500/20 text-emerald-300 font-medium' : 'text-emerald-400/80 hover:bg-[var(--bg-hover)]'
              }`}
            >
              <MapPin className="w-3 h-3" />
              空间
            </button>
          )}
          <button
            type="button"
            onClick={() => setViewTab('hex')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'hex' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <Hash className="w-3 h-3" />
            Hex
          </button>
        </div>

        <button
          type="button"
          onClick={handleCopy}
          className="inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer shrink-0"
        >
          <Copy className="w-3 h-3" />
          复制
        </button>
      </div>

      {/* 内容区 */}
      <div className="flex-1 min-h-0 p-3 overflow-auto">
        {viewTab === 'text' &&
          (target.canEdit && !isBlob ? (
            <textarea
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              spellCheck={false}
              className="w-full h-full min-h-[260px] p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-xs leading-relaxed resize-none focus:outline-none focus:border-[var(--accent-primary)]"
              placeholder={isNull ? '当前为 NULL，输入内容后点击写回将覆盖为非空值' : ''}
            />
          ) : (
            <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-xs whitespace-pre-wrap break-all overflow-auto">
              {isNull ? 'NULL' : toEditableString(target.value)}
            </pre>
          ))}

        {viewTab === 'json' &&
          (jsonCheck.ok ? (
            <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-xs whitespace-pre overflow-auto">
              {jsonCheck.formatted}
            </pre>
          ) : (
            <div className="text-xs text-[var(--text-muted)] py-10 text-center">
              当前单元格内容不是合法 JSON 结构
            </div>
          ))}

        {viewTab === 'vector' && parsedVector && (
          <div className="space-y-3 text-xs">
            {/* 向量统计摘要卡片 */}
            <div className="grid grid-cols-2 gap-2">
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10.5px] text-[var(--text-muted)]">维度（Dimensions）</div>
                <div className="mt-0.5 text-sm font-semibold font-mono-code text-cyan-400">{parsedVector.dims}</div>
              </div>
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10.5px] text-[var(--text-muted)]">L2 模长（Norm）</div>
                <div className="mt-0.5 text-sm font-semibold font-mono-code text-[var(--text-primary)]">
                  {parsedVector.norm.toFixed(6)}
                </div>
              </div>
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10.5px] text-[var(--text-muted)]">最小值 / 最大值</div>
                <div className="mt-0.5 font-mono-code text-[11px] text-[var(--text-primary)]">
                  {parsedVector.min.toFixed(4)} ~ {parsedVector.max.toFixed(4)}
                </div>
              </div>
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10.5px] text-[var(--text-muted)]">分量均值（Mean）</div>
                <div className="mt-0.5 font-mono-code text-[11px] text-[var(--text-primary)]">
                  {parsedVector.mean.toFixed(6)}
                </div>
              </div>
            </div>

            {/* 前 48 维迷你能量条预览（纯 CSS 离线绘制） */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5">
              <div className="text-[11px] text-[var(--text-secondary)]">
                前 {Math.min(48, parsedVector.dims)} 维分量分布（青正 / 橙负）
              </div>
              <div className="h-16 flex items-center gap-[2px] px-1">
                {(() => {
                  const slice = parsedVector.values.slice(0, 48);
                  const maxAbs = Math.max(1e-9, ...slice.map((v) => Math.abs(v)));
                  return slice.map((v, i) => {
                    const pct = Math.max(6, Math.round((Math.abs(v) / maxAbs) * 100));
                    return (
                      <div
                        key={i}
                        className="flex-1 h-full flex items-center"
                        title={`dim[${i}] = ${v}`}
                      >
                        <div
                          style={{ height: `${pct}%` }}
                          className={`w-full rounded-[1px] ${v >= 0 ? 'bg-cyan-400/80' : 'bg-amber-400/80'}`}
                        />
                      </div>
                    );
                  });
                })()}
              </div>
            </div>

            {/* 一键生成对应方言 KNN 相似度检索 SQL */}
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={async () => {
                  const sql = buildVectorKNNSQL(
                    target.column.name,
                    parsedVector.rawLiteral,
                    target.driver || 'postgres',
                    target.tableName || 'your_table',
                  );
                  if (target.onOpenKNNSQL) {
                    target.onOpenKNNSQL(sql);
                    toast.success('已在新查询页签生成 KNN 向量相似度检索 SQL');
                    onClose();
                  } else {
                    const ok = await safeCopyText(sql);
                    if (ok) toast.success('已复制 KNN 相似度检索 SQL');
                  }
                }}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-cyan-600 hover:bg-cyan-500 text-white font-medium text-xs cursor-pointer"
              >
                <Sparkles className="w-3.5 h-3.5" />
                生成 KNN 相似检索 SQL
              </button>
            </div>

            {/* 前 120 维原始数值列表 */}
            <div className="space-y-1">
              <div className="text-[11px] text-[var(--text-secondary)]">
                向量分量预览（共 {parsedVector.dims} 维，前 {Math.min(120, parsedVector.dims)} 维）
              </div>
              <pre className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] whitespace-pre-wrap break-all max-h-[220px] overflow-auto">
                [{parsedVector.values.slice(0, 120).join(', ')}
                {parsedVector.dims > 120 ? `, ... (+${parsedVector.dims - 120} dims)` : ''}]
              </pre>
            </div>
          </div>
        )}

        {viewTab === 'spatial' && parsedSpatial && (
          <div className="space-y-3 text-xs">
            <SpatialSVGPreview geom={parsedSpatial} />

            <div className="grid grid-cols-3 gap-2 text-[11px]">
              <div className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10px] text-[var(--text-muted)]">几何类型</div>
                <div className="font-mono-code font-semibold text-emerald-400">{parsedSpatial.type}</div>
              </div>
              <div className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10px] text-[var(--text-muted)]">坐标系 SRID</div>
                <div className="font-mono-code font-semibold text-[var(--text-primary)]">
                  {parsedSpatial.srid ?? '未指定'}
                </div>
              </div>
              <div className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
                <div className="text-[10px] text-[var(--text-muted)]">顶点数</div>
                <div className="font-mono-code font-semibold text-[var(--text-primary)]">
                  {parsedSpatial.pointCount}
                </div>
              </div>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden text-[11px]">
                  <button
                    type="button"
                    onClick={() => setSpatialTextMode('wkt')}
                    className={`px-2 py-0.5 cursor-pointer ${
                      spatialTextMode === 'wkt'
                        ? 'bg-emerald-500/20 text-emerald-300 font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    WKT / EWKT
                  </button>
                  <button
                    type="button"
                    onClick={() => setSpatialTextMode('geojson')}
                    className={`px-2 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                      spatialTextMode === 'geojson'
                        ? 'bg-emerald-500/20 text-emerald-300 font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    GeoJSON
                  </button>
                </div>
                <button
                  type="button"
                  onClick={async () => {
                    const txt = spatialTextMode === 'geojson' ? parsedSpatial.geojson : parsedSpatial.wkt;
                    const ok = await safeCopyText(txt);
                    if (ok) toast.success(`已复制 ${spatialTextMode.toUpperCase()}`);
                  }}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                >
                  <Copy className="w-3 h-3" />
                  复制 {spatialTextMode.toUpperCase()}
                </button>
              </div>
              <pre className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] whitespace-pre-wrap break-all max-h-[240px] overflow-auto">
                {spatialTextMode === 'geojson' ? parsedSpatial.geojson : parsedSpatial.wkt}
              </pre>
            </div>
          </div>
        )}

        {viewTab === 'hex' && (
          <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-[11px] leading-5 whitespace-pre overflow-auto">
            {hexContent}
          </pre>
        )}
      </div>

      {/* 底部编辑操作栏 */}
      {target.canEdit && !isBlob && (
        <div className="flex items-center justify-between px-3.5 py-2.5 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40">
          <button
            type="button"
            onClick={handleSetNull}
            className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
          >
            <Ban className="w-3.5 h-3.5" />
            置为 NULL
          </button>
          <button
            type="button"
            onClick={handleSave}
            className="inline-flex items-center gap-1 px-3 py-1.5 rounded text-xs bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
          >
            <Check className="w-3.5 h-3.5" />
            写回单元格
          </button>
        </div>
      )}
    </div>
  );
}
