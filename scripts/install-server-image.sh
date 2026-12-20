#!/usr/bin/env bash

set -Eeuo pipefail

TEMP_FILES=()
STAGED_COMPOSE_FILE=""
STAGED_CHECKSUM_FILE=""
STAGED_UPDATER_INSTALLER=""

cleanup() {
    local file
    for file in "${TEMP_FILES[@]:-}"; do
        [[ -n "$file" ]] && rm -f "$file"
    done
    if [[ -n "$STAGED_COMPOSE_FILE" ]]; then
        rm -f "$STAGED_COMPOSE_FILE"
    fi
    if [[ -n "$STAGED_CHECKSUM_FILE" ]]; then
        rm -f "$STAGED_CHECKSUM_FILE"
    fi
    if [[ -n "$STAGED_UPDATER_INSTALLER" ]]; then
        rm -f "$STAGED_UPDATER_INSTALLER"
    fi
}
trap cleanup EXIT

REPOSITORY="${REPOSITORY:-ddcat-ai/open-ai-canvas}"
REPOSITORY_REF="${REPOSITORY_REF:-}"
INSTALL_DIR="${INSTALL_DIR:-/opt/open-ai-canvas}"
CANVAS_HTTP_PORT="${CANVAS_HTTP_PORT:-3000}"
REQUESTED_IMAGE_TAG="${CANVAS_IMAGE_TAG:-}"
CANVAS_IMAGE_TAG="${REQUESTED_IMAGE_TAG#v}"
IMAGE_REPOSITORY="${IMAGE_REPOSITORY:-ghcr.io/ddcat-ai/open-ai-canvas}"
CANVAS_BACKEND_IMAGE=""
CANVAS_WEB_IMAGE=""
CANVAS_YINGCE_AGENT_IMAGE=""
COMPOSE_FILE="docker-compose.deploy.yml"
COMPOSE_URL="${COMPOSE_URL:-}"
CHECKSUMS_URL="${CHECKSUMS_URL:-}"
UPDATER_INSTALL_URL="${UPDATER_INSTALL_URL:-}"

step() {
    printf '\n==> %s\n' "$1"
}

fail() {
    printf '\n安装失败：%s\n' "$1" >&2
    exit 1
}

