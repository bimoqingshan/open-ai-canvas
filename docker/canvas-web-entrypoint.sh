#!/bin/sh
set -eu

release_dir=${CANVAS_WEB_RELEASE_DIR:-/opt/canvas-release}
html_dir=${CANVAS_WEB_HTML_DIR:-/usr/share/nginx/html}
content_dir=${CANVAS_INSPIRATION_BUNDLE_DIR:-/opt/canvas-inspiration-content}

# 兼容从旧 root 镜像升级：若当前以 root 启动且存在 su-exec，先将存量挂载卷与运行时目录属主统一迁移到 nginx，
# 再立刻降权重新执行本脚本，确保发布逻辑与 nginx 进程均以零特权非 root 运行。
if [ "$(id -u)" -eq 0 ] && command -v su-exec >/dev/null 2>&1; then
    mkdir -p "$html_dir" /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx
    for dir in "$html_dir" /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx; do
        find "$dir" ! -type l \( ! -user nginx -o ! -group nginx \) -exec chown nginx:nginx {} + 2>/dev/null || chown -R nginx:nginx "$dir"
    done
    exec su-exec nginx:nginx "$0" "$@"
fi
case "${1:-}" in
    install-inspirations) test "$#" -eq 2 || { echo 'Expected install-inspirations <sha256> and ZIP on stdin' >&2; exit 1; }; exec canvas-inspiration-store install "$html_dir" "$2";;
    rollback-inspirations) test "$#" -eq 1 || { echo 'Expected rollback-inspirations' >&2; exit 1; }; exec canvas-inspiration-store rollback "$html_dir";;
    '') ;;
    *) echo "Unknown web command: $1" >&2; exit 1;;
esac
retention_days=${CANVAS_WEB_ASSET_RETENTION_DAYS:-7}
case "$retention_days" in ''|*[!0-9]*|0) echo 'Invalid asset retention days' >&2; exit 1;; esac
lock_timeout=${CANVAS_WEB_LOCK_TIMEOUT_SECONDS:-60}
case "$lock_timeout" in ''|*[!0-9]*|0) echo 'Invalid publication lock timeout' >&2; exit 1;; esac
test -s "$release_dir/index.html"

mkdir -p "$html_dir"
read -r content_digest _ < "$content_dir/SHA256SUMS"
canvas-inspiration-store baseline "$html_dir" "$content_digest" "$content_dir/inspiration-content-v1.zip"
# One writer per volume; do not serve a partial publication after a copy error.
# Use kernel-managed flock so SIGKILL/OOM automatically releases the lock.
command -v flock >/dev/null 2>&1 || { echo 'flock is required for publication locking' >&2; exit 1; }
lock="$html_dir/.canvas-publish.lock"
lock_open=0
stage=''
cleanup() {
    test -z "$stage" || rm -rf "$stage"
    stage=''
    if test "$lock_open" -eq 1; then
        lock_open=0
        exec 9>&-
    fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
exec 9>"$lock"
lock_open=1
wait_seconds=0
# BusyBox flock (Alpine) supports -n but not -w; poll portably up to lock_timeout seconds.
while ! flock -n 9; do
    wait_seconds=$((wait_seconds + 1))
    if test "$wait_seconds" -ge "$lock_timeout"; then
        echo 'Another publication is active; timed out waiting for publication lock' >&2
        exit 1
    fi
    sleep 1
done
# Prune stale staging directories (and legacy dir lock) left behind by a prior crash.
for stale_stage in "$html_dir"/.canvas-stage.*; do
    test -d "$stale_stage" || continue
    rm -rf "$stale_stage"
done
test ! -d "$html_dir/.canvas-publish-lock" || rmdir "$html_dir/.canvas-publish-lock" 2>/dev/null || true
stage=$(mktemp -d "$html_dir/.canvas-stage.XXXXXX")
cp -R "$release_dir/." "$stage/"
test -d "$stage/assets"
(cd "$stage" && find assets -type f | LC_ALL=C sort) > "$stage/.canvas-assets"

# Publish complete files by rename on the same filesystem. HTML is switched last.
find "$stage" -type f ! -path "$stage/index.html" ! -path "$stage/.canvas-assets" | while IFS= read -r file; do
    relative=${file#"$stage/"}
    mkdir -p "$html_dir/$(dirname "$relative")"
    if test -f "$html_dir/$relative" && cmp -s "$file" "$html_dir/$relative"; then
        touch "$html_dir/$relative"
    else
        mv -f "$file" "$html_dir/$relative"
        touch "$html_dir/$relative"
    fi
done
if test -f "$html_dir/.canvas-assets-current" && ! cmp -s "$stage/.canvas-assets" "$html_dir/.canvas-assets-current"; then
    cp "$html_dir/.canvas-assets-current" "$html_dir/.canvas-assets-previous"
fi
mv -f "$stage/index.html" "$html_dir/index.html"
mv -f "$stage/.canvas-assets" "$html_dir/.canvas-assets-current"

# Retain current + previous builds unconditionally, and older chunks for 7 days.
# Only prune hashed assets, never application data or non-asset public files.
find "$html_dir/assets" -type f -mtime +"$retention_days" | while IFS= read -r file; do
    relative=${file#"$html_dir/"}
    if grep -Fxq "$relative" "$html_dir/.canvas-assets-current" || { test -f "$html_dir/.canvas-assets-previous" && grep -Fxq "$relative" "$html_dir/.canvas-assets-previous"; }; then
        continue
    fi
    rm -f "$file"
done
cleanup
trap - EXIT HUP INT TERM

render_trusted_proxies() {
    runtime_dir=${CANVAS_NGINX_RUNTIME_DIR:-/etc/nginx/canvas-runtime}
    realip_file="$runtime_dir/trusted-proxies-realip.inc"
    geo_file="$runtime_dir/trusted-proxies-geo.inc"
    if test ! -d "$runtime_dir" || test ! -w "$runtime_dir"; then
        if test -n "${CANVAS_TRUSTED_PROXY_CIDRS:-}"; then
            echo "Cannot write trusted proxy config to $runtime_dir" >&2
            exit 1
        fi
        return 0
    fi
    realip_tmp=$(mktemp "$runtime_dir/.trusted-realip.XXXXXX")
    geo_tmp=$(mktemp "$runtime_dir/.trusted-geo.XXXXXX")
    raw_cidrs=$(printf '%s' "${CANVAS_TRUSTED_PROXY_CIDRS:-}" | tr ',;\t\r\n' '     ')
    set -f
    for entry in $raw_cidrs; do
        case "$entry" in
            ''|*[!0-9a-fA-F.:/]*)
                set +f
                rm -f "$realip_tmp" "$geo_tmp"
                echo "Invalid CIDR/IP in CANVAS_TRUSTED_PROXY_CIDRS: $entry" >&2
                exit 1
                ;;
            127.0.0.1|127.0.0.1/32|::1|::1/128)
                continue
                ;;
        esac
        printf 'set_real_ip_from %s;\n' "$entry" >> "$realip_tmp"
        case "$entry" in
            */*) printf '%s 1;\n' "$entry" >> "$geo_tmp" ;;
            *:*) printf '%s/128 1;\n' "$entry" >> "$geo_tmp" ;;
            *)   printf '%s/32 1;\n' "$entry" >> "$geo_tmp" ;;
        esac
    done
    set +f
    chmod 644 "$realip_tmp" "$geo_tmp"
    mv -f "$realip_tmp" "$realip_file"
    mv -f "$geo_tmp" "$geo_file"
}

render_trusted_proxies

exec nginx -g 'daemon off;'
