package storage

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestStoreEncryptionCRUDCloneAndImport(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// 使用 Argon2id 主密码派生密钥测试
	kp := NewMasterPasswordKeyProvider("my-strong-master-pass", dir)
	st, err := Open(dir, kp)
	if err != nil {
		t.Fatalf("打开加密仓库失败: %v", err)
	}

	// 1. 新建连接（带密码、SSH 密钥、分组、色标）
	saved, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "生产金仓库",
		Driver:   core.DialectKingbase,
		Host:     "10.0.0.10",
		Port:     54321,
		Username: "system",
		Password: "ultra-secret-password-999",
		Database: "prod_db",
		Group:    "生产环境",
		Color:    "#ef4444",
		SSH: &core.SSHConfig{
			Enabled:  true,
			Host:     "10.0.0.1",
			Port:     22,
			Username: "ops",
			Auth:     core.SSHAuthKey,
			Secret:   "-----BEGIN PRIVATE KEY-----\nSECRET\n-----END PRIVATE KEY-----",
		},
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}
	if saved.ConnID == "" || !saved.HasPassword || saved.Password != "" {
		t.Fatalf("返回结果应脱敏且标记 HasPassword: %+v", saved)
	}

	// 2. 验证 SQLite 磁盘文件中绝对不存在明文密码
	rawDB, err := os.ReadFile(st.dbPath)
	if err != nil {
		t.Fatalf("读取 db 文件失败: %v", err)
	}
	if strings.Contains(string(rawDB), "ultra-secret-password-999") || strings.Contains(string(rawDB), "BEGIN PRIVATE KEY") {
		t.Fatalf("安全严重违规：SQLite 文件中检测到明文凭据！")
	}

	// 3. 验证同名拦截（大小写和首尾空白规范化）
	_, dupErr := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:   "  生产金仓库 ",
		Driver: core.DialectMySQL,
	})
	var dbErr *core.DbError
	if !errors.As(dupErr, &dbErr) || dbErr.Code != core.CodeConflict {
		t.Fatalf("期望同名冲突 CodeConflict，实际: %v", dupErr)
	}

	// 4. 更新非敏感字段（密码留空）必须保留原加密密码
	saved.Color = "#f59e0b"
	saved.Password = ""
	if _, err := st.SaveConnection(ctx, saved); err != nil {
		t.Fatalf("更新连接失败: %v", err)
	}
	withSecrets, err := st.GetConnectionWithSecrets(ctx, saved.ConnID)
	if err != nil {
		t.Fatalf("解密读取失败: %v", err)
	}
	if withSecrets.Password != "ultra-secret-password-999" || withSecrets.SSH == nil || !strings.Contains(withSecrets.SSH.Secret, "BEGIN PRIVATE KEY") {
		t.Fatalf("更新后原密文丢失: %+v", withSecrets)
	}

	// 5. 克隆连接应连带复制凭据并自动生成不重名标题
	cloned, err := st.CloneConnection(ctx, saved.ConnID, "")
	if err != nil {
		t.Fatalf("克隆连接失败: %v", err)
	}
	clonedSecrets, err := st.GetConnectionWithSecrets(ctx, cloned.ConnID)
	if err != nil || clonedSecrets.Password != "ultra-secret-password-999" {
		t.Fatalf("克隆连接未继承凭据: err=%v pwd=%q", err, clonedSecrets.Password)
	}

	// 6. 关闭重开（验证 Argon2id 跨进程重启稳定解密）
	if err := st.Close(); err != nil {
		t.Fatalf("关闭库失败: %v", err)
	}
	st2, err := Open(dir, NewMasterPasswordKeyProvider("my-strong-master-pass", dir))
	if err != nil {
		t.Fatalf("重启重开失败: %v", err)
	}
	defer func() { _ = st2.Close() }()

	list, err := st2.ListConnections(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("重启后列表异常: len=%d err=%v", len(list), err)
	}
	for _, item := range list {
		if item.Password != "" {
			t.Fatalf("ListConnections 禁止返回明文密码")
		}
	}

	// 7. 脱敏导入（重名改名策略）
	imported, skipped, err := st2.ImportConnections(ctx, list, true)
	if err != nil || len(imported) != 2 || len(skipped) != 0 {
		t.Fatalf("重名自动改名导入失败: imported=%d skipped=%v err=%v", len(imported), skipped, err)
	}
}

func TestSyncProfilesCRUD(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir, NewMasterPasswordKeyProvider("sync-profile-pass", dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	saved, err := st.SaveSyncProfile(ctx, SyncProfileRecord{
		Name:        "东城OA割接方案",
		Description: "MSSQL -> KingbaseES 增量切流",
		ConfigJSON:  `{"table_rules":[{"table":"Security","sync_mode":"skip"}]}`,
	})
	if err != nil || saved.ID == "" {
		t.Fatalf("保存 SyncProfile 失败: %+v err=%v", saved, err)
	}

	saved.Description = "最终演练版"
	updated, err := st.SaveSyncProfile(ctx, saved)
	if err != nil || updated.Description != "最终演练版" {
		t.Fatalf("更新 SyncProfile 失败: %+v err=%v", updated, err)
	}

	got, err := st.GetSyncProfile(ctx, saved.ID)
	if err != nil || got.Name != "东城OA割接方案" {
		t.Fatalf("读取 SyncProfile 失败: %+v err=%v", got, err)
	}

	list, err := st.ListSyncProfiles(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("列出 SyncProfile 异常: len=%d err=%v", len(list), err)
	}

	if err := st.DeleteSyncProfile(ctx, saved.ID); err != nil {
		t.Fatalf("删除 SyncProfile 失败: %v", err)
	}
	list2, _ := st.ListSyncProfiles(ctx)
	if len(list2) != 0 {
		t.Fatalf("删除后应为空列表，实际 %d", len(list2))
	}
}
