package core

import (
	"encoding/json"
	"testing"
)

func TestIsRedactedCredentialCell_ThreeLocksAndTokenBoundary(t *testing.T) {
	cases := []struct {
		name     string
		col      string
		dataType string
		val      string
		want     bool
	}{
		// 1. 常规业务列绝不被 3 字母短词 "pin" 误杀
		{"shipping_status", "shipping_status", "varchar(32)", "SHIPPED", false},
		{"shopping_cart", "shopping_cart", "varchar(64)", "cart_01", false},
		{"mapping_type", "mapping_type", "varchar(16)", "STANDARD", false},
		{"pinned_at", "pinned_at", "timestamp", "2026-12-30 10:00:00", false},

		// 2. 真正的凭据/PIN/哈希/盐/令牌无论什么值必红抹
		{"pin_code", "pin_code", "varchar(16)", "884821", true},
		{"user_pin", "user_pin", "varchar(16)", "123456", true},
		{"pin1", "pin1", "int", "884821", true},
		{"pwd_hash", "pwd_hash", "varchar(128)", "$2a$12$abcdef", true},
		{"pwd_salt", "pwd_salt", "varchar(64)", "a8f5f167f44f", true},
		{"refresh_token", "refresh_token", "varchar(128)", "rt_live_xxxx", true},
		{"token_id", "token_id", "bigint", "981234", true},
		{"api_key", "api_key", "varchar(64)", "sk_live_abc", true},

		// 3. 满足三锁的纯标量凭据元数据列精准豁免
		{"pwd_iterations", "pwd_iterations", "integer", "600000", false},
		{"must_change_pwd", "must_change_pwd", "boolean", "false", false},
		{"credential_version", "credential_version", "integer", "2", false},
		{"pwd_hash_version", "pwd_hash_version", "smallint", "2", false},
		{"token_count", "token_count", "integer", "5", false},
		{"salt_len", "salt_len", "integer", "16", false},
		{"pwd_updated_at", "pwd_updated_at", "timestamp", "2026-12-30T09:00:00Z", false},

		// 4. 锁 2（值形态锁）与锁 3（物理类型锁）兜底：元数据列名里违规塞真密文或挂 text/json 列仍必红抹
		{"pwd_version_with_hex_secret", "pwd_version", "varchar(64)", "e3b0c44298fc1c149afbf4c8996fb924", true},
		{"credential_version_text_col", "credential_version", "text", "2", true},
		{"pwd_iterations_json_col", "pwd_iterations", "jsonb", "600000", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := IsRedactedCredentialCell(tc.col, tc.dataType, tc.val)
			if got != tc.want {
				t.Fatalf("IsRedactedCredentialCell(%q, %q, %q) = %v, want %v", tc.col, tc.dataType, tc.val, got, tc.want)
			}
		})
	}
}

func TestSafeInt64AndNormalizeSafeJSONValue(t *testing.T) {
	// 安全整数保留数值，雪花 ID 转精确字符串
	if v, ok := SafeInt64ForJSON(1001).(int64); !ok || v != 1001 {
		t.Fatalf("安全小整数应保留 int64，实际: %T %v", v, v)
	}
	const snowflake int64 = 925563146779615234
	if s, ok := SafeInt64ForJSON(snowflake).(string); !ok || s != "925563146779615234" {
		t.Fatalf("19 位雪花 ID 必须输出精确十进制字符串，实际: %T %v", s, s)
	}
	norm := NormalizeSafeJSONValue(map[string]any{
		"small_id":     json.Number("42"),
		"snowflake_id": json.Number("925563146779615234"),
	}).(map[string]any)
	if norm["small_id"] != int64(42) {
		t.Fatalf("small_id 期望 int64(42)，实际 %T %v", norm["small_id"], norm["small_id"])
	}
	if norm["snowflake_id"] != "925563146779615234" {
		t.Fatalf("snowflake_id 期望字符串防尾数丢失，实际 %T %v", norm["snowflake_id"], norm["snowflake_id"])
	}
}
