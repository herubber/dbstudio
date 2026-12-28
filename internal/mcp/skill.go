package mcp

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed assets/SKILL.md
var embeddedSkillMD string

const skillDirName = "dbstudio-mcp"

var skillFingerprintRe = regexp.MustCompile(`<!--\s*dbstudio-skill-sha256:\s*([0-9a-f]{64})\s*-->`)

// SkillMarkdown 返回单二进制内嵌的权威 DBStudio MCP SKILL.md 内容（带 SHA-256 指纹注释，便于安全增量更新）
func SkillMarkdown() string {
	body := strings.TrimSpace(embeddedSkillMD)
	sum := sha256.Sum256([]byte(body))
	return body + "\n\n<!-- dbstudio-skill-sha256: " + hex.EncodeToString(sum[:]) + " -->\n"
}

// SkillTargetInfo 单个 AI Agent 宿主的 Skill 目标路径探测信息
type SkillTargetInfo struct {
	Agent      string `json:"agent"`
	HostDir    string `json:"host_dir"`
	TargetFile string `json:"target_file"`
	HostExists bool   `json:"host_exists"`
	Installed  bool   `json:"installed"`
	Status     string `json:"status,omitempty"` // installed | updated | unchanged | skipped_modified | skipped_missing_host | uninstalled | not_installed
	Message    string `json:"message,omitempty"`
}

// SkillInstallOptions Skill 一键安装/卸载选项
type SkillInstallOptions struct {
	Target    string // all(默认) | claude | codex | antigravity | cursor | opencode
	CustomDir string // 可选：自定义目标 skills 根目录
	HomeDir   string // 可选：测试注入宿主 Home 目录（留空使用 os.UserHomeDir）
	Force     bool   // 强制覆盖用户已手工修改过的 SKILL.md
	Uninstall bool   // 卸载模式
	ListOnly  bool   // 仅探测展示，不写入磁盘
}

// InstallSkill 将内嵌 SKILL.md 幂等安装（或列出/卸载）到本机已存在的 AI Agent Skill 目录
func InstallSkill(opts SkillInstallOptions) ([]SkillTargetInfo, error) {
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("无法定位当前用户主目录: %w", err)
		}
		home = h
	}

	candidates, explicitTarget, err := resolveSkillTargets(home, opts.Target, opts.CustomDir)
	if err != nil {
		return nil, err
	}

	content := SkillMarkdown()
	expectedHash := extractFingerprint(content)
	results := make([]SkillTargetInfo, 0, len(candidates))

	for _, item := range candidates {
		res := item
		existingBytes, readErr := os.ReadFile(res.TargetFile)
		res.Installed = readErr == nil

		if opts.ListOnly {
			if res.Installed {
				curHash := extractFingerprint(string(existingBytes))
				if curHash == expectedHash && string(existingBytes) == content {
					res.Status = "installed"
					res.Message = "已安装且为最新版本"
				} else if curHash != "" && isUntouchedManagedSkill(string(existingBytes)) {
					res.Status = "outdated"
					res.Message = "已安装旧版，可重新执行 install-skill 无损升级"
				} else {
					res.Status = "modified"
					res.Message = "已安装但检测到本地手改内容（需 --force 覆盖）"
				}
			} else if res.HostExists {
				res.Status = "not_installed"
				res.Message = "检测到宿主目录，尚未安装"
			} else {
				res.Status = "host_not_found"
				res.Message = "未检测到该客户端目录"
			}
			results = append(results, res)
			continue
		}

		if opts.Uninstall {
			if !res.Installed {
				res.Status = "not_installed"
				res.Message = "未安装，跳过"
				results = append(results, res)
				continue
			}
			if err := os.Remove(res.TargetFile); err != nil && !os.IsNotExist(err) {
				return results, fmt.Errorf("删除 %s 失败: %w", res.TargetFile, err)
			}
			// 若 dbstudio-mcp 子目录已空，顺手清理空目录
			_ = os.Remove(filepath.Dir(res.TargetFile))
			res.Installed = false
			res.Status = "uninstalled"
			res.Message = "已卸载"
			results = append(results, res)
			continue
		}

		// 安装/升级模式：--target all 时仅写入本机实际存在的客户端宿主目录，不污染未装软件的目录
		if !explicitTarget && !res.HostExists {
			res.Status = "skipped_missing_host"
			res.Message = "本机未检测到该客户端目录，已跳过（如需强制安装请指定 --target " + res.Agent + "）"
			results = append(results, res)
			continue
		}

		if res.Installed {
			if string(existingBytes) == content {
				res.Status = "unchanged"
				res.Message = "已是最新版本，无需更新"
				results = append(results, res)
				continue
			}
			// 防冲掉用户本地手改：只有未手改的托管版本或显式 --force 才允许覆盖
			if !opts.Force && !isUntouchedManagedSkill(string(existingBytes)) {
				res.Status = "skipped_modified"
				res.Message = "检测到该 SKILL.md 已被人工修改，已自动跳过保护（如需覆盖请追加 --force）"
				results = append(results, res)
				continue
			}
		}

		if err := os.MkdirAll(filepath.Dir(res.TargetFile), 0o755); err != nil {
			return results, fmt.Errorf("创建目录 %s 失败: %w", filepath.Dir(res.TargetFile), err)
		}
		if err := os.WriteFile(res.TargetFile, []byte(content), 0o644); err != nil {
			return results, fmt.Errorf("写入 %s 失败: %w", res.TargetFile, err)
		}
		if res.Installed {
			res.Status = "updated"
			res.Message = "已更新至最新版"
		} else {
			res.Installed = true
			res.Status = "installed"
			res.Message = "安装成功"
		}
		results = append(results, res)
	}
	return results, nil
}

