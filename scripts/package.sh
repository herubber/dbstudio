#!/usr/bin/env bash
# ==============================================================================
# DBStudio 交互式编译打包脚本（离线生产交付专用）
#
# 功能：
#   1. 交互式菜单选择目标架构（含 Linux x86_64 / ARM64 / 龙芯 LoongArch64、Windows、macOS）
#   2. 自动构建离线前端并嵌入单二进制（CGO_ENABLED=0，零外网 CDN、零高版本 glibc 符号绑定）
#   3. 生成即解即用的生产交付包（二进制 + 启停脚本 + systemd 安装脚本 + 配置模板 + DEPLOY.md）
#   4. 自动输出 SHA256SUMS.txt 校验清单，并支持非交互 CLI 参数复打
#
# 用法：
#   交互模式：./scripts/package.sh  （或 make package）
#   参数模式：./scripts/package.sh --targets linux/amd64,linux/arm64 --version v1.0.0 --yes
#   查看帮助：./scripts/package.sh --help
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${ROOT_DIR}"

# ---- 终端着色（非 TTY 自动关闭颜色） ----
if [[ -t 1 ]]; then
  C_RESET='\033[0m'
  C_BOLD='\033[1m'
  C_CYAN='\033[36m'
  C_GREEN='\033[32m'
  C_YELLOW='\033[33m'
  C_RED='\033[31m'
  C_DIM='\033[2m'
else
  C_RESET='' C_BOLD='' C_CYAN='' C_GREEN='' C_YELLOW='' C_RED='' C_DIM=''
fi

info()  { printf -- "${C_CYAN}[INFO]${C_RESET} %s\n" "$*"; }
ok()    { printf -- "${C_GREEN}[OK]${C_RESET}   %s\n" "$*"; }
warn()  { printf -- "${C_YELLOW}[WARN]${C_RESET} %s\n" "$*"; }
err()   { printf -- "${C_RED}[ERR]${C_RESET}  %s\n" "$*" >&2; }
die()   { err "$*"; exit 1; }

# ---- 检测工具链 ----
GO_BIN="${GO:-$(command -v go || true)}"
[[ -n "${GO_BIN}" && -x "${GO_BIN}" ]] || die "未找到 Go 工具链，请先安装 Go 或设置环境变量 GO"

if command -v bun >/dev/null 2>&1; then
  WEB_PM="bun"
elif command -v pnpm >/dev/null 2>&1; then
  WEB_PM="pnpm"
else
  die "未找到 bun 或 pnpm，无法构建 Web 前端"
fi

# ---- 支持的目标平台清单 ----
ALL_TARGETS=(
  "linux/amd64"
  "linux/arm64"
  "linux/loong64"
  "windows/amd64"
  "darwin/arm64"
  "darwin/amd64"
)

target_label() {
  case "$1" in
    linux/amd64)   echo "Linux x86_64（通用服务器 / 麒麟 / openEuler / UOS）" ;;
    linux/arm64)   echo "Linux ARM64（鲲鹏 / 飞腾 / 麒麟 ARM 信创服务器）" ;;
    linux/loong64) echo "Linux LoongArch64（龙芯 3A5000/3C5000 信创服务器）" ;;
    windows/amd64) echo "Windows x64（64 位桌面 / Server）" ;;
    darwin/arm64)  echo "macOS Apple Silicon（M1/M2/M3/M4）" ;;
    darwin/amd64)  echo "macOS Intel（x86_64）" ;;
    *)             echo "$1" ;;
  esac
}

is_valid_target() {
  local cand="$1"
  for t in "${ALL_TARGETS[@]}"; do
    [[ "${t}" == "${cand}" ]] && return 0
  done
  return 1
}

# ---- 默认参数 ----
GIT_COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo 'dev')"
GIT_TAG="$(git describe --tags --exact-match 2>/dev/null || true)"
DEFAULT_VERSION="${GIT_TAG:-0.1.0-${GIT_COMMIT}}"
BUILD_TIME="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"

TARGETS_RAW=""
VERSION=""
LISTEN_ADDR=""
DATA_DIR_DEFAULT=""
BASE_PATH_DEFAULT=""
OUT_DIR=""
RUN_TESTS=""
REBUILD_WEB=""
AUTO_YES=0
NON_INTERACTIVE=0

