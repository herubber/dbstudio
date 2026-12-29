package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ChatMessageInput 前端传入的历史对话条目
type ChatMessageInput struct {
	Role    string `json:"role" enum:"user,assistant"`
	Content string `json:"content"`
}

// ChatAgentRequest 通用多轮 AI 助手对话请求（支持自动 Function Calling 只读工具）
type ChatAgentRequest struct {
	ProviderID  string             `json:"provider_id,omitempty"`
	ConnID      string             `json:"conn_id,omitempty"`
	Database    string             `json:"database,omitempty"`
	Schema      string             `json:"schema,omitempty"`
	Dialect     string             `json:"dialect,omitempty"`
	CurrentSQL  string             `json:"current_sql,omitempty"`
	Messages    []ChatMessageInput `json:"messages"`
	EnableTools bool               `json:"enable_tools,omitempty"`
}

// ERDiagramActionResult AI 助手创建或更新 ER 图后的结构化结果卡片（供前端一键打开画布）
type ERDiagramActionResult struct {
	Action    string `json:"action" enum:"created,updated"`
	DiagramID string `json:"diagram_id"`
	Name      string `json:"name"`
	ConnID    string `json:"conn_id,omitempty"`
	Database  string `json:"database,omitempty"`
	Schema    string `json:"schema,omitempty"`
	NodeCount int    `json:"node_count"`
	EdgeCount int    `json:"edge_count"`
	Summary   string `json:"summary,omitempty"`
}

// ChatAgentResponse AI 助手综合回复（附工具轨迹、提取 SQL、连接草稿、ER 图产物卡片与写操作审批标记）
type ChatAgentResponse struct {
	Reply            string                 `json:"reply"`
	ExtractedSQL     string                 `json:"extracted_sql,omitempty"`
	ConnectionDraft  *ConnectionDraft       `json:"connection_draft,omitempty"`
	ERDiagramAction  *ERDiagramActionResult `json:"er_diagram_action,omitempty"`
	RequiresApproval bool                   `json:"requires_approval"`
	ToolTraces       []ToolTrace            `json:"tool_traces" nullable:"false"`
	Model            string                 `json:"model"`
	PrivacyMode      string                 `json:"privacy_mode"`
	PromptTokens     int                    `json:"prompt_tokens"`
	OutputTokens     int                    `json:"output_tokens"`
	DurationMs       int64                  `json:"duration_ms"`
}

// NL2SQLRequest 自然语言生成 SQL 请求
type NL2SQLRequest struct {
	ProviderID string `json:"provider_id,omitempty"`
	ConnID     string `json:"conn_id,omitempty"`
	Database   string `json:"database,omitempty"`
	Schema     string `json:"schema,omitempty"`
	Dialect    string `json:"dialect,omitempty"`
	Prompt     string `json:"prompt"`
}

// OptimizePlanRequest 执行计划 AI 深度优化请求
type OptimizePlanRequest struct {
	ProviderID string             `json:"provider_id,omitempty"`
	Dialect    string             `json:"dialect"`
	SQL        string             `json:"sql"`
	Report     *dba.ExplainReport `json:"report,omitempty"`
}

// ConvertObjectRequest 异构程序体（存储过程/函数/触发器/视图）跨方言转换请求
type ConvertObjectRequest struct {
	ProviderID    string `json:"provider_id,omitempty"`
	ObjectKind    string `json:"object_kind" enum:"procedure,function,trigger,view,ddl"`
	SourceDialect string `json:"source_dialect"`
	TargetDialect string `json:"target_dialect"`
	SourceSQL     string `json:"source_sql"`
}

// AssistSQLRequest SQL 释义 / 报错自动修复 / FIM 光标续写请求
type AssistSQLRequest struct {
	ProviderID   string `json:"provider_id,omitempty"`
	Action       string `json:"action" enum:"explain,fix,fim"`
	ConnID       string `json:"conn_id,omitempty"`
	Database     string `json:"database,omitempty"`
	Schema       string `json:"schema,omitempty"`
	Dialect      string `json:"dialect,omitempty"`
	SQL          string `json:"sql"`
	ErrorMessage string `json:"error_message,omitempty"`
	SuffixSQL    string `json:"suffix_sql,omitempty"` // FIM 光标后半段上下文
}

