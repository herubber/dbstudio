package core

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	// MaxJSSafeInt64 IEEE-754 双精度浮点安全整数上限 (2^53 - 1)，超出此范围的 BIGINT（如 18~19 位雪花 ID）必须以十进制字符串序列化，避免浏览器/JS/LLM 丢尾数
	MaxJSSafeInt64  int64  = 9007199254740991
	MinJSSafeInt64  int64  = -9007199254740991
	MaxJSSafeUint64 uint64 = 9007199254740991
)

var (
	reSafeShortNum = regexp.MustCompile(`^-?\d{1,9}(\.\d{1,4})?$`)
	reSafeISOTime  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?$`)

	// 必须按独立词元精确匹配的极短敏感词（防止 "pin" 误杀 shipping_status / shopping_cart / mapping_type / pinned_at）
	exactSensitiveTokens = map[string]bool{
		"pin": true,
		"cvv": true,
		"cvc": true,
		"pwd": true,
		"otp": true,
	}

	// 长敏感词根（允许词元本身或包含匹配，如 password_hash / user_secret / api_token / encrypted_mobile）
	sensitiveRoots = []string{
		"password", "passwd", "secret", "token", "apikey", "credential",
		"salt", "cipher", "encrypted", "privatekey", "accesskey", "secretkey",
	}

	// 锁 1：非秘密度量/状态尾词严格闭集（严禁收录 code/id/no/num/key/val/value/hash/salt/digest/info/meta/data/json/raw/text/str）
	safeMetaSuffixTokens = map[string]bool{
		"count": true, "cnt": true, "iterations": true, "iteration": true, "rounds": true,
		"cost": true, "len": true, "length": true, "size": true, "version": true, "ver": true,
		"retries": true, "attempts": true, "ttl": true, "days": true, "hours": true,
		"minutes": true, "seconds": true, "expired": true, "locked": true, "enabled": true,
		"disabled": true, "required": true, "changed": true, "verified": true, "revoked": true,
		"active": true, "valid": true, "flag": true,
	}

	safeTimestampPreTokens = map[string]bool{
		"updated": true, "changed": true, "expires": true, "expire": true, "expired": true,
		"created": true, "rotated": true, "issued": true, "used": true, "verified": true,
		"revoked": true, "reset": true, "last": true,
	}

	safeTimeSuffixTokens = map[string]bool{
		"time": true, "date": true, "ts": true,
	}

	// 绝对不可豁免的密文/明文载荷词尾（哪怕出现在中间词后，凡以这些词结尾一律红抹）
	hardSecretSuffixTokens = map[string]bool{
		"hash": true, "salt": true, "digest": true, "secret": true, "cipher": true,
		"encrypted": true, "key": true, "value": true, "val": true, "code": true,
		"token": true, "password": true, "passwd": true, "pwd": true, "pin": true,
		"cvv": true, "otp": true, "credential": true, "raw": true, "data": true,
		"payload": true, "body": true, "text": true, "str": true, "id": true, "no": true,
	}
)

// SplitIdentWords 将数据库列名按非字母边界（含下划线、数字）与驼峰边界切分为纯小写英文字母词元。
// 示例：
//   - "shipping_status" -> ["shipping", "status"]（不会误中 "pin"）
//   - "pin1" / "userPinCode" -> ["pin"] / ["user", "pin", "code"]（不会因数字后缀绕过）
//   - "pwd_iterations" -> ["pwd", "iterations"]
func SplitIdentWords(colName string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(colName)
	for i, r := range runes {
		if !unicode.IsLetter(r) {
			flush()
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// IsRedactedCredentialCell 判断指定单元格是否属于应彻底红抹为 [REDACTED] 的凭据/密文列。
// 采用「切词防误杀 + 三锁联动（标量元数据尾词锁 + 值形态锁 + 物理类型锁）」设计，宁严勿松、绝不放漏真秘密。
func IsRedactedCredentialCell(colName, dataType, rawVal string) bool {
	words := SplitIdentWords(colName)
	if len(words) == 0 {
		return false
	}

	// 1. 判定列名是否命中敏感凭据词元/词根
	hitSensitive := false
	joined := strings.Join(words, "")
	for _, w := range words {
		if exactSensitiveTokens[w] {
			hitSensitive = true
			break
		}
		for _, root := range sensitiveRoots {
			if w == root || strings.Contains(w, root) {
				hitSensitive = true
				break
			}
		}
		if hitSensitive {
			break
		}
	}
	if !hitSensitive {
		// 覆盖复合驼峰/下划线组合词（如 api_key / private_key / access_key / secret_key）
		for _, combo := range []string{"apikey", "privatekey", "accesskey", "secretkey"} {
			if strings.Contains(joined, combo) {
				hitSensitive = true
				break
			}
		}
	}
	if !hitSensitive {
		return false
	}

	// 2. 锁 3：物理大文本/二进制/JSON 类型一律不可豁免（防在 metadata/text/json 列里夹带真密钥）
	if dtLow := strings.ToLower(strings.TrimSpace(dataType)); dtLow != "" {
		for _, forbid := range []string{"bytea", "blob", "binary", "varbinary", "json", "text", "clob", "xml"} {
			if strings.Contains(dtLow, forbid) {
				return false == false // 强制红抹
			}
		}
	}

	// 3. 锁 1：严格标量元数据尾词 / 明确时间戳双词 / 布尔状态前缀锁
	if !isSafeScalarMetaColWords(words) {
		return true
	}

	// 4. 锁 2：单元格值形态锁（仅当值确实为低熵布尔、<=9 位短数字或 ISO 日期时间时才允许豁免；若为空字符串也安全放行）
	val := strings.TrimSpace(rawVal)
	if val == "" {
		return false
	}
	if !isSafeScalarMetaValue(val) {
		return true
	}
	return false
}

func isSafeScalarMetaColWords(words []string) bool {
	n := len(words)
	if n == 0 {
		return false
	}
	last := words[n-1]

	// 显式布尔前缀形态：must_change_pwd / need_reset_password / force_change_pwd / has_pwd / is_pwd_set
	if n >= 2 {
		first := words[0]
		if (first == "has" || first == "need" || first == "must" || first == "force" || first == "require") &&
			(last == "pwd" || last == "password" || last == "passwd" || last == "pin" || last == "token" || last == "secret") {
			if first == "has" && n == 2 {
				return true
			}
			if n >= 3 && (words[1] == "change" || words[1] == "reset" || words[1] == "update" || words[1] == "set") {
				return true
			}
		}
		if (first == "is" || first == "has") && (last == "set" || last == "configured" || last == "enabled" || last == "expired" || last == "locked" || last == "valid") {
			return true
		}
	}

	// 任何以硬敏感载荷词结尾的列绝不豁免（如 pwd_hash / pwd_salt / pin_code / token_id / refresh_token）
	if hardSecretSuffixTokens[last] {
		return false
	}

	// 明确度量/计数/版本/状态尾词闭集
	if safeMetaSuffixTokens[last] {
		return true
	}

	// 明确时间戳双词结尾（如 pwd_updated_at / token_expires_at / credential_rotated_at）
	if last == "at" && n >= 2 && safeTimestampPreTokens[words[n-2]] {
		return true
	}
	if safeTimeSuffixTokens[last] && n >= 2 {
		return true
	}

	return false
}

func isSafeScalarMetaValue(val string) bool {
	if len(val) > 32 {
		return false
	}
	switch strings.ToLower(val) {
	case "true", "false", "t", "f", "yes", "no":
		return true
	}
	if reSafeShortNum.MatchString(val) {
		return true
	}
	if reSafeISOTime.MatchString(val) {
		return true
	}
	return false
}

// SafeInt64ForJSON 将 int64 转为对 JavaScript/浏览器 JSON.parse 绝对无损的值：
// 在 [-2^53+1, 2^53-1] 内保持 int64 JSON 数字，超出则转为精确十进制字符串。
func SafeInt64ForJSON(v int64) any {
	if v > MaxJSSafeInt64 || v < MinJSSafeInt64 {
		return strconv.FormatInt(v, 10)
	}
	return v
}

// SafeUint64ForJSON 将 uint64 转为对 JavaScript/浏览器 JSON.parse 绝对无损的值。
func SafeUint64ForJSON(v uint64) any {
	if v > MaxJSSafeUint64 {
		return strconv.FormatUint(v, 10)
	}
	return v
}

// NormalizeSafeJSONValue 递归将 json.Decoder(UseNumber) 产出的 json.Number 归一化：
// 超出 IEEE-754 安全整数范围的整数转为精确字符串，其余转为常规 int64 / float64。
func NormalizeSafeJSONValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := strings.TrimSpace(x.String())
		if i64, err := strconv.ParseInt(s, 10, 64); err == nil {
			return SafeInt64ForJSON(i64)
		}
		if u64, err := strconv.ParseUint(s, 10, 64); err == nil {
			return SafeUint64ForJSON(u64)
		}
		if f64, err := strconv.ParseFloat(s, 64); err == nil {
			return f64
		}
		return s
	case map[string]any:
		for k, val := range x {
			x[k] = NormalizeSafeJSONValue(val)
		}
		return x
	case []any:
		for i, val := range x {
			x[i] = NormalizeSafeJSONValue(val)
		}
		return x
	default:
		return v
	}
}
