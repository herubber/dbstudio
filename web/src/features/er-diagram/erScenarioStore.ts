import { create } from 'zustand';
import type {
  ERNode,
  ERScenario,
  ERScenarioValidationReport,
} from '@/shared/api/types';
import { resolveCanvasTableNodeId } from './erCrossDbUtils';

export const EMPTY_STR_ARR: string[] = [];
const EMPTY_NUM_MAP: Record<string, number> = {};
const EMPTY_STR_MAP: Record<string, string> = {};
const EMPTY_ARR_MAP: Record<string, string[]> = {};

export type ERDrawerTab = 'scenarios' | 'inspector' | 'lint';

export interface ERCanvasTopologySnapshot {
  primaryDatabase: string;
  defaultSchema: string;
  tables: Array<{ id: string; entity: ERNode }>;
  edges: Array<{ id: string; source: string; target: string; origin?: string }>;
  annotations: Array<{ id: string; type?: string }>;
}

export interface ERTabScenarioState {
  diagramId: string;
  scenarios: ERScenario[];
  validation: ERScenarioValidationReport | null;
  scenariosUpdatedAtMs: number;
  loading: boolean;
  drawerOpen: boolean;
  drawerTab: ERDrawerTab;
  scenarioFilterNodeId: string | null;
  activeScenarioId: string | null;
  activeStepIndex: number | null;
  spotlightIsolate: boolean;
  oneHopNodeId: string | null;
  inspectedNodeId: string | null;
  flashingColKey: string | null; // "<nodeId>::<colLower>"
  // 预计算轻量派生索引（供节点细粒度 O(1) 订阅，切换聚光灯无关表 0 重渲染）
  spotlightActive: boolean;
  spotlightTitle: string;
  spotlightNodeIds: string[];
  spotlightEdgeIds: string[];
  focusColsByNode: Record<string, string[]>;
  roleByNode: Record<string, string>;
  scenarioCountByNode: Record<string, number>;
  topology: ERCanvasTopologySnapshot;
}

function createInitialTabState(): ERTabScenarioState {
  return {
    diagramId: '',
    scenarios: [],
    validation: null,
    scenariosUpdatedAtMs: 0,
    loading: false,
    drawerOpen: false,
    drawerTab: 'scenarios',
    scenarioFilterNodeId: null,
    activeScenarioId: null,
    activeStepIndex: null,
    spotlightIsolate: false,
    oneHopNodeId: null,
    inspectedNodeId: null,
    flashingColKey: null,
    spotlightActive: false,
    spotlightTitle: '',
    spotlightNodeIds: EMPTY_STR_ARR,
    spotlightEdgeIds: EMPTY_STR_ARR,
    focusColsByNode: EMPTY_ARR_MAP,
    roleByNode: EMPTY_STR_MAP,
    scenarioCountByNode: EMPTY_NUM_MAP,
    topology: {
      primaryDatabase: '',
      defaultSchema: '',
      tables: [],
      edges: [],
      annotations: [],
    },
  };
}

