import i18next, { type Resource } from "i18next";
import { initReactI18next } from "react-i18next";

import { useLocaleStore } from "@/stores/use-locale-store";
import { DEFAULT_LOCALE, type AppLocale } from "./locales";
import { zhCN } from "./messages/zh-CN";
import { zhCN as accountZhCN } from "./messages/areas/account/zh-CN";
import { membershipMessages } from "./membership-messages";

export type LazyI18nArea = "create" | "library" | "accountSettings" | "canvasPage" | "canvasA" | "canvasB" | "canvasC" | "drama" | "ecommerce" | "personalAppearance" | "personalAvatar";

function buildCoreZhCNBundle() {
    return {
        ...zhCN,
        membership: membershipMessages["zh-CN"],
        account: { ...accountZhCN },
    };
}

const loadedLocales = new Set<AppLocale>(["zh-CN"]);
const pendingLocaleLoads = new Map<AppLocale, Promise<void>>();
const activatedAreas = new Set<LazyI18nArea>();
const loadedAreasByLocale = new Map<AppLocale, Set<LazyI18nArea>>();
const pendingAreaLoads = new Map<string, Promise<void>>();
const areaListeners = new Set<() => void>();
let i18nAreasVersion = 0;

function notifyI18nAreasChange() {
    i18nAreasVersion += 1;
    for (const listener of areaListeners) {
        listener();
    }
}

export function subscribeI18nAreas(listener: () => void): () => void {
    areaListeners.add(listener);
    return () => {
        areaListeners.delete(listener);
    };
}

export function getI18nAreasVersion(): number {
    return i18nAreasVersion;
}

async function loadAreaBundle(area: LazyI18nArea, locale: AppLocale): Promise<Record<string, unknown>> {
    switch (area) {
        case "create":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/create/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/create/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/create/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/create/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/create/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/create/ko-KR")).koKR;
            }
        case "library":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/library/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/library/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/library/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/library/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/library/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/library/ko-KR")).koKR;
            }
        case "accountSettings":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/accountSettings/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/accountSettings/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/accountSettings/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/accountSettings/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/accountSettings/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/accountSettings/ko-KR")).koKR;
            }
        case "canvasPage":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/canvasPage/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/canvasPage/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/canvasPage/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/canvasPage/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/canvasPage/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/canvasPage/ko-KR")).koKR;
            }
        case "canvasA":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/canvasA/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/canvasA/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/canvasA/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/canvasA/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/canvasA/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/canvasA/ko-KR")).koKR;
            }
        case "canvasB":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/canvasB/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/canvasB/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/canvasB/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/canvasB/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/canvasB/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/canvasB/ko-KR")).koKR;
            }
        case "canvasC":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/canvasC/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/canvasC/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/canvasC/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/canvasC/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/canvasC/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/canvasC/ko-KR")).koKR;
            }
        case "drama":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/drama/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/drama/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/drama/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/drama/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/drama/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/drama/ko-KR")).koKR;
            }
        case "ecommerce":
            switch (locale) {
                case "zh-CN":
                    return (await import("./messages/areas/ecommerce/zh-CN")).zhCN;
                case "en-US":
                    return (await import("./messages/areas/ecommerce/en-US")).enUS;
                case "fr-FR":
                    return (await import("./messages/areas/ecommerce/fr-FR")).frFR;
                case "de-DE":
                    return (await import("./messages/areas/ecommerce/de-DE")).deDE;
                case "ja-JP":
                    return (await import("./messages/areas/ecommerce/ja-JP")).jaJP;
                case "ko-KR":
                    return (await import("./messages/areas/ecommerce/ko-KR")).koKR;
            }
        case "personalAppearance":
            return (await import("./personal-appearance-messages")).personalAppearanceMessages[locale] as Record<string, unknown>;
        case "personalAvatar":
            return (await import("./personal-avatar-messages")).personalAvatarMessages[locale] as Record<string, unknown>;
    }
}

export function hasI18nAreasLoaded(areas: readonly LazyI18nArea[], locale: AppLocale = currentLocale()): boolean {
    if (areas.length === 0) return true;
    const loaded = loadedAreasByLocale.get(locale);
    if (!loaded) return false;
    return areas.every((area) => loaded.has(area));
}

export async function ensureI18nAreas(areas: readonly LazyI18nArea[], locale: AppLocale = currentLocale()): Promise<void> {
    if (areas.length === 0) return;
    const uniqueAreas = Array.from(new Set(areas));
    for (const area of uniqueAreas) activatedAreas.add(area);
    let loaded = loadedAreasByLocale.get(locale);
    if (!loaded) {
        loaded = new Set<LazyI18nArea>();
        loadedAreasByLocale.set(locale, loaded);
    }
    if (locale !== DEFAULT_LOCALE) {
        void ensureI18nAreas(uniqueAreas, DEFAULT_LOCALE).catch(() => undefined);
    }
    const missing = uniqueAreas.filter((area) => !loaded.has(area));
    if (missing.length === 0) return;
    await Promise.all(
        missing.map((area) => {
            const key = `${locale}:${area}`;
            let pending = pendingAreaLoads.get(key);
            if (!pending) {
                pending = (async () => {
                    const messages = await loadAreaBundle(area, locale);
                    const bundle = area === "accountSettings" ? { account: { settings: messages } } : { [area]: messages };
                    i18n.addResourceBundle(locale, "translation", bundle, true, true);
                    loaded.add(area);
                    notifyI18nAreasChange();
                })().finally(() => {
                    pendingAreaLoads.delete(key);
                });
                pendingAreaLoads.set(key, pending);
            }
            return pending;
        }),
    );
}

