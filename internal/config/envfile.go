package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnvLoadOptions 控制 .env 与 .env.secret 文件的加载策略
type EnvLoadOptions struct {
	// ExplicitFiles 来自 CLI --env-file 或 DBSTUDIO_ENV_FILE 的显式路径（支持逗号分隔多路径）
	// 显式指定的文件必须存在，否则返回错误；若仅指定单个非 .secret 文件且同路径存在 <file>.secret，会自动叠加加载。
	ExplicitFiles string
	// ConfigPath 可选 YAML 配置文件路径；默认自动发现阶段若工作目录与二进制目录均未命中，则回退检查该配置所在目录。
	ConfigPath string
	// WorkDir 可选覆盖当前工作目录（主要用于单元测试；留空则自动调用 os.Getwd）
	WorkDir string
	// ExecDir 可选覆盖可执行文件所在目录（主要用于单元测试；留空则自动解析 os.Executable）
	ExecDir string
}

// EnvLoadResult 描述本次加载命中的 env 文件与实际写入进程的环境变量数
type EnvLoadResult struct {
	LoadedFiles []string
	AppliedKeys int
}

// LoadEnvFiles 按严格优先级加载 .env / .env.secret 环境变量：
//   - 优先级：CLI 参数 > 宿主进程已有 OS 环境变量 > 靠后的 env 文件(.env.secret) > 靠前的 env 文件(.env) > YAML 配置 > 默认值
//   - 宿主进程中已存在的环境变量绝不会被 env 文件覆盖；
//   - 同一批次中，靠后的文件（如 .env.secret）会覆盖靠前文件（如 .env）的同名键。
func LoadEnvFiles(opts EnvLoadOptions) (EnvLoadResult, error) {
	files, required, err := resolveEnvFileTargets(opts)
	if err != nil {
		return EnvLoadResult{}, err
	}
	if len(files) == 0 {
		return EnvLoadResult{}, nil
	}

	merged := make(map[string]string)
	var orderedKeys []string
	var loaded []string

	for i, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			if os.IsNotExist(rErr) && !required[i] {
				continue
			}
			return EnvLoadResult{}, fmt.Errorf("读取环境变量文件 %s 失败: %w", p, rErr)
		}
		entries, pErr := parseDotEnv(string(raw))
		if pErr != nil {
			return EnvLoadResult{}, fmt.Errorf("解析环境变量文件 %s 失败: %w", p, pErr)
		}
		for _, kv := range entries {
			if _, seen := merged[kv.key]; !seen {
				orderedKeys = append(orderedKeys, kv.key)
			}
			merged[kv.key] = kv.val
		}
		loaded = append(loaded, p)
	}

	applied := 0
	for _, k := range orderedKeys {
		// 宿主进程已显式注入的环境变量优先级更高，不予覆盖
		if _, exists := os.LookupEnv(k); exists {
			continue
		}
		if err := os.Setenv(k, merged[k]); err != nil {
			return EnvLoadResult{LoadedFiles: loaded, AppliedKeys: applied}, fmt.Errorf("写入环境变量 %s 失败: %w", k, err)
		}
		applied++
	}
	return EnvLoadResult{LoadedFiles: loaded, AppliedKeys: applied}, nil
}

// resolveEnvFileTargets 根据是否显式传入 --env-file 解析待加载的文件顺序及必选标记
func resolveEnvFileTargets(opts EnvLoadOptions) ([]string, []bool, error) {
	explicit := strings.TrimSpace(opts.ExplicitFiles)
	if explicit != "" {
		parts := splitEnvPaths(explicit)
		if len(parts) == 0 {
			return nil, nil, fmt.Errorf("--env-file 路径不能为空")
		}
		files := make([]string, 0, len(parts)+1)
		required := make([]bool, 0, len(parts)+1)
		for _, p := range parts {
			files = append(files, p)
			required = append(required, true)
		}
		// 仅显式指定单个常规 env 文件（非 .secret）时，若存在同路径 <file>.secret 则自动叠加
		if len(parts) == 1 && !strings.HasSuffix(strings.ToLower(parts[0]), ".secret") {
			secretSibling := parts[0] + ".secret"
			if fileExists(secretSibling) {
				files = append(files, secretSibling)
				required = append(required, false)
			}
		}
		return files, required, nil
	}

	// 自动发现模式：按「当前工作目录 -> 二进制所在目录 -> --config 所在目录」找到首个包含 .env 或 .env.secret 的目录
	candidates := collectSearchDirs(opts)
	for _, dir := range candidates {
		envPath := filepath.Join(dir, ".env")
		secretPath := filepath.Join(dir, ".env.secret")
		hasEnv := fileExists(envPath)
		hasSecret := fileExists(secretPath)
		if !hasEnv && !hasSecret {
			continue
		}
		var files []string
		var required []bool
		if hasEnv {
			files = append(files, envPath)
			required = append(required, false)
		}
		if hasSecret {
			files = append(files, secretPath)
			required = append(required, false)
		}
		return files, required, nil
	}
	return nil, nil, nil
}

