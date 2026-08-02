#!/usr/bin/env bash
#
# file-tunnel-daemon 安装脚本：编译 -> 装成 systemd 服务 -> 拉起来。
#
# 只能在部署机（Linux + systemd）上跑。在 mac 上开发的话，先 make build-linux
# 把二进制拷到服务器，再用 --binary 指定它，就不需要在服务器上装 Go。
#
#   ./install.sh                      # 在本机编译并安装
#   ./install.sh --binary ./daemon    # 用现成的二进制安装，跳过编译
#   ./install.sh --uninstall          # 卸载服务，保留配置与数据
#   ./install.sh --uninstall --purge  # 连配置和数据一起删
#
# 重复执行是安全的：会换掉二进制并重启服务，但不会覆盖已有的 config.yaml 与密钥文件。
set -euo pipefail

BIN_NAME="file_tunnel_daemon"
SERVICE_NAME="${BIN_NAME}.service"
INSTALL_DIR="/usr/local/bin"
CONF_DIR="/etc/${BIN_NAME}"
STATE_DIR="/var/lib/${BIN_NAME}"
UNIT_PATH="/etc/systemd/system/${SERVICE_NAME}"
SERVICE_USER="file-tunnel"

CONF_FILE="${CONF_DIR}/config.yaml"
ENV_FILE="${CONF_DIR}/daemon.env"
TARGET_BIN="${INSTALL_DIR}/${BIN_NAME}"

SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

PREBUILT=""
DO_UNINSTALL=0
DO_PURGE=0
NO_START=0
# 本次是不是新建的配置：新建的话里面还没填 token，起不来，就先不启动
FRESH_CONFIG=0

log()  { printf '\033[32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33m警告:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m错误:\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
    cat <<EOF
file-tunnel-daemon 安装脚本：编译 -> 装成 systemd 服务 -> 拉起来。
只能在部署机（Linux + systemd）上跑。

用法:
  ./install.sh                      在本机编译并安装
  ./install.sh --binary PATH        用现成的二进制安装，跳过编译
  ./install.sh --uninstall          卸载服务，保留配置与数据
  ./install.sh --uninstall --purge  连配置和数据一起删

选项:
  --binary PATH   指定编译好的二进制（mac 上 make build-linux 的产物），服务器上就不需要装 Go
  --user NAME     服务运行账号，默认 ${SERVICE_USER}
  --no-start      装完不启动，只设开机自启
  --purge         配合 --uninstall，一并删掉配置、数据和服务账号
  -h, --help      显示本帮助

重复执行是安全的：会换掉二进制并重启服务，但不会覆盖已有的 config.yaml 与密钥文件。
EOF
    exit 0
}

while [ $# -gt 0 ]; do
    case "$1" in
        --binary)    PREBUILT="${2:-}"; shift 2 ;;
        --binary=*)  PREBUILT="${1#*=}"; shift ;;
        --user)      SERVICE_USER="${2:-}"; shift 2 ;;
        --user=*)    SERVICE_USER="${1#*=}"; shift ;;
        --uninstall) DO_UNINSTALL=1; shift ;;
        --purge)     DO_PURGE=1; shift ;;
        --no-start)  NO_START=1; shift ;;
        -h|--help)   usage ;;
        *)           die "未知参数: $1（-h 看用法）" ;;
    esac
done

# 需要 root 的动作统一走这里：以普通用户跑时自动加 sudo。
# 编译不走它——用 root 编译会把 Go 的缓存搞成 root 所有。
SUDO=""
as_root() {
    if [ -n "$SUDO" ]; then
        $SUDO "$@"
    else
        "$@"
    fi
}

check_env() {
    [ "$(uname -s)" = "Linux" ] || die "只能装在 Linux 上（当前是 $(uname -s)）。在 mac 上开发请用 make build-linux，把二进制拷到服务器再跑本脚本。"
    command -v systemctl >/dev/null 2>&1 || die "没找到 systemctl，本脚本只支持 systemd"
    if [ "$(id -u)" -ne 0 ]; then
        command -v sudo >/dev/null 2>&1 || die "需要 root 权限，但没找到 sudo"
        SUDO="sudo"
    fi
}

# ============================== 卸载 ==============================

