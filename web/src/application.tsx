import React from "react";
import { createRoot } from "react-dom/client";
import "antd/dist/reset.css";
import "./styles/globals.css";
import "./styles/shared/overlays.css";
import "./styles/shared/scrollbars.css";
import "@/themes/load";
import { RouterProvider } from "react-router";

import { AppProviders } from "@/components/layout/app-providers";
import { currentLocale, ensureLocaleLoaded } from "@/i18n";
import { preloadWorkspaceRoute } from "@/lib/workspace-route-modules";
import { router } from "@/router";
import { installSiteTrafficCollector } from "@/services/site-traffic";

if (typeof window !== "undefined") {
    void preloadWorkspaceRoute(window.location.pathname);
    const loadMonoFont = () => {
        void import("@fontsource-variable/jetbrains-mono");
    };
    if (typeof window.requestIdleCallback === "function") {
        window.requestIdleCallback(loadMonoFont, { timeout: 2000 });
    } else {
        window.setTimeout(loadMonoFont, 300);
    }
}

async function mountApplication() {
    try {
        await ensureLocaleLoaded(currentLocale());
    } catch (error) {
        // 弱网或发版哈希切换时动态语种分片可能拉取失败；回退到已内联的默认语言继续挂载，避免永久白屏。
        console.warn("Locale bundle preload failed; falling back to bundled default locale", error);
    }
    createRoot(document.getElementById("root")!).render(
        <React.StrictMode>
            <AppProviders>
                <RouterProvider router={router} />
            </AppProviders>
        </React.StrictMode>,
    );
}

void mountApplication();

// 在 React 生命周期外安装，游客与 StrictMode 都共用一次路由订阅。
const disposeTraffic = installSiteTrafficCollector(router);
if (import.meta.hot) import.meta.hot.dispose(disposeTraffic);
