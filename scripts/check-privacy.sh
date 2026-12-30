#!/usr/bin/env bash
# 开源仓库提交/推送前隐私与敏感信息门禁脚本
# 零外部依赖（仅用 bash + git + grep），支持通用规则 + 本地忽略文件 .privacy-denylist.local
set -euo pipefail

ROOT_DIR="$(git rev-parse --show-toplevel)"
cd "$ROOT_DIR"

CHECK_PENDING_PUSH=0
for arg in "$@"; do
  case "$arg" in
    --pending-push) CHECK_PENDING_PUSH=1 ;;
    -h|--help)
      echo "用法: $0 [--pending-push]"
      echo "  默认检查所有 Git 已跟踪及已暂存文件；"
      echo "  --pending-push 额外扫描尚未推送至上游分支的本地提交历史。"
      exit 0
      ;;
  esac
done

FAIL=0
report_fail() {
  echo "❌ [privacy-guard] $1" >&2
  FAIL=1
}

# 公共排除：锁文件与隐私门禁示例模板自身
EXCLUDES=(
  ':!go.sum'
  ':!web/bun.lock'
  ':!web/pnpm-lock.yaml'
  ':!web/package-lock.json'
  ':!scripts/check-privacy.sh'
  ':!.privacy-denylist.example'
)

# 1. 禁止跟踪敏感/运行产物文件
echo "🔍 [1/5] 检查已跟踪敏感文件类型..."
SENSITIVE_FILES="$(git ls-files | grep -iE '(^|/)\.env($|\.)|(^|/)testenv/local\.env$|(^|/)\.privacy-denylist\.local$|\.(db|sqlite|sqlite3|dbbak|dbpatch|pem|key|crt|p12|pfx|jks|bak)$' || true)"
if [ -n "$SENSITIVE_FILES" ]; then
  report_fail "发现禁止入库的敏感/数据文件:"
  echo "$SENSITIVE_FILES" >&2
fi

# 2. 禁止出现宿主机个人/服务器绝对路径
echo "🔍 [2/5] 检查宿主机个人或服务器绝对路径..."
HOST_PATHS="$(git grep -n -I -E '(/home/[A-Za-z0-9._-]+/|/Users/[A-Za-z0-9._-]+/|/mnt/[A-Za-z0-9._-]+/|C:\\Users\\[A-Za-z0-9._-]+\\)' -- "${EXCLUDES[@]}" || true)"
if [ -n "$HOST_PATHS" ]; then
  report_fail "发现宿主机绝对路径（请替换为相对路径或通用占位符）:"
  echo "$HOST_PATHS" >&2
fi

# 3. 禁止出现高置信真实密钥、私钥或生产令牌
echo "🔍 [3/5] 检查私钥与真实凭证/Token 模式..."
SECRET_HITS="$(git grep -n -I -E 'ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|sk-[A-Za-z0-9]{24,}|dbs_pat_[a-f0-9]{24,}' -- "${EXCLUDES[@]}" || true)"
if [ -n "$SECRET_HITS" ]; then
  report_fail "发现疑似真实 API Key / Token:"
  echo "$SECRET_HITS" >&2
fi

PRIVKEY_HITS="$(git grep -n -I -E 'BEGIN (RSA |EC |OPENSSH |DSA )?PRIVATE KEY' -- "${EXCLUDES[@]}" ':!*_test.go' ':!*.test.ts' ':!web/src/features/connections/ConnectionDialog.tsx' || true)"
if [ -n "$PRIVKEY_HITS" ]; then
  report_fail "在非测试源码中发现私钥片段:"
  echo "$PRIVKEY_HITS" >&2
fi

# 4. 禁止出现非保留公网 IPv4（允许环回/私网/RFC 5737 文档保留网段/明确单测占位/版本号）
echo "🔍 [4/5] 检查非保留公网 IPv4 地址..."
IP_HITS="$(git grep -n -I -E '\b([0-9]{1,3}\.){3}[0-9]{1,3}\b' -- "${EXCLUDES[@]}" \
  | grep -vE '127\.0\.0\.1|0\.0\.0\.0|203\.0\.113\.|198\.51\.100\.|192\.0\.2\.|10\.[0-9]+\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|255\.255\.|169\.254\.|1\.2\.3\.4|5\.6\.7\.8|1\.1\.1\.1|2\.2\.2\.2|3\.3\.3\.3|4\.4\.4\.4|19\.3\.0\.0|24\.8\.3\.1' || true)"
if [ -n "$IP_HITS" ]; then
  report_fail "发现非保留公网 IPv4 地址（文档/单测请统一使用 RFC 5737 网段 203.0.113.x / 198.51.100.x / 192.0.2.x）:"
  echo "$IP_HITS" >&2
fi

# 5. 加载本机私有脱敏黑名单（.privacy-denylist.local，已被 .gitignore 忽略）
DENYLIST_FILE="$ROOT_DIR/.privacy-denylist.local"
if [ -f "$DENYLIST_FILE" ]; then
  echo "🔍 [5/5] 按本地私有黑名单 (.privacy-denylist.local) 扫描工作区..."
  PATTERNS=()
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    case "$line" in
      ""|\#*) continue ;;
    esac
    PATTERNS+=("$line")
  done < "$DENYLIST_FILE"

  if [ "${#PATTERNS[@]}" -gt 0 ]; then
    COMBINED="$(IFS='|'; echo "${PATTERNS[*]}")"
    DENY_HITS="$(git grep -n -I -iE "$COMBINED" -- "${EXCLUDES[@]}" || true)"
    if [ -n "$DENY_HITS" ]; then
      report_fail "命中本地私有脱敏黑名单（请替换为通用中性示例）:"
      echo "$DENY_HITS" >&2
    fi

    # 若指定 --pending-push，额外检查待推送提交的增量补丁
    if [ "$CHECK_PENDING_PUSH" -eq 1 ]; then
      UPSTREAM="$(git rev-parse --abbrev-ref --symbolic-full-name '@{u}' 2>/dev/null || true)"
      if [ -n "$UPSTREAM" ]; then
        RANGE="${UPSTREAM}..HEAD"
        HIST_HITS="$(git log "$RANGE" -p -- "${EXCLUDES[@]}" | grep -iE "^\+.*($COMBINED)" | head -n 40 || true)"
        if [ -n "$HIST_HITS" ]; then
          report_fail "待推送提交历史 ($RANGE) 中命中本地私有黑名单（请 amend / rebase 清理后再推送）:"
          echo "$HIST_HITS" >&2
        fi
      fi
    fi
  fi
else
  echo "ℹ️  [5/5] 未配置 .privacy-denylist.local（可参考 .privacy-denylist.example 按需添加本机私有词过滤）"
fi

if [ "$FAIL" -ne 0 ]; then
  echo "" >&2
  echo "🚫 隐私与脱敏门禁未通过！请清理上述告警后再提交或推送。" >&2
  exit 1
fi

echo "✅ 隐私与开源脱敏检查全部通过（0 告警）。"