usage() {
  cat <<'EOF'
DBStudio 交互式编译打包脚本

用法：
  ./scripts/package.sh                          # 进入交互式中文菜单（推荐）
  ./scripts/package.sh [参数...]                 # 非交互 / 半交互参数模式

常用参数：
  --targets <list>      目标平台，逗号分隔，例如：linux/amd64,linux/arm64,linux/loong64
                        支持别名：domestic（信创三架构 linux/amd64,arm64,loong64）、all（全部 6 平台）
  --version <ver>       发布版本号（默认自动取 git tag 或 0.1.0-<commit>）
  --addr <host:port>    生成配置模板中的默认监听地址（默认 0.0.0.0:8520）
  --data-dir <dir>      生成配置模板中的默认数据目录（默认 ./data）
  --base-path <prefix>  可选反向代理虚拟前缀（例如 /dbstudio，默认留空）
  --out-dir <dir>       打包产物输出根目录（默认 dist/release）
  --with-test           编译前先执行 go test 与前端 typecheck
  --skip-web            跳过前端重新构建（复用已有 internal/webembed/dist）
  -y, --yes             跳过最终确认直接开始构建（非交互模式）
  -h, --help            打印本帮助信息

示例：
  ./scripts/package.sh
  ./scripts/package.sh --targets domestic --version v1.0.0 --yes
  ./scripts/package.sh --targets linux/amd64 --addr 127.0.0.1:8520 --base-path /dbstudio -y
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --targets)     TARGETS_RAW="${2:-}"; NON_INTERACTIVE=1; shift 2 ;;
    --version)     VERSION="${2:-}"; shift 2 ;;
    --addr)        LISTEN_ADDR="${2:-}"; shift 2 ;;
    --data-dir)    DATA_DIR_DEFAULT="${2:-}"; shift 2 ;;
    --base-path)   BASE_PATH_DEFAULT="${2:-}"; shift 2 ;;
    --out-dir)     OUT_DIR="${2:-}"; shift 2 ;;
    --with-test)   RUN_TESTS="y"; shift ;;
    --skip-web)    REBUILD_WEB="n"; shift ;;
    -y|--yes)      AUTO_YES=1; NON_INTERACTIVE=1; shift ;;
    -h|--help)     usage; exit 0 ;;
    *)             die "未知参数: $1（使用 --help 查看帮助）" ;;
  esac
done

# ---- 交互式输入辅助 ----
prompt_input() {
  local prompt="$1"
  local default_val="$2"
  local ans=""
  if [[ -n "${default_val}" ]]; then
    printf -- "${C_BOLD}%s${C_RESET} ${C_DIM}[默认: %s]${C_RESET}: " "${prompt}" "${default_val}" >&2
  else
    printf -- "${C_BOLD}%s${C_RESET}: " "${prompt}" >&2
  fi
  read -r ans || true
  if [[ -z "${ans}" ]]; then
    echo "${default_val}"
  else
    echo "${ans}"
  fi
}

prompt_yn() {
  local prompt="$1"
  local default_yn="$2" # y 或 n
  local hint="y/N"
  [[ "${default_yn}" == "y" ]] && hint="Y/n"
  local ans=""
  printf -- "${C_BOLD}%s${C_RESET} ${C_DIM}[%s]${C_RESET}: " "${prompt}" "${hint}" >&2
  read -r ans || true
  ans="$(echo "${ans}" | tr '[:upper:]' '[:lower:]')"
  if [[ -z "${ans}" ]]; then
    [[ "${default_yn}" == "y" ]]
  elif [[ "${ans}" == "y" || "${ans}" == "yes" ]]; then
    return 0
  else
    return 1
  fi
}

# ---- 解析目标平台 ----
SELECTED_TARGETS=()

add_target_unique() {
  local t="$1"
  for exist in "${SELECTED_TARGETS[@]:-}"; do
    [[ "${exist}" == "${t}" ]] && return 0
  done
  SELECTED_TARGETS+=("${t}")
}

parse_targets_spec() {
  local spec="$1"
  spec="${spec//,/ }"
  for tok in ${spec}; do
    case "${tok}" in
      1|linux/amd64)   add_target_unique "linux/amd64" ;;
      2|linux/arm64)   add_target_unique "linux/arm64" ;;
      3|linux/loong64) add_target_unique "linux/loong64" ;;
      4|windows/amd64) add_target_unique "windows/amd64" ;;
      5|darwin/arm64)  add_target_unique "darwin/arm64" ;;
      6|darwin/amd64)  add_target_unique "darwin/amd64" ;;
      7|domestic)
        add_target_unique "linux/amd64"
        add_target_unique "linux/arm64"
        add_target_unique "linux/loong64"
        ;;
      8|all)
        for t in "${ALL_TARGETS[@]}"; do
          add_target_unique "${t}"
        done
        ;;
      *)
        if is_valid_target "${tok}"; then
          add_target_unique "${tok}"
        else
          die "不支持的目标平台选项: ${tok}"
        fi
        ;;
    esac
  done
}

