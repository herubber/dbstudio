package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	input := "\uFEFF" + `
# 顶部注释
DBSTUDIO_ADDR=0.0.0.0:8520 # 行尾注释
export DBSTUDIO_BASE_PATH="/dbstudio"
DBSTUDIO_AUTH_PASSWORD='p@ss#123$word\raw'
DBSTUDIO_AUTH_PASSWORD_HASH="scrypt$16384$abc=\"def\""
DBSTUDIO_PLAIN_HASH=abc#notcomment # 真正的注释
EMPTY_VAL=
`
	entries, err := parseDotEnv(input)
	if err != nil {
		t.Fatalf("parseDotEnv 失败: %v", err)
	}
	got := make(map[string]string, len(entries))
	for _, kv := range entries {
		got[kv.key] = kv.val
	}

	wants := map[string]string{
		"DBSTUDIO_ADDR":               "0.0.0.0:8520",
		"DBSTUDIO_BASE_PATH":          "/dbstudio",
		"DBSTUDIO_AUTH_PASSWORD":      `p@ss#123$word\raw`,
		"DBSTUDIO_AUTH_PASSWORD_HASH": `scrypt$16384$abc="def"`,
		"DBSTUDIO_PLAIN_HASH":         "abc#notcomment",
		"EMPTY_VAL":                   "",
	}
	for k, want := range wants {
		if got[k] != want {
			t.Errorf("键 %s 期望 %q，实际 %q", k, want, got[k])
		}
	}
}

func TestLoadEnvFilesPrecedenceAndSecretOverride(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	secretPath := filepath.Join(dir, ".env.secret")

	if err := os.WriteFile(envPath, []byte(strings.Join([]string{
		"DBSTUDIO_TEST_ADDR=127.0.0.1:8520",
		"DBSTUDIO_TEST_SECRET=from-env",
		"DBSTUDIO_TEST_HOST=from-env",
	}, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte(strings.Join([]string{
		"DBSTUDIO_TEST_SECRET=from-secret",
		"DBSTUDIO_TEST_ONLY_SECRET=top-secret",
		"DBSTUDIO_TEST_HOST=from-secret",
	}, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	// 宿主进程已有环境变量优先级应高于 .env 与 .env.secret
	t.Setenv("DBSTUDIO_TEST_HOST", "from-host-os")
	// 确保测试结束时自动清理写入的测试变量
	t.Cleanup(func() {
		_ = os.Unsetenv("DBSTUDIO_TEST_ADDR")
		_ = os.Unsetenv("DBSTUDIO_TEST_SECRET")
		_ = os.Unsetenv("DBSTUDIO_TEST_ONLY_SECRET")
	})

	res, err := LoadEnvFiles(EnvLoadOptions{
		WorkDir: dir,
		ExecDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("LoadEnvFiles 失败: %v", err)
	}
	if len(res.LoadedFiles) != 2 {
		t.Fatalf("期望加载 2 个 env 文件，实际 %v", res.LoadedFiles)
	}
	if got := os.Getenv("DBSTUDIO_TEST_ADDR"); got != "127.0.0.1:8520" {
		t.Errorf("DBSTUDIO_TEST_ADDR 期望 127.0.0.1:8520，实际 %q", got)
	}
	if got := os.Getenv("DBSTUDIO_TEST_SECRET"); got != "from-secret" {
		t.Errorf(".env.secret 应覆盖 .env，期望 from-secret，实际 %q", got)
	}
	if got := os.Getenv("DBSTUDIO_TEST_ONLY_SECRET"); got != "top-secret" {
		t.Errorf("DBSTUDIO_TEST_ONLY_SECRET 期望 top-secret，实际 %q", got)
	}
	if got := os.Getenv("DBSTUDIO_TEST_HOST"); got != "from-host-os" {
		t.Errorf("宿主 OS 环境变量不应被覆写，期望 from-host-os，实际 %q", got)
	}
}

func TestLoadEnvFilesExplicitAndSiblingSecret(t *testing.T) {
	dir := t.TempDir()
	customEnv := filepath.Join(dir, "prod.env")
	customSecret := filepath.Join(dir, "prod.env.secret")

	if err := os.WriteFile(customEnv, []byte("DBSTUDIO_TEST_EXPLICIT_A=base\nDBSTUDIO_TEST_EXPLICIT_B=base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customSecret, []byte("DBSTUDIO_TEST_EXPLICIT_B=secret-override\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Unsetenv("DBSTUDIO_TEST_EXPLICIT_A")
		_ = os.Unsetenv("DBSTUDIO_TEST_EXPLICIT_B")
	})

	// 1. 显式指定单个文件，自动叠加同路径 .secret
	res, err := LoadEnvFiles(EnvLoadOptions{
		ExplicitFiles: customEnv,
		WorkDir:       t.TempDir(),
		ExecDir:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("加载显式 --env-file 失败: %v", err)
	}
	if len(res.LoadedFiles) != 2 {
		t.Fatalf("期望自动叠加 prod.env.secret 共 2 个文件，实际 %v", res.LoadedFiles)
	}
	if got := os.Getenv("DBSTUDIO_TEST_EXPLICIT_A"); got != "base" {
		t.Errorf("期望 base，实际 %q", got)
	}
	if got := os.Getenv("DBSTUDIO_TEST_EXPLICIT_B"); got != "secret-override" {
		t.Errorf("期望 secret-override，实际 %q", got)
	}

	// 2. 显式指定不存在的文件必须报错
	_, err = LoadEnvFiles(EnvLoadOptions{
		ExplicitFiles: filepath.Join(dir, "missing.env"),
	})
	if err == nil {
		t.Fatalf("显式指定不存在的 --env-file 时必须报错")
	}
}

func TestLoadEnvFilesFallbackToConfigDir(t *testing.T) {
	emptyCwd := t.TempDir()
	emptyExec := t.TempDir()
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "dbstudio.yaml")

	if err := os.WriteFile(filepath.Join(cfgDir, ".env.secret"), []byte("DBSTUDIO_TEST_CFGDIR=ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("DBSTUDIO_TEST_CFGDIR") })

	res, err := LoadEnvFiles(EnvLoadOptions{
		ConfigPath: cfgPath,
		WorkDir:    emptyCwd,
		ExecDir:    emptyExec,
	})
	if err != nil {
		t.Fatalf("回退读取配置目录 .env.secret 失败: %v", err)
	}
	if len(res.LoadedFiles) != 1 || os.Getenv("DBSTUDIO_TEST_CFGDIR") != "ok" {
		t.Fatalf("回退加载未生效: res=%+v, val=%q", res, os.Getenv("DBSTUDIO_TEST_CFGDIR"))
	}
}
