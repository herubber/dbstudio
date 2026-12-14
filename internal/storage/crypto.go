package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/argon2"

	"github.com/herubber/dbstudio/internal/core"
)

const encPrefix = "enc:v1:"

// KeyProvider 加密主密钥提供者接口（支持主密码 Argon2id / 环境变量 / 本地 0600 密钥文件 / 后续 OS Keychain）
type KeyProvider interface {
	LoadOrCreate() ([32]byte, error)
	Describe() string
}

// ResolveDefaultKeyProvider 按安全优先级自动选择密钥策略（零 C 依赖，适配桌面/服务器/容器/信创）：
// 1. DBSTUDIO_ENCRYPTION_KEY（32字节 Base64，适合 CI/外部密钥管理系统注入）
// 2. DBSTUDIO_MASTER_PASSWORD（Argon2id + 0600 master.salt 派生）
// 3. 本地 0600 权限随机密钥文件 <dataDir>/local.key（开箱即用，防明文密码直接落入 SQLite）
func ResolveDefaultKeyProvider(dataDir string) KeyProvider {
	if raw := strings.TrimSpace(os.Getenv("DBSTUDIO_ENCRYPTION_KEY")); raw != "" {
		return &envKeyProvider{rawB64: raw}
	}
	if pwd := os.Getenv("DBSTUDIO_MASTER_PASSWORD"); pwd != "" {
		return NewMasterPasswordKeyProvider(pwd, dataDir)
	}
	return NewLocalFileKeyProvider(dataDir)
}

type envKeyProvider struct {
	rawB64 string
}

func (p *envKeyProvider) LoadOrCreate() ([32]byte, error) {
	var key [32]byte
	raw, err := base64.StdEncoding.DecodeString(p.rawB64)
	if err != nil || len(raw) != 32 {
		return key, core.NewError(core.CodeBadRequest, "DBSTUDIO_ENCRYPTION_KEY 必须为 32 字节标准 Base64", err)
	}
	copy(key[:], raw)
	return key, nil
}

func (p *envKeyProvider) Describe() string { return "环境变量注入主密钥" }

// MasterPasswordKeyProvider 主密码经 Argon2id + 本地随机盐派生 256 位密钥
type MasterPasswordKeyProvider struct {
	password string
	saltPath string
}

func NewMasterPasswordKeyProvider(password, dataDir string) *MasterPasswordKeyProvider {
	return &MasterPasswordKeyProvider{
		password: password,
		saltPath: filepath.Join(dataDir, "master.salt"),
	}
}

func (p *MasterPasswordKeyProvider) LoadOrCreate() ([32]byte, error) {
	var key [32]byte
	salt, err := loadOrCreateRandomBytes(p.saltPath, 16)
	if err != nil {
		return key, err
	}
	derived := argon2.IDKey([]byte(p.password), salt, 3, 64*1024, 2, 32)
	copy(key[:], derived)
	return key, nil
}

func (p *MasterPasswordKeyProvider) Describe() string { return "主密码派生密钥 (Argon2id)" }

// LocalFileKeyProvider 本地 0600 权限密钥文件（无桌面服务器/单机开箱回退）
type LocalFileKeyProvider struct {
	keyPath string
}

func NewLocalFileKeyProvider(dataDir string) *LocalFileKeyProvider {
	return &LocalFileKeyProvider{
		keyPath: filepath.Join(dataDir, "local.key"),
	}
}

func (p *LocalFileKeyProvider) LoadOrCreate() ([32]byte, error) {
	var key [32]byte
	if b, err := os.ReadFile(p.keyPath); err == nil {
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
		if decErr != nil || len(raw) != 32 {
			return key, core.NewError(core.CodeInternal, "本地密钥文件格式损坏: "+p.keyPath, decErr)
		}
		copy(key[:], raw)
		return key, nil
	}
	if err := os.MkdirAll(filepath.Dir(p.keyPath), 0o700); err != nil {
		return key, err
	}
	if _, err := io.ReadFull(rand.Reader, key[:]); err != nil {
		return key, err
	}
	encoded := base64.StdEncoding.EncodeToString(key[:]) + "\n"
	if err := os.WriteFile(p.keyPath, []byte(encoded), 0o600); err != nil {
		return key, err
	}
	return key, nil
}

func (p *LocalFileKeyProvider) Describe() string { return "本地 0600 密钥文件" }

func loadOrCreateRandomBytes(path string, n int) ([]byte, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if len(raw) == n {
			return raw, nil
		}
		return nil, fmt.Errorf("随机盐文件 %s 长度非法: %d", path, len(raw))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return nil, err
	}
	return buf, nil
}

// SecretBox 使用 AES-256-GCM 加解密连接密码与私钥
type SecretBox struct {
	aead cipher.AEAD
}

func NewSecretBox(key [32]byte) (*SecretBox, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SecretBox{aead: aead}, nil
}

func (b *SecretBox) Encrypt(plaintext []byte) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nonce, nonce, plaintext, nil)
	return encPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (b *SecretBox) Decrypt(ciphertext string) ([]byte, error) {
	if ciphertext == "" {
		return nil, nil
	}
	if !strings.HasPrefix(ciphertext, encPrefix) {
		return nil, errors.New("不支持的密文版本前缀")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, encPrefix))
	if err != nil {
		return nil, fmt.Errorf("密文 Base64 解码失败: %w", err)
	}
	nonceSize := b.aead.NonceSize()
	if len(raw) < nonceSize {
		return nil, errors.New("密文长度不足")
	}
	return b.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
}
