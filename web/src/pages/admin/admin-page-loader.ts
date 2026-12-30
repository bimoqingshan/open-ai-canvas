import { isValidElement, type ComponentType } from "react";
import type { RouteObject } from "react-router";
import { preloadableLazy, type PreloadableComponent } from "@/lib/preloadable-lazy";

const adminLoaders = new Map<string, () => Promise<unknown>>();

// 后台路由页面都不接收 props。
type AdminPageModule = { default: ComponentType };

export function lazyAdminPage(factory: () => Promise<AdminPageModule>) {
    return preloadableLazy(factory);
}

// 从实际路由取同一个懒加载组件，悬停和点击共用请求，不另维护一份后台路径表。
export function adminPageRoutes(routes: RouteObject[]) {
    for (const route of routes) {
        if (!isValidElement(route.element)) continue;
        const page = route.element.type as Partial<PreloadableComponent<object>>;
        if (page.preload) adminLoaders.set(route.index ? "/admin" : `/admin/${route.path}`, page.preload);
    }
    return routes;
}

export function adminPreloadHandlers(path: string) {
    const pathname = path.split(/[?#]/, 1)[0];
    const preload = () => {
        const load = adminLoaders.get(pathname);
        if (load) void load().catch((error) => console.warn("后台页面预加载失败，打开时将重新加载", pathname, error));
    };
    return { onPointerEnter: preload, onFocus: preload };
}
