package core

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestValueWireEncoding(t *testing.T) {
	// 1. 超过 JS 安全整数边界（2^53 - 1）的整数应序列化为精确字符串
	bigI64 := Int64Value(9007199254740993)
	if got, ok := bigI64.ToWireJSON().(string); !ok || got != "9007199254740993" {
		t.Fatalf("大 int64 应转精确字符串，实际: %#v", bigI64.ToWireJSON())
	}

	bigU64 := Uint64Value(math.MaxUint64)
	if got, ok := bigU64.ToWireJSON().(string); !ok || got != "18446744073709551615" {
		t.Fatalf("大 uint64 应转精确字符串，实际: %#v", bigU64.ToWireJSON())
	}

	// 2. NaN / ±Inf 不应使 json.Marshal 报错
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		b, err := json.Marshal(Float64Value(f))
		if err != nil {
			t.Fatalf("特殊浮点 %v JSON 编码失败: %v", f, err)
		}
		if len(b) == 0 {
			t.Fatalf("特殊浮点 %v 编码结果为空", f)
		}
	}

	// 3. Decimal 保留精确文本
	dec := DecimalValue("12345678901234567890.004500")
	if dec.ToWireJSON() != "12345678901234567890.004500" {
		t.Fatalf("Decimal 精度丢失: %#v", dec.ToWireJSON())
	}

	// 4. Bytes 转显式 base64 包装对象
	raw := BytesValue([]byte{0x00, 0xff, 0x10})
	wb, ok := raw.ToWireJSON().(WireBytes)
	if !ok || wb.Length != 3 || wb.Base64 != "AP8Q" {
		t.Fatalf("Bytes 编码异常: %#v", raw.ToWireJSON())
	}

	// 5. Temporal 哨兵值完整保留
	infTs := TemporalValueOf("-infinity", "timestamptz", -1)
	if infTs.Temporal.Sentinel != -1 || infTs.DisplayString() != "-infinity" {
		t.Fatalf("Temporal 哨兵异常: %+v", infTs)
	}
}

func TestDialectsAllCovered(t *testing.T) {
	if len(AllDialects) != 47 {
		t.Fatalf("期望 47 个方言，实际 %d", len(AllDialects))
	}
	for _, d := range AllDialects {
		if !d.IsValid() {
			t.Fatalf("方言 %s IsValid 应为 true", d)
		}
		if d.Family() == "" {
			t.Fatalf("方言 %s 血缘为空", d)
		}
	}
	if DialectKingbase.Family() != FamilyPGLike {
		t.Fatalf("kingbase 应属 pg-like")
	}
	if DialectDM.Family() != FamilyOracleLike {
		t.Fatalf("dm 应属 oracle-like")
	}
	if DialectTiDB.Family() != FamilyMySQLLike {
		t.Fatalf("tidb 应属 mysql-like")
	}
}

func TestProfileSanitizedNeverLeaksSecrets(t *testing.T) {
	p := ConnectionProfile{
		Name:     "prod",
		Driver:   DialectKingbase,
		Password: "top-secret-password",
		SSL:      &SSLConfig{Mode: SSLRequire, ClientKey: "PRIVATE-KEY-DATA"},
		SSH:      &SSHConfig{Enabled: true, Host: "jump", Username: "ops", Auth: SSHAuthKey, Secret: "SSH-KEY", Passphrase: "pass"},
	}
	san := p.Sanitized()
	if !san.HasPassword || san.Password != "" {
		t.Fatalf("密码未脱敏: %+v", san)
	}
	if san.SSL.ClientKey != "" || san.SSH.Secret != "" || san.SSH.Passphrase != "" {
		t.Fatalf("SSL/SSH 敏感字段未脱敏: ssl=%+v ssh=%+v", san.SSL, san.SSH)
	}
	// 原对象不能被污染
	if p.Password != "top-secret-password" || p.SSH.Secret != "SSH-KEY" {
		t.Fatalf("Sanitized 意外修改了原对象")
	}
}

func TestDbErrorUnwrap(t *testing.T) {
	root := errors.New("broken pipe")
	err := NewError(CodeConnFailed, "连接中断", root)
	err.Detail = "peer reset"
	if !errors.Is(err, root) {
		t.Fatalf("DbError 未正确 Unwrap 原始错误")
	}
	if err.Error() != "[CONN_FAILED] 连接中断 (peer reset)" {
		t.Fatalf("DbError 格式化异常: %s", err.Error())
	}
}