// Service AI 深度集成统一编排服务
type Service struct {
	store            *storage.Store
	sessions         *session.Manager
	catalog          *catalog.Service
	dba              *dba.Service
	schemaOps        *schemaops.Service
	enforceMultiUser func(ctx context.Context) bool
	onERChanged      func(action, diagramID, name, connID, ownerUserID string, updatedAtMs int64)
}

// NewService 构造 AI 网关服务
func NewService(store *storage.Store, sessions *session.Manager, cat *catalog.Service, dbaSvc *dba.Service) *Service {
	return &Service{
		store:    store,
		sessions: sessions,
		catalog:  cat,
		dba:      dbaSvc,
	}
}

// SetSchemaOps 注入 ER 图编排与结构运维服务，供内置 AI 读取无外键语义及生成/修改 ER 图
func (s *Service) SetSchemaOps(ops *schemaops.Service) {
	s.schemaOps = ops
}

// SetAccessAndHooks 注入多账号认证判定与 ER 图变更广播回调
func (s *Service) SetAccessAndHooks(
	enforceMultiUser func(ctx context.Context) bool,
	onERChanged func(action, diagramID, name, connID, ownerUserID string, updatedAtMs int64),
) {
	s.enforceMultiUser = enforceMultiUser
	s.onERChanged = onERChanged
}

func (s *Service) erAccessContext(ctx context.Context) storage.ERDiagramAccessContext {
	multiUserOn := s.enforceMultiUser != nil && s.enforceMultiUser(ctx)
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		return storage.ERDiagramAccessContext{
			UserID:     p.UserID,
			Username:   p.Username,
			IsAdmin:    p.IsAdmin(),
			IncludeAll: !multiUserOn,
		}
	}
	local := auth.LocalAdminPrincipal("ai-local")
	return storage.ERDiagramAccessContext{
		UserID:     local.UserID,
		Username:   local.Username,
		IsAdmin:    true,
		IncludeAll: !multiUserOn,
	}
}

func (s *Service) ListProviders(ctx context.Context) ([]storage.AIProviderProfile, error) {
	if s.store == nil {
		return []storage.AIProviderProfile{}, nil
	}
	return s.store.ListAIProviders(ctx)
}