function sameStrArray(a: string[] | undefined, b: string[] | undefined): boolean {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

/** 根据当前拓扑、场景列表、激活场景 ID、当前演练步骤或 1 跳聚焦节点 ID 确定性计算聚光灯与角标映射（保留未变数组的旧引用防重绘） */
function recomputeTabDerived(prev: ERTabScenarioState): ERTabScenarioState {
  const { topology, scenarios, activeScenarioId, activeStepIndex, oneHopNodeId } = prev;
  const { tables, edges, primaryDatabase, defaultSchema } = topology;

  // 1. 统计每张表关联的场景用例数量（绑定表 + 示例数据表 + 故事板聚焦表）
  const nextCountByNode: Record<string, number> = {};
  if (tables.length > 0 && scenarios.length > 0) {
    for (const sc of scenarios) {
      const touched = new Set<string>();
      for (const b of sc.bindings ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, b.target);
        if (nid) touched.add(nid);
      }
      for (const ds of sc.sample_datasets ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, ds.table);
        if (nid) touched.add(nid);
      }
      for (const st of sc.steps ?? []) {
        for (const ft of st.focus_tables ?? []) {
          const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, ft);
          if (nid) touched.add(nid);
        }
      }
      for (const nid of touched) {
        nextCountByNode[nid] = (nextCountByNode[nid] ?? 0) + 1;
      }
    }
  }

  // 2. 计算聚光灯集合（activeScenarioId 优先，其次单表 1 跳邻域 oneHopNodeId）
  const activeSc = activeScenarioId ? scenarios.find((s) => s.id === activeScenarioId) ?? null : null;
  if (activeSc && tables.length > 0) {
    const nodeSet = new Set<string>();
    const edgeSet = new Set<string>();
    const nextFocusCols: Record<string, string[]> = {};
    const nextRoles: Record<string, string> = {};

    const steps = activeSc.steps ?? [];
    const activeStep =
      activeStepIndex !== null && activeStepIndex >= 0 && activeStepIndex < steps.length
        ? steps[activeStepIndex]
        : null;

    if (activeStep) {
      for (const ft of activeStep.focus_tables ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, ft);
        if (nid) nodeSet.add(nid);
      }
      if (activeStep.focus_columns) {
        for (const [tblKey, cols] of Object.entries(activeStep.focus_columns)) {
          const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, tblKey);
          if (!nid) continue;
          nodeSet.add(nid);
          const norm = Array.from(
            new Set((cols ?? []).map((c) => c.trim().toLowerCase()).filter(Boolean)),
          ).sort();
          if (norm.length > 0) {
            const prevArr = prev.focusColsByNode[nid];
            nextFocusCols[nid] = sameStrArray(prevArr, norm) ? prevArr! : norm;
          }
        }
      }
      // 顺带保留该表在场景 bindings 中的角色标注
      for (const b of activeSc.bindings ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, b.target);
        if (nid && nodeSet.has(nid) && b.role?.trim()) {
          nextRoles[nid] = b.role.trim();
        }
      }
    }

    // 未进入单步或该步未填 focus_tables 时回退到整个场景的绑定表集合
    if (!activeStep || nodeSet.size === 0) {
      for (const b of activeSc.bindings ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, b.target);
        if (!nid) continue;
        nodeSet.add(nid);
        if (b.role?.trim()) {
          nextRoles[nid] = b.role.trim();
        }
        const cols = Array.from(
          new Set((b.columns ?? []).map((c) => c.trim().toLowerCase()).filter(Boolean)),
        ).sort();
        if (cols.length > 0) {
          const prevArr = prev.focusColsByNode[nid];
          nextFocusCols[nid] = sameStrArray(prevArr, cols) ? prevArr! : cols;
        }
        for (const eid of b.edge_ids ?? []) {
          if (eid) edgeSet.add(eid);
        }
      }

      // 示例数据涉及的表同样纳入聚光灯高亮
      for (const ds of activeSc.sample_datasets ?? []) {
        const nid = resolveCanvasTableNodeId(tables, primaryDatabase, defaultSchema, ds.table);
        if (nid) nodeSet.add(nid);
      }
    }

    // 自动点亮绑定表之间的全部表间关系连线，以及挂载在绑定表上的 enumCard 枚举字典卡
    const annoIds = new Set(topology.annotations.filter((a) => a.type === 'enumCard').map((a) => a.id));
    for (const e of edges) {
      if (nodeSet.has(e.source) && nodeSet.has(e.target)) {
        edgeSet.add(e.id);
      } else if (e.origin === 'annotation') {
        if (nodeSet.has(e.source) && annoIds.has(e.target)) {
          nodeSet.add(e.target);
          edgeSet.add(e.id);
        } else if (nodeSet.has(e.target) && annoIds.has(e.source)) {
          nodeSet.add(e.source);
          edgeSet.add(e.id);
        }
      }
    }

    const title = activeStep
      ? `分步演练 (${activeStepIndex! + 1}/${steps.length})：${activeStep.title}`
      : `场景聚光灯：${activeSc.title}`;

    return {
      ...prev,
      spotlightActive: nodeSet.size > 0,
      spotlightTitle: title,
      spotlightNodeIds: Array.from(nodeSet),
      spotlightEdgeIds: Array.from(edgeSet),
      focusColsByNode: nextFocusCols,
      roleByNode: nextRoles,
      scenarioCountByNode: nextCountByNode,
    };
  }

  if (oneHopNodeId && tables.some((t) => t.id === oneHopNodeId)) {
    const centerTable = tables.find((t) => t.id === oneHopNodeId);
    const nodeSet = new Set<string>([oneHopNodeId]);
    const edgeSet = new Set<string>();
    for (const e of edges) {
      if (e.source === oneHopNodeId) {
        nodeSet.add(e.target);
        edgeSet.add(e.id);
      } else if (e.target === oneHopNodeId) {
        nodeSet.add(e.source);
        edgeSet.add(e.id);
      }
    }
    return {
      ...prev,
      spotlightActive: true,
      spotlightTitle: `1 跳关联邻域：${centerTable?.entity.table ?? oneHopNodeId}`,
      spotlightNodeIds: Array.from(nodeSet),
      spotlightEdgeIds: Array.from(edgeSet),
      focusColsByNode: EMPTY_ARR_MAP,
      roleByNode: centerTable ? { [oneHopNodeId]: '中心表' } : EMPTY_STR_MAP,
      scenarioCountByNode: nextCountByNode,
    };
  }

  return {
    ...prev,
    spotlightActive: false,
    spotlightTitle: '',
    spotlightNodeIds: EMPTY_STR_ARR,
    spotlightEdgeIds: EMPTY_STR_ARR,
    focusColsByNode: EMPTY_ARR_MAP,
    roleByNode: EMPTY_STR_MAP,
    scenarioCountByNode: nextCountByNode,
  };
}

