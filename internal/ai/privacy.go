package ai

import (
	"regexp"
	"strings"
)

var (
	sensitiveColKeywords = []string{
		"password", "passwd", "pwd", "secret", "token", "apikey", "api_key",
		"private_key", "credential", "salt", "cvv", "pin",
	}
	piiColKeywords = []string{
		"phone", "mobile", "tel", "id_card", "idcard", "identity", "ssn",
		"email", "mail", "bank_card", "card_no", "address", "real_name",
	}
	reCNPhone = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	reIDCard  = regexp.MustCompile(`\b\d{6}(19|20)\d{2}(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
	reEmail   = regexp.MustCompile(`([a-zA-Z0-9._%+\-]{1,3})[a-zA-Z0-9._%+\-]*(@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,})`)
)

// SanitizeCell 根据隐私级别（schema_only / masked_sample / full）与列名对单个单元格文本进行安全脱敏
func SanitizeCell(privacyMode, colName, raw string) string {
	trimmed := raw
	if len(trimmed) > 200 {
		trimmed = trimmed[:200] + "...(截断)"
	}
	lowCol := strings.ToLower(colName)
	// 任何模式下，显式密码/密钥/Token 列一律彻底红抹
	for _, kw := range sensitiveColKeywords {
		if strings.Contains(lowCol, kw) {
			return "[REDACTED]"
		}
	}
	if privacyMode == "schema_only" {
		return "[MASKED:schema_only]"
	}
	if privacyMode == "full" {
		return trimmed
	}

	// masked_sample 模式：对敏感 PII 列与通用手机号/身份证/邮箱做保留格式掩码
	for _, kw := range piiColKeywords {
		if strings.Contains(lowCol, kw) {
			return maskMiddle(trimmed)
		}
	}
	masked := reIDCard.ReplaceAllStringFunc(trimmed, func(m string) string {
		if len(m) >= 10 {
			return m[:6] + "********" + m[len(m)-4:]
		}
		return "****"
	})
	masked = reCNPhone.ReplaceAllStringFunc(masked, func(m string) string {
		return m[:3] + "****" + m[len(m)-4:]
	})
	masked = reEmail.ReplaceAllString(masked, "${1}***${2}")
	return masked
}

func maskMiddle(s string) string {
	r := []rune(strings.TrimSpace(s))
	n := len(r)
	if n == 0 {
		return ""
	}
	if n <= 2 {
		return "**"
	}
	if n <= 6 {
		return string(r[:1]) + "***" + string(r[n-1:])
	}
	return string(r[:2]) + "****" + string(r[n-2:])
}
