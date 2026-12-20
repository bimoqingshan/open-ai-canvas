#!/usr/bin/env bash

set -Eeuo pipefail

INSTALL_DIR="${INSTALL_DIR:-/opt/open-ai-canvas}"
REPOSITORY="${REPOSITORY:-ddcat-ai/open-ai-canvas}"
SOCKET_DIR="${CANVAS_UPDATER_SOCKET_DIR:-/run/open-ai-canvas-updater}"
SOCKET_MODE="${HOST_UPDATER_SOCKET_MODE:-0660}"
SOCKET_GID="${HOST_UPDATER_SOCKET_GID:-}"
UPDATER_BIN="/usr/local/bin/open-ai-canvas-host-updater"
UPDATER_ENV="/etc/open-ai-canvas-updater.env"
UPDATER_SERVICE="/etc/systemd/system/open-ai-canvas-updater.service"
UPDATER_DOCKER_CONFIG="${CANVAS_UPDATER_DOCKER_CONFIG:-/var/lib/open-ai-canvas-updater/docker}"
TEMP_FILES=()

cleanup() {
    local file
    for file in "${TEMP_FILES[@]}"; do
        [[ -n "$file" && -e "$file" ]] && rm -f "$file" || true
    done
}
trap cleanup EXIT

register_temp() {
    TEMP_FILES+=("$1")
}

fail() {
    printf 'Host Updater 安装失败：%s\n' "$1" >&2
    exit 1
}

require_root() {
    [[ "${EUID}" -eq 0 ]] || fail "请使用 sudo 运行"
    [[ "$(uname -s)" == "Linux" ]] || fail "仅支持 Linux 服务器"
    command -v systemctl >/dev/null 2>&1 || fail "服务器必须使用 systemd"
    command -v curl >/dev/null 2>&1 || fail "缺少 curl"
    command -v sha256sum >/dev/null 2>&1 || fail "缺少 sha256sum"
    command -v openssl >/dev/null 2>&1 || fail "缺少 openssl"
    [[ -f "${INSTALL_DIR}/.env" ]] || fail "未找到 ${INSTALL_DIR}/.env"
    [[ -f "${INSTALL_DIR}/docker-compose.deploy.yml" ]] || fail "未找到部署 Compose"
    local backend_image web_image agent_image
    backend_image="$(sed -n 's/^CANVAS_BACKEND_IMAGE=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    web_image="$(sed -n 's/^CANVAS_WEB_IMAGE=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    agent_image="$(sed -n 's/^CANVAS_YINGCE_AGENT_IMAGE=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    [[ "$backend_image" =~ ^(ghcr\.io|ghcr\.nju\.edu\.cn)/[^[:space:]]+@sha256:[a-f0-9]{64}$ ]] || fail "CANVAS_BACKEND_IMAGE 必须固定为 GHCR 或南京大学镜像源 digest"
    [[ "$web_image" =~ ^(ghcr\.io|ghcr\.nju\.edu\.cn)/[^[:space:]]+@sha256:[a-f0-9]{64}$ ]] || fail "CANVAS_WEB_IMAGE 必须固定为 GHCR 或南京大学镜像源 digest"
    [[ "$agent_image" =~ ^(ghcr\.io|ghcr\.nju\.edu\.cn)/[^[:space:]]+@sha256:[a-f0-9]{64}$ ]] || fail "CANVAS_YINGCE_AGENT_IMAGE 必须固定为 GHCR 或南京大学镜像源 digest"
}

read_image_tag() {
    local configured
    configured="$(sed -n 's/^CANVAS_IMAGE_TAG=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    [[ -n "$configured" && "$configured" != "latest" ]] || fail "请先把 CANVAS_IMAGE_TAG 固定为已发布版本"
    if [[ "$configured" == v* ]]; then
        RELEASE_TAG="$configured"
    else
        RELEASE_TAG="v${configured}"
    fi
}

install_binary() {
    local arch asset temporary checksum_file expected
    case "$(uname -m)" in
        x86_64|amd64) arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
        *) fail "不支持的 CPU 架构：$(uname -m)" ;;
    esac
    asset="open-ai-canvas-host-updater-linux-${arch}"
    temporary="$(mktemp)"
    checksum_file="$(mktemp)"
    register_temp "$temporary"
    register_temp "$checksum_file"
    curl -fsSL "https://github.com/${REPOSITORY}/releases/download/${RELEASE_TAG}/${asset}" -o "$temporary"
    curl -fsSL "https://github.com/${REPOSITORY}/releases/download/${RELEASE_TAG}/SHA256SUMS" -o "$checksum_file"
    expected="$(TARGET_ASSET="$asset" awk 'BEGIN { asset=ENVIRON["TARGET_ASSET"] } { name=$2; sub(/^\*/, "", name); if (name == asset) { print $1; exit } }' "$checksum_file")"
    [[ "$expected" =~ ^[a-f0-9]{64}$ ]] || fail "Release 校验清单缺少 ${asset}"
    printf '%s  %s\n' "$expected" "$temporary" | sha256sum -c - >/dev/null || fail "Host Updater SHA-256 校验失败"
    install -m 0755 "$temporary" "$UPDATER_BIN"
    rm -f "$temporary" "$checksum_file"
}