uninstall() {
    log "停止并禁用 ${SERVICE_NAME}"
    as_root systemctl disable --now "$SERVICE_NAME" 2>/dev/null || true
    as_root rm -f "$UNIT_PATH"
    as_root systemctl daemon-reload
    as_root rm -f "$TARGET_BIN"

    if [ "$DO_PURGE" -eq 1 ]; then
        log "删除配置与数据目录"
        as_root rm -rf "$CONF_DIR" "$STATE_DIR"
        # 用户可能还跑着别的东西，删账号前先确认它是本脚本建的系统账号
        if id "$SERVICE_USER" >/dev/null 2>&1; then
            as_root userdel "$SERVICE_USER" 2>/dev/null \
                || warn "删除用户 ${SERVICE_USER} 失败，可能还有进程或文件属于它，请手工检查"
        fi
    else
        log "已保留配置 ${CONF_DIR} 与数据 ${STATE_DIR}（加 --purge 可一并删除）"
    fi
    log "卸载完成"
}

# ============================== 安装 ==============================

build_binary() {
    if [ -n "$PREBUILT" ]; then
        [ -f "$PREBUILT" ] || die "找不到指定的二进制: ${PREBUILT}"
        BIN_SRC="$(cd "$(dirname "$PREBUILT")" && pwd)/$(basename "$PREBUILT")"
        log "使用现成的二进制 ${BIN_SRC}，跳过编译"
        return
    fi

    command -v go >/dev/null 2>&1 \
        || die "没找到 go，装不了。要么在这台机器上装 Go，要么在别处 make build-linux 后用 --binary 指定二进制"

    local version
    version="$(git -C "$SRC_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)"
    log "编译 ${BIN_NAME}（version=${version}）"
    # CGO_ENABLED=0 出静态二进制，换个发行版也能跑
    ( cd "$SRC_DIR" && CGO_ENABLED=0 go build \
        -ldflags "-s -w -X main.version=${version}" \
        -o "bin/${BIN_NAME}" ./cmd/daemon )
    BIN_SRC="${SRC_DIR}/bin/${BIN_NAME}"
}

ensure_user() {
    if id "$SERVICE_USER" >/dev/null 2>&1; then
        log "服务账号 ${SERVICE_USER} 已存在"
    else
        log "创建服务账号 ${SERVICE_USER}"
        as_root useradd --system --no-create-home --shell /usr/sbin/nologin "$SERVICE_USER"
    fi

    # docker 镜像任务要能连 docker.sock，否则 daemon 启动时探测失败，
    # 会降级成只接普通下载任务（不影响启动）。
    if getent group docker >/dev/null 2>&1; then
        if id -nG "$SERVICE_USER" | tr ' ' '\n' | grep -qx docker; then
            log "${SERVICE_USER} 已在 docker 组里"
        else
            log "把 ${SERVICE_USER} 加进 docker 组（docker 镜像任务需要）"
            as_root usermod -aG docker "$SERVICE_USER"
            warn "docker 组等同于 root 权限，如果不需要 docker 镜像任务，可以执行 gpasswd -d ${SERVICE_USER} docker 撤销，并在 config.yaml 里把 docker.enabled 设为 false"
        fi
    else
        warn "本机没有 docker 组，daemon 只会接普通下载任务；装好 docker 后重跑本脚本即可"
    fi
}

install_binary() {
    log "安装二进制到 ${TARGET_BIN}"
    as_root install -d -m 0755 "$INSTALL_DIR"
    # 先装到临时名再 mv：直接覆盖正在运行的可执行文件会报 text file busy，
    # mv 是换 inode，不会碰到这个问题。
    as_root install -m 0755 "$BIN_SRC" "${INSTALL_DIR}/.${BIN_NAME}.new"
    as_root mv -f "${INSTALL_DIR}/.${BIN_NAME}.new" "$TARGET_BIN"
}

