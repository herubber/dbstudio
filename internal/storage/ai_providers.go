package storage

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// AIProviderProfile AI 模型供应商持久化配置（API Key 经 AES-256-GCM 加密存储，列表查询仅返回脱敏掩码）
type AIProviderProfile struct {
	ID           string  `json:"id,omitempty"`
	Name         string  `json:"name"`
	Vendor       string  `json:"vendor" enum:"openai_compatible,anthropic,gemini,ollama,antigravity_cli"`
	BaseURL      string  `json:"base_url"`
	Model        string  `json:"model"`
	APIKey       string  `json:"api_key,omitempty"`     // 仅在保存/测试请求中传入，查询列表永远为空
	HasAPIKey    bool    `json:"has_api_key,omitempty"` // 是否已在本地安全存储 API Key
	APIKeyMasked string  `json:"api_key_masked,omitempty"`
	PrivacyMode  string  `json:"privacy_mode" enum:"schema_only,masked_sample,full"`
	Temperature  float64 `json:"temperature,omitempty"`
	MaxTokens    int     `json:"max_tokens,omitempty"`
	TimeoutSec   int     `json:"timeout_sec,omitempty"`
	IsDefault    bool    `json:"is_default"`
	UpdatedAtMs  int64   `json:"updated_at_ms,omitempty"`
}

