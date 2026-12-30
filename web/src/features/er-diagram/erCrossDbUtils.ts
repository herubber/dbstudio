import type {
  ERNode,
  ForeignKeyEdge,
  TableSchema,
} from '@/shared/api/types';
import { colHandleId, type TableFlowNode } from './ERTableEntityNode';
import { decorateFlowEdge } from './erPayloadCodec';
import type { ERFlowEdge } from './erEdges';

const MYSQL_FAMILY_DRIVERS = new Set([
  'mysql',
  'mariadb',
  'tidb',
  'oceanbase-mysql',
  'polardb-mysql',
  'tdsql-mysql',
  'goldendb',
  'hotdb',
  'doris',
  'starrocks',
  'selectdb',
  'adb-mysql',
  'gbase8a',
  'kundb',
  'sequoiadb',
]);

export function makeLocalTableNodeId(schema: string | undefined, table: string): string {
  const s = (schema ?? '').trim();
  const t = table.trim();
  return s ? `${s}.${t}` : t;
}

/** 与后端 MakeExternalNodeID 100% 协议一致的跨库/跨连接命名空间节点 ID */
export function makeExternalTableNodeId(
  connId: string,
  database: string,
  schema: string | undefined,
  table: string,
): string {
  return `ext:${connId.trim()}:${database.trim()}:${makeLocalTableNodeId(schema, table)}`;
}

/** 判断表实体是否为跨连接/跨库的外部只读引用实表 */
export function isExternalRefEntity(entity: ERNode | null | undefined): boolean {
  if (!entity || entity.is_draft) return false;
  return Boolean(entity.source_conn_id?.trim() || entity.source_database?.trim());
}

/** 解析表节点实际归属的连接、数据库与方言（外来表取节点自身来源，主库表继承图主作用域） */
export function getEffectiveEntityScope(
  entity: ERNode,
  primaryConnId: string,
  primaryDatabase: string,
  primaryDriver: string,
): { connId: string; database: string; driver: string } {
  return {
    connId: (entity.source_conn_id || '').trim() || primaryConnId.trim(),
    database: (entity.source_database || '').trim() || primaryDatabase.trim(),
    driver: (entity.source_driver || '').trim() || primaryDriver.trim(),
  };
}

/** 判断拖入表与画布主作用域是否处于同一连接与同一数据库 */
export function isSamePrimaryScope(
  primaryConnId: string,
  primaryDatabase: string,
  incomingConnId: string,
  incomingDatabase: string,
): boolean {
  if (!primaryConnId) return true;
  if (primaryConnId.trim().toLowerCase() !== incomingConnId.trim().toLowerCase()) {
    return false;
  }
  return primaryDatabase.trim().toLowerCase() === incomingDatabase.trim().toLowerCase();
}

/** 与后端 FormatNodeSourceBadge 100% 一致的外部来源徽标文案 */
export function formatEntitySourceBadge(entity: ERNode, primaryConnId: string): string {
  if (!isExternalRefEntity(entity)) return '';
  const db = (entity.source_database || '').trim();
  const cid = (entity.source_conn_id || '').trim();
  const cname = (entity.source_conn_name || '').trim();
  const sameConn =
    !cid || (Boolean(primaryConnId) && cid.toLowerCase() === primaryConnId.trim().toLowerCase());
  if (sameConn) {
    return db || cname;
  }
  if (cname && db) return `${cname}/${db}`;
  return cname || db || cid;
}

/** 与后端 CanHavePhysicalFKBetween 一致：跨连接一律禁止物理外键，非 MySQL 族跨库亦禁止 */
export function canHavePhysicalFKBetween(
  src: ERNode | null | undefined,
  tgt: ERNode | null | undefined,
  primaryConnId: string,
  primaryDatabase: string,
  primaryDriver: string,
): boolean {
  if (!src || !tgt) return false;
  const s = getEffectiveEntityScope(src, primaryConnId, primaryDatabase, primaryDriver);
  const t = getEffectiveEntityScope(tgt, primaryConnId, primaryDatabase, primaryDriver);
  if (s.connId && t.connId && s.connId.toLowerCase() !== t.connId.toLowerCase()) {
    return false;
  }
  if (s.database && t.database && s.database.toLowerCase() !== t.database.toLowerCase()) {
    if (!MYSQL_FAMILY_DRIVERS.has(s.driver.toLowerCase())) {
      return false;
    }
  }
  return true;
}

