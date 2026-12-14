/**
 * DBStudio 双层全自动 E2E 回归测试套件（100% 本地离线运行，无需外网）：
 *   Tier 1: 单二进制 HTTP OpenAPI + WebSocket 全链路回归（含 Phase 1~4 全能力）
 *   Tier 2: 真浏览器 Playwright Headless Chrome 全交互 UI 自动化测试（含零外网 CDN 强制断言）
 *
 * 运行方式：make e2e  或  bun run e2e/run.ts
 */

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { createRequire } from 'node:module';

const ROOT_DIR = path.resolve(import.meta.dir, '..');
const BIN_PATH = path.join(ROOT_DIR, 'bin', 'dbstudio');
const ARTIFACTS_DIR = path.join(ROOT_DIR, 'e2e', 'artifacts');

// 从 web/node_modules 加载本地已安装的 playwright-core
const webRequire = createRequire(path.join(ROOT_DIR, 'web', 'package.json'));

function assert(cond: unknown, message: string): asserts cond {
  if (!cond) {
    throw new Error(`断言失败: ${message}`);
  }
}

function findLocalChrome(): string | undefined {
  const candidates = [
    process.env.CHROME_PATH,
    '/usr/bin/google-chrome-stable',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ].filter(Boolean) as string[];
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  return undefined;
}

