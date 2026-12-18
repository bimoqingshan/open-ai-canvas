#!/bin/sh
set -eu

if [ "$#" -ne 0 ]; then
    echo 'Usage: canvas-inspiration-update' >&2
    exit 2
fi
if [ "$(id -u)" -eq 0 ] && command -v su-exec >/dev/null 2>&1; then
    exec su-exec nginx:nginx canvas-inspiration-store update "${CANVAS_WEB_HTML_DIR:-/usr/share/nginx/html}" "$(cat /opt/canvas-inspiration-repository)"
fi
exec canvas-inspiration-store update "${CANVAS_WEB_HTML_DIR:-/usr/share/nginx/html}" "$(cat /opt/canvas-inspiration-repository)"