/** 将权威单表 TableSchema 无损转换为 ERNode（保留 foreign_keys / indexes / checks） */
export function tableSchemaToERNode(
  ts: TableSchema,
  extSource?: {
    connId: string;
    connName: string;
    driver: string;
    database: string;
  } | null,
): ERNode {
  const fkCols = new Set<string>();
  for (const fk of ts.foreign_keys ?? []) {
    for (const c of fk.columns ?? []) {
      fkCols.add(c.toLowerCase());
    }
  }
  const singleUniqueCols = new Set<string>();
  for (const idx of ts.indexes ?? []) {
    if (idx.unique && !idx.primary && (idx.columns?.length ?? 0) === 1) {
      singleUniqueCols.add(idx.columns[0]!.toLowerCase());
    }
  }

  const schemaName = ts.schema || '';
  const id = extSource
    ? makeExternalTableNodeId(extSource.connId, extSource.database, schemaName, ts.name)
    : makeLocalTableNodeId(schemaName, ts.name);

  return {
    id,
    schema: schemaName || undefined,
    table: ts.name,
    comment: ts.comment || undefined,
    is_draft: false,
    ...(extSource
      ? {
          source_conn_id: extSource.connId,
          source_conn_name: extSource.connName,
          source_driver: extSource.driver,
          source_database: extSource.database,
        }
      : {}),
    engine: ts.engine || undefined,
    charset: ts.charset || undefined,
    columns: (ts.columns ?? []).map((c) => ({
      name: c.name,
      data_type: c.data_type,
      nullable: c.nullable,
      is_primary_key: c.is_primary_key,
      is_foreign_key: fkCols.has(c.name.toLowerCase()),
      default_expr: c.default_expr ?? undefined,
      generated_expr: c.generated_expr || undefined,
      generated_stored: c.generated_stored || undefined,
      auto_increment: c.auto_increment || undefined,
      unique: singleUniqueCols.has(c.name.toLowerCase()) || undefined,
      comment: c.comment || undefined,
    })),
    foreign_keys: ts.foreign_keys?.length ? ts.foreign_keys : undefined,
    indexes: (ts.indexes ?? []).filter((idx) => !idx.primary),
    checks: ts.checks?.length ? ts.checks : undefined,
  };
}

function fkEdgeNaturalKey(srcId: string, tgtId: string, srcCols: string, tgtCols: string): string {
  return `${srcId.toLowerCase()}->${tgtId.toLowerCase()}|${srcCols.toLowerCase()}:${tgtCols.toLowerCase()}`;
}

/**
 * 从库刷新时按列名（大小写无关）无损继承旧列上的安全语义徽标（semantic_tags），
 * 与后端 preserveColumnSemanticTags 保持 100% 一致，防止刷库清空密文/盲索引/脱敏/业务键标注。
 */
export function preserveColumnSemanticTags(
  oldCols: ERNode['columns'] | undefined,
  newCols: ERNode['columns'] | undefined,
): { columns: ERNode['columns']; preservedCount: number } {
  const nextCols = newCols ?? [];
  if (!oldCols || oldCols.length === 0 || nextCols.length === 0) {
    return { columns: nextCols, preservedCount: 0 };
  }
  const tagMap = new Map<string, string[]>();
  for (const oc of oldCols) {
    if (oc.semantic_tags && oc.semantic_tags.length > 0) {
      tagMap.set(oc.name.toLowerCase(), [...oc.semantic_tags]);
    }
  }
  if (tagMap.size === 0) {
    return { columns: nextCols, preservedCount: 0 };
  }
  let preservedCount = 0;
  const merged = nextCols.map((nc) => {
    const tags = tagMap.get(nc.name.toLowerCase());
    if (!tags || tags.length === 0) return nc;
    preservedCount += tags.length;
    return { ...nc, semantic_tags: tags };
  });
  return { columns: merged, preservedCount };
}