async function loadNonDefaultLocaleBundle(locale: Exclude<AppLocale, "zh-CN">) {
    switch (locale) {
        case "en-US": {
            const [core, account] = await Promise.all([import("./messages/en-US"), import("./messages/areas/account/en-US")]);
            return { ...core.enUS, account: { ...account.enUS } };
        }
        case "fr-FR": {
            const [core, account] = await Promise.all([import("./messages/fr-FR"), import("./messages/areas/account/fr-FR")]);
            return { ...core.frFR, account: { ...account.frFR } };
        }
        case "de-DE": {
            const [core, account] = await Promise.all([import("./messages/de-DE"), import("./messages/areas/account/de-DE")]);
            return { ...core.deDE, account: { ...account.deDE } };
        }
        case "ja-JP": {
            const [core, account] = await Promise.all([import("./messages/ja-JP"), import("./messages/areas/account/ja-JP")]);
            return { ...core.jaJP, account: { ...account.jaJP } };
        }
        case "ko-KR": {
            const [core, account] = await Promise.all([import("./messages/ko-KR"), import("./messages/areas/account/ko-KR")]);
            return { ...core.koKR, account: { ...account.koKR } };
        }
    }
}

const initialResources: Resource = {
    "zh-CN": { translation: buildCoreZhCNBundle() },
};

/**
 * 应用唯一的 i18next 实例。默认仅同步内联核心简体中文（兼作回退语言），
 * 非首屏页面区域词表按路由/弹窗按需加载，其余 5 种语言按当前设备偏好动态分片加载。
 */
export const i18n = i18next.createInstance();

void i18n.use(initReactI18next).init({
    resources: initialResources,
    lng: useLocaleStore.getState().locale,
    fallbackLng: DEFAULT_LOCALE,
    initAsync: false,
    returnNull: false,
    interpolation: { escapeValue: false },
});

export async function ensureLocaleLoaded(locale: AppLocale = currentLocale()): Promise<void> {
    if (locale !== "zh-CN" && !loadedLocales.has(locale)) {
        let pending = pendingLocaleLoads.get(locale);
        if (!pending) {
            pending = (async () => {
                const messages = await loadNonDefaultLocaleBundle(locale);
                i18n.addResourceBundle(
                    locale,
                    "translation",
                    {
                        ...messages,
                        membership: membershipMessages[locale],
                    },
                    true,
                    true,
                );
                loadedLocales.add(locale);
                notifyI18nAreasChange();
            })().finally(() => {
                pendingLocaleLoads.delete(locale);
            });
            pendingLocaleLoads.set(locale, pending);
        }
        await pending;
    }
    if (activatedAreas.size > 0) {
        await ensureI18nAreas(Array.from(activatedAreas), locale);
    }
    if (useLocaleStore.getState().locale === locale && i18n.language !== locale) {
        await i18n.changeLanguage(locale);
    }
}

// 若初始设备偏好非简体中文，启动后立刻触发按需加载（入口也会 await ensureLocaleLoaded）。
if (useLocaleStore.getState().locale !== "zh-CN") {
    void ensureLocaleLoaded(useLocaleStore.getState().locale).catch((error) => {
        console.warn("[i18n] initial locale load failed", error);
    });
}

useLocaleStore.subscribe((state, previous) => {
    if (state.locale === previous.locale) return;
    if (loadedLocales.has(state.locale) && hasI18nAreasLoaded(Array.from(activatedAreas), state.locale)) {
        void i18n.changeLanguage(state.locale);
    } else {
        void ensureLocaleLoaded(state.locale).catch((error) => {
            console.warn("[i18n] locale change load failed", error);
        });
    }
});

/** 当前界面语言；用于 Intl 日期与数字格式化。 */
export function currentLocale(): AppLocale {
    return useLocaleStore.getState().locale;
}

/** 非组件代码（服务层、工具函数）使用的翻译函数。 */
export function translate(key: string, options?: Record<string, unknown>): string {
    return i18n.t(key, options) as string;
}

/**
 * 用户切换界面语言：保存偏好后整页刷新。部分文案在模块加载或缓存数据里生成，
 * 只靠组件重渲染会出现新旧语言混排；刷新保证整页使用同一种语言。
 */
export function switchLocale(next: AppLocale) {
    if (next === currentLocale()) return;
    useLocaleStore.getState().setLocale(next);
    if (typeof window !== "undefined") window.location.reload();
}