# ---- 交互式菜单引导 ----
if [[ "${NON_INTERACTIVE}" -eq 0 ]]; then
  printf -- "\n${C_BOLD}${C_CYAN}==============================================================${C_RESET}\n"
  printf -- "${C_BOLD}${C_CYAN}          DBStudio 交互式编译打包向导（离线生产交付）          ${C_RESET}\n"
  printf -- "${C_BOLD}${C_CYAN}==============================================================${C_RESET}\n"
  printf -- "${C_DIM}构建环境: %s | 前端工具: %s | Commit: %s${C_RESET}\n\n" "$("${GO_BIN}" version | awk '{print $3}')" "${WEB_PM}" "${GIT_COMMIT}"

  printf -- "${C_BOLD}1) 请选择要打包的目标平台（支持多选，用逗号或空格分隔）：${C_RESET}\n"
  printf "   [1] linux/amd64    — %s\n" "$(target_label linux/amd64)"
  printf "   [2] linux/arm64    — %s\n" "$(target_label linux/arm64)"
  printf "   [3] linux/loong64  — %s\n" "$(target_label linux/loong64)"
  printf "   [4] windows/amd64  — %s\n" "$(target_label windows/amd64)"
  printf "   [5] darwin/arm64   — %s\n" "$(target_label darwin/arm64)"
  printf "   [6] darwin/amd64   — %s\n" "$(target_label darwin/amd64)"
  printf "   [7] 国产信创三件套 — linux/amd64 + linux/arm64 + linux/loong64\n"
  printf "   [8] 全部 6 平台    — 全量交叉编译打包\n\n"

  while [[ ${#SELECTED_TARGETS[@]} -eq 0 ]]; do
    raw="$(prompt_input "输入编号或平台名（如 1 或 1,2 或 7）" "1")"
    SELECTED_TARGETS=()
    if ! (
      # 先校验输入避免直接退出循环
      tmp="${raw//,/ }"
      for tok in ${tmp}; do
        case "${tok}" in
          1|2|3|4|5|6|7|8|domestic|all|linux/amd64|linux/arm64|linux/loong64|windows/amd64|darwin/arm64|darwin/amd64) ;;
          *) exit 1 ;;
        esac
      done
    ); then
      warn "包含无效选项，请重新输入（例如 1、1,2、7 或 8）"
      continue
    fi
    parse_targets_spec "${raw}"
  done

  echo ""
  VERSION="$(prompt_input "2) 发布版本号" "${VERSION:-${DEFAULT_VERSION}}")"
  LISTEN_ADDR="$(prompt_input "3) 生产模板默认监听地址（如 0.0.0.0:8520 或 127.0.0.1:8520）" "${LISTEN_ADDR:-0.0.0.0:8520}")"
  DATA_DIR_DEFAULT="$(prompt_input "4) 生产模板默认数据目录（存放加密连接库与任务归档）" "${DATA_DIR_DEFAULT:-./data}")"
  BASE_PATH_DEFAULT="$(prompt_input "5) 反向代理子路径前缀（如 /dbstudio，无子路径直接回车留空）" "${BASE_PATH_DEFAULT:-}")"
  OUT_DIR="$(prompt_input "6) 打包输出根目录" "${OUT_DIR:-dist/release}")"

  echo ""
  if [[ -z "${REBUILD_WEB}" ]]; then
    if [[ -f "${ROOT_DIR}/internal/webembed/dist/index.html" ]]; then
      if prompt_yn "7) 重新编译并嵌入最新 Web 前端？（若刚改过前端选 Y）" "y"; then
        REBUILD_WEB="y"
      else
        REBUILD_WEB="n"
      fi
    else
      REBUILD_WEB="y"
    fi
  fi

  if [[ -z "${RUN_TESTS}" ]]; then
    if prompt_yn "8) 打包前先运行 Go 单元测试 + 前端 TypeScript 检查？" "n"; then
      RUN_TESTS="y"
    else
      RUN_TESTS="n"
    fi
  fi
else
  [[ -n "${TARGETS_RAW}" ]] || TARGETS_RAW="linux/amd64"
  parse_targets_spec "${TARGETS_RAW}"
  VERSION="${VERSION:-${DEFAULT_VERSION}}"
  LISTEN_ADDR="${LISTEN_ADDR:-0.0.0.0:8520}"
  DATA_DIR_DEFAULT="${DATA_DIR_DEFAULT:-./data}"
  OUT_DIR="${OUT_DIR:-dist/release}"
  REBUILD_WEB="${REBUILD_WEB:-y}"
  RUN_TESTS="${RUN_TESTS:-n}"
fi