/**
 * 草稿表落库转正并重算真实物理外键后，自动剔除已被同列真实物理外键覆盖的 planned_fk 规划线，
 * 避免同一对表列上同时重叠一条物理外键蓝线和一条旧规划线。
 */
export function dedupePlannedFkEdgesCoveredByRealFk(
  freshFkEdges: ERFlowEdge[],
  nonFkEdges: ERFlowEdge[],
): { edges: ERFlowEdge[]; removedCount: number } {
  if (freshFkEdges.length === 0 || nonFkEdges.length === 0) {
    return { edges: nonFkEdges, removedCount: 0 };
  }
  const realKeySet = new Set<string>();
  for (const fk of freshFkEdges) {
    const srcCols = (fk.data?.sourceColumn || '')
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .join(',');
    const tgtCols = (fk.data?.targetColumn || '')
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .join(',');
    realKeySet.add(fkEdgeNaturalKey(fk.source, fk.target, srcCols, tgtCols));
  }
  let removedCount = 0;
  const filtered = nonFkEdges.filter((e) => {
    if (e.data?.origin !== 'custom' || e.data?.relationKind !== 'planned_fk') return true;
    const pairs = e.data.columnPairs?.length
      ? e.data.columnPairs
      : e.data.sourceColumn || e.data.targetColumn
        ? [{ sourceColumn: e.data.sourceColumn || '', targetColumn: e.data.targetColumn || '' }]
        : [];
    const srcCols = pairs.map((p) => p.sourceColumn.trim()).filter(Boolean).join(',');
    const tgtCols = pairs.map((p) => p.targetColumn.trim()).filter(Boolean).join(',');
    if (realKeySet.has(fkEdgeNaturalKey(e.source, e.target, srcCols, tgtCols))) {
      removedCount++;
      return false;
    }
    return true;
  });
  return { edges: filtered, removedCount };
}

/**
 * 内存 O(V) 双向物理外键自动缝合：
 * 利用 ERNode.foreign_keys，在任意拖表顺序（先主后子 / 先子后主）下自动补齐同源表间缺失的物理外键蓝线，0 额外 SQL 查询。
 */
export function stitchPhysicalFKEdgesForCanvas(
  tableNodes: TableFlowNode[],
  primaryConnId: string,
  primaryDatabase: string,
  primaryDriver: string,
  existingEdges: ERFlowEdge[],
): ERFlowEdge[] {
  const existingFKKeys = new Set<string>();
  for (const e of existingEdges) {
    if (e.data?.origin !== 'fk') continue;
    existingFKKeys.add(
      fkEdgeNaturalKey(
        e.source,
        e.target,
        e.data.sourceColumn || '',
        e.data.targetColumn || '',
      ),
    );
  }

  // 按实际来源作用域 (connId::database) 建立表名快速索引
  const lookupByScope = new Map<string, Map<string, TableFlowNode>>();
  for (const n of tableNodes) {
    if (n.data.entity.is_draft) continue;
    const sc = getEffectiveEntityScope(n.data.entity, primaryConnId, primaryDatabase, primaryDriver);
    const scopeKey = `${sc.connId.toLowerCase()}::${sc.database.toLowerCase()}`;
    let map = lookupByScope.get(scopeKey);
    if (!map) {
      map = new Map();
      lookupByScope.set(scopeKey, map);
    }
    const tblLow = n.data.entity.table.toLowerCase();
    const schLow = (n.data.entity.schema || '').toLowerCase();
    if (schLow) {
      map.set(`${schLow}.${tblLow}`, n);
    }
    if (!map.has(tblLow)) {
      map.set(tblLow, n);
    }
  }

  const newlyAdded: ERFlowEdge[] = [];
  for (const srcNode of tableNodes) {
    const srcEnt = srcNode.data.entity;
    if (srcEnt.is_draft || !srcEnt.foreign_keys?.length) continue;
    const sc = getEffectiveEntityScope(srcEnt, primaryConnId, primaryDatabase, primaryDriver);
    const scopeKey = `${sc.connId.toLowerCase()}::${sc.database.toLowerCase()}`;
    const scopeMap = lookupByScope.get(scopeKey);
    if (!scopeMap) continue;

    for (const fk of srcEnt.foreign_keys) {
      const refTblLow = (fk.ref_table || '').toLowerCase();
      if (!refTblLow) continue;
      const refSchLow = (fk.ref_schema || srcEnt.schema || '').toLowerCase();
      const tgtNode =
        (refSchLow ? scopeMap.get(`${refSchLow}.${refTblLow}`) : undefined) ??
        scopeMap.get(refTblLow);
      if (!tgtNode) continue;

      const srcColStr = (fk.columns ?? []).join(',');
      const tgtColStr = (fk.ref_columns ?? []).join(',');
      const nk = fkEdgeNaturalKey(srcNode.id, tgtNode.id, srcColStr, tgtColStr);
      if (existingFKKeys.has(nk)) continue;
      existingFKKeys.add(nk);

      const firstSrc = (fk.columns?.[0] ?? '').trim();
      const firstTgt = (fk.ref_columns?.[0] ?? '').trim();
      const hasSrcCol = firstSrc && srcEnt.columns.some((c) => c.name === firstSrc);
      const hasTgtCol = firstTgt && tgtNode.data.entity.columns.some((c) => c.name === firstTgt);

      newlyAdded.push(
        decorateFlowEdge({
          id: `fk-stitch-${srcNode.id}-${tgtNode.id}-${fk.name || firstSrc || newlyAdded.length}`,
          source: srcNode.id,
          target: tgtNode.id,
          sourceHandle: hasSrcCol ? colHandleId('r', firstSrc) : 'tbl-r',
          targetHandle: hasTgtCol ? colHandleId('l', firstTgt) : 'tbl-l',
          data: {
            origin: 'fk',
            sourceColumn: srcColStr,
            targetColumn: tgtColStr,
            fkName: fk.name,
            onDelete: fk.on_delete,
            onUpdate: fk.on_update,
          },
        }),
      );
    }
  }
  return newlyAdded;
}