interface ERScenarioStore {
  tabs: Record<string, ERTabScenarioState>;
  syncTopology: (tabId: string, diagramId: string, topology: ERCanvasTopologySnapshot) => void;
  setScenariosData: (
    tabId: string,
    diagramId: string,
    scenarios: ERScenario[],
    validation: ERScenarioValidationReport | null,
    updatedAtMs?: number,
  ) => void;
  setLoading: (tabId: string, loading: boolean) => void;
  openDrawer: (
    tabId: string,
    opts?: {
      tab?: ERDrawerTab;
      inspectedNodeId?: string | null;
      scenarioFilterNodeId?: string | null;
      activeScenarioId?: string | null;
    },
  ) => void;
  setDrawerOpen: (tabId: string, open: boolean) => void;
  setDrawerTab: (tabId: string, drawerTab: ERDrawerTab) => void;
  setInspectedNode: (tabId: string, nodeId: string | null) => void;
  setScenarioFilterNode: (tabId: string, nodeId: string | null) => void;
  activateScenario: (tabId: string, scenarioId: string | null) => void;
  setActiveStepIndex: (tabId: string, stepIndex: number | null) => void;
  toggleSpotlightIsolate: (tabId: string) => void;
  toggleOneHopSpotlight: (tabId: string, nodeId: string | null) => void;
  clearSpotlight: (tabId: string) => void;
  flashColumn: (tabId: string, nodeId: string, colName: string) => void;
  disposeTab: (tabId: string) => void;
}

const flashTimers = new Map<string, number>();