require_root() {
    if [[ "${EUID}" -ne 0 ]]; then
        fail "请使用 README 中带 sudo 的一键安装命令"
    fi
    [[ "$(uname -s)" == "Linux" ]] || fail "一键部署脚本仅支持 Linux 服务器"
    [[ "$CANVAS_HTTP_PORT" =~ ^[0-9]+$ ]] || fail "CANVAS_HTTP_PORT 必须是 1 到 65535 的数字"
    ((CANVAS_HTTP_PORT >= 1 && CANVAS_HTTP_PORT <= 65535)) || fail "CANVAS_HTTP_PORT 必须是 1 到 65535 的数字"
    if [[ -n "$CANVAS_IMAGE_TAG" ]]; then
        [[ "$CANVAS_IMAGE_TAG" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || fail "CANVAS_IMAGE_TAG 不是有效的 Docker 镜像标签"
        [[ "$CANVAS_IMAGE_TAG" != "latest" ]] || fail "生产部署必须固定到具体 Release，不能使用 latest"
    fi
}

install_packages() {
    local packages=(ca-certificates curl openssl)

    if command -v apt-get >/dev/null 2>&1; then
        apt-get update
        DEBIAN_FRONTEND=noninteractive apt-get install -y "${packages[@]}"
    elif command -v dnf >/dev/null 2>&1; then
        dnf install -y "${packages[@]}"
    elif command -v yum >/dev/null 2>&1; then
        yum install -y "${packages[@]}"
    else
        fail "暂不支持当前 Linux 发行版，请先手动安装 Docker、curl 和 OpenSSL"
    fi
}

install_docker() {
    if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
        return
    fi

    step "安装 Docker 和 Docker Compose"
    local installer
    installer="$(mktemp)"
    TEMP_FILES+=("$installer")
    curl -fsSL https://get.docker.com -o "$installer"
    sh "$installer"
    rm -f "$installer"

    if command -v systemctl >/dev/null 2>&1; then
        systemctl enable --now docker
    elif command -v service >/dev/null 2>&1; then
        service docker start
    fi

    docker compose version >/dev/null 2>&1 || fail "Docker Compose 安装失败"
}

login_ghcr() {
    if [[ -n "${GHCR_USERNAME:-}" || -n "${GHCR_TOKEN:-}" ]]; then
        [[ -n "${GHCR_USERNAME:-}" && -n "${GHCR_TOKEN:-}" ]] || fail "GHCR_USERNAME 和 GHCR_TOKEN 必须同时配置"
        step "登录 GitHub Container Registry"
        # token 只通过 stdin 交给 Docker，避免出现在命令参数和进程列表中。
        printf '%s' "$GHCR_TOKEN" | docker login ghcr.io --username "$GHCR_USERNAME" --password-stdin
        # 同步写入独立目录供启用 ProtectHome=true 的 Host Updater 读取。
        local updater_docker_dir="${CANVAS_UPDATER_DOCKER_CONFIG:-/var/lib/open-ai-canvas-updater/docker}"
        install -d -m 0700 /var/lib/open-ai-canvas-updater "$updater_docker_dir"
        printf '%s' "$GHCR_TOKEN" | DOCKER_CONFIG="$updater_docker_dir" docker login ghcr.io --username "$GHCR_USERNAME" --password-stdin
    fi
}

prepare_environment() {
    mkdir -p "$INSTALL_DIR"
    cd "$INSTALL_DIR"

    if [[ -f .env ]]; then
        chmod 600 .env
        grep -Eq '^POSTGRES_PASSWORD=.+$' .env || fail "现有 .env 缺少 POSTGRES_PASSWORD"
        grep -Eq '^DATABASE_URL=.+$' .env || fail "现有 .env 缺少 DATABASE_URL"

        local configured_http_port
        configured_http_port="$(sed -n 's/^CANVAS_HTTP_PORT=//p' .env | tail -n 1)"
        if [[ -n "$configured_http_port" ]]; then
            [[ "$configured_http_port" =~ ^[0-9]+$ ]] || fail ".env 中的 CANVAS_HTTP_PORT 无效"
            ((configured_http_port >= 1 && configured_http_port <= 65535)) || fail ".env 中的 CANVAS_HTTP_PORT 无效"
            CANVAS_HTTP_PORT="$configured_http_port"
        else
            set_env_value .env CANVAS_HTTP_PORT "$CANVAS_HTTP_PORT"
        fi

        local configured_image_tag
        configured_image_tag="$(sed -n 's/^CANVAS_IMAGE_TAG=//p' .env | tail -n 1)"
        if [[ -n "$REQUESTED_IMAGE_TAG" ]]; then
            # Delay writing CANVAS_IMAGE_TAG until start_services pulls and verifies the new digests.
            :
        elif [[ -n "$configured_image_tag" ]]; then
            [[ "$configured_image_tag" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ && "$configured_image_tag" != "latest" ]] || fail ".env 中的 CANVAS_IMAGE_TAG 必须固定为具体 Release"
            CANVAS_IMAGE_TAG="${configured_image_tag#v}"
        else
            fail "请通过 CANVAS_IMAGE_TAG 指定具体 Release，例如 v1.5.7.1"
        fi
        CANVAS_BACKEND_IMAGE="${IMAGE_REPOSITORY}-backend:${CANVAS_IMAGE_TAG}"
        CANVAS_WEB_IMAGE="${IMAGE_REPOSITORY}-web:${CANVAS_IMAGE_TAG}"
        CANVAS_YINGCE_AGENT_IMAGE="${IMAGE_REPOSITORY}-yingce-agent:${CANVAS_IMAGE_TAG}"
        # Keep existing pinned digests in .env untouched until start_services pulls and verifies the new digests.
        local existing_redis_url
        existing_redis_url="$(sed -n 's/^REDIS_URL=//p' .env | tail -n 1)"
        if { [[ -z "$existing_redis_url" ]] || [[ "$existing_redis_url" =~ ^rediss?://redis(:[0-9]+)?(/|$) ]]; } && ! grep -Eq '^CANVAS_REDIS_PASSWORD=.{16,}$' .env; then
            set_env_value .env CANVAS_REDIS_PASSWORD "$(openssl rand -hex 32)"
        fi
        local existing_agent_token existing_updater_token
        existing_agent_token="$(sed -n 's/^YINGCE_AGENT_TOKEN=//p' .env | tail -n 1)"
        existing_updater_token="$(sed -n 's/^CANVAS_UPDATER_TOKEN=//p' .env | tail -n 1)"
        if [[ ${#existing_agent_token} -lt 32 || ( -n "$existing_updater_token" && "$existing_agent_token" == "$existing_updater_token" ) ]]; then
            set_env_value .env YINGCE_AGENT_TOKEN "$(openssl rand -hex 32)"
        fi
        return
    fi

    [[ -n "$CANVAS_IMAGE_TAG" ]] || fail "首次安装必须通过 CANVAS_IMAGE_TAG 指定具体 Release，例如 v1.5.7.1"
    [[ "$CANVAS_IMAGE_TAG" != "latest" ]] || fail "生产部署必须固定到具体 Release，不能使用 latest"

    step "生成 PostgreSQL / Redis 随机密码和部署配置"
    local database_password redis_password
    database_password="$(openssl rand -hex 32)"
    redis_password="$(openssl rand -hex 32)"
    CANVAS_BACKEND_IMAGE="${IMAGE_REPOSITORY}-backend:${CANVAS_IMAGE_TAG}"
    CANVAS_WEB_IMAGE="${IMAGE_REPOSITORY}-web:${CANVAS_IMAGE_TAG}"
    CANVAS_YINGCE_AGENT_IMAGE="${IMAGE_REPOSITORY}-yingce-agent:${CANVAS_IMAGE_TAG}"
    local bind_host trusted_proxies
    bind_host="${CANVAS_BIND_HOST:-0.0.0.0}"
    trusted_proxies="${CANVAS_TRUSTED_PROXY_CIDRS:-}"
    if [[ "$bind_host" == "127.0.0.1" && -z "$trusted_proxies" ]]; then
        trusted_proxies="172.16.0.0/12,10.0.0.0/8,192.168.0.0/16"
    fi
    (
        umask 077
        cat >.env <<EOF
POSTGRES_DB=open_ai_canvas
POSTGRES_USER=open_ai_canvas
POSTGRES_PASSWORD=${database_password}
DATABASE_URL=postgresql://open_ai_canvas:${database_password}@postgres:5432/open_ai_canvas?sslmode=disable
CANVAS_REDIS_PASSWORD=${redis_password}
CANVAS_BIND_HOST=${bind_host}
CANVAS_HTTP_PORT=${CANVAS_HTTP_PORT}
CANVAS_TRUSTED_PROXY_CIDRS=${trusted_proxies}
CANVAS_IMAGE_TAG=${CANVAS_IMAGE_TAG}
CANVAS_BACKEND_IMAGE=${IMAGE_REPOSITORY}-backend:${CANVAS_IMAGE_TAG}
CANVAS_WEB_IMAGE=${IMAGE_REPOSITORY}-web:${CANVAS_IMAGE_TAG}
CANVAS_YINGCE_AGENT_IMAGE=${IMAGE_REPOSITORY}-yingce-agent:${CANVAS_IMAGE_TAG}
YINGCE_AGENT_TOKEN=$(openssl rand -hex 32)
CANVAS_REGISTRATION_ENABLED=false
CANVAS_ALLOW_PRIVATE_UPSTREAMS=false
CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS=
CANVAS_CORS_ORIGINS=
EOF
    )
    chmod 600 .env
}

set_env_value() {
    local path="$1"
    local key="$2"
    local value="$3"
    local temporary
    temporary="$(mktemp "${path}.XXXXXX")"
    TEMP_FILES+=("$temporary")
    SET_ENV_KEY="$key" SET_ENV_VALUE="$value" awk '
        BEGIN { key=ENVIRON["SET_ENV_KEY"]; value=ENVIRON["SET_ENV_VALUE"]; updated=0 }
        index($0, key "=") == 1 { print key "=" value; updated=1; next }
        { print }
        END { if (!updated) print key "=" value }
    ' "$path" > "$temporary"
    chmod 600 "$temporary"
    mv "$temporary" "$path"
}

resolve_release_urls() {
    local release_tag="v${CANVAS_IMAGE_TAG#v}"
    REPOSITORY_REF="${REPOSITORY_REF:-$release_tag}"
    COMPOSE_URL="${COMPOSE_URL:-https://raw.githubusercontent.com/${REPOSITORY}/${REPOSITORY_REF}/${COMPOSE_FILE}}"
    CHECKSUMS_URL="${CHECKSUMS_URL:-https://github.com/${REPOSITORY}/releases/download/${release_tag}/SHA256SUMS}"
    UPDATER_INSTALL_URL="${UPDATER_INSTALL_URL:-https://raw.githubusercontent.com/${REPOSITORY}/${REPOSITORY_REF}/scripts/install-host-updater.sh}"
}

download_compose() {
    step "下载并校验 GHCR 镜像部署配置"
    command -v sha256sum >/dev/null 2>&1 || fail "缺少 sha256sum"
    STAGED_COMPOSE_FILE="$(mktemp "${INSTALL_DIR}/.docker-compose.deploy.XXXXXX")"
    STAGED_CHECKSUM_FILE="$(mktemp)"
    curl -fsSL "$COMPOSE_URL" -o "$STAGED_COMPOSE_FILE"
    curl -fsSL "$CHECKSUMS_URL" -o "$STAGED_CHECKSUM_FILE"
    local expected
    expected="$(TARGET_ASSET="$COMPOSE_FILE" awk 'BEGIN { asset=ENVIRON["TARGET_ASSET"] } { name=$2; sub(/^\*/, "", name); if (name == asset) { print $1; exit } }' "$STAGED_CHECKSUM_FILE")"
    [[ "$expected" =~ ^[a-f0-9]{64}$ ]] || fail "Release 校验清单缺少 ${COMPOSE_FILE}"
    printf '%s  %s\n' "$expected" "$STAGED_COMPOSE_FILE" | sha256sum -c - >/dev/null || fail "${COMPOSE_FILE} SHA-256 校验失败"
}

install_host_updater() {
    step "安装宿主机在线更新服务"
    STAGED_UPDATER_INSTALLER="$(mktemp)"
    curl -fsSL "$UPDATER_INSTALL_URL" -o "$STAGED_UPDATER_INSTALLER"
    local expected=""
    if [[ -n "$STAGED_CHECKSUM_FILE" && -f "$STAGED_CHECKSUM_FILE" ]]; then
        expected="$(awk '{ name=$2; sub(/^\*/, "", name); if (name == "install-host-updater.sh" || name == "scripts/install-host-updater.sh") { print $1; exit } }' "$STAGED_CHECKSUM_FILE")"
    fi
    if [[ -n "$expected" ]]; then
        [[ "$expected" =~ ^[a-f0-9]{64}$ ]] || fail "Release 校验清单中的 install-host-updater.sh 校验值无效"
        printf '%s  %s\n' "$expected" "$STAGED_UPDATER_INSTALLER" | sha256sum -c - >/dev/null || fail "install-host-updater.sh SHA-256 校验失败"
    elif [[ "${ALLOW_UNVERIFIED_UPDATER_INSTALL:-0}" != "1" ]]; then
        fail "Release 校验清单缺少 install-host-updater.sh 校验值；如确需继续请显式设置 ALLOW_UNVERIFIED_UPDATER_INSTALL=1"
    fi
    INSTALL_DIR="$INSTALL_DIR" bash "$STAGED_UPDATER_INSTALLER"
    rm -f "$STAGED_UPDATER_INSTALLER"
    STAGED_UPDATER_INSTALLER=""
    if [[ -n "$STAGED_CHECKSUM_FILE" ]]; then
        rm -f "$STAGED_CHECKSUM_FILE"
        STAGED_CHECKSUM_FILE=""
    fi

    step "重建 backend 以启用在线更新"
    docker compose --env-file .env -f "$COMPOSE_FILE" up -d --no-deps --force-recreate --wait --wait-timeout 600 backend
}

start_services() {
    step "拉取并启动 GHCR 网页与后端镜像"
    if ! CANVAS_BACKEND_IMAGE="$CANVAS_BACKEND_IMAGE" CANVAS_WEB_IMAGE="$CANVAS_WEB_IMAGE" CANVAS_YINGCE_AGENT_IMAGE="$CANVAS_YINGCE_AGENT_IMAGE" docker compose --env-file .env -f "$STAGED_COMPOSE_FILE" pull; then
        fail "GHCR 镜像拉取失败；如果容器包尚未公开，请通过 GHCR_USERNAME 和 GHCR_TOKEN 登录后重试"
    fi
    local backend_digest web_digest agent_digest
    backend_digest="$(docker image inspect "$CANVAS_BACKEND_IMAGE" --format '{{range .RepoDigests}}{{println .}}{{end}}' | awk -v repository="${IMAGE_REPOSITORY}-backend" '$0 ~ "^" repository "@sha256:" { print; exit }')"
    web_digest="$(docker image inspect "$CANVAS_WEB_IMAGE" --format '{{range .RepoDigests}}{{println .}}{{end}}' | awk -v repository="${IMAGE_REPOSITORY}-web" '$0 ~ "^" repository "@sha256:" { print; exit }')"
    agent_digest="$(docker image inspect "$CANVAS_YINGCE_AGENT_IMAGE" --format '{{range .RepoDigests}}{{println .}}{{end}}' | awk -v repository="${IMAGE_REPOSITORY}-yingce-agent" '$0 ~ "^" repository "@sha256:" { print; exit }')"
    [[ "$backend_digest" =~ ^${IMAGE_REPOSITORY//\//\/}-backend@sha256:[a-f0-9]{64}$ ]] || fail "后端镜像未返回可验证的仓库 digest"
    [[ "$web_digest" =~ ^${IMAGE_REPOSITORY//\//\/}-web@sha256:[a-f0-9]{64}$ ]] || fail "Web 镜像未返回可验证的仓库 digest"
    [[ "$agent_digest" =~ ^${IMAGE_REPOSITORY//\//\/}-yingce-agent@sha256:[a-f0-9]{64}$ ]] || fail "Agent 镜像未返回可验证的仓库 digest"
    mv "$STAGED_COMPOSE_FILE" "$COMPOSE_FILE"
    STAGED_COMPOSE_FILE=""
    set_env_value .env CANVAS_IMAGE_TAG "$CANVAS_IMAGE_TAG"
    set_env_value .env CANVAS_BACKEND_IMAGE "$backend_digest"
    set_env_value .env CANVAS_WEB_IMAGE "$web_digest"
    set_env_value .env CANVAS_YINGCE_AGENT_IMAGE "$agent_digest"
    docker compose --env-file .env -f "$COMPOSE_FILE" up -d --remove-orphans --wait --wait-timeout 600
}

print_result() {
    local local_ip configured_bind_host
    configured_bind_host="$(sed -n 's/^CANVAS_BIND_HOST=//p' .env 2>/dev/null | tail -n 1)"
    if [[ "$configured_bind_host" == "127.0.0.1" ]]; then
        local_ip="127.0.0.1"
    else
        local_ip="$(hostname -I 2>/dev/null | awk '{print $1}')"
        [[ -n "$local_ip" ]] || local_ip="服务器IP"
    fi

    printf '\n部署完成。\n'
    printf '访问地址：http://%s:%s\n' "$local_ip" "$CANVAS_HTTP_PORT"
    printf '安装目录：%s\n' "$INSTALL_DIR"
    printf '查看状态：cd %q && docker compose --env-file .env -f %s ps\n' "$INSTALL_DIR" "$COMPOSE_FILE"
    printf '\n首次打开后注册的第一个账号会自动成为管理员。公网长期使用前请配置 HTTPS。\n'
}

main() {
    require_root
    step "安装服务器基础工具"
    install_packages
    install_docker
    login_ghcr
    prepare_environment
    resolve_release_urls
    download_compose
    start_services
    install_host_updater
    print_result
}

main "$@"