export interface RelatedTableCandidate {
  key: string;
  schema: string;
  table: string;
  direction: 'parent' | 'child';
  viaColumn: string;
  refColumn: string;
  fkName?: string;
}

/**
 * 探测刚拖入表在同库中的 1 跳未入图物理外键关联表：
 * - 出向（parent）：直接读取 droppedEntity.foreign_keys（0 额外开销）
 * - 入向（child）：读取会话级异步缓存的 ListForeignKeyEdges（800ms 超时熔断降级）
 */
export function collectRelatedTablesForDroppedNode(
  droppedEntity: ERNode,
  allCanvasTableNodes: TableFlowNode[],
  cachedInboundEdges: ForeignKeyEdge[] | null | undefined,
  primaryConnId: string,
  primaryDatabase: string,
  primaryDriver: string,
): RelatedTableCandidate[] {
  const droppedScope = getEffectiveEntityScope(
    droppedEntity,
    primaryConnId,
    primaryDatabase,
    primaryDriver,
  );
  const droppedSchLow = (droppedEntity.schema || '').toLowerCase();
  const droppedTblLow = droppedEntity.table.toLowerCase();

  // 收集当前同源库已在画布中的所有表（去重防重复推荐）
  const presentKeys = new Set<string>();
  const presentBare = new Set<string>();
  for (const n of allCanvasTableNodes) {
    const sc = getEffectiveEntityScope(n.data.entity, primaryConnId, primaryDatabase, primaryDriver);
    if (
      sc.connId.toLowerCase() !== droppedScope.connId.toLowerCase() ||
      sc.database.toLowerCase() !== droppedScope.database.toLowerCase()
    ) {
      continue;
    }
    const s = (n.data.entity.schema || '').toLowerCase();
    const t = n.data.entity.table.toLowerCase();
    presentKeys.add(`${s}.${t}`);
    presentBare.add(t);
  }
  presentKeys.add(`${droppedSchLow}.${droppedTblLow}`);
  presentBare.add(droppedTblLow);

  const out: RelatedTableCandidate[] = [];
  const seen = new Set<string>();

  // 1. 出向 FK（主表：被当前表引用）
  for (const fk of droppedEntity.foreign_keys ?? []) {
    const refTbl = (fk.ref_table || '').trim();
    if (!refTbl) continue;
    const refSch = (fk.ref_schema || droppedEntity.schema || '').trim();
    const k = `${refSch.toLowerCase()}.${refTbl.toLowerCase()}`;
    if (presentKeys.has(k) || (!refSch && presentBare.has(refTbl.toLowerCase())) || seen.has(k)) {
      continue;
    }
    seen.add(k);
    out.push({
      key: k,
      schema: refSch,
      table: refTbl,
      direction: 'parent',
      viaColumn: (fk.columns ?? []).join(', '),
      refColumn: (fk.ref_columns ?? []).join(', '),
      fkName: fk.name,
    });
  }

  // 2. 入向 FK（子表：引用了当前表）
  for (const edge of cachedInboundEdges ?? []) {
    const toTbl = (edge.to_table || '').trim();
    const fromTbl = (edge.from_table || '').trim();
    if (!toTbl || !fromTbl) continue;
    if (toTbl.toLowerCase() !== droppedTblLow) continue;
    const sch = droppedEntity.schema || '';
    const k = `${sch.toLowerCase()}.${fromTbl.toLowerCase()}`;
    if (presentKeys.has(k) || (!sch && presentBare.has(fromTbl.toLowerCase())) || seen.has(k)) {
      continue;
    }
    seen.add(k);
    out.push({
      key: k,
      schema: sch,
      table: fromTbl,
      direction: 'child',
      viaColumn: edge.from_col || '',
      refColumn: edge.to_col || '',
    });
  }

  return out;
}

