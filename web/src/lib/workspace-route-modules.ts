import { ensureI18nAreas } from "@/i18n";
import { i18nAreasForPath } from "@/i18n/route-areas";
import { preloadableLazy } from "@/lib/preloadable-lazy";

// 用户端页面统一在这里声明：路由渲染和导航意图预取用同一个组件实例，
// 预取完成后切换页面同步渲染，不再闪出加载提示。
export const workspaceRoutePages = {
    assets: preloadableLazy(() => import("@/pages/assets")),
    canvas: preloadableLazy(() => import("@/pages/canvas")),
    canvasProject: preloadableLazy(() => import("@/pages/canvas/project")),
    create: preloadableLazy(() => import("@/pages/create")),
    studioHome: preloadableLazy(() => import("@/pages/studio-home")),
    ecommerce: preloadableLazy(() => import("@/pages/ecommerce")),
    imageWorkbench: preloadableLazy(() => import("@/pages/workbench/image-workbench-route")),
    mediaParse: preloadableLazy(() => import("@/pages/workbench/media-parse-page")),
    videoWorkbench: preloadableLazy(() => import("@/pages/workbench/video-workbench-page")),
    projects: preloadableLazy(() => import("@/pages/projects")),
    projectDetail: preloadableLazy(() => import("@/pages/projects/detail")),
    projectCreate: preloadableLazy(() => import("@/pages/projects/create")),
    skills: preloadableLazy(() => import("@/pages/skills")),
    skillWorkbench: preloadableLazy(() => import("@/pages/skills/skill-workbench-route")),
    plugins: preloadableLazy(() => import("@/pages/plugins")),
    eagleLibrary: preloadableLazy(() => import("@/pages/plugins/eagle")),
    tasks: preloadableLazy(() => import("@/pages/tasks")),
    settings: preloadableLazy(() => import("@/pages/settings")),
    referral: preloadableLazy(() => import("@/pages/referral")),
};

export const workspaceShellLayout = preloadableLazy(() => import("@/layouts/user-layout"));

export const loadCanvasProjectPage = workspaceRoutePages.canvasProject.preload;

const workspaceRouteSlugs: Record<string, keyof typeof workspaceRoutePages> = {
    create: "create",
    canvas: "canvas",
    assets: "assets",
    projects: "projects",
    tasks: "tasks",
    skills: "skills",
    plugins: "plugins",
    settings: "settings",
    referral: "referral",
    ecommerce: "ecommerce",
};

function warm(key: keyof typeof workspaceRoutePages) {
    // 预取失败不打断交互；真正打开页面时会重新拉取并交给路由错误页。
    void workspaceRoutePages[key].preload().catch(() => undefined);
}

function warmShell() {
    void workspaceShellLayout.preload().catch(() => undefined);
}

export function preloadWorkspaceRoute(pathnameOrSlug: string) {
    const areas = i18nAreasForPath(pathnameOrSlug.startsWith("/") ? pathnameOrSlug : `/${pathnameOrSlug}`);
    if (areas.length > 0) void ensureI18nAreas(areas).catch(() => undefined);
    const rawSegments = pathnameOrSlug.split(/[?#]/, 1)[0].split("/").filter(Boolean);
    const isTeamRoute = rawSegments[0] === "teams" && rawSegments.length >= 2;
    const segments = isTeamRoute ? rawSegments.slice(2) : rawSegments;
    if (segments.length === 0) {
        warmShell();
        warm(isTeamRoute ? "create" : "studioHome");
        return;
    }
    const slug = segments[0];
    if (slug === "canvas" && segments.length > 1) {
        warmShell();
        warm("canvasProject");
        return;
    }
    if (slug === "projects" && segments.length > 1) {
        warmShell();
        warm(segments[1] === "new" ? "projectCreate" : "projectDetail");
        return;
    }
    if (slug === "skills" && segments[2] === "edit") {
        warmShell();
        warm("skillWorkbench");
        return;
    }
    if (slug === "plugins" && segments[1] === "eagle") {
        warmShell();
        warm("eagleLibrary");
        return;
    }
    if (slug === "toolbox") {
        warmShell();
        if (segments[1] === "image") warm("imageWorkbench");
        if (segments[1] === "media-parse") warm("mediaParse");
        if (segments[1] === "video") warm("videoWorkbench");
        return;
    }
    const key = workspaceRouteSlugs[slug];
    if (key) {
        warmShell();
        warm(key);
    }
}