async function waitForHealth(baseUrl: string, timeoutMs = 15_000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseUrl}/api/v1/health`);
      if (res.ok) return;
    } catch {
      // 等待服务拉起
    }
    await Bun.sleep(150);
  }
  throw new Error(`等待 DBStudio 服务就绪超时 (${baseUrl})`);
}

async function runTier1ApiWsE2E(baseUrl: string, wsUrl: string, tmpDir: string, mockAIUrl: string) {
  console.log('\n=== [Tier 1] 单二进制 HTTP OpenAPI + WebSocket 全链路 E2E ===');

  // 1. 保存 SQLite 文件库连接
  const dbFile = path.join(tmpDir, 'tier1.db');
  const connRes = await (
    await fetch(`${baseUrl}/api/v1/connections`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ name: 'T1-SQLite', driver: 'sqlite', file_path: dbFile }),
    })
  ).json();
  assert(connRes.conn_id, '保存 SQLite 连接应返回 conn_id');

  // 2. WS 握手 + 打开持久会话
  const ws = new WebSocket(wsUrl);
  await new Promise<void>((resolve, reject) => {
    ws.onopen = () => resolve();
    ws.onerror = () => reject(new Error('WS 连接失败'));
  });

  const waitWS = (pred: (m: any) => boolean, ms = 8000) =>
    new Promise<any>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('WS 等待超时')), ms);
      const onMsg = (ev: MessageEvent) => {
        const msg = JSON.parse(String(ev.data));
        if (pred(msg)) {
          clearTimeout(timer);
          ws.removeEventListener('message', onMsg);
          resolve(msg);
        }
      };
      ws.addEventListener('message', onMsg);
    });

  const helloP = waitWS((m) => m.type === 'system.hello.ok');
  ws.send(JSON.stringify({ type: 'system.hello', id: 'h1', ts: Date.now(), payload: { protocol_version: 1, client: 'e2e-t1' } }));
  const hello = await helloP;
  const clientId = hello.payload.client_id as string;
  assert(clientId, 'WS 握手应分配 client_id');

  const openRes = await (
    await fetch(`${baseUrl}/api/v1/sessions/open`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session_id: 't1-sess', conn_id: connRes.conn_id, mode: 'persistent', owner_client_id: clientId }),
    })
  ).json();
  const sid = openRes.session_id as string;
  assert(sid === 't1-sess', '会话应正常打开');

  const execWS = async (sql: string) => {
    const qid = `q-${Math.random().toString(36).slice(2, 8)}`;
    const rows: unknown[][] = [];
    let cols: any[] = [];
    const doneP = new Promise<{ cols: any[]; rows: unknown[][]; summary: any }>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`SQL 超时: ${sql}`)), 8000);
      const onMsg = (ev: MessageEvent) => {
        const m = JSON.parse(String(ev.data));
        if (m.type === 'query.meta' && m.payload.query_id === qid) cols = m.payload.columns;
        if (m.type === 'query.chunk' && m.payload.query_id === qid) rows.push(...m.payload.rows);
        if (m.type === 'query.done' && m.payload.query_id === qid) {
          clearTimeout(timer);
          ws.removeEventListener('message', onMsg);
          resolve({ cols, rows, summary: m.payload });
        }
        if (m.type === 'query.error' && m.payload.query_id === qid) {
          clearTimeout(timer);
          ws.removeEventListener('message', onMsg);
          reject(new Error(m.payload.error?.message || 'query error'));
        }
      };
      ws.addEventListener('message', onMsg);
    });
    ws.send(JSON.stringify({ type: 'query.start', id: `s-${qid}`, ts: Date.now(), payload: { query_id: qid, session_id: sid, sql } }));
    return doneP;
  };

  // 3. Phase 4：可视化设计表建两张关联表（部门 + 员工）并触发 SQLite 整表重建改表
  const deptPlan = await (
    await fetch(`${baseUrl}/api/v1/schema/table/preview`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        session_id: sid,
        mode: 'create',
        desired: {
          name: 'departments',
          kind: 'table',
          columns: [
            { name: 'id', ordinal: 1, data_type: 'INTEGER', nullable: false, auto_increment: true, is_primary_key: true },
            { name: 'dept_name', ordinal: 2, data_type: 'TEXT', nullable: false, auto_increment: false, is_primary_key: false },
          ],
          primary_key: ['id'],
          indexes: [],
          foreign_keys: [],
          checks: [],
          triggers: [],
        },
      }),
    })
  ).json();
  assert(deptPlan.statements?.length >= 1, '建表 DDL 预览应返回语句');
  const applyDept = await fetch(`${baseUrl}/api/v1/schema/ddl/apply`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ session_id: sid, statements: deptPlan.statements }),
  });
  assert(applyDept.ok, '应用 departments 建表应成功');

  const empPlan = await (
    await fetch(`${baseUrl}/api/v1/schema/table/preview`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        session_id: sid,
        mode: 'create',
        desired: {
          name: 'employees',
          kind: 'table',
          columns: [
            { name: 'id', ordinal: 1, data_type: 'INTEGER', nullable: false, auto_increment: true, is_primary_key: true },
            { name: 'dept_id', ordinal: 2, data_type: 'INTEGER', nullable: false, auto_increment: false, is_primary_key: false },
            { name: 'emp_name', ordinal: 3, data_type: 'TEXT', nullable: false, auto_increment: false, is_primary_key: false },
          ],
          primary_key: ['id'],
          indexes: [{ name: 'idx_emp_dept', columns: ['dept_id'], unique: false, primary: false }],
          foreign_keys: [{ name: 'fk_emp_dept', columns: ['dept_id'], ref_table: 'departments', ref_columns: ['id'], on_delete: 'CASCADE' }],
          checks: [],
          triggers: [],
        },
      }),
    })
  ).json();
  assert((await fetch(`${baseUrl}/api/v1/schema/ddl/apply`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ session_id: sid, statements: empPlan.statements }),
  })).ok, '应用 employees 建表应成功');

  // 4. 写入数据 + 流式查询 + 智能补全 + 乐观锁编辑 + 事务回滚
  await execWS("INSERT INTO departments (id, dept_name) VALUES (1, '架构部')");
  await execWS("INSERT INTO employees (id, dept_id, emp_name) VALUES (100, 1, '李工')");
  const qRes = await execWS('SELECT id, emp_name FROM employees ORDER BY id');
  assert(qRes.rows.length === 1 && qRes.rows[0]![1] === '李工', '流式查询结果不符');

  const compRes = await (
    await fetch(`${baseUrl}/api/v1/query/complete`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session_id: sid, sql: 'SELECT * FROM ', cursor_pos: 14 }),
    })
  ).json();
  assert(compRes.context === 'table_ref' && compRes.items.some((i: any) => i.label === 'employees'), 'FROM 空格智能补全未命中 employees');

  // 5. Phase 4 ER 图 & 数据字典（Markdown + 零外链 HTML）& SQL 历史/收藏夹验证
  const erRes = await (
    await fetch(`${baseUrl}/api/v1/schema/er`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session_id: sid }),
    })
  ).json();
  assert(erRes.nodes.length === 2 && erRes.edges.length === 1, `ER 节点/边数量异常: ${JSON.stringify(erRes)}`);

  const htmlDict = await (
    await fetch(`${baseUrl}/api/v1/schema/dictionary`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session_id: sid, format: 'html' }),
    })
  ).json();
  assert(htmlDict.table_count === 2 && !/https?:\/\//i.test(htmlDict.content), '离线 HTML 数据字典不得含外网链接');

  // 给异步历史落盘一点写入时间
  await Bun.sleep(150);
  const histRes = await (await fetch(`${baseUrl}/api/v1/history?q=employees`)).json();
  assert(histRes.items.length >= 1, 'SQL 执行历史应已自动落盘');

  const snpSaved = await (
    await fetch(`${baseUrl}/api/v1/snippets`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ title: '员工查询', category: '常用', sql: 'SELECT * FROM employees', updated_at_ms: Date.now() }),
    })
  ).json();
  assert(snpSaved.id, '保存 SQL 收藏片段应返回 id');

  // 6. Phase 5：7 合 1 流式数据搬运（XLSX 导出 / .dbbak 备份预检拓扑恢复 / CSV 上传预检导入 / 跨库在线直传）
  const waitJobDone = async (jobId: string, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const rec = await (await fetch(`${baseUrl}/api/v1/jobs/${jobId}`)).json();
      if (rec.status === 'completed' || rec.status === 'failed' || rec.status === 'cancelled') {
        return rec;
      }
      await Bun.sleep(100);
    }
    throw new Error(`等待后台任务完成超时: ${jobId}`);
  };

  // 6.1 流式部分导出原生 Excel (.xlsx)（列裁剪 + WHERE 过滤 + LIMIT）并校验 ZIP/OOXML 产物头
  const browseRes = await (
    await fetch(`${baseUrl}/api/v1/catalog/browse`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id, table: 'employees' }),
    })
  ).json();
  assert(
    browseRes.tables?.length >= 2 && browseRes.columns?.length === 3,
    `目录联动速查 /api/v1/catalog/browse 返回异常: ${JSON.stringify(browseRes)}`,
  );

  const expJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/export`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        conn_id: connRes.conn_id,
        table: 'employees',
        columns: ['id', 'emp_name'],
        where_clause: 'id >= 100',
        limit: 10,
        format: 'xlsx',
      }),
    })
  ).json();
  assert(expJob.id, '导出 XLSX 任务应返回 job id');
  const expDone = await waitJobDone(expJob.id);
  assert(expDone.status === 'completed' && expDone.rows_done === 1, `XLSX 部分导出状态异常: ${JSON.stringify(expDone)}`);
  const xlsxResp = await fetch(`${baseUrl}/api/v1/jobs/${expJob.id}/artifact`);
  assert(xlsxResp.ok, '下载 XLSX 产物应返回 200');
  const xlsxBytes = new Uint8Array(await xlsxResp.arrayBuffer());
  assert(xlsxBytes.length > 100 && xlsxBytes[0] === 0x50 && xlsxBytes[1] === 0x4b, 'XLSX 产物应为合法 ZIP/OOXML 文件');

  // 6.1b 验证本地 upload 目录扫描 + 多表外键拓扑规划（逆序传参自动纠正为 departments → employees）
  const localUploadsRes = await (await fetch(`${baseUrl}/api/v1/pipeline/uploads?kind=all`)).json();
  assert(Array.isArray(localUploadsRes.search_dirs) && localUploadsRes.search_dirs.length >= 1, '扫描 upload 目录应返回 search_dirs');
  const orderPlan = await (
    await fetch(`${baseUrl}/api/v1/pipeline/import/plan-order`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id, tables: ['employees', 'departments'] }),
    })
  ).json();
  assert(
    orderPlan.ordered_tables?.[0] === 'departments' && orderPlan.ordered_tables?.[1] === 'employees',
    `外键拓扑排序规划异常: ${JSON.stringify(orderPlan)}`,
  );

  // 6.2 .dbbak 一致性快照备份 → 上传 → 预检 → 拓扑恢复到新 SQLite 库并验证外键与数据无损
  const bakJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/backup`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id, consistent_snapshot: true, include_views: true, include_routines: true }),
    })
  ).json();
  const bakDone = await waitJobDone(bakJob.id);
  assert(bakDone.status === 'completed' && bakDone.tables_done === 2, `备份状态异常: ${JSON.stringify(bakDone)}`);
  const bakBuf = await (await fetch(`${baseUrl}/api/v1/jobs/${bakJob.id}/artifact`)).arrayBuffer();

  const bakFd = new FormData();
  bakFd.append('file', new Blob([bakBuf], { type: 'application/octet-stream' }), 't1.dbbak');
  const bakUp = await (await fetch(`${baseUrl}/api/v1/pipeline/upload`, { method: 'POST', body: bakFd })).json();
  assert(bakUp.upload_id, '上传 .dbbak 应返回 upload_id');

  const inspectRes = await (
    await fetch(`${baseUrl}/api/v1/pipeline/backup/inspect`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ upload_id: bakUp.upload_id }),
    })
  ).json();
  assert(inspectRes.tables?.length === 2 && inspectRes.total_rows === 2, `备份预检异常: ${JSON.stringify(inspectRes)}`);

  const restoreDbFile = path.join(tmpDir, 'tier1-restored.db');
  const dstConnRes = await (
    await fetch(`${baseUrl}/api/v1/connections`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ name: 'T1-SQLite-Restored', driver: 'sqlite', file_path: restoreDbFile }),
    })
  ).json();
  const rstJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/restore`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ upload_id: bakUp.upload_id, target_conn_id: dstConnRes.conn_id, drop_if_exists: true }),
    })
  ).json();
  const rstDone = await waitJobDone(rstJob.id);
  assert(rstDone.status === 'completed' && rstDone.rows_done === 2, `拓扑恢复失败: ${JSON.stringify(rstDone)}`);

  // 6.3 CSV 上传预检 + 流式批量导入到恢复库的 departments 表
  const csvFd = new FormData();
  csvFd.append('file', new Blob(['id,dept_name\n2,研发中心\n3,数据平台部\n'], { type: 'text/csv' }), 'depts.csv');
  const csvUp = await (await fetch(`${baseUrl}/api/v1/pipeline/upload`, { method: 'POST', body: csvFd })).json();
  const impPreview = await (
    await fetch(`${baseUrl}/api/v1/pipeline/import/preview`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        upload_id: csvUp.upload_id,
        filename: 'depts.csv',
        format: 'csv',
        conn_id: dstConnRes.conn_id,
        table: 'departments',
      }),
    })
  ).json();
  assert(impPreview.auto_mappings?.length === 2 && impPreview.estimated_rows === 2, `CSV 预检异常: ${JSON.stringify(impPreview)}`);

  const impJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/import`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        upload_id: csvUp.upload_id,
        format: 'csv',
        conn_id: dstConnRes.conn_id,
        table: 'departments',
        mappings: impPreview.auto_mappings,
      }),
    })
  ).json();
  const impDone = await waitJobDone(impJob.id);
  assert(impDone.status === 'completed' && impDone.rows_done === 2, `CSV 导入失败: ${JSON.stringify(impDone)}`);

  // 6.4 跨库在线直传（把 3 行 departments + 1 行 employees 从目标库直传到第三个干净 SQLite 库）
  const xferDbFile = path.join(tmpDir, 'tier1-transfer.db');
  const xferConnRes = await (
    await fetch(`${baseUrl}/api/v1/connections`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ name: 'T1-SQLite-Xfer', driver: 'sqlite', file_path: xferDbFile }),
    })
  ).json();
  const xferJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/transfer`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source_conn_id: dstConnRes.conn_id,
        target_conn_id: xferConnRes.conn_id,
        include_data: true,
        drop_if_exists: true,
      }),
    })
  ).json();
  const xferDone = await waitJobDone(xferJob.id);
  assert(xferDone.status === 'completed' && xferDone.rows_done === 4, `跨库在线直传失败: ${JSON.stringify(xferDone)}`);

  // 7. Phase 6：双向结构两步制比对 + 主键流式数据比对与后台同步收敛
  const cmpCaps = await (await fetch(`${baseUrl}/api/v1/compare/capabilities`)).json();
  assert(typeof cmpCaps.available === 'boolean', 'compare capabilities 应返回 available 布尔状态');

  // 7.1 向源库加一列并在目标库做差异化数据改动，测试结构两步制比对与应用
  await execWS('ALTER TABLE departments ADD COLUMN location TEXT');
  const schDiff = await (
    await fetch(`${baseUrl}/api/v1/compare/schema`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { conn_id: connRes.conn_id },
        target: { conn_id: xferConnRes.conn_id },
        include_views: true,
      }),
    })
  ).json();
  const deptDiff = schDiff.items?.find((i: any) => i.name === 'departments');
  assert(deptDiff && deptDiff.action === 'alter' && deptDiff.statements.length > 0, `结构比对未检出 departments 新增列: ${JSON.stringify(schDiff)}`);
  const applySch = await (
    await fetch(`${baseUrl}/api/v1/compare/schema/apply`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ target: { conn_id: xferConnRes.conn_id }, statements: deptDiff.statements, stop_on_error: true }),
    })
  ).json();
  assert(applySch.failed_count === 0 && applySch.executed_count >= 1, `结构同步应用失败: ${JSON.stringify(applySch)}`);

  // 7.2 数据流式归并比对 + 差异复核表导出 + SyncProfile CRUD + 带前置 .dbbak 备份与后置 VACUUM 的增量同步审计验证
  const profSaved = await (
    await fetch(`${baseUrl}/api/v1/compare/profiles`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        id: '',
        name: 'E2E割接方案',
        description: '自动化验证方案',
        config_json: JSON.stringify({ table_rules: [{ table: 'departments', sync_mode: 'upsert' }] }),
        created_at_ms: 0,
        updated_at_ms: 0,
      }),
    })
  ).json();
  assert(profSaved.id, `保存 SyncProfile 失败: ${JSON.stringify(profSaved)}`);
  const profList = await (await fetch(`${baseUrl}/api/v1/compare/profiles`)).json();
  assert(profList.profiles?.some((p: any) => p.id === profSaved.id), 'SyncProfile 列表未包含刚保存的方案');

  const dataDiff1 = await (
    await fetch(`${baseUrl}/api/v1/compare/data`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { conn_id: connRes.conn_id },
        target: { conn_id: xferConnRes.conn_id },
        tables: ['departments'],
        options: { treat_empty_as_null: true, apply_transforms_before_compare: true },
      }),
    })
  ).json();
  assert(dataDiff1.total_delete === 2, `数据比对期望检出 2 行目标多余，实际: ${JSON.stringify(dataDiff1)}`);

  const diffExpJob = await (
    await fetch(`${baseUrl}/api/v1/compare/data/export-diff`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { conn_id: connRes.conn_id },
        target: { conn_id: xferConnRes.conn_id },
        tables: ['departments'],
        format: 'xlsx',
      }),
    })
  ).json();
  const diffExpDone = await waitJobDone(diffExpJob.id);
  assert(diffExpDone.status === 'completed' && diffExpDone.rows_done === 2, `差异复核表导出失败: ${JSON.stringify(diffExpDone)}`);

  // 提交后台流式同步任务（开启前置 .dbbak 备份 + 后置 VACUUM 钩子 + 结构化审计摘要）把目标库收敛成与源库完全一致
  const syncJob = await (
    await fetch(`${baseUrl}/api/v1/compare/data/apply`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { conn_id: connRes.conn_id },
        target: { conn_id: xferConnRes.conn_id },
        tables: ['departments'],
        include_insert: true,
        include_update: true,
        include_delete: true,
        backup_before_sync: true,
        post_sql: 'VACUUM;',
      }),
    })
  ).json();
  const syncDone = await waitJobDone(syncJob.id);
  assert(
    syncDone.status === 'completed' &&
      syncDone.rows_done === 2 &&
      syncDone.audit_summary?.backup_artifact &&
      syncDone.audit_summary?.post_sql?.length === 1,
    `后台数据同步或审计摘要异常: ${JSON.stringify(syncDone)}`,
  );
  // 7.2a 验证多产物共存 (.dbbak + .dbpatch) 以及 .dbpatch 预检 / 导出回滚 SQL / 一键精确回滚 / 一键正向重放完整闭环
  const syncArtifacts: Array<{ kind: string; name: string }> = syncDone.artifacts ?? [];
  const patchArt = syncArtifacts.find((a) => a.kind === 'patch');
  const bakArt = syncArtifacts.find((a) => a.kind === 'backup');
  assert(
    Boolean(patchArt && bakArt),
    `全量流式同步应同时产出 .dbbak 与 .dbpatch 互不覆盖: ${JSON.stringify(syncArtifacts)}`,
  );
  const patchInsp = await (
    await fetch(`${baseUrl}/api/v1/compare/patch/inspect`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ job_id: syncJob.id, artifact_name: patchArt!.name }),
    })
  ).json();
  assert(patchInsp.total_rows === 2, `.dbpatch 预检统计异常: ${JSON.stringify(patchInsp)}`);
  const exportRbSQL = await (
    await fetch(
      `${baseUrl}/api/v1/compare/patch/export-sql?job_id=${encodeURIComponent(syncJob.id)}&artifact_name=${encodeURIComponent(patchArt!.name)}&direction=rollback&inline=1`,
    )
  ).text();
  assert(
    exportRbSQL.includes('精确逆向回滚脚本') && exportRbSQL.toLowerCase().includes('departments'),
    `流式导出回滚 SQL 内容异常: ${exportRbSQL.slice(0, 200)}`,
  );
  const patchRbJob = await (
    await fetch(`${baseUrl}/api/v1/compare/patch/apply`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        job_id: syncJob.id,
        artifact_name: patchArt!.name,
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        direction: 'rollback',
      }),
    })
  ).json();
  const patchRbDone = await waitJobDone(patchRbJob.id);
  assert(patchRbDone.status === 'completed' && patchRbDone.rows_done === 2, `.dbpatch 精确回滚失败: ${JSON.stringify(patchRbDone)}`);
  const patchReplayJob = await (
    await fetch(`${baseUrl}/api/v1/compare/patch/apply`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        job_id: syncJob.id,
        artifact_name: patchArt!.name,
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        direction: 'forward',
      }),
    })
  ).json();
  const patchReplayDone = await waitJobDone(patchReplayJob.id);
  assert(patchReplayDone.status === 'completed' && patchReplayDone.rows_done === 2, `.dbpatch 正向重放失败: ${JSON.stringify(patchReplayDone)}`);

  // 7.2b 离线 CSV 冲突 UPSERT + 列级值变换 验证
  const upsertFd = new FormData();
  upsertFd.append('file', new Blob(['id,dept_name\n1,架构部\\升级版\n'], { type: 'text/csv' }), 'upsert_dept.csv');
  const upsertUp = await (await fetch(`${baseUrl}/api/v1/pipeline/upload`, { method: 'POST', body: upsertFd })).json();
  const upsertJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/import`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        upload_id: upsertUp.upload_id,
        format: 'csv',
        conn_id: xferConnRes.conn_id,
        table: 'departments',
        conflict_mode: 'upsert',
        mappings: [
          { mode: 'column', source_column: 'id', target_column: 'id' },
          { mode: 'column', source_column: 'dept_name', target_column: 'dept_name' },
        ],
        transforms: [{ table: '*', column: 'dept_name', op: 'replace', from: '\\', to: '/' }],
      }),
    })
  ).json();
  const upsertDone = await waitJobDone(upsertJob.id);
  assert(upsertDone.status === 'completed' && upsertDone.rows_done === 1, `UPSERT 列变换导入失败: ${JSON.stringify(upsertDone)}`);
  // 还原 xferConnRes id=1 以便后续 dataDiff2 断言通过
  const restoreOriginFd = new FormData();
  restoreOriginFd.append('file', new Blob(['id,dept_name\n1,架构部\n'], { type: 'text/csv' }), 'restore_dept.csv');
  const restoreOriginUp = await (await fetch(`${baseUrl}/api/v1/pipeline/upload`, { method: 'POST', body: restoreOriginFd })).json();
  const restoreOriginJob = await (
    await fetch(`${baseUrl}/api/v1/pipeline/import`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        upload_id: restoreOriginUp.upload_id,
        format: 'csv',
        conn_id: xferConnRes.conn_id,
        table: 'departments',
        conflict_mode: 'upsert',
        mappings: [
          { mode: 'column', source_column: 'id', target_column: 'id' },
          { mode: 'column', source_column: 'dept_name', target_column: 'dept_name' },
        ],
      }),
    })
  ).json();
  assert((await waitJobDone(restoreOriginJob.id)).status === 'completed', '还原部门名称应成功');
  await fetch(`${baseUrl}/api/v1/compare/profiles/${profSaved.id}`, { method: 'DELETE' });

  const dataDiff2 = await (
    await fetch(`${baseUrl}/api/v1/compare/data`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { conn_id: connRes.conn_id },
        target: { conn_id: xferConnRes.conn_id },
        tables: ['departments'],
      }),
    })
  ).json();
  assert(dataDiff2.total_insert === 0 && dataDiff2.total_update === 0 && dataDiff2.total_delete === 0, `数据同步后未完全收敛: ${JSON.stringify(dataDiff2)}`);

  // 7b. 三源统一比对（CSV 文件条件筛选 → 目标库）+ 可视化精确行修改执行 (+自动逆向回滚 Undo SQL) + CLI `dbstudio sync`
  const fileDiffFD = new FormData();
  fileDiffFD.append(
    'file',
    new Blob(['id,dept_name\n1,研发一部_文件改\n99,文件新增部\n100,被过滤部\n'], { type: 'text/csv' }),
    'dept_patch.csv',
  );
  const fileDiffUp = await (await fetch(`${baseUrl}/api/v1/pipeline/upload`, { method: 'POST', body: fileDiffFD })).json();
  assert(fileDiffUp.upload_id, `三源比对文件上传失败: ${JSON.stringify(fileDiffUp)}`);
  const fileDiffRep = await (
    await fetch(`${baseUrl}/api/v1/compare/data`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: {
          kind: 'file',
          upload_id: fileDiffUp.upload_id,
          format: 'csv',
          target_table: 'departments',
          filter_logic: 'and',
          filters: [{ source_column: 'dept_name', operator: 'not_contains', value: '被过滤' }],
        },
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
      }),
    })
  ).json();
  assert(
    fileDiffRep.total_insert === 1 && fileDiffRep.total_update === 1,
    `文件条件比对结果异常: ${JSON.stringify(fileDiffRep)}`,
  );

  // 精确行预览 + 手工改值精确提交 + 验证逆向回滚 Undo SQL
  const patchPreview = await (
    await fetch(`${baseUrl}/api/v1/compare/data/preview-rows`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        tables: [
          {
            table: 'departments',
            primary_key: ['id'],
            columns: ['id', 'dept_name'],
            rows: [{ kind: 'insert', key_values: [99], row_values: [99, '人工微调部门'] }],
          },
        ],
      }),
    })
  ).json();
  assert(
    patchPreview.insert_count === 1 && patchPreview.undo_statements?.length === 1,
    `精确行预览或 Undo 生成异常: ${JSON.stringify(patchPreview)}`,
  );

  const patchApply = await (
    await fetch(`${baseUrl}/api/v1/compare/data/apply-rows`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        tables: [
          {
            table: 'departments',
            primary_key: ['id'],
            columns: ['id', 'dept_name'],
            rows: [{ kind: 'insert', key_values: [99], row_values: [99, '人工微调部门'] }],
          },
        ],
      }),
    })
  ).json();
  assert(
    patchApply.applied_insert === 1 && patchApply.undo_statements?.length === 1,
    `精确行执行结果异常: ${JSON.stringify(patchApply)}`,
  );

  // 真单二进制 CLI `dbstudio sync --dry-run --report` 验证
  const cliProf = await (
    await fetch(`${baseUrl}/api/v1/compare/profiles`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        id: '',
        name: 'E2E-CLI增量方案',
        config_json: JSON.stringify({
          source: { kind: 'database', conn_id: connRes.conn_id },
          target: { kind: 'database', conn_id: xferConnRes.conn_id },
          tables: ['departments'],
          include_insert: true,
          include_update: true,
          include_delete: false,
        }),
        created_at_ms: 0,
        updated_at_ms: 0,
      }),
    })
  ).json();
  assert(cliProf.id, `保存 CLI Sync Profile 失败: ${JSON.stringify(cliProf)}`);
  const syncReportMd = path.join(tmpDir, 'cli-sync-dryrun.md');
  const syncCliProc = Bun.spawnSync([
    BIN_PATH,
    'sync',
    '--data-dir',
    tmpDir,
    '--profile',
    cliProf.id,
    '--dry-run',
    '--report',
    syncReportMd,
  ]);
  assert(
    syncCliProc.exitCode === 0 && fs.existsSync(syncReportMd),
    `CLI dbstudio sync --dry-run 失败 (code=${syncCliProc.exitCode}): ${syncCliProc.stderr.toString()}`,
  );

  // 7c. 体验与防呆增强 API 闭环：批量表列自省 + 0 行/COUNT WHERE 预检 + 高水位线设定 + 列归因/防呆告警
  const cmpInspectRes = await (
    await fetch(`${baseUrl}/api/v1/compare/inspect-tables`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { kind: 'database', conn_id: connRes.conn_id },
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
      }),
    })
  ).json();
  assert(
    cmpInspectRes.source_dialect?.quote_style &&
      cmpInspectRes.tables?.some((t: any) => t.table === 'departments' && t.common_count >= 2),
    `批量表列元数据自省异常: ${JSON.stringify(cmpInspectRes)}`,
  );

  const vwRes = await (
    await fetch(`${baseUrl}/api/v1/compare/validate-where`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { kind: 'database', conn_id: connRes.conn_id },
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        count_matches: true,
        items: [
          { table: 'departments', source_where: 'id >= 1', target_where: 'bad_col = 1' },
        ],
      }),
    })
  ).json();
  assert(
    vwRes.results?.length === 1 &&
      vwRes.results[0].source?.valid === true &&
      vwRes.results[0].source?.matched_rows >= 1 &&
      vwRes.results[0].target?.valid === false,
    `WHERE 预检结果异常: ${JSON.stringify(vwRes)}`,
  );

  const wmFixed = Date.parse('2026-12-01T00:00:00Z');
  const wmRes = await (
    await fetch(`${baseUrl}/api/v1/compare/profiles/${cliProf.id}/watermark`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ last_sync_at_ms: wmFixed }),
    })
  ).json();
  assert(wmRes.last_sync_at_ms === wmFixed, `更新方案高水位线失败: ${JSON.stringify(wmRes)}`);

  // 7d. 单元格实时规则试算 API + 混合 0 偏移判等 + 异步并发数据比对任务
  const cellSepRes = await (
    await fetch(`${baseUrl}/api/v1/compare/test-cell-rule`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        table: 'files',
        column: 'FilePath',
        source_value: 'uploads\\20230317\\demo.pdf',
        target_value: 'uploads/20230317/demo.pdf',
        options: { apply_transforms_before_compare: true },
        transforms: [{ table: 'files', column: 'FilePath', op: 'replace', from: '\\', to: '/' }],
      }),
    })
  ).json();
  assert(
    cellSepRes.equal === true && cellSepRes.transform_applied === true,
    `单元格列变换试算异常: ${JSON.stringify(cellSepRes)}`,
  );

  const cellTimeRes = await (
    await fetch(`${baseUrl}/api/v1/compare/test-cell-rule`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        table: 'Department',
        column: 'UpdateTime',
        source_value: '0001-01-01T00:00:00Z',
        target_value: '0001-01-01 08:05:43+08:05:43',
        options: { temporal_offset_minutes: -480, temporal_allow_zero_offset: true },
      }),
    })
  ).json();
  assert(cellTimeRes.equal === true, `时间混合 0 偏移试算异常: ${JSON.stringify(cellTimeRes)}`);

  const asyncCmpJob = await (
    await fetch(`${baseUrl}/api/v1/compare/data/start`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source: { kind: 'database', conn_id: connRes.conn_id },
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        tables: ['departments'],
      }),
    })
  ).json();
  assert(asyncCmpJob.id && asyncCmpJob.kind === 'data_compare', `异步数据比对任务启动异常: ${JSON.stringify(asyncCmpJob)}`);
  let doneCmpJob: any = null;
  for (let i = 0; i < 40; i++) {
    doneCmpJob = await (await fetch(`${baseUrl}/api/v1/jobs/${asyncCmpJob.id}`)).json();
    if (doneCmpJob.status === 'completed' || doneCmpJob.status === 'failed') break;
    await Bun.sleep(150);
  }
  assert(doneCmpJob?.status === 'completed', `异步数据比对未完成: ${JSON.stringify(doneCmpJob)}`);
  const asyncReport = await (await fetch(`${baseUrl}/api/v1/jobs/${asyncCmpJob.id}/artifact`)).json();
  assert(Array.isArray(asyncReport.tables) && asyncReport.tables.length === 1, `异步比对产物异常: ${JSON.stringify(asyncReport)}`);

  // 7e. 哨兵空时间等价 NULL 试算 + 异步精确行同步 Job 与持久化 Undo SQL 产物
  const sentinelRes = await (
    await fetch(`${baseUrl}/api/v1/compare/test-cell-rule`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        table: 'orders',
        column: 'AuditTime',
        source_value: '0001-01-01T00:00:00Z',
        target_value: null,
        options: { temporal_null_sentinels: ['0001-01-01'] },
      }),
    })
  ).json();
  assert(sentinelRes.equal === true, `哨兵空时间等价 NULL 试算异常: ${JSON.stringify(sentinelRes)}`);

  const asyncPatchJob = await (
    await fetch(`${baseUrl}/api/v1/compare/data/apply-rows/start`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        target: { kind: 'database', conn_id: xferConnRes.conn_id },
        tables: [
          {
            table: 'departments',
            primary_key: ['id'],
            columns: ['id', 'dept_name'],
            rows: [{ kind: 'insert', key_values: [199], row_values: [199, '异步精确同步测试部门'] }],
          },
        ],
      }),
    })
  ).json();
  assert(asyncPatchJob.id, `异步精确行同步任务启动失败: ${JSON.stringify(asyncPatchJob)}`);
  let donePatchJob: any = null;
  for (let i = 0; i < 40; i++) {
    donePatchJob = await (await fetch(`${baseUrl}/api/v1/jobs/${asyncPatchJob.id}`)).json();
    if (donePatchJob.status === 'completed' || donePatchJob.status === 'failed') break;
    await Bun.sleep(150);
  }
  assert(
    donePatchJob?.status === 'completed' && donePatchJob?.artifact_name?.endsWith('.sql'),
    `异步精确行任务未生成持久化 Undo 产物: ${JSON.stringify(donePatchJob)}`,
  );
  const undoSqlText = await (await fetch(`${baseUrl}/api/v1/jobs/${asyncPatchJob.id}/artifact`)).text();
  assert(undoSqlText.includes('DELETE FROM') && undoSqlText.includes('199'), `持久化 Undo SQL 内容异常: ${undoSqlText}`);

  // 8. Phase 7：执行计划静态诊断 + DBA 监控/权限/变量 + Cron 校验 + 真单二进制 CLI `task-trigger` 触发定期备份
  const expRep = await (
    await fetch(`${baseUrl}/api/v1/dba/explain`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session_id: sid, sql: "SELECT * FROM employees WHERE emp_name LIKE '%工' ORDER BY id DESC", analyze: true }),
    })
  ).json();
  assert(
    expRep.diagnostics?.some((d: any) => d.code === 'FULL_TABLE_SCAN') &&
      expRep.diagnostics?.some((d: any) => d.code === 'LEADING_WILDCARD'),
    `执行计划静态诊断未命中预期规则: ${JSON.stringify(expRep)}`,
  );

  const actSnap = await (
    await fetch(`${baseUrl}/api/v1/dba/activity`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id }),
    })
  ).json();
  assert(actSnap.sessions?.length >= 1, `会话监控返回异常: ${JSON.stringify(actSnap)}`);

  const usrRes = await (
    await fetch(`${baseUrl}/api/v1/dba/users`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id }),
    })
  ).json();
  assert(usrRes.users?.length >= 1, '用户权限矩阵应有返回');

  const varRes = await (
    await fetch(`${baseUrl}/api/v1/dba/variables`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ conn_id: connRes.conn_id, search: 'journal' }),
    })
  ).json();
  assert(varRes.variables?.some((v: any) => v.name === 'journal_mode'), `变量检索异常: ${JSON.stringify(varRes)}`);

  const cronChk = await (
    await fetch(`${baseUrl}/api/v1/tasks/validate-cron`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ cron_expr: '0 2 * * *' }),
    })
  ).json();
  assert(cronChk.valid && cronChk.next_runs?.length === 5, `Cron 校验失败: ${JSON.stringify(cronChk)}`);

  const taskBakDir = path.join(tmpDir, 'sched-baks');
  const savedTask = await (
    await fetch(`${baseUrl}/api/v1/tasks`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        name: 'E2E 每日自动备份',
        kind: 'backup',
        cron_expr: '0 2 * * *',
        enabled: true,
        conn_id: connRes.conn_id,
        retention_count: 3,
        payload: { output_dir: taskBakDir, consistent_snapshot: true },
      }),
    })
  ).json();
  assert(savedTask.id, `创建定期任务失败: ${JSON.stringify(savedTask)}`);

  // 通过真单二进制 CLI `dbstudio task-trigger` 验证系统 Crontab 无常驻触发链路
  const cliProc = Bun.spawnSync([BIN_PATH, 'task-trigger', '--data-dir', tmpDir, '--task-id', savedTask.id]);
  assert(cliProc.exitCode === 0, `CLI task-trigger 失败 (code=${cliProc.exitCode}): ${cliProc.stderr.toString()}`);
  const runsList = await (await fetch(`${baseUrl}/api/v1/tasks/${savedTask.id}/runs`)).json();
  assert(
    runsList.runs?.length === 1 && runsList.runs[0].trigger_by === 'cli-crontab' && runsList.runs[0].status === 'completed',
    `CLI 触发运行历史异常: ${JSON.stringify(runsList)}`,
  );

  // 9. Phase 8：AI 供应商 AES 加密存储 + 连通测试 + 本地 Mock Function Calling 闭环 + 执行计划优化 + 异构程序体转换
  const aiProv = await (
    await fetch(`${baseUrl}/api/v1/ai/providers`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        name: 'Local-Mock-LLM',
        vendor: 'openai_compatible',
        base_url: `${mockAIUrl}/v1`,
        model: 'mock-sql-coder',
        api_key: 'sk-e2e-mock-secret-8888',
        privacy_mode: 'masked_sample',
        is_default: true,
      }),
    })
  ).json();
  assert(aiProv.id && !aiProv.api_key && aiProv.has_api_key, `AI 供应商保存或脱敏异常: ${JSON.stringify(aiProv)}`);

  const aiTest = await (
    await fetch(`${baseUrl}/api/v1/ai/providers/test`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ id: aiProv.id, name: aiProv.name, vendor: aiProv.vendor, base_url: aiProv.base_url, model: aiProv.model, privacy_mode: aiProv.privacy_mode, is_default: true }),
    })
  ).json();
  assert(aiTest.ok, `AI 连通测试失败: ${JSON.stringify(aiTest)}`);

  const nlRes = await (
    await fetch(`${baseUrl}/api/v1/ai/nl2sql`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ provider_id: aiProv.id, conn_id: connRes.conn_id, prompt: '查询所有员工列表' }),
    })
  ).json();
  assert(
    nlRes.tool_traces?.some((t: any) => t.tool_name === 'list_tables') && /SELECT/i.test(nlRes.extracted_sql || ''),
    `NL2SQL 工具闭环异常: ${JSON.stringify(nlRes)}`,
  );

  const convRes = await (
    await fetch(`${baseUrl}/api/v1/ai/convert-object`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        provider_id: aiProv.id,
        object_kind: 'view',
        source_dialect: 'oracle',
        target_dialect: 'kingbase',
        source_sql: 'CREATE VIEW v_now AS SELECT SYSDATE FROM DUAL',
      }),
    })
  ).json();
  assert(convRes.reply && convRes.extracted_sql, `异构程序体转换异常: ${JSON.stringify(convRes)}`);

  ws.close();
  console.log('PASS [Tier 1]: Phase 1~8 全链路（含 AI 加密网关 / Function Calling / NL2SQL / 异构转换）全通！');
}

async function runTier2BrowserE2E(baseUrl: string, tmpDir: string) {
  console.log('\n=== [Tier 2] 真浏览器 Playwright Headless Chrome 全交互 UI E2E ===');
  const { chromium } = webRequire('playwright-core');
  const executablePath = findLocalChrome();
  const browser = await chromium.launch({
    headless: true,
    executablePath,
    args: ['--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage'],
  });

  const externalRequests: string[] = [];
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];

  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();

  page.on('request', (req: any) => {
    const url: string = req.url();
    if (/^https?:\/\//i.test(url) && !url.startsWith(baseUrl)) {
      externalRequests.push(url);
    }
  });
  page.on('console', (msg: any) => {
    if (msg.type() === 'error') consoleErrors.push(msg.text());
  });
  page.on('pageerror', (err: any) => {
    pageErrors.push(String(err));
  });

  let currentStep = 'init';
  try {
    // 1. 打开工作台首页并验证 WS 就绪
    currentStep = 'open-home';
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByText('欢迎使用 DBStudio').waitFor({ timeout: 10_000 });
    await page.getByText('WS 已连接').waitFor({ timeout: 10_000 });
    console.log('  [1/11] 首页加载与 WS 握手就绪');

    // 2. 通过 UI 新建一个 SQLite 连接（测试连通 + 保存）
    currentStep = 'create-connection';
    const uiDbFile = path.join(tmpDir, 'ui-e2e.db');
    await page.locator('header').getByRole('button', { name: '新建连接' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.waitFor({ timeout: 10_000 });
    await dialog.getByRole('button', { name: /SQLite/i }).first().click();
    await dialog.getByPlaceholder(/例如：测试/i).fill('UI-SQLite');
    await dialog.getByPlaceholder('/path/to/app.db 或 :memory:').fill(uiDbFile);
    await dialog.getByRole('button', { name: '测试连接' }).click();
    await dialog.getByText('SQLite', { exact: false }).nth(1).waitFor({ timeout: 10_000 });
    await dialog.getByRole('button', { name: '保存连接' }).click();
    await page.locator('aside').getByText('UI-SQLite').waitFor({ timeout: 10_000 });
    console.log('  [2/11] UI 新建、测试并加密保存 SQLite 连接成功');

    // 3. 展开左侧树 → 点击「建表」打开可视化设计表 → 新增列 → 预览 DDL → 保存应用
    currentStep = 'table-designer';
    await page.locator('aside').getByText('UI-SQLite').click();
    await page.locator('aside').getByRole('button', { name: '建表', exact: true }).waitFor({ timeout: 10_000 });
    await page.locator('aside').getByRole('button', { name: '建表', exact: true }).click();
    await page.getByLabel('表名').waitFor({ timeout: 10_000 });
    await page.getByLabel('表名').fill('e2e_products');
    await page.getByRole('button', { name: '添加字段列' }).click();
    await page.getByRole('button', { name: '预览 DDL' }).click();
    await page.getByText('CREATE TABLE e2e_products', { exact: false }).waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '保存并应用' }).click();
    await page.getByText('建表「e2e_products」成功').waitFor({ timeout: 10_000 });
    // 验证 Navicat 分类文件夹：表默认自动展开可见 e2e_products，同时视图/函数/触发器文件夹就绪
    await page.getByTestId('tree-folder-tables-main').waitFor({ timeout: 10_000 });
    await page.getByTestId('tree-folder-views-main').waitFor({ timeout: 10_000 });
    await page.getByTestId('tree-folder-routines-main').waitFor({ timeout: 10_000 });
    await page.getByTestId('tree-folder-triggers-main').waitFor({ timeout: 10_000 });
    await page.locator('aside').getByText('e2e_products').waitFor({ timeout: 10_000 });
    console.log('  [3/11] 可视化设计表建表 + Navicat 对象树分类文件夹自动展开验证通过');

    // 4. 打开新建查询 → 输入 SQL → 一键格式化 → 按 Ctrl+R 运行并验证左侧树未刷新/未折叠！
    currentStep = 'query-ctrl-r';
    await page.locator('header').getByRole('button', { name: '新建查询' }).click();
    const editorContent = page.locator('.cm-content');
    await editorContent.waitFor({ timeout: 10_000 });
    await editorContent.click();
    const seedSQL =
      "INSERT INTO e2e_products (id, name, col_3) VALUES (1, '机械键盘', '外设'), (2, '人体工学椅', '办公'); SELECT id, name, col_3 FROM e2e_products ORDER BY id;";
    await page.keyboard.type(seedSQL, { delay: 2 });

    // 测试离线 SQL 格式化按钮
    await page.getByRole('button', { name: '格式化' }).click();
    await page.getByText('已完成 SQL 格式化排版').waitFor({ timeout: 5_000 });

    // 重点回归：直接按 Ctrl+R 运行 SQL，断言左侧树 e2e_products 仍保持展开未刷新！
    await editorContent.click();
    await page.keyboard.press('Control+r');
    await page.getByText('机械键盘').waitFor({ timeout: 10_000 });
    await page.getByText('人体工学椅').waitFor({ timeout: 10_000 });
    assert(
      await page.locator('aside').getByText('e2e_products').isVisible(),
      '按 Ctrl+R 运行 SQL 后左侧对象树不得刷新或折叠',
    );
    // 4b. 回归测试：等上一条流式查询彻底结束后，在已有 SELECT 网格结果时按 Ctrl+R 执行非幂等纯 UPDATE，
    // 必须仅执行 1 次（col_3 变为 '外设_x' 而非 '外设_x_x'）、自动切到「摘要」并弹成功反馈（绝不死停旧网格）
    await page.getByRole('button', { name: '运行', exact: true }).waitFor({ timeout: 5_000 });
    const cmContent = page.locator('.cm-content').first();
    await cmContent.click();
    await page.keyboard.press('Control+a');
    await page.keyboard.type(`UPDATE e2e_products SET col_3 = col_3 || '_x' WHERE id = 1;`);
    await page.keyboard.press('Control+r');
    await page.getByText('执行成功：影响 1 行', { exact: false }).first().waitFor({ timeout: 10_000 });
    await page.getByRole('cell', { name: '1 行' }).first().waitFor({ timeout: 5_000 });
    // 复查确认仅被执行了 1 次（外设 -> 外设_x，而非连跑两次变 外设_x_x），同时恢复查询网格供步骤 5 使用
    await page.getByRole('button', { name: '运行', exact: true }).waitFor({ timeout: 5_000 });
    await cmContent.click();
    await page.keyboard.press('Control+a');
    await page.keyboard.type(`SELECT id, name, col_3 FROM e2e_products ORDER BY id;`);
    await page.keyboard.press('Control+r');
    await page.getByText('外设_x', { exact: true }).first().waitFor({ timeout: 10_000 });
    console.log('  [4/11] SQL 格式化 + Ctrl+R 单次触发流式查询/DML自动切摘要与提示 + 左侧树零刷回归通过');

    // 5. 测试三视图切换（网格 → 表单 → JSON）与「导出 → 编辑器」打开独立文本页签
    currentStep = 'grid-form-json-export';
    await page.getByRole('button', { name: '表单', exact: true }).click();
    await page.getByText('/ 2 条').waitFor({ timeout: 5_000 });
    await page.getByRole('button', { name: 'JSON', exact: true }).click();
    await page.getByText('"机械键盘"', { exact: false }).waitFor({ timeout: 5_000 });
    await page.getByRole('button', { name: '网格', exact: true }).click();

    await page.getByRole('button', { name: '导出', exact: true }).click();
    // 在 JSON 行点击「编辑器」按钮发送到独立文本页签
    await page.getByTitle('将 JSON 打开到新编辑器页签（剪贴板受限时可用）').click();
    await page.getByRole('button', { name: '复制全文' }).waitFor({ timeout: 5_000 });
    console.log('  [5/11] 网格 / 表单 / 虚拟化 JSON 三视图切换 + 导出到编辑器页签通过');

    // 6. 点击左侧树「ER图」打开离线 React Flow ER 关系图，断言实体节点渲染
    currentStep = 'er-diagram';
    await page.locator('aside').getByRole('button', { name: 'ER图' }).click();
    await page.locator('.react-flow__node').first().waitFor({ timeout: 10_000 });
    const nodeText = await page.locator('.react-flow__node').first().innerText();
    assert(nodeText.includes('e2e_products'), `ER 节点应包含 e2e_products，实际: ${nodeText}`);
    console.log('  [6/11] 离线 React Flow ER 关系图渲染与实体节点验证通过');

    // 7. 打开顶栏「历史 / 收藏」抽屉，断言执行历史自动留痕后关闭
    currentStep = 'history-drawer';
    await page.getByRole('button', { name: '历史 / 收藏' }).click();
    await page.getByText('SELECT id, name', { exact: false }).first().waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '关闭历史抽屉' }).click();
    console.log('  [7/11] SQL 执行历史与收藏夹抽屉验证通过');

    // 8. Phase 5+：打开「数据搬运」验证全链路联动下拉、部分导出 WHERE 过滤、项目 upload 目录查找与可视化备份选表
    currentStep = 'pipeline-job-center';
    await page.locator('header').getByRole('button', { name: '数据搬运' }).click();
    const xferDialog = page.getByRole('dialog');
    await xferDialog.waitFor({ timeout: 10_000 });
    // 验证源表 ComboInput 联动下拉可以直接点选 e2e_products
    const srcTableInput = xferDialog.getByPlaceholder('下拉选择或输入表名');
    await srcTableInput.click();
    await xferDialog.getByRole('button', { name: /e2e_products/ }).first().waitFor({ timeout: 10_000 });
    await xferDialog.getByRole('button', { name: /e2e_products/ }).first().click();
    // 验证部分导出 WHERE 过滤与实时 SQL 预览
    await xferDialog.getByPlaceholder(/status = 1/i).fill('id = 1');
    await xferDialog.getByText('WHERE id = 1', { exact: false }).waitFor({ timeout: 5_000 });
    // 验证切到「文件导入」可见「从项目 upload 目录查找」与「多表 / 多 Sheet 批量导入」模式
    await xferDialog.getByRole('button', { name: '文件导入' }).click();
    await xferDialog.getByRole('button', { name: '从项目 upload 目录查找' }).click();
    await xferDialog.getByPlaceholder(/搜索项目 upload/i).waitFor({ timeout: 5_000 });
    await xferDialog.getByRole('button', { name: /多表 \/ 多 Sheet 批量导入/ }).click();
    // 验证切到「.dbbak 备份」可见压缩算法选择与可视化多选表选择器
    await xferDialog.getByRole('button', { name: '.dbbak 备份' }).click();
    await xferDialog.getByLabel('选择 .dbbak 压缩档位').waitFor({ timeout: 5_000 });
    await xferDialog.getByText('仅备份勾选表').click();
    await xferDialog.getByText('e2e_products').first().waitFor({ timeout: 10_000 });
    // 切回「大表导出」启动带 WHERE 过滤的原生 Excel (.xlsx) 后台流式导出任务
    await xferDialog.getByRole('button', { name: '大表导出' }).click();
    await xferDialog.getByRole('button', { name: '启动后台任务' }).click();
    await page.getByText('后台任务中心 (Job Center)').waitFor({ timeout: 10_000 });
    const downloadLink = page.locator('a[download$=".xlsx"]').first();
    await downloadLink.waitFor({ timeout: 15_000 });
    const dlHref = await downloadLink.getAttribute('href');
    assert(dlHref && dlHref.includes('/api/v1/jobs/'), `产物下载链接异常: ${dlHref}`);
    const dlRes = await fetch(new URL(dlHref, baseUrl).toString());
    assert(dlRes.ok, `产物下载请求失败: ${dlRes.status}`);
    const dlBuf = new Uint8Array(await dlRes.arrayBuffer());
    assert(dlBuf[0] === 0x50 && dlBuf[1] === 0x4b, 'UI 导出的 XLSX 产物应为有效 ZIP/OOXML');
    await page.getByRole('button', { name: '关闭任务中心' }).click();
    console.log('  [8/11] 数据搬运全联动下拉 + 部分导出 WHERE + 项目 upload 查找 + 可视化选表 + XLSX 产物验证通过');

    // 9. Phase 6+：打开顶栏「双向比对」工作室，验证改名「双向比对 · 工作室」+ 灵活时间规则 + 策略多选批量 + 保存弹窗
    currentStep = 'compare-studio';
    await page.locator('header').getByRole('button', { name: '双向比对' }).click();
    await page.getByText(/双向比对 ·/).first().waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '开始结构比对' }).waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '开始结构比对' }).click();
    await page.getByText('目标库同步 DDL 预览').waitFor({ timeout: 10_000 });
    await page.getByText('CREATE TABLE', { exact: false }).first().waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '数据比对与裁决' }).click();
    await page.getByText('时间语义等价').waitFor({ timeout: 5_000 });
    await page.getByText('忽略尾空格').waitFor({ timeout: 5_000 });
    await page.getByLabel('跨库时间时区比对策略').waitFor({ timeout: 5_000 });
    await page.getByRole('button', { name: /时间规则/ }).waitFor({ timeout: 5_000 });
    // 验证三源切换按钮（库 / 文件 / 备份）可见
    await page.getByRole('button', { name: '文件', exact: true }).waitFor({ timeout: 5_000 });
    await page.getByRole('button', { name: '备份', exact: true }).first().waitFor({ timeout: 5_000 });
    // 验证高级策略弹窗：可切非模态、批量元数据就绪、导出/导入纯规则、WHERE 预检、全选批量操作条与比对语义/时间规则页签
    await page.getByRole('button', { name: /高级策略/ }).click();
    const syncCfgDialog = page.getByRole('dialog');
    await syncCfgDialog.getByText('生产增量迁移与并行割接策略配置').waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: '非模态' }).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: '导出纯规则' }).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: '导入纯规则' }).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByText(/一键预检全部 WHERE/).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByLabel('全选当前筛选表').check();
    await syncCfgDialog.getByText(/批量操作/).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: /比对语义与时间规则/ }).click();
    await syncCfgDialog.getByLabel('全局固定时间偏移分钟数').waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByText('同时兼容 0 偏移（混合正常行与历史偏移行）').waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByText(/哨兵默认时间等价 NULL/).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByLabel('全局允许时间误差秒数').waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: '添加单表/单列规则' }).waitFor({ timeout: 5_000 });
    await syncCfgDialog.getByRole('button', { name: '确认配置' }).click();
    // 验证页签保活与顶栏成对快照按钮：从双向比对工作室切到「新建查询」页签再切回，仍保持在「数据比对与裁决」模式（状态零丢失）
    await page.locator('header').getByRole('button', { name: '新建查询' }).click();
    await page.locator('.cm-content').waitFor({ timeout: 10_000 });
    await page.getByText(/双向比对 ·/).first().click();
    await page.getByRole('button', { name: '导出快照' }).waitFor({ timeout: 5_000 });
    await page.getByRole('button', { name: '导入快照' }).waitFor({ timeout: 5_000 });
    await page.getByText('时间语义等价').waitFor({ timeout: 5_000 });
    // 验证保存迁移方案使用统一模态弹窗而非浏览器原生 prompt
    await page.getByRole('button', { name: '保存', exact: true }).click();
    const saveProfDialog = page.getByRole('dialog');
    await saveProfDialog.getByText('保存增量迁移方案').waitFor({ timeout: 5_000 });
    await saveProfDialog.getByRole('button', { name: '取消' }).click();
    console.log('  [9/11] 双向比对工作室 + 页签保活 + 弹窗非模态/时间兼容0偏移/快照导入导出验证通过');

    // 10. Phase 7：打开顶栏「DBA 运维」验证会话监控 / 参数变量检索 / 定期任务列表，并测试查询页签「执行计划」可视化
    currentStep = 'dba-monitor-and-explain';
    await page.locator('header').getByRole('button', { name: 'DBA 运维' }).click();
    await page.getByText('当前会话：', { exact: false }).waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '参数与变量' }).click();
    await page.getByText('journal_mode').waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '定期任务 / 备份计划' }).click();
    await page.getByText('E2E 每日自动备份').waitFor({ timeout: 10_000 });

    // 切回查询页签点击「执行计划」分析当前查询并断言可视化节点与诊断呈现
    await page.locator('header').getByRole('button', { name: '新建查询' }).click();
    const expEditor = page.locator('.cm-content');
    await expEditor.waitFor({ timeout: 10_000 });
    await expEditor.click();
    await page.keyboard.type('SELECT * FROM e2e_products ORDER BY name DESC', { delay: 2 });
    await page.getByTitle('可视化分析当前或已选中 SQL 的执行计划、火焰成本占比与索引优化建议').click();
    await page.getByText('检测到全表扫描', { exact: false }).waitFor({ timeout: 10_000 });
    console.log('  [10/11] DBA 运维仪表盘（会话/变量/定期任务）与可视化执行计划诊断全绿通过');

    // 11. Phase 8：从执行计划面板点击「AI 深度优化」联动滑出 AI 助手抽屉，验证优化 SQL 与一键插入编辑器
    currentStep = 'ai-assistant-optimize';
    await page.getByRole('button', { name: 'AI 深度优化' }).click();
    await page.getByText('AI 数据库助手').waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '插入编辑器' }).first().waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '插入编辑器' }).first().click();
    await page.getByText('已插入当前查询编辑器').waitFor({ timeout: 5_000 });
    console.log('  [11/12] AI 深度优化联动、SQL 提取与一键插入编辑器全绿通过');

    // 12. SQL 智能编写体验：验证方言知识包版本门控 API、语法速查抽屉搜索插入、一键展开 SELECT * 与编辑器微状态条
    currentStep = 'sql-intelligent-editor';
    await page.getByLabel('关闭 AI 助手').click();

    const mysql57Pack = await (
      await fetch(`${baseUrl}/api/v1/dialects/mysql/knowledge?version=5.7.44`)
    ).json();
    const denseRank = (mysql57Pack.functions ?? []).find((f: any) => f.name === 'DENSE_RANK');
    assert(
      denseRank && denseRank.is_deprecated_or_unsupported && denseRank.version_note,
      `MySQL 5.7 知识包应对 DENSE_RANK 启用版本门控置灰: ${JSON.stringify(denseRank)}`,
    );

    // 打开方言函数/语法模板速查抽屉并搜索 COALESCE
    await page.getByRole('button', { name: '语法速查' }).click();
    await page.getByText('方言语法速查').waitFor({ timeout: 5_000 });
    await page.getByPlaceholder('搜函数名、中文用途、语法模板...').fill('COALESCE');
    await page.getByText('COALESCE', { exact: true }).first().waitFor({ timeout: 5_000 });
    await page.getByTitle('关闭速查抽屉 (Alt+K)').click();

    // 在查询编辑器写入 `SELECT * FROM e2e_products` 并点击「展开 *」按钮验证自动展开精准列名
    await expEditor.click();
    await page.keyboard.press('Control+a');
    await page.keyboard.press('Backspace');
    await page.keyboard.type('SELECT * FROM e2e_products', { delay: 2 });
    await page.getByRole('button', { name: '展开 *' }).click();
    await page.getByText('已展开', { exact: false }).waitFor({ timeout: 5_000 });
    const expandedText = await expEditor.innerText();
    assert(
      !expandedText.includes('*') && expandedText.includes('id') && expandedText.includes('name'),
      `展开 SELECT * 未替换为具体列名: ${expandedText}`,
    );
    console.log('  [12/12] 方言知识包版本门控、语法速查抽屉与一键展开 SELECT * 全绿通过');

    // 强制硬红线审计：真浏览器零外网 CDN 请求、零运行时 JS 错误
    assert(
      externalRequests.length === 0,
      `检测到 ${externalRequests.length} 个外网请求（违反零 CDN 红线）: ${externalRequests.join(', ')}`,
    );
    assert(pageErrors.length === 0, `检测到页面未捕获 JS 异常: ${pageErrors.join(' | ')}`);
    assert(consoleErrors.length === 0, `检测到控制台报错: ${consoleErrors.join(' | ')}`);

    console.log('PASS [Tier 2]: 真浏览器 12 大交互链路 + 0 外网 CDN 请求 + 0 JS 报错全绿通过！');
  } catch (err) {
    fs.mkdirSync(ARTIFACTS_DIR, { recursive: true });
    const shotPath = path.join(ARTIFACTS_DIR, `fail-${currentStep}.png`);
    await page.screenshot({ path: shotPath, fullPage: true }).catch(() => {});
    console.error(`FAIL [Tier 2] 步骤 ${currentStep} 失败，已保存现场截图: ${shotPath}`);
    if (consoleErrors.length) console.error('Console errors:', consoleErrors);
    if (pageErrors.length) console.error('Page errors:', pageErrors);
    throw err;
  } finally {
    await browser.close();
  }
}

async function main() {
  assert(fs.existsSync(BIN_PATH), `单二进制不存在: ${BIN_PATH}，请先执行 make build`);

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'dbstudio-e2e-'));
  const port = 18600 + Math.floor(Math.random() * 300);
  const baseUrl = `http://127.0.0.1:${port}`;
  const wsUrl = `ws://127.0.0.1:${port}/ws/v1`;

  // 启动 100% 本地离线 Mock OpenAI 兼容服务端供 Phase 8 E2E 零外网闭环验证
  const mockAI = Bun.serve({
    hostname: '127.0.0.1',
    port: 0,
    async fetch(req) {
      const body = (await req.json().catch(() => ({}))) as any;
      const msgs: any[] = body.messages ?? [];
      const hasTools = Array.isArray(body.tools) && body.tools.length > 0;
      const hasToolResult = msgs.some((m) => m.role === 'tool');
      if (hasTools && !hasToolResult) {
        return Response.json({
          choices: [
            {
              finish_reason: 'tool_calls',
              message: {
                role: 'assistant',
                content: '',
                tool_calls: [
                  { id: 'e2e-tc-1', type: 'function', function: { name: 'list_tables', arguments: '{}' } },
                ],
              },
            },
          ],
          usage: { prompt_tokens: 40, completion_tokens: 12 },
        });
      }
      return Response.json({
        choices: [
          {
            finish_reason: 'stop',
            message: {
              role: 'assistant',
              content:
                '已完成离线 AI 分析，建议创建索引并执行如下优化 SQL：\n```sql\nCREATE INDEX idx_e2e_name ON e2e_products(name);\nSELECT id, name FROM e2e_products ORDER BY name DESC;\n```',
            },
          },
        ],
        usage: { prompt_tokens: 80, completion_tokens: 30 },
      });
    },
  });
  const mockAIUrl = `http://127.0.0.1:${mockAI.port}`;

  const proc = Bun.spawn([BIN_PATH, 'serve', '--addr', `127.0.0.1:${port}`, '--data-dir', tmpDir], {
    stdout: 'pipe',
    stderr: 'pipe',
  });

  try {
    await waitForHealth(baseUrl);
    await runTier1ApiWsE2E(baseUrl, wsUrl, tmpDir, mockAIUrl);
    await runTier2BrowserE2E(baseUrl, tmpDir);
    console.log('\n🎉 DBStudio 双层自动化 E2E 回归全部 PASS！');
  } finally {
    mockAI.stop(true);
    proc.kill();
    await proc.exited.catch(() => {});
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
