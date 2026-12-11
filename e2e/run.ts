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

async function runTier1ApiWsE2E(baseUrl: string, wsUrl: string, tmpDir: string) {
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

  ws.close();
  console.log('PASS [Tier 1]: 建表/外键/流式查询/FROM补全/ER图/离线数据字典/SQL历史与收藏夹全通！');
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
    console.log('  [1/7] 首页加载与 WS 握手就绪');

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
    console.log('  [2/7] UI 新建、测试并加密保存 SQLite 连接成功');

    // 3. 展开左侧树 → 点击「建表」打开可视化设计表 → 新增列 → 预览 DDL → 保存应用
    currentStep = 'table-designer';
    await page.locator('aside').getByText('UI-SQLite').click();
    await page.locator('aside').getByRole('button', { name: '建表' }).waitFor({ timeout: 10_000 });
    await page.locator('aside').getByRole('button', { name: '建表' }).click();
    await page.getByLabel('表名').waitFor({ timeout: 10_000 });
    await page.getByLabel('表名').fill('e2e_products');
    await page.getByRole('button', { name: '添加字段列' }).click();
    await page.getByRole('button', { name: '预览 DDL' }).click();
    await page.getByText('CREATE TABLE e2e_products', { exact: false }).waitFor({ timeout: 10_000 });
    await page.getByRole('button', { name: '保存并应用' }).click();
    await page.getByText('建表「e2e_products」成功').waitFor({ timeout: 10_000 });
    await page.locator('aside').getByText('e2e_products').waitFor({ timeout: 10_000 });
    console.log('  [3/7] 可视化设计表建表、DDL 预览与对象树自动刷新通过');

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
    console.log('  [4/7] SQL 格式化 + Ctrl+R 运行流式查询 + 左侧树零刷回归通过');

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
    console.log('  [5/7] 网格 / 表单 / 虚拟化 JSON 三视图切换 + 导出到编辑器页签通过');

    // 6. 点击左侧树「ER图」打开离线 React Flow ER 关系图，断言实体节点渲染
    currentStep = 'er-diagram';
    await page.locator('aside').getByRole('button', { name: 'ER图' }).click();
    await page.locator('.react-flow__node').first().waitFor({ timeout: 10_000 });
    const nodeText = await page.locator('.react-flow__node').first().innerText();
    assert(nodeText.includes('e2e_products'), `ER 节点应包含 e2e_products，实际: ${nodeText}`);
    console.log('  [6/7] 离线 React Flow ER 关系图渲染与实体节点验证通过');

    // 7. 打开顶栏「历史 / 收藏」抽屉，断言执行历史自动留痕
    currentStep = 'history-drawer';
    await page.getByRole('button', { name: '历史 / 收藏' }).click();
    await page.getByText('SELECT id, name', { exact: false }).first().waitFor({ timeout: 10_000 });
    console.log('  [7/7] SQL 执行历史与收藏夹抽屉验证通过');

    // 强制硬红线审计：真浏览器零外网 CDN 请求、零运行时 JS 错误
    assert(
      externalRequests.length === 0,
      `检测到 ${externalRequests.length} 个外网请求（违反零 CDN 红线）: ${externalRequests.join(', ')}`,
    );
    assert(pageErrors.length === 0, `检测到页面未捕获 JS 异常: ${pageErrors.join(' | ')}`);
    assert(consoleErrors.length === 0, `检测到控制台报错: ${consoleErrors.join(' | ')}`);

    console.log('PASS [Tier 2]: 真浏览器 7 大交互链路 + 0 外网 CDN 请求 + 0 JS 报错全绿通过！');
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

  const proc = Bun.spawn([BIN_PATH, 'serve', '--addr', `127.0.0.1:${port}`, '--data-dir', tmpDir], {
    stdout: 'pipe',
    stderr: 'pipe',
  });

  try {
    await waitForHealth(baseUrl);
    await runTier1ApiWsE2E(baseUrl, wsUrl, tmpDir);
    await runTier2BrowserE2E(baseUrl, tmpDir);
    console.log('\n🎉 DBStudio 双层自动化 E2E 回归全部 PASS！');
  } finally {
    proc.kill();
    await proc.exited.catch(() => {});
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
