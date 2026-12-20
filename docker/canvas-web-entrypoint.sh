#!/bin/sh
set -eu

release_dir=${CANVAS_WEB_RELEASE_DIR:-/opt/canvas-release}
html_dir=${CANVAS_WEB_HTML_DIR:-/usr/share/nginx/html}
content_dir=${CANVAS_INSPIRATION_BUNDLE_DIR:-/opt/canvas-inspiration-content}
release_dir=${release_dir%/}
[ -n "$release_dir" ] || release_dir=/
html_dir=${html_dir%/}
[ -n "$html_dir" ] || html_dir=/

prepare_only=0
if [ "$(id -u)" -eq 0 ] && command -v su-exec >/dev/null 2>&1; then
    mkdir -p "$html_dir" /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx
    for dir in "$html_dir" /etc/nginx/canvas-runtime /var/cache/nginx /var/log/nginx; do
        dir_owner=$(stat -c '%U:%G' "$dir" 2>/dev/null || echo "")
        if [ "$dir_owner" != "nginx:nginx" ] || { [ "$dir" = "$html_dir" ] && { { [ -f "$html_dir/.canvas-release-id" ] && [ "$(stat -c '%U:%G' "$html_dir/.canvas-release-id" 2>/dev/null || echo "")" != "nginx:nginx" ]; } || { [ -d "$html_dir/.canvas-inspirations" ] && [ "$(stat -c '%U:%G' "$html_dir/.canvas-inspirations" 2>/dev/null || echo "")" != "nginx:nginx" ]; } || { [ -d "$html_dir/assets" ] && [ "$(stat -c '%U:%G' "$html_dir/assets" 2>/dev/null || echo "")" != "nginx:nginx" ]; }; }; }; then
            find "$dir" ! -type l \( ! -user nginx -o ! -group nginx \) -exec chown nginx:nginx {} + 2>/dev/null || chown -R nginx:nginx "$dir"
        fi
    done
    case "${1:-}" in
        install-inspirations|rollback-inspirations)
            exec su-exec nginx:nginx "$0" "$@"
            ;;
        '')
            # 资源发布、灵感基线与反代配置均降权为 nginx:nginx 执行；
            # 随后 nginx master 以最小权限打开 /dev/stdout、/dev/stderr 日志并按 user nginx; 派生无特权 worker。
            su-exec nginx:nginx "$0" --prepare-only
            nginx_workers=${CANVAS_NGINX_WORKERS:-2}
            case "$nginx_workers" in
                ''|*[!0-9]*|0) echo 'Invalid CANVAS_NGINX_WORKERS' >&2; exit 1 ;;
            esac
            if [ "$nginx_workers" -gt 16 ]; then
                echo 'CANVAS_NGINX_WORKERS must be <= 16' >&2
                exit 1
            fi
            if [ -w /etc/nginx/nginx.conf ]; then
                sed -i -E "s,worker_processes[[:space:]]+[^;]+;,worker_processes ${nginx_workers};," /etc/nginx/nginx.conf
            fi
            exec nginx -g 'daemon off;'
            ;;
        *)
            echo "Unknown web command: $1" >&2
            exit 1
            ;;
    esac
fi
case "${1:-}" in
    install-inspirations) test "$#" -eq 2 || { echo 'Expected install-inspirations <sha256> and ZIP on stdin' >&2; exit 1; }; exec canvas-inspiration-store install "$html_dir" "$2";;
    rollback-inspirations) test "$#" -eq 1 || { echo 'Expected rollback-inspirations' >&2; exit 1; }; exec canvas-inspiration-store rollback "$html_dir";;
    --prepare-only) prepare_only=1;;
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

release_id_file="$release_dir/.canvas-release-id"
html_id_file="$html_dir/.canvas-release-id"
skip_publish=0
if test -s "$release_id_file" && test -s "$html_id_file" && cmp -s "$release_id_file" "$html_id_file" && test -s "$html_dir/index.html" && cmp -s "$release_dir/index.html" "$html_dir/index.html" && test -s "$html_dir/.canvas-assets-current"; then
    skip_publish=1
fi