upsert_env_file() {
    local target="$1" key="$2" value="$3" tmp dir
    dir="$(dirname "$target")"
    tmp="$(mktemp "${dir}/.$(basename "$target").XXXXXX")"
    register_temp "$tmp"
    if [[ -f "$target" ]]; then
        SET_ENV_KEY="$key" SET_ENV_VALUE="$value" awk '
            BEGIN { key=ENVIRON["SET_ENV_KEY"]; value=ENVIRON["SET_ENV_VALUE"]; done=0 }
            index($0, key "=") == 1 { print key "=" value; done=1; next }
            { print }
            END { if (!done) print key "=" value }
        ' "$target" > "$tmp"
        if ! chmod --reference="$target" "$tmp" 2>/dev/null; then
            chmod 600 "$tmp"
        fi
    else
        printf '%s=%s\n' "$key" "$value" > "$tmp"
        chmod 600 "$tmp"
    fi
    mv "$tmp" "$target"
}

upsert_env_value() {
    upsert_env_file "${INSTALL_DIR}/.env" "$1" "$2"
}

ensure_token() {
    local token
    token="$(sed -n 's/^CANVAS_UPDATER_TOKEN=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    if [[ -z "$token" ]]; then
        token="$(openssl rand -hex 32)"
        upsert_env_value CANVAS_UPDATER_TOKEN "$token"
    fi
    [[ ${#token} -ge 32 ]] || fail "CANVAS_UPDATER_TOKEN 长度不足"
    if [[ -z "$SOCKET_GID" ]]; then
        SOCKET_GID="$(sed -n 's/^CANVAS_UPDATER_SOCKET_GID=//p' "${INSTALL_DIR}/.env" | tail -n 1)"
    fi
    if [[ -z "$SOCKET_GID" ]]; then
        SOCKET_GID="65500"
    fi
    [[ "$SOCKET_GID" =~ ^[0-9]+$ ]] || fail "HOST_UPDATER_SOCKET_GID 必须是非负整数"
    [[ "$SOCKET_MODE" =~ ^0?[0-7]{3}$ ]] || fail "HOST_UPDATER_SOCKET_MODE 必须是八进制权限（例如 0660）"
    upsert_env_value CANVAS_UPDATER_SOCKET_GID "$SOCKET_GID"
    upsert_env_value CANVAS_UPDATER_SOCKET_DIR "$SOCKET_DIR"
    umask 077
    if [[ ! -f "$UPDATER_ENV" ]]; then
        install -m 0600 /dev/null "$UPDATER_ENV"
    fi
    upsert_env_file "$UPDATER_ENV" CANVAS_UPDATER_TOKEN "$token"
    upsert_env_file "$UPDATER_ENV" CANVAS_UPDATER_INSTALL_DIR "$INSTALL_DIR"
    upsert_env_file "$UPDATER_ENV" CANVAS_UPDATER_BACKUP_DIR "${INSTALL_DIR}/backups"
    upsert_env_file "$UPDATER_ENV" CANVAS_UPDATER_SOCKET "${SOCKET_DIR}/updater.sock"
    upsert_env_file "$UPDATER_ENV" HOST_UPDATER_SOCKET_MODE "$SOCKET_MODE"
    upsert_env_file "$UPDATER_ENV" HOST_UPDATER_SOCKET_GID "$SOCKET_GID"
    upsert_env_file "$UPDATER_ENV" DOCKER_CONFIG "$UPDATER_DOCKER_CONFIG"
    chmod 0600 "$UPDATER_ENV"
}

sync_docker_credentials() {
    install -d -m 0700 /var/lib/open-ai-canvas-updater "$UPDATER_DOCKER_CONFIG"
    # ProtectHome=true hides /root inside the updater unit; sync root's GHCR Docker auth
    # into the updater state directory so manifest inspect and compose pull remain authenticated.
    if [[ -f /root/.docker/config.json ]]; then
        if [[ ! -f "${UPDATER_DOCKER_CONFIG}/config.json" || /root/.docker/config.json -nt "${UPDATER_DOCKER_CONFIG}/config.json" ]]; then
            install -m 0600 /root/.docker/config.json "${UPDATER_DOCKER_CONFIG}/config.json"
        fi
    fi
}

install_service() {
    local temporary_service runtime_dir=""
    install -d -m 0750 "$SOCKET_DIR"
    chown "0:${SOCKET_GID}" "$SOCKET_DIR"
    install -d -m 0700 /var/lib/open-ai-canvas-updater "$UPDATER_DOCKER_CONFIG" "${INSTALL_DIR}/backups"
    sync_docker_credentials
    if [[ "$SOCKET_DIR" == /run/* ]]; then
        runtime_dir="${SOCKET_DIR#/run/}"
    fi
    temporary_service="$(mktemp)"
    register_temp "$temporary_service"
    printf '%s\n' \
        '[Unit]' \
        'Description=Open AI Canvas Host Updater' \
        'After=docker.service network-online.target' \
        'Requires=docker.service' \
        'Wants=network-online.target' \
        '' \
        '[Service]' \
        'Type=simple' \
        "EnvironmentFile=${UPDATER_ENV}" \
        "ExecStart=${UPDATER_BIN}" \
        'Restart=on-failure' \
        'RestartSec=5s' \
        'NoNewPrivileges=true' \
        'PrivateTmp=true' \
        'ProtectHome=true' \
        'ProtectSystem=full' > "$temporary_service"
    if [[ -n "$runtime_dir" ]]; then
        printf '%s\n' \
            "RuntimeDirectory=${runtime_dir}" \
            'RuntimeDirectoryMode=0750' \
            'RuntimeDirectoryPreserve=yes' >> "$temporary_service"
    fi
    printf '%s\n' \
        "ReadWritePaths=${INSTALL_DIR} /var/lib/open-ai-canvas-updater -${SOCKET_DIR} /usr/local/bin" \
        '' \
        '[Install]' \
        'WantedBy=multi-user.target' >> "$temporary_service"
    install -m 0644 "$temporary_service" "$UPDATER_SERVICE"
    rm -f "$temporary_service"
    systemctl daemon-reload
    systemctl enable open-ai-canvas-updater.service
    systemctl restart open-ai-canvas-updater.service
}

main() {
    require_root
    read_image_tag
    install_binary
    ensure_token
    install_service
    printf 'Host Updater 已安装，Socket：%s/updater.sock\n' "$SOCKET_DIR"
    printf '请重建 backend 容器，使 Token 与 Socket 挂载生效。\n'
}

main "$@"
