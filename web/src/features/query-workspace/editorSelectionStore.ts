import { create } from 'zustand';
import type { EditorSelectionSnapshot } from './SqlEditor';

interface EditorSelectionState {
  selection: EditorSelectionSnapshot | null;
  setSelection: (snap: EditorSelectionSnapshot | null) => void;
}

/** 独立于 App 壳层的编辑器光标与选区状态池（敲字/移动光标绝不触发侧边栏与主壳层重渲染） */
export const useEditorSelectionStore = create<EditorSelectionState>((set) => ({
  selection: null,
  setSelection: (selection) => set({ selection }),
}));
