# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS inspiration-installer
ARG TARGETOS
ARG TARGETARCH
COPY docker/inspiration-release/main.go docker/inspiration-release/update.go /src/
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/canvas-inspiration-store /src/main.go /src/update.go

# 构建 Vite 前端产物。
FROM --platform=$BUILDPLATFORM oven/bun:1.3.9 AS web-build

WORKDIR /app/web
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache bun install --frozen-lockfile --cache-dir=/root/.bun/install/cache
COPY web/inspiration-content.lock.json ./
COPY web/bootstrap ./bootstrap
COPY web/scripts/inspiration-content.mjs ./scripts/inspiration-content.mjs
RUN bun scripts/inspiration-content.mjs prepare --package /opt/canvas-inspiration-content/inspiration-content-v1.zip \
    && cd /opt/canvas-inspiration-content && sha256sum inspiration-content-v1.zip > SHA256SUMS
COPY VERSION /app/VERSION
COPY CHANGELOG.md /app/CHANGELOG.md
COPY README.md /app/README.md
COPY assets/user-* /app/assets/
COPY web ./
COPY backend/internal/ecommerceagent/platform_knowledge.json /app/backend/internal/ecommerceagent/platform_knowledge.json
COPY backend/internal/app/appearance_theme_packs.json /app/backend/internal/app/appearance_theme_packs.json
COPY backend/internal/app/agent_workspace_pages.json /app/backend/internal/app/agent_workspace_pages.json
COPY backend/internal/app/video_model_presets.json /app/backend/internal/app/video_model_presets.json
ARG VITE_TLDRAW_LICENSE_KEY
ARG BUILD_VERSION
ARG BUILD_COMMIT=unknown
ARG BUILD_TIME=unknown
# 生产镜像只构建云端工作台前端；Agent Runtime 在后端 Worker 中运行。
RUN CANVAS_PACKAGED_INSPIRATIONS=1 \
    VITE_TLDRAW_LICENSE_KEY="${VITE_TLDRAW_LICENSE_KEY}" \
    CANVAS_BUILD_VERSION="${BUILD_VERSION}" \
    CANVAS_BUILD_COMMIT="${BUILD_COMMIT}" \
    CANVAS_BUILD_TIME="${BUILD_TIME}" \
    bun --bun ./node_modules/vite/bin/vite.js build

# 运行镜像：nginx 托管静态前端，并在 Compose 中把 /api 转发到后端服务。
FROM nginx:1.27.5-alpine

ARG INSPIRATION_CONTENT_REPOSITORY=ddcat-ai/open-ai-canvas
RUN printf '%s\n' "$INSPIRATION_CONTENT_REPOSITORY" > /opt/canvas-inspiration-repository
COPY --from=web-build /app/web/dist /opt/canvas-release
RUN find /opt/canvas-release -type f \( -name '*.wasm' -o -name '*.js' -o -name '*.css' -o -name '*.svg' -o -name '*.json' -o -name '*.md' \) -size +1024c -print0 \
        | xargs -0 -r -n 1 -P "$(nproc)" sh -c 'gzip -9 -c "$1" > "$1.gz"' _ \
    && (cd /opt/canvas-release && find . -type f ! -name '.canvas-release-id' ! -name '.canvas-release-manifest' -print0 | xargs -0 -r sha256sum | LC_ALL=C sort -k2 > /opt/canvas-release/.canvas-release-manifest && sha256sum /opt/canvas-release/.canvas-release-manifest | awk '{print $1}' > /opt/canvas-release/.canvas-release-id)
COPY --from=web-build /opt/canvas-inspiration-content /opt/canvas-inspiration-content
COPY --from=inspiration-installer /out/canvas-inspiration-store /usr/local/bin/canvas-inspiration-store
COPY --chmod=755 docker/canvas-web-entrypoint.sh /usr/local/bin/canvas-web-entrypoint
COPY --chmod=755 docker/canvas-inspiration-update.sh /usr/local/bin/canvas-inspiration-update
COPY nginx.conf /etc/nginx/conf.d/default.conf

RUN apk add --no-cache su-exec \
    && sed -i -E 's,pid[[:space:]]+/[^;]+;,pid /tmp/nginx.pid;,' /etc/nginx/nginx.conf \
    && sed -i -E 's,worker_processes[[:space:]]+[^;]+;,worker_processes 2;,' /etc/nginx/nginx.conf \
    && (grep -q '^worker_rlimit_nofile' /etc/nginx/nginx.conf || sed -i '1i worker_rlimit_nofile 8192;' /etc/nginx/nginx.conf) \
    && sed -i -E 's,worker_connections[[:space:]]+[0-9]+;,worker_connections 4096;,' /etc/nginx/nginx.conf \
    && grep -q 'text/markdown' /etc/nginx/mime.types || sed -i -E 's,^[[:space:]]*text/plain[[:space:]]+txt;,    text/plain                                       txt;\n    text/markdown                                    md;,' /etc/nginx/mime.types \
    && mkdir -p /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx /usr/share/nginx/html \
    && touch /etc/nginx/canvas-runtime/trusted-proxies-realip.inc /etc/nginx/canvas-runtime/trusted-proxies-geo.inc \
    && chown -R nginx:nginx /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx /usr/share/nginx/html

# 入口先以 nginx:nginx 完成静态资源发布与配置生成，再由 nginx master 按 user nginx; 派生无特权 worker（保留 master 打开容器 stdout/stderr 日志所需能力）。
ENTRYPOINT ["/usr/local/bin/canvas-web-entrypoint"]

EXPOSE 3000
HEALTHCHECK --interval=30s --timeout=3s --start-period=60s --retries=3 CMD wget -qO- http://127.0.0.1:3000/healthz >/dev/null || exit 1
