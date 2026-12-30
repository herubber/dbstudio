export type HelpCategory =
  | 'er'
  | 'compare'
  | 'routine'
  | 'pipeline'
  | 'query'
  | 'ops'
  | 'network';

export interface HelpComparisonTable {
  readonly title?: string;
  readonly headers: readonly string[];
  readonly rows: readonly (readonly string[])[];
}

export interface HelpCodeSnippet {
  readonly title: string;
  readonly code: string;
}

interface HelpTopicBase {
  readonly id: string;
  readonly category: HelpCategory;
  readonly title: string;
  readonly badge: string;
  readonly summary: string;
  readonly keywords: readonly string[];
  readonly keyTakeaways: readonly string[];
  readonly tables?: readonly HelpComparisonTable[];
  readonly pitfalls?: readonly string[];
  readonly snippets?: readonly HelpCodeSnippet[];
}

export const HELP_CATEGORIES: Array<{ id: HelpCategory; label: string }> = [
  { id: 'er', label: 'ER 建模与跨库设计' },
  { id: 'compare', label: '双向比对与同步' },
  { id: 'routine', label: '存储过程与调试' },
  { id: 'pipeline', label: '数据搬运与备份' },
  { id: 'query', label: '查询与事务编辑' },
  { id: 'ops', label: '执行计划与 AI' },
  { id: 'network', label: '反代保活与快捷键' },
];

