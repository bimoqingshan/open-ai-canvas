import { dirname, resolve } from "node:path";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

import { startupChunks } from "./build/startup-chunks";
import { antdDirectImports } from "./build/antd-direct-imports";
import { resilientPreload } from "./build/resilient-preload";
import { changelogContent } from "./build/changelog-content";
import { inspirationContent } from "./build/inspiration-content";
import { modelLogoLoaders } from "./build/model-logo-loaders";

const webDir = dirname(fileURLToPath(import.meta.url));
const appVersion = process.env.CANVAS_BUILD_VERSION?.trim() || readFileSync(resolve(webDir, "../VERSION"), "utf8").trim();
const buildCommit = process.env.CANVAS_BUILD_COMMIT?.trim() || process.env.VITE_BUILD_COMMIT?.trim() || "unknown";
const buildTime = process.env.CANVAS_BUILD_TIME?.trim() || process.env.VITE_BUILD_TIME?.trim() || "unknown";
const apiProxyTarget = process.env.VITE_API_PROXY_TARGET?.trim() || "http://127.0.0.1:8080";
const LEGACY_WEBP_FALLBACK_RE = /^\/(short-drama-styles|home-banner|tutorials\/canvas-basics(?:\/(?:chapters|posters))?)\/([a-zA-Z0-9_-]+)\.jpg(\?.*)?$/;

// 与 nginx.conf 保持一致：开发/预览服务器中将旧数据库或缓存残留的 .jpg 静态图透明回落到 .webp。
function legacyWebpFallback(rootDir: string): Plugin {
    const publicDir = resolve(rootDir, "public");
    const rewrite = (req: { url?: string }, _res: unknown, next: () => void) => {
        const match = typeof req.url === "string" ? LEGACY_WEBP_FALLBACK_RE.exec(req.url) : null;
        if (match) {
            const [, dir, name, query = ""] = match;
            if (!existsSync(resolve(publicDir, dir, `${name}.jpg`)) && existsSync(resolve(publicDir, dir, `${name}.webp`))) {
                req.url = `/${dir}/${name}.webp${query}`;
            }
        }
        next();
    };
    return {
        name: "legacy-webp-fallback",
        configureServer(server) {
            server.middlewares.use(rewrite);
        },
        configurePreviewServer(server) {
            server.middlewares.use(rewrite);
        },
    };
}

export default defineConfig({
    plugins: [react(), legacyWebpFallback(webDir), antdDirectImports(webDir), resilientPreload(), startupChunks(), inspirationContent(webDir), changelogContent(webDir), modelLogoLoaders(webDir)],
    worker: { format: "es" },
    define: {
        __APP_VERSION__: JSON.stringify(appVersion),
        "import.meta.env.VITE_APP_VERSION": JSON.stringify(appVersion),
        "import.meta.env.VITE_BUILD_COMMIT": JSON.stringify(buildCommit),
        "import.meta.env.VITE_BUILD_TIME": JSON.stringify(buildTime),
    },
    server: {
        proxy: {
            "/api": {
                target: apiProxyTarget,
                changeOrigin: true,
                xfwd: true,
                ws: true,
            },
            "/oauth/linuxdo/callback": {
                target: apiProxyTarget,
                changeOrigin: true,
                xfwd: true,
            },
        },
    },
    resolve: {
        alias: {
            "@": resolve(webDir, "src"),
        },
    },
    build: {
        rolldownOptions: {
            output: {
                strictExecutionOrder: true,
                codeSplitting: {
                    // Keep route-level lazy imports isolated. Recursively merging dependencies
                    // pulls unrelated pages into the initial modulepreload graph.
                    includeDependenciesRecursively: false,
                    minSize: 40 * 1024,
                    groups: [
                        {
                            // Shared interop helpers must not be emitted into a route entry:
                            // AntD would import that entry back and execute its bootstrap early.
                            name: "vendor-babel-runtime",
                            minSize: 0,
                            test: /node_modules[\\/]@babel[\\/]runtime[\\/]/,
                            priority: 40,
                        },
                        {
                            name: "vendor-react",
                            test: /node_modules[\\/](?:react(?:-dom|-router|-router-dom)?|scheduler|zustand|use-sync-external-store|@tanstack[\\/](?:query-core|react-query))[\\/]/,
                            priority: 30,
                        },
                        {
                            name: "vendor-icons",
                            test: /node_modules[\\/]lucide-react[\\/]/,
                            priority: 20,
                            entriesAware: true,
                            entriesAwareMergeThreshold: 4 * 1024,
                        },
                        {
                            name: "vendor-motion",
                            test: /node_modules[\\/](?:motion|framer-motion|motion-dom|motion-utils)[\\/]/,
                            priority: 18,
                            entriesAware: true,
                        },
                        {
                            name: "vendor-leafer",
                            test: /node_modules[\\/]@?leafer[^\\/]*[\\/]/,
                            priority: 16,
                        },
                        {
                            // 将重型管理台/编辑态 AntD 子包独立拆出：
                            // 1) 排除 locale（避免 antd/locale/zh_CN 把 heavy chunk 反向拖进首屏）；
                            // 2) 不含 form（Input/Select/Switch/Modal 等基础控件依赖 antd/es/form/context，留在 vendor-antd 可斩断 vendor-antd → vendor-antd-heavy 静态边）。
                            name: "vendor-antd-heavy",
                            test: /node_modules[\\/](?:(?:@rc-component[\\/]|rc-)(?:table|picker|tree|upload)[\\/](?!.*locale)|antd[\\/](?:es|lib)[\\/](?:table|date-picker|time-picker|calendar|tree|tree-select|upload|color-picker|qr-code|cascader|transfer|mentions|pagination)[\\/](?!.*locale))/,
                            priority: 15,
                            minSize: 16 * 1024,
                            entriesAware: true,
                        },
                        {
                            name: "vendor-antd",
                            test: (id) => /node_modules[\\/](?:antd|@ant-design|@rc-component|rc-[^\\/]+|dayjs)[\\/]/.test(id) && !/(?:antd(?:[\\/](?:es|lib))?|dayjs)[\\/]locale[\\/](?!en_US\b)/.test(id),
                            priority: 10,
                        },
                    ],
                },
            },
        },
    },
});