/**
 * 与后端 resolveTableNodeIDWithScope 100% 协议一致的 4 级确定性跨库自然键解析器：
 * P1: ext: 底层精确 ID；
 * P2: 连接限定 (<connName|connID>/<db>.[<schema>.]<table> 或 <connName|connID>.<db>.[<schema>.]<table>)；
 * P3: 库级/模式级限定 (local.[<schema>.]<table>、<db>.[<schema>.]<table>、主库 <schema>.<table>)；
 * P4: 唯一裸表名（跨库同名冲突时绝不静默错配）。
 */
export function resolveCanvasTableNodeId(
  tableNodes: Array<{ id: string; entity: ERNode }>,
  primaryDatabase: string,
  defaultSchema: string,
  raw: string,
): string {
  const key = (raw || '').trim();
  if (!key || tableNodes.length === 0) return '';
  const low = key.toLowerCase();

  // P1: ext: 精确 ID 或直接节点 ID 精确命中
  if (low.startsWith('ext:')) {
    const exact = tableNodes.find((n) => n.id.toLowerCase() === low);
    return exact ? exact.id : '';
  }

  // P2a: <conn>/<rest>
  const slashIdx = key.indexOf('/');
  if (slashIdx > 0 && slashIdx < key.length - 1) {
    const connPart = key.slice(0, slashIdx).trim().toLowerCase();
    const rest = key.slice(slashIdx + 1).trim().toLowerCase();
    const hits = tableNodes.filter((n) => {
      if (!isExternalRefEntity(n.entity)) return false;
      const cName = (n.entity.source_conn_name || '').toLowerCase();
      const cId = (n.entity.source_conn_id || '').toLowerCase();
      if (cName !== connPart && cId !== connPart) return false;
      const db = (n.entity.source_database || '').trim().toLowerCase();
      const sch = (n.entity.schema || '').trim().toLowerCase();
      const tbl = n.entity.table.toLowerCase();
      return (
        (db && `${db}.${tbl}` === rest) ||
        (db && sch && `${db}.${sch}.${tbl}` === rest) ||
        (!db && (tbl === rest || (sch && `${sch}.${tbl}` === rest)))
      );
    });
    if (hits.length === 1) return hits[0]!.id;
    if (hits.length > 1) return '';
  }

  if (key.includes('.')) {
    const parts = key.split('.');
    // P2b: <conn>.<db>.<table> 或 <conn>.<db>.<schema>.<table>
    if (parts.length >= 3) {
      const connPart = parts[0]!.trim().toLowerCase();
      const rest = parts.slice(1).join('.').toLowerCase();
      const hits = tableNodes.filter((n) => {
        if (!isExternalRefEntity(n.entity)) return false;
        const cName = (n.entity.source_conn_name || '').toLowerCase();
        const cId = (n.entity.source_conn_id || '').toLowerCase();
        if (cName !== connPart && cId !== connPart) return false;
        const db = (n.entity.source_database || '').trim().toLowerCase();
        const sch = (n.entity.schema || '').trim().toLowerCase();
        const tbl = n.entity.table.toLowerCase();
        return (db && `${db}.${tbl}` === rest) || (db && sch && `${db}.${sch}.${tbl}` === rest);
      });
      if (hits.length === 1) return hits[0]!.id;
      if (hits.length > 1) return '';
    }

    // P3a: local.<table> 或 local.<schema>.<table>
    if (parts[0]!.trim().toLowerCase() === 'local' && parts.length >= 2) {
      const rest = parts.slice(1).join('.').toLowerCase();
      const hits = tableNodes.filter((n) => {
        if (isExternalRefEntity(n.entity)) return false;
        const sch = (n.entity.schema || '').toLowerCase();
        const tbl = n.entity.table.toLowerCase();
        return n.id.toLowerCase() === rest || tbl === rest || (Boolean(sch) && `${sch}.${tbl}` === rest);
      });
      return hits.length === 1 ? hits[0]!.id : '';
    }

    // P3b: 库级 / 模式级限定匹配
    const pDb = (primaryDatabase || '').trim().toLowerCase();
    const hits = tableNodes.filter((n) => {
      const sch = (n.entity.schema || '').trim().toLowerCase();
      const tbl = n.entity.table.toLowerCase();
      if (isExternalRefEntity(n.entity)) {
        const db = (n.entity.source_database || '').trim().toLowerCase();
        return (Boolean(db) && `${db}.${tbl}` === low) || (Boolean(db && sch) && `${db}.${sch}.${tbl}` === low);
      }
      if (n.id.toLowerCase() === low || (sch && `${sch}.${tbl}` === low)) return true;
      if (pDb && (`${pDb}.${tbl}` === low || (sch && `${pDb}.${sch}.${tbl}` === low))) return true;
      return false;
    });
    return hits.length === 1 ? hits[0]!.id : '';
  }

  // P4: 裸表名匹配
  const bareHits = tableNodes.filter((n) => n.entity.table.toLowerCase() === low);
  if (bareHits.length === 1) return bareHits[0]!.id;
  if (bareHits.length > 1) {
    const allPrimary = bareHits.every((h) => !isExternalRefEntity(h.entity));
    const defSch = (defaultSchema || '').trim().toLowerCase();
    if (allPrimary && defSch) {
      const defHits = bareHits.filter((h) => (h.entity.schema || '').toLowerCase() === defSch);
      if (defHits.length === 1) return defHits[0]!.id;
    }
  }
  return '';
}

