import type { ErrorInfo, ReactNode } from "react";
import { Component, lazy, Suspense, useEffect, useLayoutEffect, useMemo, useState } from "react";
import { QueryClientProvider } from "@tanstack/react-query";
import { ConfigProvider } from "antd";
import type { Locale as AntdLocale } from "antd/es/locale";
import zhCN from "antd/locale/zh_CN";
import dayjs from "dayjs";
import "dayjs/locale/zh-cn";
import { I18nextProvider } from "react-i18next";

import { AuthSessionHydrator } from "@/components/auth/auth-session-hydrator";
import { AppFeedbackProvider } from "@/components/layout/app-feedback";
import { getAntThemeConfig } from "@/lib/app-theme";
import { applySkinTheme } from "@/lib/skin-themes";
import { appQueryClient } from "@/lib/query-client";
import { isIsolatedPrevisRepro } from "@/lib/dev-repro";
import { preloadableLazy } from "@/lib/preloadable-lazy";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import { applyAppearanceMetadata, useAppearanceStore } from "@/stores/use-appearance-store";
import { useUserStore } from "@/stores/use-user-store";
import { refreshPublicAppearance } from "@/services/appearance-bootstrap";
import { i18n } from "@/i18n";
import type { AppLocale } from "@/i18n/locales";
import { useLocaleStore } from "@/stores/use-locale-store";
import { useEffectiveSkin } from "@/stores/use-appearance-preferences-store";
import { useCanvasTransferStore } from "@/stores/canvas/use-canvas-transfer-store";

const CanvasTransferDialogs = lazy(() => import("@/components/canvas/canvas-transfer-dialogs"));

function CanvasTransferOverlay() {
    const open = useCanvasTransferStore((state) => !!state.exportChoice || !!state.importRequest);
    return open ? (
        <Suspense fallback={null}>
            <CanvasTransferDialogs />
        </Suspense>
    ) : null;
}
import { applyThemePackCanvas } from "@/themes/apply";
import { ensureThemePackLoaded } from "@/themes/load";

// antd 组件内置文案与 dayjs 日期格式随界面语言按需加载，默认仅同步内联 zh-CN。
const DAYJS_LOCALES: Record<AppLocale, string> = { "zh-CN": "zh-cn", "en-US": "en", "fr-FR": "fr", "de-DE": "de", "ja-JP": "ja", "ko-KR": "ko" };

async function loadAntdAndDayjsLocale(locale: AppLocale): Promise<AntdLocale> {
    switch (locale) {
        case "zh-CN":
            return zhCN;
        case "en-US":
            return (await import("antd/locale/en_US")).default;
        case "fr-FR": {
            const [antdLocale] = await Promise.all([import("antd/locale/fr_FR"), import("dayjs/locale/fr")]);
            return antdLocale.default;
        }
        case "de-DE": {
            const [antdLocale] = await Promise.all([import("antd/locale/de_DE"), import("dayjs/locale/de")]);
            return antdLocale.default;
        }
        case "ja-JP": {
            const [antdLocale] = await Promise.all([import("antd/locale/ja_JP"), import("dayjs/locale/ja")]);
            return antdLocale.default;
        }
        case "ko-KR": {
            const [antdLocale] = await Promise.all([import("antd/locale/ko_KR"), import("dayjs/locale/ko")]);
            return antdLocale.default;
        }
    }
}

const ClientRootInit = preloadableLazy<Record<string, never>>(() => import("@/components/layout/client-root-init").then((module) => ({ default: module.ClientRootInit })));

function ClientRootBoundary({ children }: { children: ReactNode }) {
    const authenticated = useUserStore((state) => Boolean(state.user));
    return (
        <>
            {authenticated ? (
                <Suspense fallback={null}>
                    <ClientRootInit />
                </Suspense>
            ) : null}
            {children}
        </>
    );
}

class RootAppErrorBoundary extends Component<{ children: ReactNode }, { hasError: boolean }> {
    state = { hasError: false };

    static getDerivedStateFromError() {
        return { hasError: true };
    }

    componentDidCatch(error: Error, info: ErrorInfo) {
        console.error("[RootAppErrorBoundary]", error, info.componentStack);
    }

    render() {
        if (!this.state.hasError) return this.props.children;
        return (
            <div style={{ minHeight: "100vh", display: "flex", flexDirection: "column", alignItems: "center", justifyContent: "center", gap: 12, padding: 24, textAlign: "center" }}>
                <div style={{ fontSize: 16, fontWeight: 600 }}>页面遇到异常</div>
                <div style={{ fontSize: 13, opacity: 0.7 }}>刷新页面即可恢复，不会影响已保存的数据。</div>
                <button type="button" onClick={() => window.location.reload()} style={{ padding: "6px 16px", borderRadius: 8, border: "1px solid currentColor", background: "transparent", cursor: "pointer" }}>
                    刷新页面
                </button>
            </div>
        );
    }
}