# 规范化输出目录
RELEASE_ROOT="${ROOT_DIR}/${OUT_DIR}/${VERSION}"
if [[ "${OUT_DIR}" == /* ]]; then
  RELEASE_ROOT="${OUT_DIR}/${VERSION}"
fi

# ---- 构建摘要确认 ----
# 统一使用 `printf --` 防止非 TTY 下颜色变量为空时以 `-` 开头被误判为 printf 选项
printf -- "\n${C_BOLD}------------------- 打包构建清单 -------------------${C_RESET}\n"
printf -- "  版本号       : %s (commit: %s)\n" "${VERSION}" "${GIT_COMMIT}"
printf -- "  目标平台(%d)  : %s\n" "${#SELECTED_TARGETS[@]}" "${SELECTED_TARGETS[*]}"
printf -- "  默认监听地址 : %s\n" "${LISTEN_ADDR}"
printf -- "  默认数据目录 : %s\n" "${DATA_DIR_DEFAULT}"
printf -- "  反向代理前缀 : %s\n" "${BASE_PATH_DEFAULT:-（无，根路径 /）}"
printf -- "  重新编译前端 : %s\n" "$([[ "${REBUILD_WEB}" == "y" ]] && echo '是' || echo '否（复用现有 dist）')"
printf -- "  打包前测试   : %s\n" "$([[ "${RUN_TESTS}" == "y" ]] && echo '是（go test + typecheck）' || echo '否')"
printf -- "  输出目录     : %s\n" "${RELEASE_ROOT}"
printf -- "${C_BOLD}----------------------------------------------------${C_RESET}\n\n"

if [[ "${AUTO_YES}" -eq 0 ]]; then
  if ! prompt_yn "确认开始编译打包？" "y"; then
    warn "已取消打包。"
    exit 0
  fi
fi

# ---- Step 1: 可选打包前测试 ----
if [[ "${RUN_TESTS}" == "y" ]]; then
  info "[Step 1] 运行 Go 单元测试与前端 TypeScript 类型检查..."
  "${GO_BIN}" test ./...
  "${GO_BIN}" vet ./...
  if [[ "${WEB_PM}" == "bun" ]]; then
    bun run --cwd web typecheck
  else
    pnpm --dir web run typecheck
  fi
  ok "测试与静态检查全部通过"
fi

# ---- Step 2: 构建离线前端并嵌入 Go embed 目录 ----
if [[ "${REBUILD_WEB}" == "y" || ! -f "${ROOT_DIR}/internal/webembed/dist/index.html" ]]; then
  info "[Step 2] 使用 ${WEB_PM} 构建全离线前端（零外网 CDN）..."
  if [[ ! -d "${ROOT_DIR}/web/node_modules" ]]; then
    info "检测到 web/node_modules 不存在，正在安装依赖..."
    if [[ "${WEB_PM}" == "bun" ]]; then
      bun install --cwd web
    else
      pnpm --dir web install
    fi
  fi
  if [[ "${WEB_PM}" == "bun" ]]; then
    bun run --cwd web build
  else
    pnpm --dir web run build
  fi
  rm -rf "${ROOT_DIR}/internal/webembed/dist"
  mkdir -p "${ROOT_DIR}/internal/webembed/dist"
  cp -r "${ROOT_DIR}/web/dist/." "${ROOT_DIR}/internal/webembed/dist/"
  touch "${ROOT_DIR}/internal/webembed/dist/.gitkeep"
  ok "前端构建完成并已同步至 internal/webembed/dist"
else
  info "[Step 2] 跳过前端重新构建，复用现有 internal/webembed/dist"
fi

# ---- 模板生成函数（生成生产即用脚本与文档） ----
write_linux_scripts() {
  local pkg_dir="$1"
  local os_name="$2"

  cat > "${pkg_dir}/dbstudio.env.example" <<EOF
# DBStudio 生产运行配置（请复制为 dbstudio.env 后按需修改）
# 1. HTTP 监听地址：
#    - 仅本机访问配合 Nginx 反代推荐：127.0.0.1:8520
#    - 局域网直接访问：0.0.0.0:8520（请配合防火墙白名单）
DBSTUDIO_ADDR="${LISTEN_ADDR}"

# 2. 本地加密数据目录（存储 AES-256-GCM 加密连接库、SQL 历史、定时任务与归档备份）
#    生产环境建议指向独立持久卷，如 /var/lib/dbstudio
DBSTUDIO_DATA_DIR="${DATA_DIR_DEFAULT}"

# 3. 反向代理子路径前缀（例如经 Nginx 挂载到 /dbstudio；根路径部署请保持为空）
DBSTUDIO_BASE_PATH="${BASE_PATH_DEFAULT}"

# 4. 日志级别：info（默认）或 debug
DBSTUDIO_LOG_LEVEL="info"
EOF

  cat > "${pkg_dir}/start.sh" <<'EOF'
#!/usr/bin/env bash
# DBStudio 生产启动脚本
# 用法：
#   ./start.sh        前台运行（Ctrl+C 优雅停机）
#   ./start.sh -d     后台守护运行（日志输出至 logs/dbstudio.log，PID 记入 run/dbstudio.pid）
set -euo pipefail

APP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "${APP_DIR}"

# 加载顺序（兼容旧版 dbstudio.env，同时原生支持 .env + .env.secret 分离敏感配置）
if [[ -f "${APP_DIR}/dbstudio.env" ]]; then
  # shellcheck disable=SC1091
  set -a; source "${APP_DIR}/dbstudio.env"; set +a
elif [[ -f "${APP_DIR}/.env" || -f "${APP_DIR}/.env.secret" ]]; then
  # 优先保留外部宿主环境，并按 .env -> .env.secret 顺序加载
  set -a
  [[ -f "${APP_DIR}/.env" ]] && source "${APP_DIR}/.env"
  [[ -f "${APP_DIR}/.env.secret" ]] && source "${APP_DIR}/.env.secret"
  set +a
elif [[ -f "${APP_DIR}/dbstudio.env.example" ]]; then
  # shellcheck disable=SC1091
  set -a; source "${APP_DIR}/dbstudio.env.example"; set +a
fi

export DBSTUDIO_ADDR="${DBSTUDIO_ADDR:-0.0.0.0:8520}"
export DBSTUDIO_DATA_DIR="${DBSTUDIO_DATA_DIR:-${APP_DIR}/data}"
export DBSTUDIO_BASE_PATH="${DBSTUDIO_BASE_PATH:-}"
export DBSTUDIO_LOG_LEVEL="${DBSTUDIO_LOG_LEVEL:-info}"

# 相对数据目录基于安装包目录解析，避免从外部 cwd 启动时数据跑偏
if [[ "${DBSTUDIO_DATA_DIR}" != /* ]]; then
  export DBSTUDIO_DATA_DIR="${APP_DIR}/${DBSTUDIO_DATA_DIR#./}"
fi

mkdir -p "${DBSTUDIO_DATA_DIR}" "${APP_DIR}/logs" "${APP_DIR}/run"
chmod 700 "${DBSTUDIO_DATA_DIR}" 2>/dev/null || true

PID_FILE="${APP_DIR}/run/dbstudio.pid"
LOG_FILE="${APP_DIR}/logs/dbstudio.log"

if [[ -f "${PID_FILE}" ]]; then
  OLD_PID="$(cat "${PID_FILE}" 2>/dev/null || true)"
  if [[ -n "${OLD_PID}" ]] && kill -0 "${OLD_PID}" 2>/dev/null; then
    echo "DBStudio 已在运行中（PID: ${OLD_PID}），如需重启请先执行 ./stop.sh"
    exit 0
  fi
  rm -f "${PID_FILE}"
fi

ARGS=(serve --addr "${DBSTUDIO_ADDR}" --data-dir "${DBSTUDIO_DATA_DIR}")
if [[ -n "${DBSTUDIO_BASE_PATH}" ]]; then
  ARGS+=(--base-path "${DBSTUDIO_BASE_PATH}")
fi

if [[ "${1:-}" == "-d" || "${1:-}" == "--daemon" ]]; then
  nohup "${APP_DIR}/dbstudio" "${ARGS[@]}" >> "${LOG_FILE}" 2>&1 &
  NEW_PID=$!
  echo "${NEW_PID}" > "${PID_FILE}"
  sleep 0.6
  if kill -0 "${NEW_PID}" 2>/dev/null; then
    echo "DBStudio 已后台启动（PID: ${NEW_PID}）"
    echo "  监听地址 : http://${DBSTUDIO_ADDR}${DBSTUDIO_BASE_PATH}/"
    echo "  数据目录 : ${DBSTUDIO_DATA_DIR}"
    echo "  日志文件 : ${LOG_FILE}"
  else
    rm -f "${PID_FILE}"
    echo "启动失败，请检查日志：${LOG_FILE}" >&2
    tail -n 30 "${LOG_FILE}" >&2 || true
    exit 1
  fi
else
  exec "${APP_DIR}/dbstudio" "${ARGS[@]}"
fi
EOF

  cat > "${pkg_dir}/stop.sh" <<'EOF'
#!/usr/bin/env bash
# DBStudio 优雅停机脚本（发送 SIGTERM，等待数据库连接安全关闭）
set -euo pipefail

APP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PID_FILE="${APP_DIR}/run/dbstudio.pid"

if [[ ! -f "${PID_FILE}" ]]; then
  echo "未找到 PID 文件（${PID_FILE}），DBStudio 当前未通过 start.sh -d 运行。"
  exit 0
fi

PID="$(cat "${PID_FILE}" 2>/dev/null || true)"
if [[ -z "${PID}" ]] || ! kill -0 "${PID}" 2>/dev/null; then
  echo "进程已不存在，清理陈旧 PID 文件。"
  rm -f "${PID_FILE}"
  exit 0
fi

echo "正在优雅停止 DBStudio（PID: ${PID}）..."
kill -TERM "${PID}"
for _ in $(seq 1 20); do
  if ! kill -0 "${PID}" 2>/dev/null; then
    rm -f "${PID_FILE}"
    echo "DBStudio 已安全停止。"
    exit 0
  fi
  sleep 0.3
done

echo "等待超时，发送 SIGKILL 强制结束（PID: ${PID}）..."
kill -KILL "${PID}" 2>/dev/null || true
rm -f "${PID_FILE}"
echo "已停止。"
EOF

  chmod +x "${pkg_dir}/start.sh" "${pkg_dir}/stop.sh"

  if [[ "${os_name}" == "linux" ]]; then
    cat > "${pkg_dir}/dbstudio.service.template" <<'EOF'
[Unit]
Description=DBStudio Cross-Database SQL Workbench & Ops Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=__INSTALL_DIR__
EnvironmentFile=-__INSTALL_DIR__/dbstudio.env
ExecStart=__INSTALL_DIR__/dbstudio serve --addr ${DBSTUDIO_ADDR} --data-dir ${DBSTUDIO_DATA_DIR}
Restart=on-failure
RestartSec=3s
LimitNOFILE=65536
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
EOF

    cat > "${pkg_dir}/install-systemd.sh" <<'EOF'
#!/usr/bin/env bash
# 一键安装或更新 DBStudio 为 Linux systemd 系统服务（需 root 权限）
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "请使用 root 或 sudo 运行：sudo ./install-systemd.sh [服务名，默认 dbstudio]" >&2
  exit 1
fi

APP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SERVICE_NAME="${1:-dbstudio}"
UNIT_PATH="/etc/systemd/system/${SERVICE_NAME}.service"

if [[ ! -f "${APP_DIR}/dbstudio.env" ]]; then
  cp "${APP_DIR}/dbstudio.env.example" "${APP_DIR}/dbstudio.env"
  # systemd 服务中将相对路径 ./data 自动替换为绝对路径
  sed -i "s|DBSTUDIO_DATA_DIR=\"./data\"|DBSTUDIO_DATA_DIR=\"${APP_DIR}/data\"|g" "${APP_DIR}/dbstudio.env"
  echo "已生成配置文件：${APP_DIR}/dbstudio.env（如需调整端口或子路径请编辑此文件）"
fi

# 读取配置创建数据目录
set -a
# shellcheck disable=SC1091
source "${APP_DIR}/dbstudio.env"
set +a
DATA_DIR="${DBSTUDIO_DATA_DIR:-${APP_DIR}/data}"
[[ "${DATA_DIR}" != /* ]] && DATA_DIR="${APP_DIR}/${DATA_DIR#./}"
mkdir -p "${DATA_DIR}"
chmod 700 "${DATA_DIR}"

# 写入 systemd unit（如配置了 DBSTUDIO_BASE_PATH 则追加 --base-path 参数）
EXTRA_FLAGS=""
if [[ -n "${DBSTUDIO_BASE_PATH:-}" ]]; then
  EXTRA_FLAGS=" --base-path ${DBSTUDIO_BASE_PATH}"
fi

sed -e "s|__INSTALL_DIR__|${APP_DIR}|g" "${APP_DIR}/dbstudio.service.template" \
  | sed -e "s|--data-dir \${DBSTUDIO_DATA_DIR}|--data-dir ${DATA_DIR}${EXTRA_FLAGS}|g" \
  > "${UNIT_PATH}"

systemctl daemon-reload
systemctl enable "${SERVICE_NAME}"
systemctl restart "${SERVICE_NAME}"
systemctl status "${SERVICE_NAME}" --no-pager || true

echo ""
echo "安装完成！常用运维命令："
echo "  查看状态：systemctl status ${SERVICE_NAME}"
echo "  实时日志：journalctl -u ${SERVICE_NAME} -f"
echo "  重启服务：systemctl restart ${SERVICE_NAME}"
EOF
    chmod +x "${pkg_dir}/install-systemd.sh"
  fi
}

write_windows_scripts() {
  local pkg_dir="$1"
  # 严格输出 CRLF (\r\n) 且使用纯 ASCII，彻底规避 Windows CMD (GBK/936) 执行 chcp 65001 切换代码页
  # 或解析 LF 换行符与多字节中文时引发的脚本字节偏移截断问题。
  {
    cat <<EOF
@echo off
setlocal
cd /d "%~dp0"
if not exist "data" mkdir "data"

rem Support optional local dbstudio.env (KEY=VALUE lines)
if exist "dbstudio.env" (
  for /f "usebackq eol=# tokens=1,* delims==" %%A in ("dbstudio.env") do (
    if not "%%~A"=="" set "%%~A=%%~B"
  )
)

if "%DBSTUDIO_ADDR%"=="" set "DBSTUDIO_ADDR=${LISTEN_ADDR}"
if "%DBSTUDIO_DATA_DIR%"=="" set "DBSTUDIO_DATA_DIR=%~dp0data"
if "%DBSTUDIO_BASE_PATH%"=="" set "DBSTUDIO_BASE_PATH=${BASE_PATH_DEFAULT}"

echo ========================================================
echo   DBStudio Server Starting...
echo   URL      : http://%DBSTUDIO_ADDR%%DBSTUDIO_BASE_PATH%/
echo   Data Dir : %DBSTUDIO_DATA_DIR%
echo   Press Ctrl+C to stop gracefully
echo ========================================================
if "%DBSTUDIO_BASE_PATH%"=="" (
  "%~dp0dbstudio.exe" serve --addr "%DBSTUDIO_ADDR%" --data-dir "%DBSTUDIO_DATA_DIR%"
) else (
  "%~dp0dbstudio.exe" serve --addr "%DBSTUDIO_ADDR%" --data-dir "%DBSTUDIO_DATA_DIR%" --base-path "%DBSTUDIO_BASE_PATH%"
)
pause
EOF
  } | sed 's/$/\r/' > "${pkg_dir}/start.bat"
}

write_deploy_doc() {
  local pkg_dir="$1"
  local target="$2"
  local os_name="${target%%/*}"
  local arch_name="${target##*/}"

  cat > "${pkg_dir}/DEPLOY.md" <<EOF
# DBStudio 离线生产部署速查（${VERSION} · ${os_name}/${arch_name}）

本交付包为 **零 CGO 单二进制**（\`CGO_ENABLED=0\`），已内嵌完整离线 Web 前端，**无高版本 \`GLIBC_2.xx\` 符号绑定（兼容 CentOS 7 / 麒麟 V10 / UOS / openEuler 等主流 glibc 发行版）、无需安装 Node.js / Python / Docker，也不访问任何外网 CDN**。

---

## 一、快速启动

### 方式 A：直接脚本启动（推荐先测试）
\`\`\`bash
# 1. 可选：使用 .env + .env.secret（或复制 dbstudio.env.example 为 dbstudio.env）
#    dbstudio 二进制原生支持自动加载同目录 .env 与 .env.secret（后者覆盖前者，适合存放密码/哈希），
#    也可通过 --env-file /path/to/.env 指定自定义路径（优先级：CLI > 宿主环境变量 > .env.secret > .env > YAML > 默认值）
cp dbstudio.env.example .env
vi .env

# 2. 前台启动（观察日志，Ctrl+C 优雅停机）
./start.sh

# 3. 后台守护启动与停止
./start.sh -d
./stop.sh
\`\`\`

### 方式 B：Linux systemd 系统服务（生产常驻推荐）
\`\`\`bash
sudo ./install-systemd.sh
systemctl status dbstudio
journalctl -u dbstudio -f
\`\`\`

> Windows 平台请直接双击 \`start.bat\` 或命令行执行 \`dbstudio.exe serve --addr 127.0.0.1:8520 --data-dir .\\data\`。

---

## 二、Nginx 反向代理模板（含 WebSocket 流式查询支持）

生产环境推荐将 DBStudio 绑定为 \`DBSTUDIO_ADDR="127.0.0.1:8520"\`，前置 Nginx 提供 HTTPS 与访问控制：

\`\`\`nginx
location / {
    proxy_pass http://127.0.0.1:8520;
    proxy_http_version 1.1;
    proxy_set_header Host \$host;
    proxy_set_header X-Real-IP \$remote_addr;
    proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
    proxy_set_header Upgrade \$http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
    client_max_body_size 512m;
}
\`\`\`

### 子路径挂载示例（例如 \`https://host:8088/dbstudio\`）

请先在 \`dbstudio.env\` 中设置 \`DBSTUDIO_BASE_PATH="/dbstudio"\`（或由 Nginx 透传 \`X-Forwarded-Prefix\`），并按下方配置确保无末尾斜杠自动跳转与静态资源/WebSocket 全部命中：

\`\`\`nginx
location = /dbstudio {
    return 301 \$scheme://\$http_host/dbstudio/;
}

location /dbstudio/ {
    proxy_pass http://127.0.0.1:8520/;
    proxy_http_version 1.1;
    proxy_set_header Host \$http_host;
    proxy_set_header X-Real-IP \$remote_addr;
    proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto \$scheme;
    proxy_set_header X-Forwarded-Prefix /dbstudio;
    proxy_set_header Upgrade \$http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
    client_max_body_size 512m;
}
\`\`\`

---

## 三、备份、升级与安全注意事项

1. **安全访问控制**：DBStudio 为数据库运维工具，请勿将 8520 端口直接暴露到公网；务必配合内网防火墙白名单、VPN 或 Nginx BasicAuth/SSO 保护。
2. **数据目录与升级**：所有连接配置（AES-256-GCM 加密）、SQL 历史、增量同步方案（Sync Profiles）与定时备份归档均保存在 \`DBSTUDIO_DATA_DIR\` 目录中。升级时只需停服替换 \`dbstudio\` 二进制文件并重启，数据零丢失。
3. **健康检查**：\`curl -s http://127.0.0.1:8520/api/v1/health\` 返回 \`200 OK\` 即表示服务就绪。
4. **版本信息**：执行 \`./dbstudio version\` 查看当前构建版本、Commit 与目标架构。
EOF
}

# ---- Step 3: 逐平台静态交叉编译并打包 ----
mkdir -p "${RELEASE_ROOT}"
LDFLAGS="-s -w -X github.com/herubber/dbstudio/internal/core.Version=${VERSION} -X github.com/herubber/dbstudio/internal/core.Commit=${GIT_COMMIT} -X github.com/herubber/dbstudio/internal/core.BuildTime=${BUILD_TIME}"

BUILT_ARCHIVES=()
STAGE_TMP="$(mktemp -d "${TMPDIR:-/tmp}/dbstudio-pkg.XXXXXX")"
trap 'rm -rf "${STAGE_TMP}"' EXIT

idx=0
total="${#SELECTED_TARGETS[@]}"
for target in "${SELECTED_TARGETS[@]}"; do
  idx=$((idx + 1))
  os_name="${target%%/*}"
  arch_name="${target##*/}"
  pkg_name="dbstudio-${VERSION}-${os_name}-${arch_name}"
  pkg_dir="${STAGE_TMP}/${pkg_name}"
  mkdir -p "${pkg_dir}"

  bin_name="dbstudio"
  [[ "${os_name}" == "windows" ]] && bin_name="dbstudio.exe"

  info "[Step 3 · ${idx}/${total}] 交叉编译 ${target}（CGO_ENABLED=0 静态单二进制）..."
  CGO_ENABLED=0 GOOS="${os_name}" GOARCH="${arch_name}" \
    "${GO_BIN}" build -trimpath -ldflags "${LDFLAGS}" \
    -o "${pkg_dir}/${bin_name}" ./cmd/dbstudio

  bin_sha="$(sha256sum "${pkg_dir}/${bin_name}" | awk '{print $1}')"
  bin_size="$(du -h "${pkg_dir}/${bin_name}" | awk '{print $1}')"

  # 生成构建元信息
  cat > "${pkg_dir}/BUILD_INFO.txt" <<EOF
Product    : DBStudio
Version    : ${VERSION}
Commit     : ${GIT_COMMIT}
BuildTime  : ${BUILD_TIME}
Target     : ${os_name}/${arch_name}
GoVersion  : $("${GO_BIN}" version)
CGO        : CGO_ENABLED=0 (Pure-Go / Zero GLIBC Version Pinning)
BinarySHA256: ${bin_sha}
EOF

  # 写入部署脚本与文档
  if [[ "${os_name}" == "windows" ]]; then
    write_windows_scripts "${pkg_dir}"
  else
    write_linux_scripts "${pkg_dir}" "${os_name}"
  fi
  write_deploy_doc "${pkg_dir}" "${target}"

  # 打包归档
  if [[ "${os_name}" == "windows" ]]; then
    archive_file="${pkg_name}.zip"
    if command -v zip >/dev/null 2>&1; then
      (cd "${STAGE_TMP}" && zip -qr "${RELEASE_ROOT}/${archive_file}" "${pkg_name}")
    else
      warn "未安装 zip，回退使用 tar.gz 打包 Windows 产物"
      archive_file="${pkg_name}.tar.gz"
      tar -C "${STAGE_TMP}" -czf "${RELEASE_ROOT}/${archive_file}" "${pkg_name}"
    fi
  else
    archive_file="${pkg_name}.tar.gz"
    tar -C "${STAGE_TMP}" -czf "${RELEASE_ROOT}/${archive_file}" "${pkg_name}"
  fi

  arc_size="$(du -h "${RELEASE_ROOT}/${archive_file}" | awk '{print $1}')"
  BUILT_ARCHIVES+=("${archive_file}")
  ok "完成 ${target}：二进制 ${bin_size} → 压缩包 ${archive_file} (${arc_size})"
done

# ---- Step 4: 生成统一 SHA256SUMS.txt 校验清单 ----
info "[Step 4] 生成 SHA256SUMS.txt 校验清单..."
(
  cd "${RELEASE_ROOT}"
  sha256sum "${BUILT_ARCHIVES[@]}" > SHA256SUMS.txt
)

# ---- 输出汇总 ----
printf -- "\n${C_BOLD}${C_GREEN}==============================================================${C_RESET}\n"
printf -- "${C_BOLD}${C_GREEN}  🎉 DBStudio %s 编译打包全部完成！${C_RESET}\n" "${VERSION}"
printf -- "${C_BOLD}${C_GREEN}==============================================================${C_RESET}\n"
printf -- "输出目录：${C_CYAN}%s${C_RESET}\n\n" "${RELEASE_ROOT}"
ls -lh "${RELEASE_ROOT}"
printf -- "\n${C_BOLD}校验清单 (SHA256SUMS.txt)：${C_RESET}\n"
cat "${RELEASE_ROOT}/SHA256SUMS.txt"
printf -- "\n${C_DIM}提示：将对应架构的压缩包上传至生产服务器解压后，按包内 DEPLOY.md 执行 ./start.sh 或 sudo ./install-systemd.sh 即可。${C_RESET}\n"