func (s *Service) SaveProvider(ctx context.Context, p storage.AIProviderProfile) (storage.AIProviderProfile, error) {
	if s.store == nil {
		return storage.AIProviderProfile{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	return s.store.SaveAIProvider(ctx, p)
}

func (s *Service) DeleteProvider(ctx context.Context, id string) error {
	if s.store == nil {
		return core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	return s.store.DeleteAIProvider(ctx, id)
}

// CheckAgyCLI 探测宿主机 Antigravity CLI 可用性与版本
func (s *Service) CheckAgyCLI(ctx context.Context, binPath string) AgyCLIStatus {
	return CheckAgyCLI(ctx, binPath)
}

// TestProvider 发送最小探活请求验证供应商 Base URL / Model / Key 连通性（编辑未重输 Key 时自动复用已保存加密 Key）
func (s *Service) TestProvider(ctx context.Context, p storage.AIProviderProfile) ProviderTestResult {
	start := time.Now()
	if strings.TrimSpace(p.APIKey) == "" && strings.TrimSpace(p.ID) != "" && s.store != nil {
		if saved, err := s.store.GetAIProviderWithSecret(ctx, p.ID); err == nil {
			p.APIKey = saved.APIKey
		}
	}
	p.MaxTokens = 32
	if p.TimeoutSec <= 0 || p.TimeoutSec > 20 {
		p.TimeoutSec = 20
	}
	resp, err := completeOnce(ctx, p, []LLMMessage{
		{Role: "user", Content: "Reply OK only."},
	}, nil)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return ProviderTestResult{
			OK:        false,
			LatencyMs: lat,
			Model:     p.Model,
			Error:     err.Error(),
		}
	}
	return ProviderTestResult{
		OK:        true,
		LatencyMs: lat,
		Model:     p.Model,
		Reply:     strings.TrimSpace(resp.Content),
	}
}

func (s *Service) resolveProvider(ctx context.Context, providerID string) (storage.AIProviderProfile, error) {
	if s.store == nil {
		return storage.AIProviderProfile{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	prof, err := s.store.GetAIProviderWithSecret(ctx, providerID)
	if err != nil {
		return storage.AIProviderProfile{}, err
	}
	return *prof, nil
}

// openOptionalContextSession 若请求带了 conn_id，打开临时会话并返回简洁表结构快照摘要
func (s *Service) openOptionalContextSession(ctx context.Context, connID, database, schema string) (sessID string, dial string, schemaDigest string, cleanup func()) {
	cleanup = func() {}
	if strings.TrimSpace(connID) == "" || s.sessions == nil {
		return "", "", "", cleanup
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return "", "", "", cleanup
	}
	cleanup = func() {
		s.sessions.Close(context.Background(), res.SessionID)
	}
	sessID = res.SessionID
	dial = string(res.Dialect)

	// 预采集前 40 张表名及前 10 张表的列摘要，极大降低首轮幻觉且不爆上下文窗口
	if s.catalog != nil {
		if tbls, lErr := s.catalog.ListTables(ctx, sessID, schema); lErr == nil && len(tbls) > 0 {
			var sb strings.Builder
			sb.WriteString("当前数据库可见对象摘要：\n")
			limit := min(len(tbls), 40)
			for i := 0; i < limit; i++ {
				t := tbls[i]
				sb.WriteString(fmt.Sprintf("- %s (%s)", t.Name, t.Kind))
				if t.Comment != "" {
					sb.WriteString(" — " + t.Comment)
				}
				if i < 10 && t.Kind == catalog.KindTable {
					if ts, tErr := s.catalog.IntrospectTable(ctx, sessID, schema, t.Name); tErr == nil {
						cols := make([]string, 0, min(len(ts.Columns), 16))
						for j := 0; j < min(len(ts.Columns), 16); j++ {
							c := ts.Columns[j]
							tag := c.DataType
							if c.IsPrimaryKey {
								tag += " PK"
							}
							cols = append(cols, fmt.Sprintf("%s:%s", c.Name, tag))
						}
						sb.WriteString(" [" + strings.Join(cols, ", ") + "]")
					}
				}
				sb.WriteByte('\n')
			}
			if len(tbls) > limit {
				sb.WriteString(fmt.Sprintf("... 另有 %d 张表，可使用 list_tables / describe_table 按需查阅。\n", len(tbls)-limit))
			}
			schemaDigest = sb.String()
		}
	}
	return sessID, dial, schemaDigest, cleanup
}

// Chat 多轮 AI 数据库对话与受控 Function Calling 工具执行闭环
func (s *Service) Chat(ctx context.Context, req ChatAgentRequest) (*ChatAgentResponse, error) {
	start := time.Now()
	if len(req.Messages) == 0 {
		return nil, core.NewError(core.CodeBadRequest, "对话消息不能为空", nil)
	}
	prof, err := s.resolveProvider(ctx, req.ProviderID)
	if err != nil {
		return nil, err
	}

	sessID, detectedDial, schemaDigest, cleanup := s.openOptionalContextSession(ctx, req.ConnID, req.Database, req.Schema)
	defer cleanup()

	dial := req.Dialect
	if dial == "" {
		dial = detectedDial
	}
	if dial == "" {
		dial = "sql"
	}
	quoteHint := dialectQuoteHint(dial)

	var sysPrompt strings.Builder
	sysPrompt.WriteString("你是 DBStudio 内置的资深数据库专家与 SQL 助手，请使用简洁准确的中文回复。\n")
	sysPrompt.WriteString(fmt.Sprintf("- 当前目标数据库方言：%s（%s）\n", dial, quoteHint))
	if req.Database != "" {
		sysPrompt.WriteString(fmt.Sprintf("- 当前数据库：%s\n", req.Database))
	}
	if req.Schema != "" {
		sysPrompt.WriteString(fmt.Sprintf("- 当前模式：%s\n", req.Schema))
	}
	sysPrompt.WriteString(fmt.Sprintf("- 隐私保护模式：%s（禁止要求用户提供明文密码或绕过脱敏策略）\n", prof.PrivacyMode))
	sysPrompt.WriteString("- 给出可执行 SQL 时请放入 ```sql ... ``` 代码块中，确保符合目标方言语法与标识符引号规则。\n")
	sysPrompt.WriteString("- 当用户希望新建/添加数据库连接（提供主机、端口、库名或连接串）时，请优先调用 propose_connection 工具生成结构化连接草稿，切勿索要或回传明文密码。\n")
	sysPrompt.WriteString("- 当需要写跨表 JOIN 查询但库中缺乏物理外键时，可优先调用 get_er_semantics 读取当前库已梳理的 ER 图弱关联与业务批注。\n")
	sysPrompt.WriteString("- 当用户要求新建、设计或修改单库或跨库/跨连接 ER 关系图时，可先用 list_connections / list_databases / list_tables / describe_table 探查多库表结构，再调用 create_er_diagram / update_er_diagram（跨库表用 external_tables / add_external_tables 引入，跨库连线优先写 <db>.<table> 或 local.<table> 消歧并标为 relation_kind=logical）。\n")
	sysPrompt.WriteString("- 如涉及业务数据库写操作（INSERT/UPDATE/DELETE/DDL），仅给出建议 SQL 等待用户人工审批，绝不要尝试自动修改业务数据。\n")
	if schemaDigest != "" {
		sysPrompt.WriteString("\n" + schemaDigest)
	}
	if strings.TrimSpace(req.CurrentSQL) != "" {
		sysPrompt.WriteString("\n当前编辑器 SQL 上下文：\n```sql\n" + truncateStr(req.CurrentSQL, 3000) + "\n```\n")
	}

	msgs := make([]LLMMessage, 0, len(req.Messages)+1)
	msgs = append(msgs, LLMMessage{Role: "system", Content: sysPrompt.String()})
	for _, m := range req.Messages {
		msgs = append(msgs, LLMMessage{Role: m.Role, Content: m.Content})
	}

	var tools []ToolDef
	if req.EnableTools && prof.Vendor != "antigravity_cli" {
		tools = append(tools, buildConnectionAssistTools()...)
		if s.store != nil {
			tools = append(tools, buildERAssistTools(s.schemaOps != nil)...)
			if s.sessions != nil && s.catalog != nil {
				tools = append(tools, buildSchemaDiscoveryTools()...)
			}
		}
		if sessID != "" {
			tools = append(tools, buildDatabaseTools(prof.PrivacyMode)...)
		}
	}

	traces := make([]ToolTrace, 0)
	var finalResp *LLMResponse
	var proposedDraft *ConnectionDraft
	var erAction *ERDiagramActionResult
	totalIn, totalOut := 0, 0

	// 若用户最后一句直接贴了标准 JDBC/DSN 连接串，零成本先生成本地草稿备用
	if lastUser := lastUserMessageContent(req.Messages); lastUser != "" {
		if ruleDraft, ok := parseConnectionByRule(lastUser); ok {
			finalizeDraftDefaults(ruleDraft)
			proposedDraft = ruleDraft
		}
	}

	// 最多 4 轮工具闭环，防止模型无限调用死循环
	for round := 0; round < 4; round++ {
		resp, callErr := completeOnce(ctx, prof, msgs, tools)
		if callErr != nil {
			return nil, callErr
		}
		finalResp = resp
		totalIn += resp.PromptTokens
		totalOut += resp.OutputTokens

		if len(resp.ToolCalls) == 0 {
			break
		}

		// 将模型本轮 tool_calls 记录进对话历史
		msgs = append(msgs, LLMMessage{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})

		for _, tc := range resp.ToolCalls {
			if tc.Name == "propose_connection" {
				var rawArgs map[string]any
				_ = json.Unmarshal([]byte(tc.Arguments), &rawArgs)
				proposedDraft = draftFromToolArgs(rawArgs)
			}
			resJSON, tr, act := s.executeTool(ctx, tc, req, sessID, req.Schema, prof.PrivacyMode)
			if act != nil {
				erAction = act
			}
			traces = append(traces, tr)
			msgs = append(msgs, LLMMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    resJSON,
			})
		}
	}

	replyText := ""
	if finalResp != nil {
		replyText = strings.TrimSpace(finalResp.Content)
	}
	extracted := extractSQLCodeBlock(replyText)
	needsApproval := false
	if extracted != "" {
		if ok, _ := isReadOnlySQL(extracted); !ok {
			needsApproval = true
		}
	}

	return &ChatAgentResponse{
		Reply:            replyText,
		ExtractedSQL:     extracted,
		ConnectionDraft:  proposedDraft,
		ERDiagramAction:  erAction,
		RequiresApproval: needsApproval,
		ToolTraces:       traces,
		Model:            prof.Model,
		PrivacyMode:      prof.PrivacyMode,
		PromptTokens:     totalIn,
		OutputTokens:     totalOut,
		DurationMs:       time.Since(start).Milliseconds(),
	}, nil
}

// GenerateSQL 自然语言转目标方言精准 SQL（支持自动探测表结构）
func (s *Service) GenerateSQL(ctx context.Context, req NL2SQLRequest) (*ChatAgentResponse, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, core.NewError(core.CodeBadRequest, "请描述需要生成的 SQL 需求", nil)
	}
	return s.Chat(ctx, ChatAgentRequest{
		ProviderID:  req.ProviderID,
		ConnID:      req.ConnID,
		Database:    req.Database,
		Schema:      req.Schema,
		Dialect:     req.Dialect,
		EnableTools: true,
		Messages: []ChatMessageInput{{
			Role:    "user",
			Content: "请根据当前数据库结构，用严格符合目标方言的语法生成如下需求对应的 SQL（放入 ```sql 代码块，并简要说明关键逻辑）：\n" + req.Prompt,
		}},
	})
}

// OptimizePlan 结合 Phase 7 执行计划报告给出索引建议与改写后 SQL
func (s *Service) OptimizePlan(ctx context.Context, req OptimizePlanRequest) (*ChatAgentResponse, error) {
	if strings.TrimSpace(req.SQL) == "" {
		return nil, core.NewError(core.CodeBadRequest, "缺少待优化的 SQL", nil)
	}
	var sb strings.Builder
	sb.WriteString("请作为数据库性能调优专家，基于以下 SQL 与执行计划报告，给出：\n")
	sb.WriteString("1. 性能瓶颈根因剖析；\n2. 具体的索引创建 DDL（可直接执行）；\n3. 优化改写后的 SQL（放入 ```sql 代码块）。\n\n")
	sb.WriteString("待优化 SQL：\n```sql\n" + req.SQL + "\n```\n")
	if req.Report != nil {
		sb.WriteString(fmt.Sprintf("\n执行计划摘要（方言 %s，总成本 %.1f，耗时 %.2fms）：\n", req.Report.Dialect, req.Report.TotalCost, req.Report.TotalTimeMs))
		for _, d := range req.Report.Diagnostics {
			sb.WriteString(fmt.Sprintf("- [%s] %s：%s\n", d.Severity, d.Title, d.Detail))
		}
		if req.Report.RawOutput != "" {
			sb.WriteString("\n原始执行计划：\n```\n" + truncateStr(req.Report.RawOutput, 3000) + "\n```\n")
		}
	}
	return s.Chat(ctx, ChatAgentRequest{
		ProviderID:  req.ProviderID,
		Dialect:     req.Dialect,
		EnableTools: false,
		Messages:    []ChatMessageInput{{Role: "user", Content: sb.String()}},
	})
}

// ConvertObject 异构程序体（存储过程 / 函数 / 触发器 / 视图 / DDL）跨方言精确转换
func (s *Service) ConvertObject(ctx context.Context, req ConvertObjectRequest) (*ChatAgentResponse, error) {
	if strings.TrimSpace(req.SourceSQL) == "" {
		return nil, core.NewError(core.CodeBadRequest, "请提供待转换的源对象源码", nil)
	}
	prompt := fmt.Sprintf(
		"请将以下 %s 方言的 %s 源码精准转换为 %s 方言。\n"+
			"输出要求：\n"+
			"1. 给出完整可编译的目标方言代码（放入 ```sql 代码块中）；\n"+
			"2. 列出本次异构转换中修改的关键函数、数据类型、事务/异常语义及需人工复核的注意事项。\n\n"+
			"源 %s 代码：\n```sql\n%s\n```",
		req.SourceDialect, req.ObjectKind, req.TargetDialect, req.SourceDialect, req.SourceSQL,
	)
	return s.Chat(ctx, ChatAgentRequest{
		ProviderID:  req.ProviderID,
		Dialect:     req.TargetDialect,
		EnableTools: false,
		Messages:    []ChatMessageInput{{Role: "user", Content: prompt}},
	})
}

// AssistSQL SQL 逐句释义 / 结合报错自动修复 / FIM 光标续写补全
func (s *Service) AssistSQL(ctx context.Context, req AssistSQLRequest) (*ChatAgentResponse, error) {
	var prompt string
	switch req.Action {
	case "explain":
		prompt = "请用清晰的中文分点解释以下 SQL 的业务语义、关联逻辑与潜在注意事项：\n```sql\n" + req.SQL + "\n```"
	case "fix":
		prompt = fmt.Sprintf(
			"以下 SQL 执行报错，请诊断报错根因并给出修复后的完整 SQL（放入 ```sql 代码块）：\n报错信息：%s\n\n原 SQL：\n```sql\n%s\n```",
			req.ErrorMessage, req.SQL,
		)
	case "fim":
		prompt = fmt.Sprintf(
			"请作为 SQL 代码补全引擎（Fill-In-The-Middle），根据光标前后文直接补全光标 <CURSOR> 处缺失的 SQL 片段，仅输出补全片段并放入 ```sql 代码块：\n```sql\n%s<CURSOR>%s\n```",
			req.SQL, req.SuffixSQL,
		)
	default:
		return nil, core.NewError(core.CodeBadRequest, "不支持的辅助动作: "+req.Action, nil)
	}
	return s.Chat(ctx, ChatAgentRequest{
		ProviderID:  req.ProviderID,
		ConnID:      req.ConnID,
		Database:    req.Database,
		Schema:      req.Schema,
		Dialect:     req.Dialect,
		EnableTools: req.Action == "fix",
		Messages:    []ChatMessageInput{{Role: "user", Content: prompt}},
	})
}

var sqlFenceRe = regexp.MustCompile("(?is)```(?:sql|postgresql|mysql|tsql|plsql)?\\s*\\n([\\s\\S]*?)```")

func extractSQLCodeBlock(markdown string) string {
	matches := sqlFenceRe.FindAllStringSubmatch(markdown, -1)
	if len(matches) == 0 {
		return ""
	}
	// 取最后一个 SQL 代码块（通常为最终推荐可执行版本）
	return strings.TrimSpace(matches[len(matches)-1][1])
}

func dialectQuoteHint(dial string) string {
	id := core.DialectId(strings.ToLower(strings.TrimSpace(dial)))
	spec := dialect.SpecFor(id)
	if spec.Label != "" {
		return fmt.Sprintf("%s，标识符引号风格 %s", spec.Label, spec.QuoteStyle)
	}
	return "标准 SQL"
}
