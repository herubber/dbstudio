package mcp

import (
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestRenderPublicGuideMarkdownCoversAllCapabilitiesAndSafe(t *testing.T) {
	cat := DescribeCapabilities(Options{AllowWrite: true})

	md := RenderPublicGuideMarkdown(PublicGuideOptions{
		MCPEndpointURL:        "https://db.example.com/dbstudio/mcp",
		SkillURL:              "https://db.example.com/dbstudio/SKILL.md",
		IsSelfSignedCandidate: false,
	})

	// 1. 严格符合 llms.txt 顶层结构：H1 + blockquote
	if !strings.HasPrefix(md, "# DBStudio MCP\n\n> ") {
		t.Fatalf("引导文档必须以 llms.txt 规范的 H1 + blockquote 开头，实际前 60 字符: %q", md[:min(len(md), 60)])
	}

	// 2. 强约束：所有已注册的 Tool Name、Prompt Name 与静态 Resource URI 必须全部出现在引导文档中，防止漂移
	for _, tool := range cat.Tools {
		token := "`" + tool.Name + "`"
		if !strings.Contains(md, token) {
			t.Errorf("公共引导文档遗漏已注册 MCP 工具 %s（请在 internal/mcp/guide.go 中补充）", tool.Name)
		}
	}
	for _, pr := range cat.Prompts {
		token := "`" + pr.Name + "`"
		if !strings.Contains(md, token) {
			t.Errorf("公共引导文档遗漏已注册 MCP Prompt %s", pr.Name)
		}
	}
	for _, res := range cat.Resources {
		token := "`" + res.URI + "`"
		if !strings.Contains(md, token) {
			t.Errorf("公共引导文档遗漏静态 MCP Resource %s", res.URI)
		}
	}

	// 3. 安全红线：绝不泄露构建版本号、宿主机路径或真实令牌
	if strings.Contains(md, core.Version) {
		t.Errorf("公共免认证引导文档不应暴露精确版本号 %q", core.Version)
	}
	if strings.Contains(md, "--insecure-skip-verify") || strings.Contains(md, "curl -fsSLk") {
		t.Errorf("正规域名 HTTPS 不应默认推荐关闭 TLS 校验")
	}

	// 4. 关键防幻觉协议提示与链接完整
	for _, must := range []string{
		"streamable-http",
		"严禁拼接旧版 `/sse`",
		"https://db.example.com/dbstudio/mcp",
		"https://db.example.com/dbstudio/SKILL.md",
		"https://db.example.com/dbstudio/api/v1/mcp/grant-requests",
		"https://db.example.com/dbstudio/?open=mcp-grant",
		"严禁向用户索要 DBStudio 登录账号或密码",
		"Authorization: Bearer <DBSTUDIO_API_TOKEN>",
	} {
		if !strings.Contains(md, must) {
			t.Errorf("引导文档缺少关键内容 %q", must)
		}
	}

	// 5. 自签名 IP/localhost 场景条件渲染 -k 与 --insecure-skip-verify
	selfSignedMD := RenderPublicGuideMarkdown(PublicGuideOptions{
		MCPEndpointURL:        "https://203.0.113.10:8443/dbstudio/mcp",
		SkillURL:              "https://203.0.113.10:8443/dbstudio/SKILL.md",
		IsSelfSignedCandidate: true,
	})
	for _, must := range []string{
		"--insecure-skip-verify",
		"curl -fsSLk",
		"自签名 HTTPS 提示",
		"https://203.0.113.10:8443/dbstudio/api/v1/mcp/grant-requests",
	} {
		if !strings.Contains(selfSignedMD, must) {
			t.Errorf("自签名场景引导文档缺少提示 %q", must)
		}
	}
}