/**
 * 解析 [[table]] 或 [[table.column]]（支持跨库自然键如 iam.sys_user.status）：
 * 返回 { nodeId, column }；未命中返回 { nodeId: '', column: '' }。
 */
export function resolveCanvasEntityRef(
  tableNodes: Array<{ id: string; entity: ERNode }>,
  primaryDatabase: string,
  defaultSchema: string,
  rawRef: string,
): { nodeId: string; column: string } {
  const trimmed = (rawRef || '').trim();
  if (!trimmed) return { nodeId: '', column: '' };
  const directNodeId = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, trimmed);
  if (directNodeId) {
    return { nodeId: directNodeId, column: '' };
  }
  const lastDot = trimmed.lastIndexOf('.');
  if (lastDot > 0 && lastDot < trimmed.length - 1) {
    const tblPart = trimmed.slice(0, lastDot).trim();
    const colPart = trimmed.slice(lastDot + 1).trim();
    const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, tblPart);
    if (nid) {
      const node = tableNodes.find((n) => n.id === nid);
      const exactCol = node?.entity.columns.find((c) => c.name.toLowerCase() === colPart.toLowerCase());
      return { nodeId: nid, column: exactCol ? exactCol.name : colPart };
    }
  }
  return { nodeId: '', column: '' };
}