// ListAIProviders 返回所有已配置的 AI 供应商（脱敏，绝不返回明文 API Key）
func (s *Store) ListAIProviders(ctx context.Context) ([]AIProviderProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, vendor, base_url, model, privacy_mode, temperature, max_tokens, timeout_sec, is_default, api_key_enc, updated_at
		FROM ai_providers ORDER BY is_default DESC, updated_at DESC`)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 AI 供应商配置失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]AIProviderProfile, 0)
	for rows.Next() {
		var p AIProviderProfile
		var isDef int
		var keyEnc string
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Vendor, &p.BaseURL, &p.Model, &p.PrivacyMode,
			&p.Temperature, &p.MaxTokens, &p.TimeoutSec, &isDef, &keyEnc, &p.UpdatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "解析 AI 配置记录失败", err)
		}
		p.IsDefault = isDef != 0
		if keyEnc != "" {
			p.HasAPIKey = true
			if plain, decErr := s.box.Decrypt(keyEnc); decErr == nil {
				p.APIKeyMasked = maskSecretKey(string(plain))
			} else {
				p.APIKeyMasked = "****"
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// GetAIProviderWithSecret 按 ID（为空则取默认供应商）解密获取包含真实 API Key 的配置，仅限后端内部调用
func (s *Store) GetAIProviderWithSecret(ctx context.Context, id string) (*AIProviderProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var row *sql.Row
	if strings.TrimSpace(id) == "" {
		row = s.db.QueryRowContext(ctx, `
			SELECT id, name, vendor, base_url, model, privacy_mode, temperature, max_tokens, timeout_sec, is_default, api_key_enc, updated_at
			FROM ai_providers ORDER BY is_default DESC, updated_at DESC LIMIT 1`)
	} else {
		row = s.db.QueryRowContext(ctx, `
			SELECT id, name, vendor, base_url, model, privacy_mode, temperature, max_tokens, timeout_sec, is_default, api_key_enc, updated_at
			FROM ai_providers WHERE id = ?`, id)
	}

	var p AIProviderProfile
	var isDef int
	var keyEnc string
	err := row.Scan(
		&p.ID, &p.Name, &p.Vendor, &p.BaseURL, &p.Model, &p.PrivacyMode,
		&p.Temperature, &p.MaxTokens, &p.TimeoutSec, &isDef, &keyEnc, &p.UpdatedAtMs,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewError(core.CodeNotFound, "尚未配置 AI 模型供应商，请先在「AI 设置」中添加", nil)
	}
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "读取 AI 供应商配置失败", err)
	}
	p.IsDefault = isDef != 0
	if keyEnc != "" {
		plain, decErr := s.box.Decrypt(keyEnc)
		if decErr != nil {
			return nil, core.NewError(core.CodeInternal, "解密 AI API Key 失败", decErr)
		}
		p.APIKey = string(plain)
		p.HasAPIKey = true
		p.APIKeyMasked = maskSecretKey(string(plain))
	}
	return &p, nil
}

// SaveAIProvider 新增或更新 AI 供应商（编辑时若 api_key 留空则自动保留原有加密密钥）
func (s *Store) SaveAIProvider(ctx context.Context, p AIProviderProfile) (AIProviderProfile, error) {
	if strings.TrimSpace(p.Name) == "" {
		return AIProviderProfile{}, core.NewError(core.CodeBadRequest, "供应商配置名称不能为空", nil)
	}
	if p.Vendor != "antigravity_cli" && (strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(p.Model) == "") {
		return AIProviderProfile{}, core.NewError(core.CodeBadRequest, "Base URL 与模型名称不能为空", nil)
	}
	if p.PrivacyMode == "" {
		p.PrivacyMode = "schema_only"
	}
	if p.MaxTokens <= 0 {
		p.MaxTokens = 2048
	}
	if p.TimeoutSec <= 0 {
		p.TimeoutSec = 60
	}
	if p.ID == "" {
		p.ID = "ai-" + uuid.NewString()[:10]
	}
	p.UpdatedAtMs = time.Now().UnixMilli()

	s.mu.Lock()
	defer s.mu.Unlock()

	var keyEnc string
	if strings.TrimSpace(p.APIKey) != "" {
		enc, err := s.box.Encrypt([]byte(strings.TrimSpace(p.APIKey)))
		if err != nil {
			return AIProviderProfile{}, core.NewError(core.CodeInternal, "加密 AI API Key 失败", err)
		}
		keyEnc = enc
		p.HasAPIKey = true
		p.APIKeyMasked = maskSecretKey(strings.TrimSpace(p.APIKey))
	} else {
		// 编辑态未输入新 Key，沿用已有加密密文
		var oldEnc string
		if err := s.db.QueryRowContext(ctx, `SELECT api_key_enc FROM ai_providers WHERE id = ?`, p.ID).Scan(&oldEnc); err == nil && oldEnc != "" {
			keyEnc = oldEnc
			p.HasAPIKey = true
			if plain, decErr := s.box.Decrypt(oldEnc); decErr == nil {
				p.APIKeyMasked = maskSecretKey(string(plain))
			}
		}
	}

	// 若尚未存在任何配置，首个自动设为默认；若用户显式勾默认，则先清除其他默认标记
	var total int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM ai_providers`).Scan(&total)
	if total == 0 {
		p.IsDefault = true
	}
	if p.IsDefault {
		_, _ = s.db.ExecContext(ctx, `UPDATE ai_providers SET is_default = 0`)
	}
	isDef := 0
	if p.IsDefault {
		isDef = 1
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO ai_providers (
			id, name, vendor, base_url, model, privacy_mode, temperature, max_tokens, timeout_sec, is_default, api_key_enc, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,
			vendor=excluded.vendor,
			base_url=excluded.base_url,
			model=excluded.model,
			privacy_mode=excluded.privacy_mode,
			temperature=excluded.temperature,
			max_tokens=excluded.max_tokens,
			timeout_sec=excluded.timeout_sec,
			is_default=excluded.is_default,
			api_key_enc=excluded.api_key_enc,
			updated_at=excluded.updated_at`,
		p.ID, p.Name, p.Vendor, strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), strings.TrimSpace(p.Model),
		p.PrivacyMode, p.Temperature, p.MaxTokens, p.TimeoutSec, isDef, keyEnc, p.UpdatedAtMs,
	)
	if err != nil {
		return AIProviderProfile{}, core.NewError(core.CodeInternal, "保存 AI 供应商配置失败", err)
	}
	// 返回值绝不包含明文 Key
	p.APIKey = ""
	return p, nil
}

// DeleteAIProvider 删除 AI 供应商配置
func (s *Store) DeleteAIProvider(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM ai_providers WHERE id = ?`, id)
	if err != nil {
		return core.NewError(core.CodeInternal, "删除 AI 供应商配置失败", err)
	}
	return nil
}

func maskSecretKey(raw string) string {
	n := len(raw)
	if n == 0 {
		return ""
	}
	if n <= 8 {
		return "****"
	}
	return raw[:3] + "****" + raw[n-4:]
}
