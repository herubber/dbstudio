import { isWireBytes } from '@/shared/api/types';

// ======================== 一、向量（Vector）识别、解析与 KNN 生成 ========================

export interface ParsedVector {
  dims: number;
  values: number[];
  min: number;
  max: number;
  mean: number;
  norm: number;
  rawLiteral: string;
}

export function isVectorNativeType(nativeType?: string): boolean {
  const t = (nativeType ?? '').toLowerCase().trim();
  return (
    t === 'vector' ||
    t.startsWith('vector(') ||
    t === 'halfvec' ||
    t.startsWith('halfvec(') ||
    t === 'sparsevec' ||
    t.startsWith('sparsevec(')
  );
}

/** O(n) 轻量扫描向量单元格，用于结果网格虚拟滚动快速渲染（不做全量 JSON.parse，1536 维 < 0.05ms） */
export function formatVectorCompact(val: unknown, nativeType?: string): string | null {
  if (val === null || val === undefined || isWireBytes(val)) return null;
  if (!isVectorNativeType(nativeType)) return null;
  const s = typeof val === 'string' ? val.trim() : Array.isArray(val) ? `[${val.join(',')}]` : '';
  if (!s) return null;

  // sparsevec 格式：{1:0.2,5:0.9}/1536
  if (s.startsWith('{') && s.includes('}/')) {
    const slashIdx = s.lastIndexOf('/');
    const dims = Number(s.slice(slashIdx + 1));
    const head = s.slice(0, Math.min(slashIdx + 1, 36));
    return Number.isFinite(dims) ? `sparse(${dims}) ${head}${slashIdx > 36 ? '...' : ''}` : `sparse ${head}`;
  }

  if (!s.startsWith('[') || !s.endsWith(']')) return null;
  const inner = s.slice(1, -1).trim();
  if (!inner) return 'vec(0) []';

  let dims = 1;
  const preview: string[] = [];
  let tokenStart = 0;
  for (let i = 0; i < inner.length; i++) {
    if (inner.charCodeAt(i) === 44 /* ',' */) {
      if (preview.length < 3) {
        const num = Number(inner.slice(tokenStart, i).trim());
        preview.push(Number.isFinite(num) ? formatCompactNum(num) : inner.slice(tokenStart, i).trim());
      }
      tokenStart = i + 1;
      dims++;
    }
  }
  if (preview.length < 3) {
    const tail = inner.slice(tokenStart).trim();
    const num = Number(tail);
    preview.push(Number.isFinite(num) ? formatCompactNum(num) : tail);
  }
  const ellipsis = dims > 3 ? ', ...' : '';
  return `vec(${dims}) [${preview.join(', ')}${ellipsis}]`;
}

function formatCompactNum(n: number): string {
  if (Object.is(n, -0)) return '0';
  const abs = Math.abs(n);
  if (abs === 0) return '0';
  if (abs >= 1000 || abs < 1e-4) return n.toExponential(2);
  return Number(n.toFixed(4)).toString();
}

/** 完整解析向量单元格（供 CellInspectorDrawer 抽屉统计与分布图渲染） */
export function parseVectorCell(val: unknown, nativeType?: string): ParsedVector | null {
  if (val === null || val === undefined || isWireBytes(val)) return null;
  let nums: number[] | null = null;
  let rawLiteral = '';

  if (Array.isArray(val) && val.length > 0 && val.every((x) => typeof x === 'number')) {
    nums = val as number[];
    rawLiteral = `[${nums.join(',')}]`;
  } else if (typeof val === 'string') {
    const s = val.trim();
    const looksLikeVec = s.startsWith('[') && s.endsWith(']') && s.length >= 3;
    if (!looksLikeVec) return null;
    // 若非显式 vector 列，仅当至少包含 3 个纯浮点数才视为向量，避免普通短 JSON 数组误判
    const inner = s.slice(1, -1).trim();
    if (!inner) return null;
    const parts = inner.split(',');
    if (!isVectorNativeType(nativeType) && parts.length < 4) return null;
    const parsed: number[] = [];
    for (let i = 0; i < parts.length; i++) {
      const n = Number(parts[i]!.trim());
      if (!Number.isFinite(n)) return null;
      parsed.push(n);
    }
    if (parsed.length === 0) return null;
    nums = parsed;
    rawLiteral = s;
  }

  if (!nums || nums.length === 0) return null;
  let min = nums[0]!;
  let max = nums[0]!;
  let sum = 0;
  let sumSq = 0;
  for (let i = 0; i < nums.length; i++) {
    const v = nums[i]!;
    if (v < min) min = v;
    if (v > max) max = v;
    sum += v;
    sumSq += v * v;
  }
  return {
    dims: nums.length,
    values: nums,
    min,
    max,
    mean: sum / nums.length,
    norm: Math.sqrt(sumSq),
    rawLiteral,
  };
}

