import { memo } from 'react';
import {
  ChevronLeft,
  ChevronRight,
  Eye,
  EyeOff,
  ListOrdered,
  Plus,
  Rows3,
  Shapes,
  SquareDashed,
  StickyNote,
  TableProperties,
  Type,
} from 'lucide-react';
import {
  ER_ANNOTATION_DRAG_MIME,
  type PalettePresetKind,
} from './erAnnotations';
import type { ERNotationMode } from './erEdges';

export type PalettePlacementMode = 'drag' | 'draw';

interface ERPaletteAndLegendProps {
  visible: boolean;
  paletteExpanded: boolean;
  placementMode: PalettePlacementMode;
  activeDrawPreset: PalettePresetKind | null;
  hideLegend: boolean;
  showLegendRight: boolean;
  notation: ERNotationMode;
  onTogglePalette: (expanded: boolean) => void;
  onSwitchPlacementMode: (mode: PalettePlacementMode) => void;
  onPaletteClick: (preset: PalettePresetKind) => void;
  onDragEnd: () => void;
  onOpenNewDraftTable: () => void;
  onToggleLegend: () => void;
}

const PALETTE_ITEMS: Array<{
  preset: PalettePresetKind;
  label: string;
  icon: typeof SquareDashed;
  colorCls: string;
  tipDrag: string;
  tipDraw: string;
}> = [
  {
    preset: 'group',
    label: '分组框',
    icon: SquareDashed,
    colorCls: 'text-sky-400',
    tipDrag: '按住拖入画布放置业务域分组框（框内表可直接拖动，拖标题栏联动整组）',
    tipDraw: '点击激活后，在画布点选或按住拉框绘制业务域分组框',
  },
  {
    preset: 'lane',
    label: '泳道',
    icon: Rows3,
    colorCls: 'text-indigo-400',
    tipDrag: '按住拖入画布放置横向分层泳道（左侧强调条，适合表达分层架构）',
    tipDraw: '点击激活后，在画布点选或拉框绘制横向分层泳道',
  },
  {
    preset: 'enum',
    label: '枚举卡',
    icon: ListOrdered,
    colorCls: 'text-purple-400',
    tipDrag: '按住拖入画布放置状态码/枚举字典卡（可拉线锚定字段，导出 Markdown 自动入字典）',
    tipDraw: '点击激活后，在画布放置状态码/枚举字典卡',
  },
  {
    preset: 'text',
    label: '文字',
    icon: Type,
    colorCls: 'text-[var(--text-primary)]',
    tipDrag: '按住拖入画布放置无边框标题 / 说明文字',
    tipDraw: '点击激活后，在画布指定位置点击或拉框放置文字说明',
  },
  {
    preset: 'note',
    label: '便签',
    icon: StickyNote,
    colorCls: 'text-amber-400',
    tipDrag: '按住拖入画布放置批注便签（悬停圆点可拉线指向表）',
    tipDraw: '点击激活后，在画布指定位置点击或拉框放置批注便签',
  },
  {
    preset: 'shape',
    label: '图形',
    icon: Shapes,
    colorCls: 'text-cyan-400',
    tipDrag: '按住拖入画布放置标注图形（圆角/胶囊/菱形/圆柱缓存/消息队列 + 图标）',
    tipDraw: '点击激活后，在画布指定位置点击或拉框放置标注图形',
  },
];

