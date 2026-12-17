export function publicCanvasShareToken(canvasUrl: string, origin: string) {
    const trustedOrigin = new URL(origin).origin;
    const shareUrl = new URL(canvasUrl, trustedOrigin);
    if (shareUrl.origin !== trustedOrigin || shareUrl.username || shareUrl.password) throw new Error("公开画布地址无效");
    const match = shareUrl.pathname.match(/^\/share\/canvas\/([^/]+)\/?$/);
    if (!match) throw new Error("公开画布地址无效");
    const token = decodeURIComponent(match[1]);
    if (!token) throw new Error("公开画布地址无效");
    return token;
}

export function communityCanvasProcessUrl(canvasUrl: string, workId: string, origin: string, embed = false) {
    const token = publicCanvasShareToken(canvasUrl, origin);
    const params = new URLSearchParams({ communityWork: workId });
    if (embed) params.set("embed", "1");
    return `/share/canvas/${encodeURIComponent(token)}?${params}`;
}

export function safeCommunityCanvasProcessUrl(canvasUrl: string | undefined | null, workId: string, origin: string, embed = false): string | null {
    if (!canvasUrl) return null;
    try {
        return communityCanvasProcessUrl(canvasUrl, workId, origin, embed);
    } catch {
        return null;
    }
}