func collectSearchDirs(opts EnvLoadOptions) []string {
	var rawDirs []string
	if d := strings.TrimSpace(opts.WorkDir); d != "" {
		rawDirs = append(rawDirs, d)
	} else if wd, err := os.Getwd(); err == nil && wd != "" {
		rawDirs = append(rawDirs, wd)
	}

	if d := strings.TrimSpace(opts.ExecDir); d != "" {
		rawDirs = append(rawDirs, d)
	} else if exe, err := os.Executable(); err == nil && exe != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
			exe = resolved
		}
		rawDirs = append(rawDirs, filepath.Dir(exe))
	}

	if cfg := strings.TrimSpace(opts.ConfigPath); cfg != "" {
		rawDirs = append(rawDirs, filepath.Dir(cfg))
	}

	seen := make(map[string]struct{}, len(rawDirs))
	out := make([]string, 0, len(rawDirs))
	for _, dir := range rawDirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = filepath.Clean(dir)
		}
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out
}

func splitEnvPaths(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

type envKV struct {
	key string
	val string
}

// parseDotEnv 解析标准 .env 文本（零外部依赖，兼容注释、export、单双引号与含 #/= 字符的密钥）
func parseDotEnv(content string) ([]envKV, error) {
	// 去除可能存在的 UTF-8 BOM
	content = strings.TrimPrefix(content, "\uFEFF")
	lines := strings.Split(content, "\n")
	out := make([]envKV, 0, len(lines))

	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// 支持可选的 `export KEY=VALUE` 前缀
		if strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "export\t") {
			trimmed = strings.TrimSpace(trimmed[len("export"):])
		}

		eqIdx := strings.IndexByte(trimmed, '=')
		if eqIdx <= 0 {
			return nil, fmt.Errorf("第 %d 行格式无效（缺少 '=' 或键名为空）", lineNo)
		}

		key := strings.TrimSpace(trimmed[:eqIdx])
		if !isValidEnvKey(key) {
			return nil, fmt.Errorf("第 %d 行变量名非法: %q", lineNo, key)
		}

		valRaw := strings.TrimLeft(trimmed[eqIdx+1:], " \t")
		val, err := parseDotEnvValue(valRaw)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行变量 %s 的值解析失败: %w", lineNo, key, err)
		}
		out = append(out, envKV{key: key, val: val})
	}
	return out, nil
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter {
				return false
			}
		} else if !isLetter && !isDigit && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func parseDotEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}

	switch raw[0] {
	case '\'':
		// 单引号字面量：不做任何转义，原样保留密码/scrypt 哈希中的 $ 与 \
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("单引号未闭合")
		}
		val := raw[1 : 1+end]
		rest := strings.TrimSpace(raw[2+end:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("闭合单引号后存在多余字符: %q", rest)
		}
		return val, nil

	case '"':
		// 双引号字符串：支持 \n \r \t \" \\ 转义
		var sb strings.Builder
		closed := false
		closeIdx := -1
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			if c == '\\' && i+1 < len(raw) {
				i++
				switch raw[i] {
				case 'n':
					sb.WriteByte('\n')
				case 'r':
					sb.WriteByte('\r')
				case 't':
					sb.WriteByte('\t')
				case '"':
					sb.WriteByte('"')
				case '\\':
					sb.WriteByte('\\')
				default:
					sb.WriteByte('\\')
					sb.WriteByte(raw[i])
				}
				continue
			}
			if c == '"' {
				closed = true
				closeIdx = i
				break
			}
			sb.WriteByte(c)
		}
		if !closed {
			return "", fmt.Errorf("双引号未闭合")
		}
		rest := strings.TrimSpace(raw[closeIdx+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("闭合双引号后存在多余字符: %q", rest)
		}
		return sb.String(), nil

	default:
		// 无引号值：仅在空白字符后出现的 `#` 视为行尾注释，避免误截断密码/DSN 中紧贴字符的 `#`
		for i := 0; i < len(raw); i++ {
			if raw[i] == '#' && i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
				raw = raw[:i]
				break
			}
		}
		return strings.TrimSpace(raw), nil
	}
}