const RAW_HELP_TOPICS = [
  {
    id: 'er-cross-db-modeling',
    category: 'er',
    title: '跨库 ER 拼图、三态表语义与 1 跳关联带入',
    badge: '跨库设计',
    summary:
      '支持直接从左侧连接树拖拽同库、跨 Schema、跨数据库与跨连接表到 ER 画布，自由拼装专题图或微服务全景图；清晰区分主库实表、设计态草稿表与跨库只读外部引用表的边界。',
    keywords: [
      'ER',
      'ER图',
      '拖拽',
      '跨库',
      '跨连接',
      '专题图',
      '草稿表',
      '外部引用',
      '弱关联',
      '规划外键',
      '1跳关联',
      '移出画布',
      '鸦足',
      '撤回',
      '锁定布局',
      '组合',
      '单表展开',
      '注释',
    ],
    keyTakeaways: [
      '从左侧树数据库 / 模式 / 「表」文件夹右键或点击行尾「···」按钮，可选择「新建空白 ER 图（拖表组装）」或「导出数据字典（Excel .xlsx / Word .docx / 离线 HTML / Markdown）」；已保存 ER 图与设计草稿 ER 图同样支持在左侧树「···」菜单免开画布直接导出含分组、枚举与业务场景的完整文档。',
      '左侧对象树全节点（连接 / 数据库 / 模式 / 文件夹 / 表 / 视图 / 函数 / 触发器 / ER 图）均支持悬停行尾「···」左键弹出与右键完全一致的菜单，平时零宽度占位不截断表名，并在开启注释时自动以双行紧凑展示完整表名与中文备注。',
      '大图浏览支持「全局总开关 + 单表独立阅读覆盖」：每张表右上角可独立临时展开全部列或显示本表注释（不标脏、自动抬高防遮挡，点顶部「还原视图」一键收齐）；也可点表头「···」菜单直达右侧「完整字段与约束」抽屉。',
      '防误操作与高效排版：顶部支持「🔒 锁定」全局只读阅览锁与单对象加锁；框选 2+ 个对象按 Ctrl+G 无框组合整体 60fps 平移（按住 Alt 拖可单独微调，Ctrl+Shift+G 解组）；画布支持 40 步零卡顿撤回/重做（Ctrl+Z / Ctrl+Shift+Z），移出表均需二次确认。',
      'PDM 专业建模闭环：顶部「全量视图」支持建立多个共享底层表结构的专题子视图（Saved Lenses，独立坐标互不覆盖主图）；点「规范体检」一键跑 9 项表设计规范检查并飞镜定位；草稿表内置 5 套标准列组（含国密敏感字段三件套前缀展开与自动盲索引）且支持保存自定义模板；「导出」菜单原生直出 4 Sheet Excel (.xlsx) 与 Word (.docx) 架构说明书。',
      '拖入带物理外键的表时，当前表立即落盘并双向缝合画布已有表外键，同时在顶部弹出非阻塞 1 跳关联表发现条（≤3 张支持一键带入，>3 张仅按需勾选防误爆）；拖入大模式/大库（>20 表）自动弹出挑表护栏。',
      '跨库/跨连接拖入的表自动打上青色来源徽标（[库名] 或 [连接/库名]），支持双击原库查数、跨库生成 JOIN SQL 与按源刷新结构；跨库连线自动锁定为紫色虚线「业务弱关联 (logical)」。',
    ],
    tables: [
      {
        title: '画布三态表全生命周期行为真值表',
        headers: ['维度', '主库实表', '设计态草稿表', '跨库 / 跨连接外部引用表'],
        rows: [
          ['卡片视觉标识', '标准实线卡片（多模式带 schema. 前缀）', '琥珀色虚线框 + 「草稿」徽标', '青色细框 + [库名] / [连接/库名] 来源徽标'],
          ['画布内改列 / 双击查数', '可双击查数 / 克隆为草稿推演', '双击表头离线增删改列与索引', '可直达原库查数 / 克隆剥离来源转为本库草稿'],
          ['支持规划物理外键 (planned_fk)', '✅ 支持同库物理外键', '✅ 支持（落库建表自动内联或追加）', '❌ 锁定为业务弱关联 (logical)，防跨库误建外键'],
          ['从库刷新 (DB → 画布)', '✅ 增量刷新最新列、备注与外键', '库中已建则自动转正，未建则保留', '✅ 按外部来源分组回源刷新（无权/离线则保留快照）'],
          ['落库同步 / 导出主库 DDL', '仅漂移时可选对齐（高危默认不勾）', '✅ 默认勾选生成权威 CREATE TABLE', '🚫 自动跳过（只读外部引用，绝不污染主库脚本）'],
        ],
      },
    ],
    pitfalls: [
      '若想以某张外部库表为模板在当前主库新建一张结构相似的新表，点击该表卡片上的「克隆为草稿推演」即可自动剥离外部来源并归入主库设计态。',
      '重复拖入画布中已有的表不会重复生成节点，画布会自动平滑居中并高亮定位该表。',
    ],
  },
  {
    id: 'er-sync-and-ai-mcp',
    category: 'er',
    title: 'ER 双向同步拆解（从库刷新 vs 勾选落库）与 AI / MCP 跨库协同',
    badge: '同步与 AI',
    summary:
      '彻底区分「从库刷新（只读拉取更新画布）」与「落库同步 (DDL)（预览并勾选执行 DDL 改库）」，并掌握通过内置 AI 或外部 MCP Agent 主动拼跨库 ER 图的最佳实践。',
    keywords: [
      '从库刷新',
      '落库同步',
      '同步结构',
      '漂移检查',
      'DDL',
      'MCP',
      'AI',
      'Skill',
      'external_tables',
      'explicit_selection',
      'has_destructive',
      '缺失表保护',
    ],
    keyTakeaways: [
      '「从库刷新」是 DB → 画布的只读刷新（0 DDL），严格仅刷新画布上已有的表，绝不会把全库无关表拉回来冲爆专题图；若发现库中已删表，弹窗保护让用户选择转为草稿或移出。',
      '「落库同步 (DDL)」是画布 → DB 的受控变更：按模式与表分组预览 47 方言权威 DDL，新建草稿表与安全规划外键默认勾选，涉及删列/改类型/整表重建的高危漂移（has_destructive）默认不勾选。',
      '部分勾选时若只勾选子表而取消了未建草稿父表，后端会按勾选子集拓扑重算 DDL 并自动剥离悬空外键，杜绝建表报错；执行完成后自动转正草稿表。',
      '内置 AI 助手与外部 MCP Agent 均支持通过 external_tables / add_external_tables 主动拼跨库 ER 图；重名表使用 <db>.<table> 或 local.<table> 消歧，遇歧义拒绝静默错连。',
    ],
    tables: [
      {
        title: '从库刷新 vs 落库同步 (DDL) 双向机制对比',
        headers: ['对比项', '从库刷新 (DB → 画布)', '落库同步 (DDL) (画布 → DB)'],
        rows: [
          ['是否修改真实数据库', '❌ 绝不改库（纯只读自省）', '✅ 仅执行你勾选确认的 47 方言权威 DDL'],
          ['对专题图无关表影响', '仅更新画布已有表，绝不拉入无关表', '仅比对画布主库表，自动跳过外部引用表'],
          ['遇到库中已不存在的实表', '弹窗保护：转离线草稿保留 / 保留快照 / 移出', '不生成 DDL，提供转草稿或移出画布按钮'],
          ['高危改表 / 删列防护', '不涉及数据库写入', '标红高危告警且默认不勾选，支持 SQL 页签审阅'],
          ['对应 MCP 能力', 'update_er_diagram(refresh_from_db=true)', 'diff_er_with_db + apply_er_ddl(explicit_selection=true)'],
        ],
      },
    ],
    snippets: [
      {
        title: '一键安装或升级本机所有 AI Agent 的 DBStudio Skill',
        code: `# 安装或按内容指纹无损升级 Claude / Codex / T3 Code / Cursor / OpenCode 的 SKILL.md
./bin/dbstudio mcp install-skill

# 查看全部最新 MCP 工具与参数 Schema（含跨库 external_tables 与精确落库参数）
./bin/dbstudio mcp tools --allow-write --json`,
      },
      {
        title: '向 AI Agent 发起跨库 ER 架构设计的推荐提问示例',
        code: `请结合订单库 (order_db) 现有的 orders 表、用户中心连接的 user_db.users 表，
帮我规划一张新增草稿表 order_coupons，并用横向泳道区分订单域与用户域、
补上跨库业务弱关联，先 dry_run 检查零重叠后再保存并导出 Markdown 设计文档。`,
      },
    ],
  },
  {
    id: 'compare-temporal-tz',
    category: 'compare',
    title: '时间时区比对三大模式',
    badge: '高频易混',
    summary:
      '跨库（如 SQL Server datetime2 ↔ KingbaseES / PG timestamptz）出现 8 小时假差异时，理解「UTC 绝对瞬间」「无时区按指定时区解析」「仅比对本地日历墙钟」的本质区别。',
    keywords: ['时间', '时区', '墙钟', 'wall_clock', 'assume_tz', '+08:00', 'UTC', '8小时', '假差异', 'datetime2', 'timestamptz'],
    keyTakeaways: [
      '「仅比对本地日历墙钟」与「无时区按 +08:00 解析」并不等同！只有在“一端无时区、另一端恰好带 +08:00”时结果相同。',
      '「无时区按 +08:00 解析」只给无时区那一端补 +08:00，带时区的值保留原时区，再统一折算 UTC 绝对瞬间判等（最严谨，推荐常规使用）。',
      '「仅比对本地日历墙钟」会直接扔掉两边的时区偏移，只比较肉眼看到的 年-月-日 时:分:秒 字面值。',
    ],
    tables: [
      {
        title: '核心场景真值对比表',
        headers: ['源端时间', '目标端时间', '无时区按 +08:00 (assume_tz)', '仅比本地墙钟 (wall_clock)', '原因'],
        rows: [
          ['10:00:00 (无时区)', '10:00:00+08:00', '相等 ✅', '相等 ✅', '仅此情况两者等同'],
          ['10:00:00 (无时区)', '02:00:00Z', '相等 ✅', '不等 ❌', '两者为同一时刻；墙钟按字面 10:00 ≠ 02:00 误报'],
          ['10:00:00 (无时区)', '10:00:00Z', '不等 ❌', '相等 ✅', '实际差 8 小时；墙钟会掩盖真正的 8 小时偏差'],
          ['10:00:00+08:00', '02:00:00Z', '相等 ✅', '不等 ❌', '同为北京时间 10 点；墙钟丢掉时区误报差异'],
          ['10:00:00Z', '10:00:00+08:00', '不等 ❌', '相等 ✅', '实际差 8 小时；assume_tz 能精准抓出错误'],
        ],
      },
    ],
    pitfalls: [
      '常规跨库（如 SQL Server → KingbaseES/PG）优先选「无时区按指定时区解析 (+08:00)」，无论目标库返回 +08:00 还是 Z 都能准确判等。',
      '仅当历史数据本身把同一北京时间错打成了 Z 和 +08:00，且你只关心字面年月日时分秒是否一致时，才用「仅比对本地日历墙钟」。',
    ],
  },
  {
    id: 'compare-offset-vs-transform',
    category: 'compare',
    title: '固定时间偏移 vs 列变换 time_shift（是否改写入值）',
    badge: '避坑必读',
    summary:
      '清晰区分「比对选项」和「列级值变换 (transforms)」：前者仅用于判等绝不改写写入数据，后者才会真正把运算后的新值写入目标库。',
    keywords: ['固定偏移', '-480', 'time_shift', '列变换', '写入', 'update', 'insert', '允许0偏移', '源端', '目标端'],
    keyTakeaways: [
      '固定时间偏移（如 -480 分钟）只对「源端」做运算，判断 (source + offset) == target，仅影响比对判等，绝不改写 INSERT / UPDATE 写入目标库的值！',
      '列级值变换中的 time_shift（如 -8h / -480m）才会真正改写 INSERT / UPDATE 写入目标库的数据。',
      '如果同时勾选「比对前应用列变换」，则比对与写入使用同一份变换结果，同步完成后再比对即为 0 差异。',
    ],
    tables: [
      {
        title: '三种时间规则本质对比',
        headers: ['配置项', '作用阶段', '对哪端生效', '是否改写目标库写入值', '最佳适用场景'],
        rows: [
          ['无时区按 +08:00 (assume_tz)', '解析阶段', '仅无时区的那一端', '❌ 不改写（写源端原值）', '全局开启，消除无时区 vs timestamptz 假差异'],
          ['固定时间偏移 (如 -480)', '比对判等阶段', '无条件平移源端 (source+offset)', '❌ 不改写（写源端原值）', '单列覆盖：历史老数据已被写偏 ±8h，只跳过不改写入'],
          ['列级值变换 time_shift', '数据变换管道', '改写源端行数据', '✅ 会改写目标库落盘值', '同步时真要把源库时间平移 ±8h 再写入目标库'],
        ],
      },
      {
        title: '为什么不要全局把「固定时间偏移」设为 -480？',
        headers: ['源端时间', '目标端时间', '无时区按 +08:00', '固定偏移 -480', '说明'],
        rows: [
          ['10:00:00 (无时区)', '10:00:00 (无时区)', '相等 ✅', '不等 ❌ (误报)', '正常无时区列会被 -480 硬生生错偏 8 小时'],
          ['10:00:00+08:00', '10:00:00+08:00', '相等 ✅', '不等 ❌ (误报)', '正常有时区列同样会被 -480 错偏 8 小时'],
          ['10:00:00+08:00', '02:00:00+08:00', '不等 ❌', '相等 ✅', '真正被历史写偏 8h 的列，应仅对该列配单列覆盖'],
        ],
      },
    ],
    pitfalls: [
      '切勿全局同时配置「无时区按 +08:00」和「固定时间偏移 -480」：两者会叠加生效，导致多减 8 小时！',
      '同一列若混有“老数据偏 8h + 新数据正常 0 偏移”，请在单列覆盖中同时勾选「同时允许 0 偏移」。',
    ],
  },
  {
    id: 'compare-sync-safety',
    category: 'compare',
    title: '精确行同步 vs 全量流式同步与回滚安全',
    badge: '数据同步',
    summary:
      '理解可视化勾选「执行已勾选」与后台「全量流式同步」的适用边界、外键拓扑序、前置备份 .dbbak 与逆向回滚包 .dbpatch。',
    keywords: ['精确行同步', '执行已勾选', '全量同步', '回滚', 'dbpatch', 'dbbak', '外键', '快照过期', '批量'],
    keyTakeaways: [
      '「执行已勾选（精确行同步）」每次执行都会新建独立目标连接、按外键父→子拓扑序写入（DELETE 逆序），支持自引用/循环外键多轮收敛。',
      '同步会自动生成 .dbpatch 结构化变更包（支持一键精确回滚或重放）；≤2000 行还额外生成可读 Undo SQL。',
      '超过几小时未执行的旧比对快照：如果这期间源库或目标库有新写入，直接执行旧勾选可能覆盖新数据，建议重新比对后再执行。',
    ],
    tables: [
      {
        title: '两种同步模式选型对比',
        headers: ['维度', '可视化「执行已勾选」(精确行同步)', '后台「全量流式同步」'],
        rows: [
          ['适用数据量', '几十 ~ 数万行人工复核精确裁决', '十万 ~ 千万级大表批量同步'],
          ['支持人工逐行/逐字段改值', '✅ 支持字段级三向裁决与预览 SQL', '✅ 支持叠加行排除与手工覆写'],
          ['写入机制', 'Multi-Row 批插 + 批量 DELETE IN + 多轮外键收敛', '流式二路归并 + 后台 Job Center 分批写入'],
          ['安全回滚保障', '可选同步前 .dbbak 备份 + 自动产出 .dbpatch / Undo SQL', '可选同步前 .dbbak 备份 + 完整任务中心审计日志'],
        ],
      },
    ],
    pitfalls: [
      '精确行同步遇到 [CONN_FAILED] wsarecv/RST 通常不是旧连接过期（执行时会现建新连接），而是 VPN/审计网关会话过期、目标库重启或 SSL 模式不匹配所致。',
    ],
  },
  {
    id: 'compare-schema-diff',
    category: 'compare',
    title: '结构比对两步制与风险分级',
    badge: '结构迁移',
    summary:
      'DBStudio 采用「权威系统目录直出 TableSchema → Diff 风险分级 → DdlEmitter 渲染目标方言」两步制，禁止易失真的文本往返。',
    keywords: ['结构比对', 'DDL', '风险', '重命名', '重建表', '两步制', '异构'],
    keyTakeaways: [
      '第 1 步仅做只读对比并输出风险分级（低/中/高）；第 2 步由你勾选确认的变更条目才会生成并执行目标方言 DDL。',
      '自动进行异构类型映射（如 MSSQL NVARCHAR/DATETIME2 ↔ PG/Kingbase VARCHAR/TIMESTAMPTZ ↔ MySQL VARCHAR/DATETIME）。',
    ],
    tables: [
      {
        title: '变更风险分级对照',
        headers: ['风险级别', '典型结构变更', '建议操作'],
        rows: [
          ['低风险', '新建表、新增可空列、新增普通索引、更新注释', '核对无误后可直接批量勾选执行'],
          ['中风险', '拓宽列长度、修改默认值、新增唯一索引/外键', '确认存量数据满足唯一性/外键约束后再执行'],
          ['高风险', '删除列/表、缩窄类型长度、修改主键、SQLite 整表重建', '默认不自动勾选，务必先备份 .dbbak 再单独确认'],
        ],
      },
    ],
  },
  {
    id: 'routine-debug',
    category: 'routine',
    title: '存储过程与函数编写、试跑与断点调试',
    badge: 'IDE 调试',
    summary:
      '双击左侧对象树中的函数/过程即可打开 Routine Studio：支持精准编译错误红线、参数表单试跑、事务沙箱自动回滚与按数据库分层的单步断点调试。',
    keywords: ['存储过程', '函数', '调试', '断点', 'pldbgapi', 'DBMS_DEBUG', 'MySQL插桩', 'RAISE NOTICE', 'DBMS_OUTPUT', 'PRINT', '沙箱回滚'],
    keyTakeaways: [
      '点击编辑器行号最左侧空白槽可打/消红点断点；不打断点启动调试将默认停在首行。',
      '强烈建议在非只读过程上勾选「沙箱回滚」：在独立事务中试跑或调试，结束后自动 ROLLBACK 保护业务表数据。',
      '调试器采用双隔离物理连接（Target 执行 + Controller 控制），关闭页签、断网或超时 15 分钟会自动 Abort 并释放双连接，杜绝锁表。',
    ],
    tables: [
      {
        title: '全生态数据库调试能力矩阵（尊重各库内核机制）',
        headers: ['数据库', '调试模式', '断点 / 单步 / 看变量', '在线改变量', '过程日志实时输出'],
        rows: [
          ['PostgreSQL / KingbaseES / openGauss', '原生内核 (pldbgapi / dbe_pldebugger)', '✅ 完整支持', '✅ 支持', '✅ RAISE NOTICE 实时流'],
          ['Oracle / 达梦 DM8', '原生内核 (DBMS_DEBUG 双SQL会话)', '✅ 完整支持（穿透 SSH）', '✅ 支持', '✅ DBMS_OUTPUT 自动拉取'],
          ['MySQL / MariaDB', '沙箱插桩单步（需显式确认）', '✅ 过程与函数均支持', '❌ 仅只读监视', '✅ 多结果集 + OUT/INOUT'],
          ['SQL Server (T-SQL)', '观测模式（微软 SSMS 18+ 已废弃调试）', '❌ 无内核协议', '❌', '✅ PRINT 实时流 + OUTPUT'],
        ],
      },
    ],
    pitfalls: [
      'MySQL 沙箱插桩会在当前库创建 __dbstudio_dbg_* 临时 MEMORY 控制表与副本过程（不修改原过程，结束或断连 100% 自动清理），建议仅在开发/测试库使用。',
      'MySQL 存储过程中如果包含 DDL（如 CREATE/TRUNCATE TABLE），MySQL 内核会触发隐式提交，事务沙箱 ROLLBACK 仅对 DML 生效。',
    ],
    snippets: [
      {
        title: 'PostgreSQL / KingbaseES 开启原生断点调试扩展',
        code: `# 1) postgresql.conf（KingbaseES V9R1 默认已预加载 plugin_debugger）
shared_preload_libraries = 'plugin_debugger'

# 2) 重启后在目标数据库执行一次：
CREATE EXTENSION IF NOT EXISTS pldbgapi;`,
      },
    ],
  },
  {
    id: 'pipeline-transfer',
    category: 'pipeline',
    title: '7 合 1 数据搬运（导出 / 导入 / .dbbak 备份恢复 / 跨库直传）',
    badge: '数据搬运',
    summary:
      '所有导出、导入、表复制、一致性备份恢复与跨库直传均走流式 Pipeline 内核并托管到后台任务中心（Job Center），支持大表低内存流式搬运。',
    keywords: ['导出', '导入', '备份', '恢复', 'dbbak', '跨库传输', 'xlsx', 'csv', 'ndjson', '一致性快照'],
    keyTakeaways: [
      '跨库迁移或操作前安全留底，优先选「.dbbak 一致性快照备份」：保留强语义类型（9 态值、高精度 Decimal、二进制 BLOB、时间哨兵）与表结构，支持跨异构库按外键拓扑恢复。',
      '大表文本导出优先选 CSV 或 NDJSON 流式导出；XLSX 适合中小规模业务交付报表。',
    ],
    tables: [
      {
        title: '导出 / 备份格式选型对比',
        headers: ['格式', '是否含表结构', '类型保真度', '大表内存占用', '推荐场景'],
        rows: [
          ['.dbbak 快照包', '✅ 权威 TableSchema', '100% 强语义无损', '极低（流式分片）', '备份留底、异构库恢复、结构+数据迁移'],
          ['SQL 脚本', '可选 CREATE TABLE', '高（转义字面量）', '低（流式写出）', '发给其他 SQL 工具或人工审阅执行'],
          ['CSV / NDJSON', '❌ 仅数据', '文本格式', '极低（百万行无压）', '大数据交换、脚本分析、快速导入'],
          ['XLSX 原生表格', '❌ 仅数据', '办公友好', '中等', '业务报表交付、财务对账'],
        ],
      },
    ],
  },
  {
    id: 'query-tx-edit',
    category: 'query',
    title: '流式查询、真取消、事务状态机与主键直编',
    badge: '查询工作台',
    summary:
      '每个查询页签绑定一条独占物理数据库连接，严格保证事务、临时表、USE/SET 会话状态互不串扰。',
    keywords: ['流式', '分页', '真取消', '事务', 'savepoint', '保存点', '乐观锁', '网格编辑', '直编'],
    keyTakeaways: [
      '流式模式支持按块实时渲染与驱动级真取消（PG CancelRequest / MySQL KILL QUERY / MSSQL Attention），取消后原连接仍健康可复用。',
      '事务状态机精准追踪 idle / active / aborted：PG 系在事务内某条 SQL 报错进入 aborted 后，可使用保存点回滚（ROLLBACK TO SAVEPOINT）而不必放弃整笔事务。',
      '结果网格直编采用主键乐观锁校验（WHERE pk = old_pk AND col = old_val），若别人在你编辑期间改过同一行，会自动拦截防覆盖。',
    ],
    tables: [
      {
        title: '流式执行 vs 分页执行对比',
        headers: ['模式', '适用语句', '特点', '注意事项'],
        rows: [
          ['流式模式 (Stream)', '任意 SQL / 多语句 / CALL / DDL', '边查边吐结果、支持多结果集摘要、支持驱动级真取消', '超大结果集可随时点停止，不会卡死浏览器'],
          ['分页模式 (Page)', '单条纯 SELECT / WITH', '自动按方言包裹 LIMIT/OFFSET/FETCH NEXT 翻页', '修改页大小立即重查，适合快速翻阅大表'],
        ],
      },
    ],
  },
  {
    id: 'dba-explain-ai',
    category: 'ops',
    title: '执行计划、DBA 运维与 AI 助手安全边界',
    badge: '诊断与 AI',
    summary:
      '安全使用 EXPLAIN / EXPLAIN ANALYZE 定位慢查询，以及了解 AI 助手的隐私脱敏分级与只读工具审批机制。',
    keywords: ['执行计划', 'explain', 'analyze', '锁', '慢查询', 'AI', '脱敏', '审批', '定期任务'],
    keyTakeaways: [
      'EXPLAIN 仅让优化器估算计划，不会真正执行 SQL；EXPLAIN ANALYZE 会真实执行语句并返回实际耗时与行数！',
      'AI 助手内置三级隐私脱敏（表结构元信息 / 仅样本脱敏 / 完全本地 Ollama & vLLM），所有写库 SQL 必须经人工确认，绝不静默执行。',
    ],
    tables: [
      {
        title: 'EXPLAIN vs EXPLAIN ANALYZE 安全对比',
        headers: ['模式', '是否实际执行 SQL', '能否看到真实耗时/行数', '对写语句 (UPDATE/DELETE) 建议'],
        rows: [
          ['EXPLAIN', '❌ 不执行', '仅优化器估算成本', '安全，随时可用'],
          ['EXPLAIN ANALYZE', '✅ 真实执行！', '✅ 真实执行耗时与行数', '生产库慎用；写语句务必先手动开启事务并在之后 ROLLBACK'],
        ],
      },
    ],
  },
  {
    id: 'proxy-reconnect',
    category: 'network',
    title: '反向代理部署、长连接保活与自动重连机制',
    badge: '运维部署',
    summary:
      '了解 DBStudio 在 Nginx / Caddy / 企业网关反代下如何防止断线、断线后如何自动重连与收养会话，以及空闲数据库连接的无感恢复策略。',
    keywords: ['重连', '断线', '反向代理', 'nginx', 'caddy', 'websocket', '心跳', '超时', '宽限期', 'wait_timeout'],
    keyTakeaways: [
      '双层心跳保活：前端每 20s 发业务心跳 + 50s 死链探测 + 切回前台自动唤醒；后端每 30s 发 RFC 6455 协议级 Ping（不受浏览器后台节流影响），稳定穿透反代 60s 默认超时。',
      '断线自动重连 + 5 分钟宽限期收养：WS 断开后指数退避自动重连，重连后自动重新认领所有已打开页签（5 分钟内无感收养原会话与未提交事务，超期自动无缝重建）。',
      '空闲数据库物理连接无感重连：非事务态空闲超过 90s 后再次操作，若底层 TCP 已被数据库 wait_timeout 或防火墙断开，后端自动探活并无感重连；处于未提交事务中时严禁静默重连以防事务静默丢失。',
    ],
    tables: [
      {
        title: '各断线场景下的自动恢复行为',
        headers: ['断线场景', '是否自动重连', 'SQL 草稿与页签', '未提交事务处理'],
        rows: [
          ['反代闪断 / 切网 (< 5 分钟)', '✅ 自动重连并原 ID 收养', '100% 保留', '✅ 原事务完好保留并展示收养提示'],
          ['反代断连超过 5 分钟 / 后端重启', '✅ 自动重连并无缝重建新连接', '100% 保留', '宽限期满已由后端安全 ROLLBACK'],
          ['浏览器后台挂机数小时', '✅ 协议 Ping 保活 + 切回前台秒唤醒', '100% 保留', '若连接仍存活则保持；超时已安全回滚'],
          ['MySQL wait_timeout 掐断空闲物理连接', '✅ 非事务态下次执行前自动无感重连', '100% 保留', '活跃事务态不静默重连，明确报错防脏写'],
        ],
      },
    ],
    snippets: [
      {
        title: 'Nginx 反向代理推荐配置（含子路径与 WebSocket 长连接）',
        code: `location /dbstudio/ {
    proxy_pass http://127.0.0.1:8520/dbstudio/;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;

    # 建议调大读写超时并关闭流式缓冲（流式大查询与 WS 必配）
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
    proxy_buffering off;
}`,
      },
      {
        title: '调整断连宽限期（默认 300 秒 = 5 分钟）',
        code: `# 启动服务时可通过环境变量延长孤儿会话保留宽限期（例如 15 分钟）：
DBSTUDIO_SESSION_TTL_SECS=900 ./bin/dbstudio serve --addr 0.0.0.0:8520 --base-path /dbstudio`,
      },
    ],
  },
  {
    id: 'shortcuts',
    category: 'network',
    title: '全局与编辑器快捷键速查表',
    badge: '效率速查',
    summary: '覆盖工作台、SQL 编辑器与存储过程断点调试器的高频键盘快捷键。',
    keywords: ['快捷键', 'F1', 'F5', 'F10', 'F11', 'Ctrl+K', 'Ctrl+Enter', 'Ctrl+S'],
    keyTakeaways: [
      '随时按 F1 可打开/关闭本快捷帮助中心；按 Ctrl+K 可快速搜索连接、表与全部功能命令。',
    ],
    tables: [
      {
        title: '高频快捷键对照',
        headers: ['快捷键', '适用场景', '功能说明'],
        rows: [
          ['F1', '全局工作台', '打开 / 关闭快捷帮助中心'],
          ['Ctrl / Cmd + K', '全局工作台', '打开全局命令面板'],
          ['Ctrl / Cmd + Enter', 'SQL 查询工作台', '执行当前光标所在 SQL 语句'],
          ['Ctrl / Cmd + Shift + Enter', 'SQL 查询工作台', '执行编辑器中全部语句'],
          ['Ctrl / Cmd + /', 'SQL / 过程编辑器', '切换行注释'],
          ['Ctrl / Cmd + S', '存储过程编辑器 (Routine Studio)', '编译并部署当前过程 / 函数'],
          ['F5', '存储过程调试器', '启动调试 / 继续执行到下一断点 (Continue)'],
          ['F10 / F11 / Shift+F11', '存储过程调试器', '步过 (Step Over) / 步入 (Step Into) / 步出 (Step Out)'],
          ['Shift + F5', '存储过程调试器', '立即中止调试并释放双数据库连接'],
        ],
      },
    ],
  },
] as const satisfies readonly HelpTopicBase[];

/** 编译期强类型主题 ID，由帮助数据源单一推导，防止上下文按钮 topicId 拼写悬空 */
export type HelpTopicId = (typeof RAW_HELP_TOPICS)[number]['id'];

export interface HelpTopic extends HelpTopicBase {
  readonly id: HelpTopicId;
}

export const HELP_TOPICS: readonly HelpTopic[] = RAW_HELP_TOPICS;
