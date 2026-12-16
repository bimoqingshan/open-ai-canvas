export function isGuestWorkspacePath(pathname: string) {
    return pathname === "/" || pathname === "/create" || pathname === "/linghua/guide" || pathname.startsWith("/linghua/guide/") || pathname === "/linghua/learning" || pathname.startsWith("/linghua/learning/");
}
