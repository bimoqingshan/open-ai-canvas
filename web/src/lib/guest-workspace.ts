export function isGuestWorkspacePath(pathname: string) {
    if (pathname === "/linghua/community/mine" || pathname.startsWith("/linghua/community/mine/")) {
        return false;
    }
    return (
        pathname === "/" ||
        pathname === "/create" ||
        pathname === "/linghua/guide" ||
        pathname.startsWith("/linghua/guide/") ||
        pathname === "/linghua/learning" ||
        pathname.startsWith("/linghua/learning/") ||
        pathname === "/linghua/community" ||
        pathname.startsWith("/linghua/community/") ||
        pathname === "/linghua/challenges" ||
        pathname.startsWith("/linghua/challenges/")
    );
}