func resolveSkillTargets(home, target, customDir string) ([]SkillTargetInfo, bool, error) {
	if cd := strings.TrimSpace(customDir); cd != "" {
		abs, err := filepath.Abs(cd)
		if err != nil {
			return nil, true, err
		}
		return []SkillTargetInfo{{
			Agent:      "custom",
			HostDir:    abs,
			TargetFile: filepath.Join(abs, skillDirName, "SKILL.md"),
			HostExists: dirExists(abs),
		}}, true, nil
	}

	norm := strings.ToLower(strings.TrimSpace(target))
	if norm == "" {
		norm = "all"
	}

	// Codex 遵循官方规范：优先复用已存在的 ~/.agents/skills；若 ~/.agents/skills 不存在而 ~/.codex 存在，则精准写入 ~/.codex/skills（二选一防重复冲突）
	codexHost := filepath.Join(home, ".agents")
	codexSkills := filepath.Join(home, ".agents", "skills")
	if !dirExists(codexSkills) && dirExists(filepath.Join(home, ".codex")) {
		codexHost = filepath.Join(home, ".codex")
		codexSkills = filepath.Join(home, ".codex", "skills")
	}

	catalogTargets := []struct {
		agent     string
		hostDir   string
		skillsDir string
	}{
		{agent: "claude", hostDir: filepath.Join(home, ".claude"), skillsDir: filepath.Join(home, ".claude", "skills")},
		{agent: "codex", hostDir: codexHost, skillsDir: codexSkills},
		// T3 Code / Gemini CLI 宿主实际扫描 ~/.gemini/config/skills
		{agent: "gemini", hostDir: filepath.Join(home, ".gemini", "config"), skillsDir: filepath.Join(home, ".gemini", "config", "skills")},
		{agent: "antigravity", hostDir: filepath.Join(home, ".gemini", "antigravity"), skillsDir: filepath.Join(home, ".gemini", "antigravity", "skills")},
		{agent: "cursor", hostDir: filepath.Join(home, ".cursor"), skillsDir: filepath.Join(home, ".cursor", "skills")},
		{agent: "opencode", hostDir: filepath.Join(home, ".config", "opencode"), skillsDir: filepath.Join(home, ".config", "opencode", "skills")},
	}

	explicit := norm != "all"
	var filtered []SkillTargetInfo
	seenRealPaths := make(map[string]bool)

	for _, t := range catalogTargets {
		if explicit && t.agent != norm {
			continue
		}
		targetFile := filepath.Join(t.skillsDir, skillDirName, "SKILL.md")
		realKey := canonicalDedupPath(targetFile)
		if seenRealPaths[realKey] {
			continue
		}
		seenRealPaths[realKey] = true
		filtered = append(filtered, SkillTargetInfo{
			Agent:      t.agent,
			HostDir:    t.hostDir,
			TargetFile: targetFile,
			HostExists: dirExists(t.hostDir),
		})
	}
	if explicit && len(filtered) == 0 {
		return nil, true, fmt.Errorf("未知 --target 目标 %q（可选值：all | claude | codex | gemini | antigravity | cursor | opencode）", target)
	}
	return filtered, explicit, nil
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// canonicalDedupPath 透过 EvalSymlinks 解析最长已存在的祖先物理路径，防止符号链接别名重复写入同一目录
func canonicalDedupPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// 逐级向上找到已存在的目录解析真实物理路径后再拼回尾部
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...)
		}
	}
}

func extractFingerprint(text string) string {
	m := skillFingerprintRe.FindStringSubmatch(text)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

// isUntouchedManagedSkill 验证文件内容主体与其底部 SHA-256 注释完全一致（确认未被用户手工改写）
func isUntouchedManagedSkill(text string) bool {
	fp := extractFingerprint(text)
	if fp == "" {
		return false
	}
	body := strings.TrimSpace(skillFingerprintRe.ReplaceAllString(text, ""))
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:]) == fp
}
