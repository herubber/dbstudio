package storage

import (
	"context"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// ValidateConnectionLocalPaths 在启用多账号认证时禁止普通成员使用宿主机本地文件路径（防本机文件探测与越权读库）
func ValidateConnectionLocalPaths(prof core.ConnectionProfile, isAdmin, authEnabled, allowLocalPaths bool) error {
	if isAdmin || allowLocalPaths || !authEnabled {
		return nil
	}
	if prof.Driver == core.DialectSQLite {
		fp := strings.TrimSpace(prof.FilePath)
		if fp == "" {
			fp = strings.TrimSpace(prof.Database)
		}
		if fp != "" && fp != ":memory:" {
			return core.NewError(core.CodeForbidden, "出于安全策略，普通成员不允许直接连接服务端本地 SQLite 文件路径（仅管理员可配置）", nil)
		}
	}
	isLocalFileRef := func(v string) bool {
		t := strings.TrimSpace(v)
		return t != "" && !strings.Contains(t, "-----BEGIN ")
	}
	if prof.SSL != nil {
		if isLocalFileRef(prof.SSL.CA) || isLocalFileRef(prof.SSL.ClientCert) || isLocalFileRef(prof.SSL.ClientKey) {
			return core.NewError(core.CodeForbidden, "出于安全策略，普通成员配置 SSL 证书/私钥时请直接粘贴 PEM 内容，禁止填写服务端本地文件路径", nil)
		}
	}
	if prof.SSH != nil && prof.SSH.Enabled && prof.SSH.Auth == core.SSHAuthKey {
		if isLocalFileRef(prof.SSH.Secret) {
			return core.NewError(core.CodeForbidden, "出于安全策略，普通成员配置 SSH 私钥时请直接粘贴 PEM 私钥内容，禁止填写服务端本地文件路径", nil)
		}
	}
	return nil
}

// CheckConnectionWritePermission 统一校验连接的保存/更新权限（HTTP API 与 MCP 共用，防越权修改共享或他人连接导致凭据外带）
func (s *Store) CheckConnectionWritePermission(
	ctx context.Context,
	prof *core.ConnectionProfile,
	userID, username string,
	isAdmin, authEnabled, allowLocalPaths bool,
) error {
	if err := ValidateConnectionLocalPaths(*prof, isAdmin, authEnabled, allowLocalPaths); err != nil {
		return err
	}
	if !authEnabled {
		if prof.Visibility == "" {
			prof.Visibility = "shared"
		}
		if prof.OwnerUserID == "" && userID != "" {
			prof.OwnerUserID = userID
		}
		if prof.OwnerUsername == "" && username != "" {
			prof.OwnerUsername = username
		}
		return nil
	}

	isUpdate := strings.TrimSpace(prof.ConnID) != ""
	if isUpdate {
		existing, err := s.GetConnection(ctx, prof.ConnID)
		if err == nil {
			if !isAdmin && (existing.Visibility != "private" || existing.OwnerUserID != userID) {
				return core.NewError(core.CodeForbidden, "普通成员仅可编辑自己的个人私有连接，团队共享或他人连接禁止修改", nil)
			}
			if !isAdmin {
				prof.Visibility = "private"
				prof.OwnerUserID = userID
				prof.OwnerUsername = username
			} else {
				if prof.Visibility == "" {
					prof.Visibility = existing.Visibility
				}
				if prof.OwnerUserID == "" {
					prof.OwnerUserID = existing.OwnerUserID
				}
				if prof.OwnerUsername == "" {
					prof.OwnerUsername = existing.OwnerUsername
				}
			}
			return nil
		}
	}

	// 新建连接
	if !isAdmin {
		prof.Visibility = "private"
		prof.OwnerUserID = userID
		prof.OwnerUsername = username
		return nil
	}
	if prof.Visibility != "private" {
		prof.Visibility = "shared"
	}
	if prof.OwnerUserID == "" {
		prof.OwnerUserID = userID
	}
	if prof.OwnerUsername == "" {
		prof.OwnerUsername = username
	}
	return nil
}

// MergeSavedSecretsForTest 在测试已有连接时安全补齐已加密保存的凭据，严禁非所有者借共享连接篡改主机/端口向外带出明文密码
func (s *Store) MergeSavedSecretsForTest(
	ctx context.Context,
	prof *core.ConnectionProfile,
	userID string,
	isAdmin, authEnabled bool,
) error {
	return s.MergeSavedSecretsForTestWithPolicy(ctx, prof, userID, isAdmin, authEnabled, false)
}

// MergeSavedSecretsForTestWithPolicy 在测试已有连接或补齐凭据时执行防外带校验；
// 当 policyRestricted=true（如携带 dbs_pat_ 策略令牌，即使由管理员签发）时，一律强制按非特权沙盒拦截任何主机/端口/驱动/用户/SSH/路径篡改。
func (s *Store) MergeSavedSecretsForTestWithPolicy(
	ctx context.Context,
	prof *core.ConnectionProfile,
	userID string,
	isAdmin, authEnabled, policyRestricted bool,
) error {
	cid := strings.TrimSpace(prof.ConnID)
	if cid == "" {
		return nil
	}
	stored, err := s.GetConnectionWithSecrets(ctx, cid)
	if err != nil {
		return err
	}
	if authEnabled && !isAdmin && stored.Visibility == "private" && stored.OwnerUserID != userID {
		return core.NewError(core.CodeForbidden, "无权访问他人的私有连接", nil)
	}

	// 防凭据借壳外带：若调用者处于策略令牌沙盒，或不是管理员且不是该连接所有者，严禁在复用凭据时修改目标地址/端口/驱动/SSH/本地路径
	isOwnerOrAdmin := !policyRestricted && (!authEnabled || isAdmin || (stored.Visibility == "private" && stored.OwnerUserID == userID))
	if !isOwnerOrAdmin {
		if prof.Driver != "" && prof.Driver != stored.Driver {
			return core.NewError(core.CodeForbidden, "无权在复用已保存连接凭据时修改数据库驱动", nil)
		}
		if strings.TrimSpace(prof.Host) != "" && !strings.EqualFold(strings.TrimSpace(prof.Host), strings.TrimSpace(stored.Host)) {
			return core.NewError(core.CodeForbidden, "无权在复用已保存连接凭据时修改目标主机地址（防凭据外带）", nil)
		}
		if prof.Port > 0 && stored.Port > 0 && prof.Port != stored.Port {
			return core.NewError(core.CodeForbidden, "无权在复用已保存连接凭据时修改目标端口（防凭据外带）", nil)
		}
		if strings.TrimSpace(prof.Username) != "" && strings.TrimSpace(prof.Username) != strings.TrimSpace(stored.Username) {
			return core.NewError(core.CodeForbidden, "无权在复用已保存连接凭据时修改登录用户名（防凭据外带）", nil)
		}
		if strings.TrimSpace(prof.FilePath) != "" && strings.TrimSpace(prof.FilePath) != strings.TrimSpace(stored.FilePath) {
			return core.NewError(core.CodeForbidden, "无权在复用已保存连接时修改本地文件路径", nil)
		}
		if prof.SSH != nil && prof.SSH.Enabled {
			if stored.SSH == nil || !stored.SSH.Enabled ||
				(strings.TrimSpace(prof.SSH.Host) != "" && !strings.EqualFold(strings.TrimSpace(prof.SSH.Host), strings.TrimSpace(stored.SSH.Host))) ||
				(prof.SSH.Port > 0 && stored.SSH.Port > 0 && prof.SSH.Port != stored.SSH.Port) {
				return core.NewError(core.CodeForbidden, "无权在复用已保存连接凭据时篡改 SSH 跳板机地址", nil)
			}
		}
	}

	if prof.Driver == "" {
		prof.Driver = stored.Driver
	}
	if prof.Host == "" {
		prof.Host = stored.Host
	}
	if prof.Port == 0 {
		prof.Port = stored.Port
	}
	if prof.Username == "" {
		prof.Username = stored.Username
	}
	if prof.FilePath == "" {
		prof.FilePath = stored.FilePath
	}
	if prof.Database == "" {
		prof.Database = stored.Database
	}
	if len(prof.Params) == 0 && len(stored.Params) > 0 {
		cpParams := make(map[string]string, len(stored.Params))
		for k, v := range stored.Params {
			cpParams[k] = v
		}
		prof.Params = cpParams
	}
	if prof.Password == "" {
		prof.Password = stored.Password
	}
	if prof.SSL == nil && stored.SSL != nil {
		cp := *stored.SSL
		prof.SSL = &cp
	} else if prof.SSL != nil && prof.SSL.ClientKey == "" && stored.SSL != nil {
		prof.SSL.ClientKey = stored.SSL.ClientKey
	}
	if prof.SSH == nil && stored.SSH != nil {
		cp := *stored.SSH
		prof.SSH = &cp
	} else if prof.SSH != nil && prof.SSH.Enabled && stored.SSH != nil {
		if prof.SSH.Secret == "" {
			prof.SSH.Secret = stored.SSH.Secret
		}
		if prof.SSH.Passphrase == "" {
			prof.SSH.Passphrase = stored.SSH.Passphrase
		}
	}
	return nil
}
