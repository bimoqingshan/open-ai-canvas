import type { LazyI18nArea } from "@/i18n";
import { workspacePagePath } from "@/lib/workspace-routes";

const CANVAS_AREAS: readonly LazyI18nArea[] = ["canvasPage", "canvasA", "canvasB", "canvasC", "library"];
const PROJECT_AREAS: readonly LazyI18nArea[] = ["drama", "library", "canvasPage", "canvasA", "canvasB", "canvasC"];
const SETTINGS_AREAS: readonly LazyI18nArea[] = ["library", "accountSettings", "personalAppearance", "personalAvatar"];
const ECOMMERCE_AREAS: readonly LazyI18nArea[] = ["ecommerce", "library"];
const HOME_AREAS: readonly LazyI18nArea[] = ["create"];
const CREATE_AREAS: readonly LazyI18nArea[] = ["create", "library", "canvasB"];
const LIBRARY_AREAS: readonly LazyI18nArea[] = ["library"];
const ADMIN_AREAS: readonly LazyI18nArea[] = ["library", "ecommerce", "drama"];
const NO_EXTRA_AREAS: readonly LazyI18nArea[] = [];

/** 按页面路径返回需要按需挂载的非核心 i18n 命名空间，保持首屏 `/` 只加载核心词表。 */
export function i18nAreasForPath(pathname: string): readonly LazyI18nArea[] {
    const clean = pathname.split(/[?#]/, 1)[0] || "/";
    if (clean.startsWith("/share/canvas")) return CANVAS_AREAS;
    if (clean === "/ark-portrait/result") return LIBRARY_AREAS;
    if (clean === "/admin" || clean.startsWith("/admin/")) return ADMIN_AREAS;

    const normalized = workspacePagePath(clean);
    if (normalized === "/" || normalized === "/welcome") return HOME_AREAS;
    if (normalized === "/canvas" || normalized.startsWith("/canvas/")) return CANVAS_AREAS;
    if (normalized === "/projects" || normalized.startsWith("/projects/")) return PROJECT_AREAS;
    if (normalized === "/settings" || normalized.startsWith("/settings/")) return SETTINGS_AREAS;
    if (normalized === "/ecommerce" || normalized.startsWith("/ecommerce/")) return ECOMMERCE_AREAS;
    if (normalized === "/create") return CREATE_AREAS;
    if (normalized === "/assets" || normalized === "/tasks" || normalized === "/plugins" || normalized.startsWith("/plugins/") || normalized === "/skills" || normalized.startsWith("/skills/") || normalized.startsWith("/toolbox/")) {
        return LIBRARY_AREAS;
    }
    return NO_EXTRA_AREAS;
}
