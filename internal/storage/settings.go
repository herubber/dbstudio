package storage

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// GetSetting 按键读取本地加密应用配置（不存在时返回 "", false, nil）
func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return "", false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var valEnc string
	err := s.db.QueryRowContext(ctx, `SELECT value_enc FROM app_settings WHERE key = ?`, k).Scan(&valEnc)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, core.NewError(core.CodeInternal, "读取应用配置失败", err)
	}
	if valEnc == "" {
		return "", true, nil
	}
	plain, decErr := s.box.Decrypt(valEnc)
	if decErr != nil {
		return "", false, core.NewError(core.CodeInternal, "解密应用配置失败", decErr)
	}
	return string(plain), true, nil
}

// SetSetting 写入或更新本地加密应用配置（统一经 AES-256-GCM 加密后落盘）
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return core.NewError(core.CodeBadRequest, "配置键不能为空", nil)
	}
	enc, err := s.box.Encrypt([]byte(value))
	if err != nil {
		return core.NewError(core.CodeInternal, "加密应用配置失败", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO app_settings (key, value_enc, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_enc = excluded.value_enc, updated_at = excluded.updated_at`,
		k, enc, time.Now().UnixMilli(),
	)
	if err != nil {
		return core.NewError(core.CodeInternal, "保存应用配置失败", err)
	}
	return nil
}

// DeleteSetting 删除指定键的应用配置
func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM app_settings WHERE key = ?`, k); err != nil {
		return core.NewError(core.CodeInternal, "删除应用配置失败", err)
	}
	return nil
}