if test "$skip_publish" -eq 0; then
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
    trap 'exit 1' HUP INT QUIT TERM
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
    # Re-check after acquiring lock in case a concurrent replica just finished publishing this exact release.
    if test -s "$release_id_file" && test -s "$html_id_file" && cmp -s "$release_id_file" "$html_id_file" && test -s "$html_dir/index.html" && cmp -s "$release_dir/index.html" "$html_dir/index.html" && test -s "$html_dir/.canvas-assets-current"; then
        skip_publish=1
    fi
    if test "$skip_publish" -eq 0; then
        # Prune stale staging directories (and legacy dir lock) left behind by a prior crash.
        for stale_stage in "$html_dir"/.canvas-stage.*; do
            test -d "$stale_stage" || continue
            rm -rf "$stale_stage"
        done
        test ! -d "$html_dir/.canvas-publish-lock" || rmdir "$html_dir/.canvas-publish-lock" 2>/dev/null || true
        stage=$(mktemp -d "$html_dir/.canvas-stage.XXXXXX")
        test -d "$release_dir/assets"
        (cd "$release_dir" && find assets -type f | LC_ALL=C sort) > "$stage/.canvas-assets"

        # Publish only new/changed files through staging. When build-time SHA-256 manifests exist,
        # diff manifests directly instead of spawning cmp -s on ~178MB of static files.
        manifest_file="$release_dir/.canvas-release-manifest"
        prev_manifest_file="$html_dir/.canvas-release-manifest"
        (cd "$release_dir" && find . -type f ! -path './index.html' ! -path './.canvas-release-id' ! -path './.canvas-release-manifest') > "$stage/.canvas-release-files"
        mkdir -p "$stage/payload"
        use_manifest=0
        if test -s "$manifest_file" && test -s "$prev_manifest_file"; then
            use_manifest=1
            (cd "$html_dir" && find . -path './.canvas-inspirations' -prune -o -type f ! -path './.canvas-stage.*' ! -path './index.html' ! -path './.canvas-release-id' ! -path './.canvas-release-manifest' -print) > "$stage/.canvas-existing-files"
            awk '
                NR==FNR { prev[$2]=$1; next }
                FILENAME==ARGV[2] { exists[$0]=1; next }
                $2 != "./index.html" && $2 != "./.canvas-release-id" && $2 != "./.canvas-release-manifest" && (prev[$2] != $1 || !exists[$2]) { print $2 }
            ' "$prev_manifest_file" "$stage/.canvas-existing-files" "$manifest_file" > "$stage/.canvas-changed-files"
            awk 'NR==FNR{curr[$2]=1; next} {if (!curr[$2] && $2 !~ /^\.\/assets\// && $2 != "./index.html" && $2 != "./.canvas-release-id" && $2 != "./.canvas-release-manifest") print $2}' "$manifest_file" "$prev_manifest_file" > "$stage/.canvas-obsolete-files"
        fi
        if test "$use_manifest" -eq 1; then
            # Fast incremental publish: copy only changed/missing files and batch-touch assets.
            if test -s "$stage/.canvas-changed-files"; then
                (cd "$release_dir" && tar -cf "$stage/payload.tar" -T "$stage/.canvas-changed-files")
                (cd "$stage/payload" && tar -xf "$stage/payload.tar")
                rm -f "$stage/payload.tar"
                last_dst_dir=''
                while IFS= read -r rel_dot; do
                    relative=${rel_dot#./}
                    staged="$stage/payload/$relative"
                    dst="$html_dir/$relative"
                    if ! test -f "$staged"; then
                        echo "missing staged web release file: $relative" >&2
                        exit 1
                    fi
                    case "$relative" in
                        */*)
                            rel_dir=${relative%/*}
                            if test "$rel_dir" != "$last_dst_dir"; then
                                mkdir -p "$html_dir/$rel_dir"
                                last_dst_dir=$rel_dir
                            fi
                            ;;
                    esac
                    mv -f "$staged" "$dst"
                done < "$stage/.canvas-changed-files"
            fi
            if test -s "$stage/.canvas-assets"; then
                (cd "$html_dir" && tr '\n' '\0' < "$stage/.canvas-assets" | xargs -0 -r touch)
            fi
            awk '{print $2}' "$prev_manifest_file" | grep '\.gz$' > "$stage/.canvas-prev-gz" || true
            if test -s "$stage/.canvas-prev-gz"; then
                awk 'NR==FNR{curr[$2]=1; next} !curr[$0]{print $0}' "$manifest_file" "$stage/.canvas-prev-gz" | while IFS= read -r old_gz; do
                    gz_path=${old_gz#./}
                    case "$gz_path" in
                        ""|*..*|.canvas-*|assets/*) continue ;;
                    esac
                    rm -f "$html_dir/$gz_path"
                done
            fi
        elif test ! -s "$prev_manifest_file" && test ! -f "$html_dir/index.html"; then
            # Fresh volume publish: stream release payload in one pass instead of thousands of cp/mv forks.
            (cd "$release_dir" && tar -cf "$stage/payload.tar" --exclude='./index.html' --exclude='./.canvas-release-id' --exclude='./.canvas-release-manifest' .)
            (cd "$html_dir" && tar -xf "$stage/payload.tar")
            rm -f "$stage/payload.tar"
            if test -s "$stage/.canvas-assets"; then
                (cd "$html_dir" && tr '\n' '\0' < "$stage/.canvas-assets" | xargs -0 -r touch)
            fi
        else
            # Fallback when upgrading from a release without SHA-256 manifest.
            : > "$stage/.canvas-fallback-copy"
            while IFS= read -r rel_dot; do
                relative=${rel_dot#./}
                src="$release_dir/$relative"
                dst="$html_dir/$relative"
                if ! (test -f "$dst" && cmp -s "$src" "$dst"); then
                    printf '%s\n' "$rel_dot" >> "$stage/.canvas-fallback-copy"
                fi
            done < "$stage/.canvas-release-files"
            if test -s "$stage/.canvas-fallback-copy"; then
                (cd "$release_dir" && tar -cf "$stage/payload.tar" -T "$stage/.canvas-fallback-copy")
                (cd "$stage/payload" && tar -xf "$stage/payload.tar")
                rm -f "$stage/payload.tar"
                last_dst_dir=''
                while IFS= read -r rel_dot; do
                    relative=${rel_dot#./}
                    staged="$stage/payload/$relative"
                    dst="$html_dir/$relative"
                    if ! test -f "$staged"; then
                        echo "missing staged web release file: $relative" >&2
                        exit 1
                    fi
                    case "$relative" in
                        */*)
                            rel_dir=${relative%/*}
                            if test "$rel_dir" != "$last_dst_dir"; then
                                mkdir -p "$html_dir/$rel_dir"
                                last_dst_dir=$rel_dir
                            fi
                            ;;
                    esac
                    mv -f "$staged" "$dst"
                done < "$stage/.canvas-fallback-copy"
            fi
            if test -s "$stage/.canvas-assets"; then
                (cd "$html_dir" && tr '\n' '\0' < "$stage/.canvas-assets" | xargs -0 -r touch)
            fi
            while IFS= read -r rel_dot; do
                relative=${rel_dot#./}
                case "$relative" in
                    *.gz) ;;
                    *)
                        if ! test -f "$release_dir/$relative.gz" && test -f "$html_dir/$relative.gz"; then
                            rm -f "$html_dir/$relative.gz"
                        fi
                        ;;
                esac
            done < "$stage/.canvas-release-files"
        fi
        if test -f "$html_dir/.canvas-assets-current" && ! cmp -s "$stage/.canvas-assets" "$html_dir/.canvas-assets-current"; then
            cp "$html_dir/.canvas-assets-current" "$stage/.canvas-assets-previous"
            mv -f "$stage/.canvas-assets-previous" "$html_dir/.canvas-assets-previous"
        fi
        cp "$release_dir/index.html" "$stage/index.html"
        mv -f "$stage/index.html" "$html_dir/index.html"
        mv -f "$stage/.canvas-assets" "$html_dir/.canvas-assets-current"
        if test -f "$manifest_file"; then
            cp "$manifest_file" "$stage/.canvas-release-manifest"
            mv -f "$stage/.canvas-release-manifest" "$prev_manifest_file"
        fi
        if test -f "$release_id_file"; then
            cp "$release_id_file" "$stage/.canvas-release-id"
            mv -f "$stage/.canvas-release-id" "$html_id_file"
        fi
        if test -s "$stage/.canvas-obsolete-files"; then
            while IFS= read -r old_rel; do
                old_path=${old_rel#./}
                case "$old_path" in
                    ""|*..*|.canvas-*|assets/*|index.html) continue ;;
                esac
                rm -f "$html_dir/$old_path" "$html_dir/$old_path.gz"
            done < "$stage/.canvas-obsolete-files"
        fi

        # Retain current + previous builds unconditionally, and older chunks for 7 days.
        # Only prune hashed assets, never application data or non-asset public files.
        find "$html_dir/assets" -type f -mtime +"$retention_days" > "$stage/.canvas-prune-candidates"
        while IFS= read -r file; do
            relative=${file#"$html_dir/"}
            if grep -Fxq "$relative" "$html_dir/.canvas-assets-current" || { test -f "$html_dir/.canvas-assets-previous" && grep -Fxq "$relative" "$html_dir/.canvas-assets-previous"; }; then
                continue
            fi
            rm -f "$file"
        done < "$stage/.canvas-prune-candidates"
    fi
    cleanup
    trap - EXIT HUP INT QUIT TERM
fi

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
    if test -z "${CANVAS_TRUSTED_PROXY_CIDRS:-}"; then
        echo "Info: CANVAS_TRUSTED_PROXY_CIDRS is empty; only loopback proxies (127.0.0.1, ::1) are trusted."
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

if test "$prepare_only" -eq 1; then
    exit 0
fi

if [ "$(id -u)" -ne 0 ]; then
    exec nginx -g 'daemon off; error_log stderr notice;'
fi
exec nginx -g 'daemon off;'
