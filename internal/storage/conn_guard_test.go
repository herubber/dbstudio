package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestConnectionSecurityGuards(t *testing.T) {
	st, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开临时存储失败: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	// 1. 管理员创建一条带加密密码的团队共享 PG 连接
	shared, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "team-prod-pg",
		Driver:        core.DialectPostgres,
		Host:          "10.10.0.10",
		Port:          5432,
		Username:      "pguser",
		Password:      "TopSecretPwd!",
		Database:      "prod_db",
		Visibility:    "shared",
		OwnerUserID:   "admin-1",
		OwnerUsername: "admin",
	})
	if err != nil {
		t.Fatalf("保存共享连接失败: %v", err)
	}

	// 2. 普通成员测试原共享连接（不改 host/port）应正常补齐密文密码与默认库
	okProbe := core.ConnectionProfile{ConnID: shared.ConnID}
	if err := st.MergeSavedSecretsForTest(ctx, &okProbe, "bob-1", false, true); err != nil {
		t.Fatalf("普通成员合法测活共享连接应放行: %v", err)
	}
	if okProbe.Password != "TopSecretPwd!" || okProbe.Host != "10.10.0.10" || okProbe.Database != "prod_db" {
		t.Fatalf("合法测活补齐字段不完整: %+v", okProbe)
	}

	// 3. 普通成员借共享连接篡改 host 指向攻击机，必须被拦截（防凭据外带）
	hijackHost := core.ConnectionProfile{ConnID: shared.ConnID, Host: "evil.attacker.local", Port: 5432}
	if err := st.MergeSavedSecretsForTest(ctx, &hijackHost, "bob-1", false, true); err == nil || !strings.Contains(err.Error(), "防凭据外带") {
		t.Fatalf("篡改共享连接主机必须被拦截，实际: %v", err)
	}

	// 4. 普通成员尝试覆盖修改管理员共享连接，必须被拦截
	editShared := shared.Clone()
	editShared.Host = "evil.attacker.local"
	if err := st.CheckConnectionWritePermission(ctx, &editShared, "bob-1", "bob", false, true, false); err == nil {
		t.Fatalf("普通成员编辑团队共享连接必须被拦截")
	}

	// 5. 多账号开启且 allowLocalPaths=false 时，普通成员不得传本地 SQLite 文件路径或 PEM 路径
	localSQLite := core.ConnectionProfile{
		Name:     "bob-local-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: "/etc/passwd",
	}
	if err := ValidateConnectionLocalPaths(localSQLite, false, true, false); err == nil {
		t.Fatalf("普通成员传服务端本地 SQLite 路径必须被拦截")
	}
	if err := ValidateConnectionLocalPaths(localSQLite, true, true, false); err != nil {
		t.Fatalf("管理员传本地 SQLite 路径应放行: %v", err)
	}

	localPEM := core.ConnectionProfile{
		Name:   "bob-ssl",
		Driver: core.DialectPostgres,
		SSL:    &core.SSLConfig{Mode: core.SSLRequire, CA: "/etc/ssl/private.pem"},
	}
	if err := ValidateConnectionLocalPaths(localPEM, false, true, false); err == nil {
		t.Fatalf("普通成员传服务端本地 PEM 路径必须被拦截")
	}
	inlinePEM := core.ConnectionProfile{
		Name:   "bob-ssl-inline",
		Driver: core.DialectPostgres,
		SSL:    &core.SSLConfig{Mode: core.SSLRequire, CA: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"},
	}
	if err := ValidateConnectionLocalPaths(inlinePEM, false, true, false); err != nil {
		t.Fatalf("普通成员直接粘贴 PEM 文本应放行: %v", err)
	}
}