/** 按目标方言生成基于当前向量的 KNN 余弦相似度检索 SQL */
export function buildVectorKNNSQL(
  colName: string,
  rawLiteral: string,
  driver: string,
  tableName = 'your_table',
): string {
  const d = driver.toLowerCase();
  const safeCol = colName || 'embedding';
  const safeTbl = tableName || 'your_table';
  if (d === 'oracle' || d === 'dm' || d === 'oceanbase-oracle') {
    return `SELECT *,\n       VECTOR_DISTANCE(${safeCol}, TO_VECTOR('${rawLiteral}'), COSINE) AS distance\nFROM ${safeTbl}\nORDER BY distance ASC\nFETCH FIRST 10 ROWS ONLY;`;
  }
  if (d === 'tidb') {
    return `SELECT *,\n       VEC_COSINE_DISTANCE(${safeCol}, '${rawLiteral}') AS distance\nFROM ${safeTbl}\nORDER BY distance ASC\nLIMIT 10;`;
  }
  if (d === 'mariadb') {
    return `SELECT *,\n       VEC_DISTANCE_COSINE(${safeCol}, VEC_FromText('${rawLiteral}')) AS distance\nFROM ${safeTbl}\nORDER BY distance ASC\nLIMIT 10;`;
  }
  if (d.includes('mysql') || d === 'oceanbase-mysql') {
    return `SELECT *,\n       cosine_distance(${safeCol}, '${rawLiteral}') AS distance\nFROM ${safeTbl}\nORDER BY distance ASC\nLIMIT 10;`;
  }
  // PostgreSQL / KingbaseES V9R1 / openGauss / PolarDB-PG 等
  return `-- KingbaseES V9R1 / pgvector 余弦相似度 KNN Top-10 检索\nSELECT *,\n       1 - (${safeCol} <=> '${rawLiteral}'::vector) AS similarity\nFROM ${safeTbl}\nORDER BY ${safeCol} <=> '${rawLiteral}'::vector\nLIMIT 10;`;
}

// ======================== 二、GIS 空间（WKB / EWKB / WKT / GeoJSON）纯离线解析 ========================

export type Coord2D = [number, number];

export interface ParsedGeometry {
  type: string;
  srid?: number;
  points: Coord2D[];
  lines: Coord2D[][];
  /** 每个多边形由外环 + 可选内孔环组成 */
  polygons: Coord2D[][][];
  pointCount: number;
  bbox: { minX: number; minY: number; maxX: number; maxY: number } | null;
  wkt: string;
  geojson: string;
}

export function isSpatialNativeType(nativeType?: string): boolean {
  const t = (nativeType ?? '').toLowerCase().trim();
  return (
    t.startsWith('geometry') ||
    t.startsWith('geography') ||
    t === 'geo' ||
    t === 'point' ||
    t === 'linestring' ||
    t === 'polygon' ||
    t === 'multipoint' ||
    t === 'multilinestring' ||
    t === 'multipolygon' ||
    t === 'geometrycollection' ||
    t === 'sdo_geometry'
  );
}