export const useERScenarioStore = create<ERScenarioStore>((set) => ({
  tabs: {},

  syncTopology: (tabId, diagramId, topology) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      const diagramChanged = Boolean(cur.diagramId && diagramId !== cur.diagramId);
      const base: ERTabScenarioState = diagramChanged
        ? {
            ...createInitialTabState(),
            drawerOpen: cur.drawerOpen,
            drawerTab: cur.drawerTab,
            diagramId,
            topology,
          }
        : {
            ...cur,
            diagramId,
            topology,
          };
      return {
        tabs: {
          ...state.tabs,
          [tabId]: recomputeTabDerived(base),
        },
      };
    }),

  setScenariosData: (tabId, diagramId, scenarios, validation, updatedAtMs) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      const activeStillExists =
        cur.activeScenarioId && scenarios.some((s) => s.id === cur.activeScenarioId)
          ? cur.activeScenarioId
          : null;
      const next = recomputeTabDerived({
        ...cur,
        diagramId,
        scenarios,
        validation,
        loading: false,
        activeScenarioId: activeStillExists,
        scenariosUpdatedAtMs: updatedAtMs ?? Date.now(),
      });
      return { tabs: { ...state.tabs, [tabId]: next } };
    }),

  setLoading: (tabId, loading) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, loading } } };
    }),

  openDrawer: (tabId, opts) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      const next = recomputeTabDerived({
        ...cur,
        drawerOpen: true,
        drawerTab: opts?.tab ?? cur.drawerTab,
        inspectedNodeId:
          opts?.inspectedNodeId !== undefined ? opts.inspectedNodeId : cur.inspectedNodeId,
        scenarioFilterNodeId:
          opts?.scenarioFilterNodeId !== undefined
            ? opts.scenarioFilterNodeId
            : cur.scenarioFilterNodeId,
        activeScenarioId:
          opts?.activeScenarioId !== undefined ? opts.activeScenarioId : cur.activeScenarioId,
        activeStepIndex:
          opts?.activeScenarioId !== undefined && opts.activeScenarioId !== cur.activeScenarioId
            ? null
            : cur.activeStepIndex,
        oneHopNodeId:
          opts?.activeScenarioId !== undefined && opts.activeScenarioId
            ? null
            : cur.oneHopNodeId,
      });
      return { tabs: { ...state.tabs, [tabId]: next } };
    }),

  setDrawerOpen: (tabId, open) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, drawerOpen: open } } };
    }),

  setDrawerTab: (tabId, drawerTab) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, drawerTab } } };
    }),

  setInspectedNode: (tabId, nodeId) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, inspectedNodeId: nodeId } } };
    }),

  setScenarioFilterNode: (tabId, nodeId) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, scenarioFilterNodeId: nodeId } } };
    }),

  activateScenario: (tabId, scenarioId) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      const nextId = cur.activeScenarioId === scenarioId ? null : scenarioId;
      const next = recomputeTabDerived({
        ...cur,
        activeScenarioId: nextId,
        activeStepIndex: null,
        spotlightIsolate: nextId ? cur.spotlightIsolate : false,
        oneHopNodeId: nextId ? null : cur.oneHopNodeId,
      });
      return { tabs: { ...state.tabs, [tabId]: next } };
    }),

  setActiveStepIndex: (tabId, stepIndex) =>
    set((state) => {
      const cur = state.tabs[tabId];
      if (!cur || !cur.activeScenarioId) return state;
      const next = recomputeTabDerived({
        ...cur,
        activeStepIndex: stepIndex,
      });
      return { tabs: { ...state.tabs, [tabId]: next } };
    }),

  toggleSpotlightIsolate: (tabId) =>
    set((state) => {
      const cur = state.tabs[tabId];
      if (!cur || !cur.spotlightActive) return state;
      return {
        tabs: {
          ...state.tabs,
          [tabId]: { ...cur, spotlightIsolate: !cur.spotlightIsolate },
        },
      };
    }),

  toggleOneHopSpotlight: (tabId, nodeId) =>
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      const nextHop = !nodeId || cur.oneHopNodeId === nodeId ? null : nodeId;
      const next = recomputeTabDerived({
        ...cur,
        oneHopNodeId: nextHop,
        activeScenarioId: nextHop ? null : cur.activeScenarioId,
        activeStepIndex: null,
        spotlightIsolate: nextHop ? cur.spotlightIsolate : false,
      });
      return { tabs: { ...state.tabs, [tabId]: next } };
    }),

  clearSpotlight: (tabId) =>
    set((state) => {
      const cur = state.tabs[tabId];
      if (!cur || (!cur.activeScenarioId && !cur.oneHopNodeId)) return state;
      return {
        tabs: {
          ...state.tabs,
          [tabId]: recomputeTabDerived({
            ...cur,
            activeScenarioId: null,
            activeStepIndex: null,
            spotlightIsolate: false,
            oneHopNodeId: null,
          }),
        },
      };
    }),

  flashColumn: (tabId, nodeId, colName) => {
    const key = colName ? `${nodeId}::${colName.toLowerCase()}` : `${nodeId}::__table__`;
    const prevTimer = flashTimers.get(tabId);
    if (prevTimer) window.clearTimeout(prevTimer);
    set((state) => {
      const cur = state.tabs[tabId] ?? createInitialTabState();
      return { tabs: { ...state.tabs, [tabId]: { ...cur, flashingColKey: key } } };
    });
    const timer = window.setTimeout(() => {
      flashTimers.delete(tabId);
      set((state) => {
        const cur = state.tabs[tabId];
        if (!cur || cur.flashingColKey !== key) return state;
        return { tabs: { ...state.tabs, [tabId]: { ...cur, flashingColKey: null } } };
      });
    }, 2400);
    flashTimers.set(tabId, timer);
  },

  disposeTab: (tabId) => {
    const prevTimer = flashTimers.get(tabId);
    if (prevTimer) {
      window.clearTimeout(prevTimer);
      flashTimers.delete(tabId);
    }
    set((state) => {
      if (!state.tabs[tabId]) return state;
      const rest = { ...state.tabs };
      delete rest[tabId];
      return { tabs: rest };
    });
  },
}));
