import type { Plugin } from "vite";

const isCssId = (id: string) => /\.css(?:\?|$)/.test(id);
const isAppSrcId = (id: string) => /[\\/]src[\\/]/.test(id) && !/[\\/]node_modules[\\/]/.test(id);
const isSrcJsId = (id: string) => isAppSrcId(id) && !isCssId(id);

/** Keep the startup dependency graph together without pulling in lazy routes. */
export function startupChunks(): Plugin {
    const startupModules = new Set<string>();
    const entryModules = new Set<string>();
    const welcomeModules = new Set<string>();
    const userLayoutModules = new Set<string>();
    const studioHomeModules = new Set<string>();
    const canvasProjectModules = new Set<string>();
    const otherRouteModules = new Set<string>();
    return {
        name: "canvas-startup-chunks",
        apply: "build",
        buildEnd(error) {
            if (error) return;
            const visit = (id: string, target: Set<string>) => {
                if (target.has(id)) return;
                target.add(id);
                const info = this.getModuleInfo(id);
                for (const dependency of info?.importedIds || []) visit(dependency, target);
            };
            for (const id of this.getModuleIds()) {
                if (/[\\/]src[\\/]main\.tsx$/.test(id)) visit(id, entryModules);
                if (/[\\/]src[\\/]application\.tsx$/.test(id)) visit(id, startupModules);
                if (/[\\/]src[\\/]welcome-application\.tsx$/.test(id)) visit(id, welcomeModules);
                if (/[\\/]src[\\/]layouts[\\/]user-layout\.tsx$/.test(id)) visit(id, userLayoutModules);
                if (/[\\/]src[\\/]pages[\\/]studio-home\.tsx$/.test(id)) visit(id, studioHomeModules);
                if (/[\\/]src[\\/]pages[\\/]canvas[\\/]project\.tsx$/.test(id)) visit(id, canvasProjectModules);
            }
            // 统计被非画布编辑页动态入口静态依赖的模块，确保 canvas-editor-shared 绝不污染其他顶层路由。
            // 画布编辑器内部的懒加载弹窗（components/canvas/*、pages/canvas/*）只在已加载编辑器后打开，不计入跨路由排除；
            // 但全局 Cloud Agent 面板（canvas-cloud-agent-panel.tsx）会在任意非画布页打开，必须计入跨路由排除避免反向拉入整包画布编辑器。
            for (const id of this.getModuleIds()) {
                const info = this.getModuleInfo(id);
                if (!info?.dynamicImporters?.length) continue;
                const isCrossRouteCanvasComponent = /[\\/]src[\\/]components[\\/]canvas[\\/](?:canvas-cloud-agent-panel|canvas-prompt-optimizer-drawer)\.tsx$/.test(id);
                if (!isCrossRouteCanvasComponent && /[\\/]src[\\/](?:pages[\\/]canvas[\\/]|components[\\/]canvas[\\/]|layouts[\\/]user-layout\.tsx$|application\.tsx$|welcome-application\.tsx$)/.test(id)) continue;
                visit(id, otherRouteModules);
            }
        },
        outputOptions(options) {
            const splitting = typeof options.codeSplitting === "object" ? options.codeSplitting : {};
            return {
                ...options,
                codeSplitting: {
                    ...splitting,
                    groups: [
                        ...(splitting.groups || []),
                        {
                            name: "vendor-antd-core",
                            // 收拢启动与 `/` 首屏静态依赖的 AntD 基础包（排除 /welcome 与 vendor-antd-heavy），避免首屏下载碎片 chunk。
                            test: (id) => (startupModules.has(id) || userLayoutModules.has(id) || studioHomeModules.has(id)) && !welcomeModules.has(id) && /node_modules[\\/](?:antd|@ant-design|@rc-component|rc-[^\\/]+|dayjs)[\\/]/.test(id),
                            priority: 12,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "app-bootstrap",
                            // 排除与 /welcome 欢迎页共享的轻量模块及第三方依赖，防止欢迎页或 vendor-antd-core 与 app-bootstrap 形成环形依赖。
                            test: (id) => startupModules.has(id) && isAppSrcId(id) && !entryModules.has(id) && !welcomeModules.has(id),
                            // Dedicated framework groups remain authoritative.
                            priority: 5,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "welcome-shared",
                            // 合并 /welcome 与主应用共同依赖的轻量启动 JS 模块，消除首屏微碎片，
                            // 同时确保欢迎页绝不反向拉入 app-bootstrap。
                            test: (id) => startupModules.has(id) && welcomeModules.has(id) && !entryModules.has(id) && !isCssId(id),
                            priority: 4,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "workspace-shell",
                            // 合并所有工作区路由必经的 UserLayout 共享 src 模块（含 CSS init thunk，排除布局入口本身、启动与欢迎页集合）。
                            test: (id) =>
                                isAppSrcId(id) &&
                                userLayoutModules.has(id) &&
                                !/[\\/]src[\\/]layouts[\\/]user-layout\.tsx$/.test(id) &&
                                !startupModules.has(id) &&
                                !entryModules.has(id) &&
                                !welcomeModules.has(id),
                            priority: 3,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "workspace-common",
                            // 合并首页与画布编辑器共同静态依赖的 src JS 模块（如模型选择器、图片预览、资源缓存），
                            // 两条核心路径均 100% 使用，零额外字节，消除 25+ 个 < 5 KB 微碎片。
                            test: (id) => isSrcJsId(id) && studioHomeModules.has(id) && canvasProjectModules.has(id) && !userLayoutModules.has(id) && !startupModules.has(id) && !entryModules.has(id) && !welcomeModules.has(id),
                            priority: 2.8,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "home-shared",
                            // 合并仅被首页（及复用其 composer 的创作页）静态依赖的 src JS 模块，
                            // 排除首页入口与画布编辑页共享模块，避免 chunk 循环依赖与跨路由膨胀。
                            test: (id) =>
                                isSrcJsId(id) &&
                                studioHomeModules.has(id) &&
                                !/[\\/]src[\\/]pages[\\/]studio-home\.tsx$/.test(id) &&
                                !canvasProjectModules.has(id) &&
                                !userLayoutModules.has(id) &&
                                !startupModules.has(id) &&
                                !entryModules.has(id) &&
                                !welcomeModules.has(id),
                            priority: 2.5,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "canvas-editor-shared",
                            // 合并仅被画布编辑器（/canvas/:id 与 /shared/:id 及编辑器内弹窗）使用的 src 模块（含 CSS init thunk），
                            // 排除画布入口文件本身及被其他顶层懒路由引用的模块，避免 chunk 循环依赖与跨路由膨胀。
                            test: (id) =>
                                isAppSrcId(id) &&
                                canvasProjectModules.has(id) &&
                                !/[\\/]src[\\/]pages[\\/]canvas[\\/]project\.tsx$/.test(id) &&
                                !otherRouteModules.has(id) &&
                                !studioHomeModules.has(id) &&
                                !userLayoutModules.has(id) &&
                                !startupModules.has(id) &&
                                !entryModules.has(id) &&
                                !welcomeModules.has(id),
                            priority: 2,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "canvas-shared-sync-leaf",
                            // Keep sync/plugin leaf modules isolated from higher-level consumers so entriesAware merging cannot create A <-> B cycles.
                            test: (id) =>
                                isSrcJsId(id) &&
                                canvasProjectModules.has(id) &&
                                otherRouteModules.has(id) &&
                                !studioHomeModules.has(id) &&
                                !userLayoutModules.has(id) &&
                                !startupModules.has(id) &&
                                !entryModules.has(id) &&
                                !welcomeModules.has(id) &&
                                /[\\/]src[\\/](?:services[\\/](?:generation-task-materializer|external-asset-sources)|lib[\\/]plugins[\\/]builtin[\\/]eagle)\.ts$/.test(id),
                            priority: 1.9,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                        {
                            name: "canvas-shared",
                            // Merge shared canvas lib/UI/service modules into a single entriesAware group to avoid static ES circular chunk dependencies.
                            test: (id) =>
                                isSrcJsId(id) &&
                                canvasProjectModules.has(id) &&
                                otherRouteModules.has(id) &&
                                !studioHomeModules.has(id) &&
                                !userLayoutModules.has(id) &&
                                !startupModules.has(id) &&
                                !entryModules.has(id) &&
                                !welcomeModules.has(id) &&
                                !/[\\/]src[\\/](?:lib|components)[\\/]canvas[\\/]previs[\\/]/.test(id) &&
                                !/[\\/]src[\\/]components[\\/](?:video-player\.tsx$|canvas[\\/](?:canvas-cloud-agent-panel|canvas-prompt-optimizer-drawer)\.tsx$)/.test(id),
                            priority: 1.8,
                            minSize: 0,
                            entriesAware: true,
                            entriesAwareMergeThreshold: 24 * 1024,
                            includeDependenciesRecursively: false,
                        },
                    ],
                },
            };
        },
    };
}