install_config() {
    as_root install -d -m 0755 "$CONF_DIR"
    as_root install -d -o "$SERVICE_USER" -g "$SERVICE_USER" -m 0750 "$STATE_DIR"
    # 下载和 docker save 的临时文件都落这里。默认的 /tmp 在不少发行版上是
    # tmpfs（占内存），搬大文件会把机器撑爆，所以显式指到磁盘上。
    as_root install -d -o "$SERVICE_USER" -g "$SERVICE_USER" -m 0750 "${STATE_DIR}/tmp"

    if [ -f "$CONF_FILE" ]; then
        log "配置 ${CONF_FILE} 已存在，保持不动"
    else
        log "生成配置 ${CONF_FILE}"
        as_root sh -c "sed 's#^  temp_dir: \"\"#  temp_dir: \"${STATE_DIR}/tmp\"#' '${SRC_DIR}/config.example.yaml' > '${CONF_FILE}'"
        as_root chmod 0644 "$CONF_FILE"
        FRESH_CONFIG=1
    fi

    if [ -f "$ENV_FILE" ]; then
        log "密钥文件 ${ENV_FILE} 已存在，保持不动"
    else
        log "生成密钥文件 ${ENV_FILE}"
        as_root sh -c "cat > '${ENV_FILE}'" <<'EOF'
# file-tunnel-daemon 的密钥。systemd 读进来传给进程，不要写进 config.yaml。
# 改完执行: systemctl restart file_tunnel_daemon
FTD_WORKER_TOKEN=
FTD_R2_ACCESS_KEY_ID=
FTD_R2_SECRET_ACCESS_KEY=
EOF
        # 只让 root 读：systemd 是以 root 身份读完再降权启动进程的
        as_root chown root:root "$ENV_FILE"
        as_root chmod 0600 "$ENV_FILE"
    fi
}

install_unit() {
    log "写入 ${UNIT_PATH}"
    as_root sh -c "cat > '${UNIT_PATH}'" <<EOF
[Unit]
Description=file-tunnel daemon
Documentation=https://github.com/tianyl1984/cf-worker-file-tunnel
Wants=network-online.target
After=network-online.target docker.service

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
ExecStart=${TARGET_BIN} -config ${CONF_FILE}
EnvironmentFile=-${ENV_FILE}
WorkingDirectory=${STATE_DIR}
Restart=always
RestartSec=5
# daemon 收到 SIGTERM 后会给在途任务留 30s 收尾，别让 systemd 提前砍掉
KillSignal=SIGTERM
TimeoutStopSec=60
# 加固。注意别开 PrivateTmp/ProtectSystem=strict 之类会挡住 docker.sock 的选项
NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
    as_root systemctl daemon-reload
}

start_service() {
    as_root systemctl enable "$SERVICE_NAME" >/dev/null

    if [ "$NO_START" -eq 1 ]; then
        log "已设为开机自启，按 --no-start 的要求没有启动"
        return
    fi
    if [ "$FRESH_CONFIG" -eq 1 ]; then
        # 新配置里 worker.url / r2.* 都还是占位值，这时启动只会在校验失败上反复重启
        log "已设为开机自启。配置还没填，先不启动"
        return
    fi

    log "重启 ${SERVICE_NAME}"
    as_root systemctl restart "$SERVICE_NAME"
    sleep 2
    if as_root systemctl is-active --quiet "$SERVICE_NAME"; then
        log "服务已在运行"
    else
        warn "服务没起来，看日志: journalctl -u ${SERVICE_NAME} -n 50 --no-pager"
    fi
}

summary() {
    echo
    log "安装完成"
    cat <<EOF

  二进制    ${TARGET_BIN}
  配置      ${CONF_FILE}
  密钥      ${ENV_FILE}
  数据/临时 ${STATE_DIR}
  服务      ${SERVICE_NAME}

EOF
    if [ "$FRESH_CONFIG" -eq 1 ]; then
        cat <<EOF
还差最后一步——填配置，然后启动：

  sudo vi ${CONF_FILE}     # worker.url、r2.bucket、r2.public_base_url 等
  sudo vi ${ENV_FILE}      # FTD_WORKER_TOKEN、R2 的 access key
  sudo systemctl start ${SERVICE_NAME}

EOF
    fi
    cat <<EOF
常用命令：

  systemctl status ${SERVICE_NAME}
  journalctl -u ${SERVICE_NAME} -f
  sudo systemctl restart ${SERVICE_NAME}

EOF
}

main() {
    check_env
    if [ "$DO_UNINSTALL" -eq 1 ]; then
        uninstall
        return
    fi
    build_binary
    ensure_user
    install_binary
    install_config
    install_unit
    start_service
    summary
}

main