export function AppProviders({ children }: { children: ReactNode }) {
    const theme = useActiveTheme();
    const dark = theme === "dark";
    const appearance = useAppearanceStore((state) => state.appearance);
    const skin = useEffectiveSkin();
    const locale = useLocaleStore((state) => state.locale);
    const [antdLocale, setAntdLocale] = useState<AntdLocale>(zhCN);

    useEffect(() => {
        const root = document.documentElement;
        const pointer = () => root.toggleAttribute("data-pointer-focus", true);
        const keyboard = () => root.removeAttribute("data-pointer-focus");
        document.addEventListener("pointerdown", pointer, { capture: true, passive: true });
        document.addEventListener("keydown", keyboard, true);
        return () => {
            document.removeEventListener("pointerdown", pointer, true);
            document.removeEventListener("keydown", keyboard, true);
            root.removeAttribute("data-pointer-focus");
        };
    }, []);

    useLayoutEffect(() => {
        document.documentElement.lang = locale;
        if (locale === "zh-CN" || locale === "en-US") dayjs.locale(DAYJS_LOCALES[locale]);
    }, [locale]);

    useEffect(() => {
        let cancelled = false;
        void loadAntdAndDayjsLocale(locale).then((loaded) => {
            if (cancelled) return;
            dayjs.locale(DAYJS_LOCALES[locale]);
            setAntdLocale(loaded);
        });
        return () => {
            cancelled = true;
        };
    }, [locale]);

    useLayoutEffect(() => {
        document.documentElement.classList.toggle("dark", dark);
        document.documentElement.style.colorScheme = theme;
        applyThemePackCanvas(skin.id);
        applySkinTheme(skin, theme);
        applyAppearanceMetadata({ ...appearance, activeSkin: skin });
    }, [appearance, dark, theme, skin]);

    useEffect(() => {
        if (!skin.id || skin.id === "classic") return;
        let cancelled = false;
        void ensureThemePackLoaded(skin.id).then((pack) => {
            if (cancelled || !pack) return;
            applyThemePackCanvas(skin.id);
        });
        return () => {
            cancelled = true;
        };
    }, [skin.id]);

    // DEV 复现台必须是同源本地确定性场景：AuthSessionHydrator 会打 /api/auth/session，
    // ClientRootInit 会打 /api/model-catalog，没有后端时产生真实 502，与导演台无关却会污染判据。
    // 与启动入口共用精确路径边界；生产构建中 import.meta.env.DEV 为 false，始终不启用隔离。
    const isolateDevRepro = typeof window !== "undefined" && isIsolatedPrevisRepro(import.meta.env.DEV, window.location.pathname);

    useEffect(() => {
        if (isolateDevRepro) return;
        let lastRefreshedAt = Date.now();
        const refresh = () => {
            if (document.visibilityState !== "visible") return;
            const now = Date.now();
            if (now - lastRefreshedAt < 30_000) return;
            lastRefreshedAt = now;
            void refreshPublicAppearance();
        };
        window.addEventListener("focus", refresh);
        document.addEventListener("visibilitychange", refresh);
        return () => {
            window.removeEventListener("focus", refresh);
            document.removeEventListener("visibilitychange", refresh);
        };
    }, [isolateDevRepro]);

    const antThemeConfig = useMemo(() => getAntThemeConfig(dark, skin), [dark, skin]);

    return (
        // 两个汉字的按钮（取消、确定）不再被 antd 拉开字距，与其他按钮的文字节奏一致。
        // I18nextProvider 放在最外层，antd 浮层与懒加载模块都能取到同一实例。
        <I18nextProvider i18n={i18n}>
            <ConfigProvider locale={antdLocale} theme={antThemeConfig} wave={{ disabled: true }} button={{ autoInsertSpace: false }}>
                <AppFeedbackProvider>
                    <QueryClientProvider client={appQueryClient}>
                        <RootAppErrorBoundary>
                            {isolateDevRepro ? (
                                children
                            ) : (
                                <AuthSessionHydrator>
                                    <ClientRootBoundary>
                                        {children}
                                        <CanvasTransferOverlay />
                                    </ClientRootBoundary>
                                </AuthSessionHydrator>
                            )}
                        </RootAppErrorBoundary>
                    </QueryClientProvider>
                </AppFeedbackProvider>
            </ConfigProvider>
        </I18nextProvider>
    );
}