/** 左上角悬浮元件条 + 右上角全语义可折叠图例 */
export const ERPaletteAndLegend = memo(function ERPaletteAndLegend({
  visible,
  paletteExpanded,
  placementMode,
  activeDrawPreset,
  hideLegend,
  showLegendRight,
  notation,
  onTogglePalette,
  onSwitchPlacementMode,
  onPaletteClick,
  onDragEnd,
  onOpenNewDraftTable,
  onToggleLegend,
}: ERPaletteAndLegendProps) {
  if (!visible) return null;

  return (
    <>
      {/* 左上角悬浮可折叠竖排迷你元件条 */}
      <div className="absolute top-2.5 left-2.5 z-20 select-none">
        {paletteExpanded ? (
          <div className="w-[82px] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-lg backdrop-blur-[3px] p-1.5 flex flex-col gap-1">
            <div className="flex items-center justify-between px-1 pb-1 border-b border-[var(--border-subtle)]">
              <span className="text-[10px] font-semibold text-[var(--text-secondary)]">元件</span>
              <button
                type="button"
                onClick={() => onTogglePalette(false)}
                className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                title="收起元件条"
              >
                <ChevronLeft className="w-3 h-3" />
              </button>
            </div>

            {/* 新建离线草稿表快捷入口 */}
            <button
              type="button"
              onClick={onOpenNewDraftTable}
              title="手工新建一张设计态草稿表（离线可用，可随时导出 47 方言 DDL）"
              className="flex flex-col items-center gap-0.5 py-1.5 px-1 rounded-lg bg-amber-500/12 hover:bg-amber-500/22 border border-amber-500/35 text-amber-300 text-[10.5px] font-medium cursor-pointer transition-colors"
            >
              <TableProperties className="w-4 h-4 text-amber-400" />
              <span>+ 草稿表</span>
            </button>

            {PALETTE_ITEMS.map((item) => {
              const Icon = item.icon;
              const isActiveDraw = activeDrawPreset === item.preset;
              return (
                <button
                  key={item.preset}
                  type="button"
                  draggable
                  onDragStart={(e) => {
                    e.dataTransfer.setData(ER_ANNOTATION_DRAG_MIME, item.preset);
                    e.dataTransfer.effectAllowed = 'copy';
                  }}
                  onDragEnd={onDragEnd}
                  onClick={() => onPaletteClick(item.preset)}
                  title={placementMode === 'drag' ? item.tipDrag : item.tipDraw}
                  className={`flex flex-col items-center gap-0.5 py-1.5 px-1 rounded-lg transition-all text-[10.5px] ${
                    isActiveDraw
                      ? 'bg-[var(--accent-primary)]/20 text-[var(--accent-primary)] ring-1 ring-[var(--accent-primary)] font-medium cursor-crosshair'
                      : placementMode === 'drag'
                        ? 'hover:bg-[var(--bg-hover)] active:scale-95 text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-grab active:cursor-grabbing'
                        : 'hover:bg-[var(--bg-hover)] active:scale-95 text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer'
                  }`}
                >
                  <Icon className={`w-4 h-4 ${isActiveDraw ? 'text-[var(--accent-primary)]' : item.colorCls}`} />
                  <span>{item.label}</span>
                </button>
              );
            })}

            {/* 拖放 / 点画切换 */}
            <div className="pt-1 border-t border-[var(--border-subtle)]">
              <div
                className="grid grid-cols-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 p-0.5 text-[9.5px]"
                title="切换元件放置方式：拖放 / 点画"
              >
                <button
                  type="button"
                  onClick={() => onSwitchPlacementMode('drag')}
                  className={`py-0.5 rounded cursor-pointer transition-colors ${
                    placementMode === 'drag'
                      ? 'bg-[var(--accent-primary)] text-white font-medium'
                      : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  拖放
                </button>
                <button
                  type="button"
                  onClick={() => onSwitchPlacementMode('draw')}
                  className={`py-0.5 rounded cursor-pointer transition-colors ${
                    placementMode === 'draw'
                      ? 'bg-[var(--accent-primary)] text-white font-medium'
                      : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  点画
                </button>
              </div>
            </div>
          </div>
        ) : (
          <button
            type="button"
            onClick={() => onTogglePalette(true)}
            className="inline-flex items-center gap-1 px-2 py-1.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 hover:bg-[var(--bg-hover)] shadow-md text-[11px] font-medium text-[var(--text-primary)] cursor-pointer"
            title="展开建模元件条（草稿表 / 分组框 / 泳道 / 枚举卡 / 便签 / 图形）"
          >
            <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            元件
            <ChevronRight className="w-3 h-3 text-[var(--text-muted)]" />
          </button>
        )}
      </div>

      {/* 右上角全语义可折叠图例 */}
      {showLegendRight && (
        <div className="absolute top-2.5 right-3 z-10 flex items-center gap-2">
          {hideLegend ? (
            <button
              type="button"
              onClick={onToggleLegend}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md bg-[var(--bg-surface)]/90 border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] text-[var(--text-secondary)] shadow-sm cursor-pointer"
              title="展开 ER 语义图例"
            >
              <Eye className="w-3 h-3" />
              图例
            </button>
          ) : (
            <div className="flex flex-wrap items-center gap-2.5 px-2.5 py-1 rounded-md bg-[var(--bg-surface)]/92 border border-[var(--border-subtle)] text-[10.5px] text-[var(--text-secondary)] shadow-sm backdrop-blur-[2px]">
              <span className="inline-flex items-center gap-1.5">
                <span className="w-4 h-0.5 bg-[#60a5fa] inline-block" /> 物理外键
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="w-4 border-t-2 border-dashed border-[#10b981] inline-block" /> 规划外键
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="w-4 border-t-2 border-dashed border-[#a855f7] inline-block" /> 弱关联
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="w-4 border-t-2 border-dotted border-[#22d3ee] inline-block" /> 批注线
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-3.5 h-2.5 rounded-[2px] border border-dashed border-amber-400 bg-amber-500/15 inline-block" /> 草稿表
              </span>
              {notation === 'crowsfoot' && (
                <span className="inline-flex items-center gap-1.5 pl-1 border-l border-[var(--border-subtle)] font-mono-code text-[10px] text-sky-300">
                  <span>||=1</span>
                  <span>|&lt;=N</span>
                </span>
              )}
              <button
                type="button"
                onClick={onToggleLegend}
                className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                title="收起图例"
              >
                <EyeOff className="w-3 h-3" />
              </button>
            </div>
          )}
        </div>
      )}
    </>
  );
});