/** 将字节数组或 hex 串解为标准 WKB/EWKB 几何对象（兼容 PostGIS/Kingbase EWKB 与 MySQL 4 字节 SRID 头） */
function hexToBytes(hex: string): Uint8Array | null {
  const clean = hex.startsWith('\\x') || hex.startsWith('0x') ? hex.slice(2) : hex;
  if (clean.length < 18 || clean.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(clean)) return null;
  const out = new Uint8Array(clean.length / 2);
  for (let i = 0; i < out.length; i++) {
    out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

function base64ToBytes(b64: string): Uint8Array | null {
  try {
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  } catch {
    return null;
  }
}

interface RawGeomNode {
  type: string;
  srid?: number;
  coord?: Coord2D;
  coords?: Coord2D[];
  rings?: Coord2D[][];
  children?: RawGeomNode[];
}

function parseWKBBytes(rawBytes: Uint8Array): RawGeomNode | null {
  if (rawBytes.length < 9) return null;

  const tryRead = (bytes: Uint8Array, initialSrid?: number): RawGeomNode | null => {
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    let offset = 0;

    const readGeom = (): RawGeomNode | null => {
      if (offset + 5 > dv.byteLength) return null;
      const byteOrder = dv.getUint8(offset);
      if (byteOrder !== 0 && byteOrder !== 1) return null;
      const le = byteOrder === 1;
      offset += 1;

      const rawType = dv.getUint32(offset, le);
      offset += 4;

      const hasSRID = (rawType & 0x20000000) !== 0;
      const hasZ = (rawType & 0x80000000) !== 0;
      const hasM = (rawType & 0x40000000) !== 0;
      let baseType = rawType & 0x0fffffff;
      let dims = 2;
      if (hasZ) dims++;
      if (hasM) dims++;
      // ISO WKB (1000..3007)
      if (baseType >= 3000 && baseType < 4000) {
        baseType -= 3000;
        dims = 4;
      } else if (baseType >= 2000 && baseType < 3000) {
        baseType -= 2000;
        dims = 3;
      } else if (baseType >= 1000 && baseType < 2000) {
        baseType -= 1000;
        dims = 3;
      }

      let srid = initialSrid;
      if (hasSRID) {
        if (offset + 4 > dv.byteLength) return null;
        srid = dv.getUint32(offset, le);
        offset += 4;
      }

      const readCoord = (): Coord2D | null => {
        if (offset + dims * 8 > dv.byteLength) return null;
        const x = dv.getFloat64(offset, le);
        const y = dv.getFloat64(offset + 8, le);
        offset += dims * 8;
        if (!Number.isFinite(x) || !Number.isFinite(y)) return null;
        return [x, y];
      };

      const readRing = (): Coord2D[] | null => {
        if (offset + 4 > dv.byteLength) return null;
        const cnt = dv.getUint32(offset, le);
        offset += 4;
        if (cnt > 200000) return null;
        const arr: Coord2D[] = [];
        for (let i = 0; i < cnt; i++) {
          const pt = readCoord();
          if (!pt) return null;
          arr.push(pt);
        }
        return arr;
      };

      switch (baseType) {
        case 1: {
          const pt = readCoord();
          return pt ? { type: 'Point', srid, coord: pt } : null;
        }
        case 2: {
          const line = readRing();
          return line ? { type: 'LineString', srid, coords: line } : null;
        }
        case 3: {
          if (offset + 4 > dv.byteLength) return null;
          const numRings = dv.getUint32(offset, le);
          offset += 4;
          if (numRings > 20000) return null;
          const rings: Coord2D[][] = [];
          for (let i = 0; i < numRings; i++) {
            const ring = readRing();
            if (!ring) return null;
            rings.push(ring);
          }
          return { type: 'Polygon', srid, rings };
        }
        case 4:
        case 5:
        case 6:
        case 7: {
          if (offset + 4 > dv.byteLength) return null;
          const num = dv.getUint32(offset, le);
          offset += 4;
          if (num > 50000) return null;
          const children: RawGeomNode[] = [];
          for (let i = 0; i < num; i++) {
            const ch = readGeom();
            if (!ch) return null;
            children.push(ch);
          }
          const names: Record<number, string> = {
            4: 'MultiPoint',
            5: 'MultiLineString',
            6: 'MultiPolygon',
            7: 'GeometryCollection',
          };
          return { type: names[baseType]!, srid, children };
        }
        default:
          return null;
      }
    };

    const res = readGeom();
    return res;
  };

  // 先尝试标准 WKB / PostGIS EWKB
  const direct = tryRead(rawBytes);
  if (direct) return direct;

  // 再尝试 MySQL 内部几何格式：前 4 字节小端 SRID + 标准 WKB
  if (rawBytes.length >= 13) {
    const dv = new DataView(rawBytes.buffer, rawBytes.byteOffset, 4);
    const mysqlSrid = dv.getUint32(0, true);
    return tryRead(rawBytes.subarray(4), mysqlSrid > 0 ? mysqlSrid : undefined);
  }
  return null;
}

function parseCoordPairList(raw: string): Coord2D[] {
  const out: Coord2D[] = [];
  for (const part of raw.split(',')) {
    const nums = part
      .trim()
      .split(/\s+/)
      .map((s) => Number(s));
    if (nums.length >= 2 && Number.isFinite(nums[0]) && Number.isFinite(nums[1])) {
      out.push([nums[0]!, nums[1]!]);
    }
  }
  return out;
}

function splitTopParenGroups(raw: string): string[] {
  const groups: string[] = [];
  let depth = 0;
  let start = -1;
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (ch === '(') {
      if (depth === 0) start = i + 1;
      depth++;
    } else if (ch === ')') {
      depth--;
      if (depth === 0 && start >= 0) {
        groups.push(raw.slice(start, i).trim());
        start = -1;
      }
    }
  }
  return groups;
}

function parseWKTString(raw: string): RawGeomNode | null {
  let s = raw.trim();
  let srid: number | undefined;
  const sridMatch = /^SRID=(\d+)\s*;\s*(.*)$/i.exec(s);
  if (sridMatch) {
    srid = Number(sridMatch[1]);
    s = sridMatch[2]!.trim();
  }
  const headMatch = /^(MULTI(?:POINT|LINESTRING|POLYGON)|POINT|LINESTRING|POLYGON)\s*(?:Z|M|ZM)?\s*\(([\s\S]*)\)$/i.exec(s);
  if (!headMatch) return null;
  const kind = headMatch[1]!.toUpperCase();
  const inner = headMatch[2]!.trim();

  switch (kind) {
    case 'POINT': {
      const pts = parseCoordPairList(inner);
      return pts[0] ? { type: 'Point', srid, coord: pts[0] } : null;
    }
    case 'LINESTRING': {
      const pts = parseCoordPairList(inner);
      return pts.length > 0 ? { type: 'LineString', srid, coords: pts } : null;
    }
    case 'POLYGON': {
      const rings = splitTopParenGroups(inner).map(parseCoordPairList).filter((r) => r.length > 0);
      return rings.length > 0 ? { type: 'Polygon', srid, rings } : null;
    }
    case 'MULTIPOINT': {
      const groups = splitTopParenGroups(inner);
      const pts = groups.length > 0 ? groups.flatMap(parseCoordPairList) : parseCoordPairList(inner);
      return pts.length > 0
        ? { type: 'MultiPoint', srid, children: pts.map((c) => ({ type: 'Point', coord: c })) }
        : null;
    }
    case 'MULTILINESTRING': {
      const lines = splitTopParenGroups(inner).map(parseCoordPairList).filter((l) => l.length > 0);
      return lines.length > 0
        ? { type: 'MultiLineString', srid, children: lines.map((l) => ({ type: 'LineString', coords: l })) }
        : null;
    }
    case 'MULTIPOLYGON': {
      const polyGroups = splitTopParenGroups(inner);
      const children: RawGeomNode[] = [];
      for (const pg of polyGroups) {
        const rings = splitTopParenGroups(pg).map(parseCoordPairList).filter((r) => r.length > 0);
        if (rings.length > 0) children.push({ type: 'Polygon', rings });
      }
      return children.length > 0 ? { type: 'MultiPolygon', srid, children } : null;
    }
    default:
      return null;
  }
}

function parseGeoJSONObject(obj: unknown): RawGeomNode | null {
  if (!obj || typeof obj !== 'object') return null;
  const g = obj as Record<string, unknown>;
  if (g.type === 'Feature' && g.geometry) return parseGeoJSONObject(g.geometry);
  const t = typeof g.type === 'string' ? g.type : '';
  const c = g.coordinates;
  const toPair = (p: unknown): Coord2D | null =>
    Array.isArray(p) && p.length >= 2 && typeof p[0] === 'number' && typeof p[1] === 'number'
      ? [p[0], p[1]]
      : null;

  switch (t) {
    case 'Point': {
      const pt = toPair(c);
      return pt ? { type: 'Point', coord: pt } : null;
    }
    case 'LineString': {
      if (!Array.isArray(c)) return null;
      const pts = c.map(toPair).filter((x): x is Coord2D => x !== null);
      return pts.length > 0 ? { type: 'LineString', coords: pts } : null;
    }
    case 'Polygon': {
      if (!Array.isArray(c)) return null;
      const rings = c
        .map((r) => (Array.isArray(r) ? r.map(toPair).filter((x): x is Coord2D => x !== null) : []))
        .filter((r) => r.length > 0);
      return rings.length > 0 ? { type: 'Polygon', rings } : null;
    }
    case 'MultiPoint': {
      if (!Array.isArray(c)) return null;
      const pts = c.map(toPair).filter((x): x is Coord2D => x !== null);
      return pts.length > 0
        ? { type: 'MultiPoint', children: pts.map((pt) => ({ type: 'Point', coord: pt })) }
        : null;
    }
    case 'MultiLineString': {
      if (!Array.isArray(c)) return null;
      const children = c
        .map((l) => (Array.isArray(l) ? l.map(toPair).filter((x): x is Coord2D => x !== null) : []))
        .filter((l) => l.length > 0)
        .map((coords) => ({ type: 'LineString', coords }));
      return children.length > 0 ? { type: 'MultiLineString', children } : null;
    }
    case 'MultiPolygon': {
      if (!Array.isArray(c)) return null;
      const children = c
        .map((p) =>
          Array.isArray(p)
            ? p
                .map((r) => (Array.isArray(r) ? r.map(toPair).filter((x): x is Coord2D => x !== null) : []))
                .filter((r) => r.length > 0)
            : [],
        )
        .filter((rings) => rings.length > 0)
        .map((rings) => ({ type: 'Polygon', rings }));
      return children.length > 0 ? { type: 'MultiPolygon', children } : null;
    }
    case 'GeometryCollection': {
      const geoms = Array.isArray(g.geometries)
        ? g.geometries.map(parseGeoJSONObject).filter((x): x is RawGeomNode => x !== null)
        : [];
      return geoms.length > 0 ? { type: 'GeometryCollection', children: geoms } : null;
    }
    default:
      return null;
  }
}

function fmtCoord(c: Coord2D): string {
  return `${Number(c[0].toFixed(6))} ${Number(c[1].toFixed(6))}`;
}

function nodeToWKT(node: RawGeomNode): string {
  const body = (() => {
    switch (node.type) {
      case 'Point':
        return node.coord ? `POINT(${fmtCoord(node.coord)})` : 'POINT EMPTY';
      case 'LineString':
        return `LINESTRING(${(node.coords ?? []).map(fmtCoord).join(', ')})`;
      case 'Polygon':
        return `POLYGON(${(node.rings ?? []).map((r) => `(${r.map(fmtCoord).join(', ')})`).join(', ')})`;
      case 'MultiPoint':
        return `MULTIPOINT(${(node.children ?? []).map((ch) => (ch.coord ? `(${fmtCoord(ch.coord)})` : '')).filter(Boolean).join(', ')})`;
      case 'MultiLineString':
        return `MULTILINESTRING(${(node.children ?? []).map((ch) => `(${(ch.coords ?? []).map(fmtCoord).join(', ')})`).join(', ')})`;
      case 'MultiPolygon':
        return `MULTIPOLYGON(${(node.children ?? [])
          .map((ch) => `(${(ch.rings ?? []).map((r) => `(${r.map(fmtCoord).join(', ')})`).join(', ')})`)
          .join(', ')})`;
      case 'GeometryCollection':
        return `GEOMETRYCOLLECTION(${(node.children ?? []).map(nodeToWKT).join(', ')})`;
      default:
        return node.type.toUpperCase();
    }
  })();
  return node.srid ? `SRID=${node.srid};${body}` : body;
}

function nodeToGeoJSONObj(node: RawGeomNode): Record<string, unknown> {
  switch (node.type) {
    case 'Point':
      return { type: 'Point', coordinates: node.coord ?? [] };
    case 'LineString':
      return { type: 'LineString', coordinates: node.coords ?? [] };
    case 'Polygon':
      return { type: 'Polygon', coordinates: node.rings ?? [] };
    case 'MultiPoint':
      return { type: 'MultiPoint', coordinates: (node.children ?? []).map((c) => c.coord).filter(Boolean) };
    case 'MultiLineString':
      return { type: 'MultiLineString', coordinates: (node.children ?? []).map((c) => c.coords ?? []) };
    case 'MultiPolygon':
      return { type: 'MultiPolygon', coordinates: (node.children ?? []).map((c) => c.rings ?? []) };
    default:
      return { type: 'GeometryCollection', geometries: (node.children ?? []).map(nodeToGeoJSONObj) };
  }
}

function finalizeGeometry(root: RawGeomNode): ParsedGeometry {
  const points: Coord2D[] = [];
  const lines: Coord2D[][] = [];
  const polygons: Coord2D[][][] = [];

  const collect = (n: RawGeomNode) => {
    if (n.type === 'Point' && n.coord) points.push(n.coord);
    else if (n.type === 'LineString' && n.coords) lines.push(n.coords);
    else if (n.type === 'Polygon' && n.rings) polygons.push(n.rings);
    else if (n.children) n.children.forEach(collect);
  };
  collect(root);

  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  let pointCount = 0;

  const touch = (c: Coord2D) => {
    pointCount++;
    if (c[0] < minX) minX = c[0];
    if (c[1] < minY) minY = c[1];
    if (c[0] > maxX) maxX = c[0];
    if (c[1] > maxY) maxY = c[1];
  };
  points.forEach(touch);
  lines.forEach((l) => l.forEach(touch));
  polygons.forEach((p) => p.forEach((r) => r.forEach(touch)));

  return {
    type: root.type,
    srid: root.srid,
    points,
    lines,
    polygons,
    pointCount,
    bbox: pointCount > 0 ? { minX, minY, maxX, maxY } : null,
    wkt: nodeToWKT(root),
    geojson: JSON.stringify(nodeToGeoJSONObj(root), null, 2),
  };
}

/** 解析任意来源的 GIS 空间单元格（EWKB Hex / WKB BLOB / WKT / EWKT / GeoJSON） */
export function parseSpatialCell(val: unknown, nativeType?: string): ParsedGeometry | null {
  if (val === null || val === undefined) return null;

  if (isWireBytes(val)) {
    if (!isSpatialNativeType(nativeType)) return null;
    const bytes = base64ToBytes(val.$bytes);
    if (!bytes) return null;
    const node = parseWKBBytes(bytes);
    return node ? finalizeGeometry(node) : null;
  }

  if (typeof val === 'object') {
    const node = parseGeoJSONObject(val);
    return node ? finalizeGeometry(node) : null;
  }

  if (typeof val === 'string') {
    const s = val.trim();
    if (!s) return null;
    // 1. WKT / EWKT
    if (/^(?:SRID=\d+\s*;\s*)?(?:MULTI(?:POINT|LINESTRING|POLYGON)|POINT|LINESTRING|POLYGON)\s*/i.test(s)) {
      const node = parseWKTString(s);
      if (node) return finalizeGeometry(node);
    }
    // 2. GeoJSON 字符串
    if (s.startsWith('{') && s.endsWith('}') && s.includes('"coordinates"')) {
      try {
        const node = parseGeoJSONObject(JSON.parse(s));
        if (node) return finalizeGeometry(node);
      } catch {
        // 忽略非法 JSON
      }
    }
    // 3. PostGIS / Kingbase EWKB Hex 字符串（通常以 01 / 00 开头）
    if (isSpatialNativeType(nativeType) || /^(?:\\x|0x)?0[01][0-9a-fA-F]{16,}$/.test(s)) {
      const bytes = hexToBytes(s);
      if (bytes) {
        const node = parseWKBBytes(bytes);
        if (node) return finalizeGeometry(node);
      }
    }
  }
  return null;
}

/** 面向结果网格单元格的紧凑 GIS 摘要（避免展示一长串 EWKB Hex 或 <BLOB>） */
export function formatSpatialCompact(val: unknown, nativeType?: string): string | null {
  if (!isSpatialNativeType(nativeType)) {
    // 非显式空间列只对明显 WKT 字符串做友好识别，不误解析普通 Hex 字符串
    if (typeof val !== 'string' || !/^(?:SRID=\d+\s*;\s*)?(?:POINT|LINESTRING|POLYGON|MULTI)/i.test(val.trim())) {
      return null;
    }
  }
  const geom = parseSpatialCell(val, nativeType);
  if (!geom) return null;
  const sridTag = geom.srid ? ` [${geom.srid}]` : '';
  if (geom.type === 'Point' && geom.points[0]) {
    const [x, y] = geom.points[0];
    return `POINT(${Number(x.toFixed(4))}, ${Number(y.toFixed(4))})${sridTag}`;
  }
  return `${geom.type.toUpperCase()} (${geom.pointCount} pts)${sridTag}`;
}
