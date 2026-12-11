import { useEffect, useState } from 'react';
import { Play } from 'lucide-react';
import { Modal } from '@/shared/ui/Modal';

interface ParamPromptDialogProps {
  open: boolean;
  paramNames: string[];
  initialValues: Record<string, string>;
  onCancel: () => void;
  onConfirm: (values: Record<string, string>) => void;
}

/** 命名参数 (:param / {{param}}) 赋值弹窗 */
export function ParamPromptDialog({
  open,
  paramNames,
  initialValues,
  onCancel,
  onConfirm,
}: ParamPromptDialogProps) {
  const [values, setValues] = useState<Record<string, string>>({});

  useEffect(() => {
    if (!open) return;
    const next: Record<string, string> = {};
    for (const name of paramNames) {
      next[name] = initialValues[name] ?? '';
    }
    setValues(next);
  }, [open, paramNames, initialValues]);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    onConfirm(values);
  };

  return (
    <Modal
      open={open}
      onOpenChange={(isOpen) => {
        if (!isOpen) onCancel();
      }}
      title="绑定 SQL 命名参数"
      description="检测到 :param 或 {{param}} 参数占位符，请填写本次执行的参数值（留空按空字符串传递，输入 NULL 按空值处理）"
      widthClass="max-w-lg"
    >
      <form onSubmit={handleSubmit} className="space-y-3">
        <div className="space-y-2.5 max-h-72 overflow-y-auto pr-1">
          {paramNames.map((name, idx) => (
            <label key={name} className="grid grid-cols-12 items-center gap-2 text-xs">
              <span className="col-span-4 font-mono-code text-[var(--accent-primary)] truncate" title={name}>
                :{name}
              </span>
              <input
                type="text"
                autoFocus={idx === 0}
                value={values[name] ?? ''}
                onChange={(e) => setValues((prev) => ({ ...prev, [name]: e.target.value }))}
                placeholder={`输入 ${name} 的值`}
                className="col-span-8 px-2.5 py-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </label>
          ))}
        </div>
        <div className="flex items-center justify-end gap-2 pt-2 border-t border-[var(--border-subtle)]">
          <button
            type="button"
            onClick={onCancel}
            className="px-3 py-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
          >
            取消
          </button>
          <button
            type="submit"
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-md bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-xs font-medium cursor-pointer"
          >
            <Play className="w-3.5 h-3.5" />
            确认并执行
          </button>
        </div>
      </form>
    </Modal>
  );
}
