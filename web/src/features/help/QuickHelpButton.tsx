import { HelpCircle } from 'lucide-react';
import { useWorkbenchStore } from '@/entities/workbench/store';
import type { HelpTopicId } from './helpTopics';

export interface QuickHelpButtonProps {
  topicId: HelpTopicId;
  label?: string;
  title?: string;
  className?: string;
}

/** 可嵌入任意复杂工作区/设置项旁的上下文快捷帮助直达按钮（与抽屉正文解耦，避免把帮助数据打入主包） */
export function QuickHelpButton({
  topicId,
  label,
  title = '查看快捷帮助与对比说明',
  className = '',
}: QuickHelpButtonProps) {
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        openQuickHelp(topicId);
      }}
      title={title}
      className={`inline-flex items-center gap-1 text-[11px] text-sky-400 hover:text-sky-300 hover:underline cursor-pointer ${className}`}
    >
      <HelpCircle className="w-3.5 h-3.5 shrink-0" />
      {label && <span>{label}</span>}
    </button>
  );
}
