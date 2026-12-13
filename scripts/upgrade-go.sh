#!/usr/bin/env bash
# 一键将本机 Go 工具链（默认 $GOROOT 或 /usr/local/go）升级至官方最新稳定版（带 SHA256 校验）
set -euo pipefail

TARGET_DIR="${GOROOT:-/usr/local/go}"
MIRROR="${GO_DL_MIRROR:-https://golang.google.cn/dl}"

echo "[1/4] 查询官方最新稳定版 Go..."
META=$(curl -fsSL --connect-timeout 10 "${MIRROR}/?mode=json" | python3 -c '
import sys, json
data = json.load(sys.stdin)
for rel in data:
    if rel.get("stable"):
        for f in rel["files"]:
            if f["os"] == "linux" and f["arch"] == "amd64" and f["kind"] == "archive":
                print(rel["version"], f["filename"], f["sha256"])
                sys.exit(0)
sys.exit(1)
')

read -r LATEST_VER FILENAME SHA256 <<< "$META"
CURRENT_VER=$("${TARGET_DIR}/bin/go" version 2>/dev/null | awk '{print $3}' || echo "none")
echo "当前版本: ${CURRENT_VER} -> 最新稳定版: ${LATEST_VER}"

if [[ "${CURRENT_VER}" == "${LATEST_VER}" ]]; then
    echo "已是最新稳定版，无需升级。"
    exit 0
fi

TMP_TAR="/tmp/${FILENAME}"
trap 'rm -f "${TMP_TAR}"' EXIT

echo "[2/4] 下载 ${FILENAME}..."
curl -fL --retry 3 -o "${TMP_TAR}" "${MIRROR}/${FILENAME}"

echo "[3/4] 校验 SHA256..."
echo "${SHA256}  ${TMP_TAR}" | sha256sum -c -

echo "[4/4] 原子替换 ${TARGET_DIR}..."
rm -rf "${TARGET_DIR}.new" "${TARGET_DIR}.prev"
mkdir -p "${TARGET_DIR}.new"
tar -C "${TARGET_DIR}.new" --strip-components=1 -xzf "${TMP_TAR}"
"${TARGET_DIR}.new/bin/go" version

if [[ -d "${TARGET_DIR}" ]]; then
    mv "${TARGET_DIR}" "${TARGET_DIR}.prev"
fi
mv "${TARGET_DIR}.new" "${TARGET_DIR}"
rm -rf "${TARGET_DIR}.prev"

echo "升级完成：$("${TARGET_DIR}/bin/go" version)"
