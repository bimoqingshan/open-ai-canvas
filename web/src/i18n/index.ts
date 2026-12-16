import i18next, { type Resource } from "i18next";
import { initReactI18next } from "react-i18next";

import { useLocaleStore } from "@/stores/use-locale-store";
import { DEFAULT_LOCALE, type AppLocale } from "./locales";
import { zhCN } from "./messages/zh-CN";
import { zhCN as createZhCN } from "./messages/areas/create/zh-CN";
import { zhCN as libraryZhCN } from "./messages/areas/library/zh-CN";
import { zhCN as accountZhCN } from "./messages/areas/account/zh-CN";
import { zhCN as canvasPageZhCN } from "./messages/areas/canvasPage/zh-CN";
import { zhCN as canvasAZhCN } from "./messages/areas/canvasA/zh-CN";
import { zhCN as canvasBZhCN } from "./messages/areas/canvasB/zh-CN";
import { zhCN as canvasCZhCN } from "./messages/areas/canvasC/zh-CN";
import { zhCN as dramaZhCN } from "./messages/areas/drama/zh-CN";
import { zhCN as ecommerceZhCN } from "./messages/areas/ecommerce/zh-CN";
import { personalAppearanceMessages } from "./personal-appearance-messages";
import { personalAvatarMessages } from "./personal-avatar-messages";
import { membershipMessages } from "./membership-messages";

function buildZhCNBundle() {
    return {
        ...zhCN,
        personalAppearance: personalAppearanceMessages["zh-CN"],
        personalAvatar: personalAvatarMessages["zh-CN"],
        membership: membershipMessages["zh-CN"],
        create: createZhCN,
        library: libraryZhCN,
        account: accountZhCN,
        canvasPage: canvasPageZhCN,
        canvasA: canvasAZhCN,
        canvasB: canvasBZhCN,
        canvasC: canvasCZhCN,
        drama: dramaZhCN,
        ecommerce: ecommerceZhCN,
    };
}

const loadedLocales = new Set<AppLocale>(["zh-CN"]);
const pendingLocaleLoads = new Map<AppLocale, Promise<void>>();

async function loadNonDefaultLocaleBundle(locale: Exclude<AppLocale, "zh-CN">) {
    switch (locale) {
        case "en-US": {
            const [core, create, library, account, canvasPage, canvasA, canvasB, canvasC, drama, ecommerce] = await Promise.all([
                import("./messages/en-US"),
                import("./messages/areas/create/en-US"),
                import("./messages/areas/library/en-US"),
                import("./messages/areas/account/en-US"),
                import("./messages/areas/canvasPage/en-US"),
                import("./messages/areas/canvasA/en-US"),
                import("./messages/areas/canvasB/en-US"),
                import("./messages/areas/canvasC/en-US"),
                import("./messages/areas/drama/en-US"),
                import("./messages/areas/ecommerce/en-US"),
            ]);
            return { ...core.enUS, create: create.enUS, library: library.enUS, account: account.enUS, canvasPage: canvasPage.enUS, canvasA: canvasA.enUS, canvasB: canvasB.enUS, canvasC: canvasC.enUS, drama: drama.enUS, ecommerce: ecommerce.enUS };
        }
        case "fr-FR": {
            const [core, create, library, account, canvasPage, canvasA, canvasB, canvasC, drama, ecommerce] = await Promise.all([
                import("./messages/fr-FR"),
                import("./messages/areas/create/fr-FR"),
                import("./messages/areas/library/fr-FR"),
                import("./messages/areas/account/fr-FR"),
                import("./messages/areas/canvasPage/fr-FR"),
                import("./messages/areas/canvasA/fr-FR"),
                import("./messages/areas/canvasB/fr-FR"),
                import("./messages/areas/canvasC/fr-FR"),
                import("./messages/areas/drama/fr-FR"),
                import("./messages/areas/ecommerce/fr-FR"),
            ]);
            return { ...core.frFR, create: create.frFR, library: library.frFR, account: account.frFR, canvasPage: canvasPage.frFR, canvasA: canvasA.frFR, canvasB: canvasB.frFR, canvasC: canvasC.frFR, drama: drama.frFR, ecommerce: ecommerce.frFR };
        }
        case "de-DE": {
            const [core, create, library, account, canvasPage, canvasA, canvasB, canvasC, drama, ecommerce] = await Promise.all([
                import("./messages/de-DE"),
                import("./messages/areas/create/de-DE"),
                import("./messages/areas/library/de-DE"),
                import("./messages/areas/account/de-DE"),
                import("./messages/areas/canvasPage/de-DE"),
                import("./messages/areas/canvasA/de-DE"),
                import("./messages/areas/canvasB/de-DE"),
                import("./messages/areas/canvasC/de-DE"),
                import("./messages/areas/drama/de-DE"),
                import("./messages/areas/ecommerce/de-DE"),
            ]);
            return { ...core.deDE, create: create.deDE, library: library.deDE, account: account.deDE, canvasPage: canvasPage.deDE, canvasA: canvasA.deDE, canvasB: canvasB.deDE, canvasC: canvasC.deDE, drama: drama.deDE, ecommerce: ecommerce.deDE };
        }
        case "ja-JP": {
            const [core, create, library, account, canvasPage, canvasA, canvasB, canvasC, drama, ecommerce] = await Promise.all([
                import("./messages/ja-JP"),
                import("./messages/areas/create/ja-JP"),
                import("./messages/areas/library/ja-JP"),
                import("./messages/areas/account/ja-JP"),
                import("./messages/areas/canvasPage/ja-JP"),
                import("./messages/areas/canvasA/ja-JP"),
                import("./messages/areas/canvasB/ja-JP"),
                import("./messages/areas/canvasC/ja-JP"),
                import("./messages/areas/drama/ja-JP"),
                import("./messages/areas/ecommerce/ja-JP"),
            ]);
            return { ...core.jaJP, create: create.jaJP, library: library.jaJP, account: account.jaJP, canvasPage: canvasPage.jaJP, canvasA: canvasA.jaJP, canvasB: canvasB.jaJP, canvasC: canvasC.jaJP, drama: drama.jaJP, ecommerce: ecommerce.jaJP };
        }
        case "ko-KR": {
            const [core, create, library, account, canvasPage, canvasA, canvasB, canvasC, drama, ecommerce] = await Promise.all([
                import("./messages/ko-KR"),
                import("./messages/areas/create/ko-KR"),
                import("./messages/areas/library/ko-KR"),
                import("./messages/areas/account/ko-KR"),
                import("./messages/areas/canvasPage/ko-KR"),
                import("./messages/areas/canvasA/ko-KR"),
                import("./messages/areas/canvasB/ko-KR"),
                import("./messages/areas/canvasC/ko-KR"),
                import("./messages/areas/drama/ko-KR"),
                import("./messages/areas/ecommerce/ko-KR"),
            ]);
            return { ...core.koKR, create: create.koKR, library: library.koKR, account: account.koKR, canvasPage: canvasPage.koKR, canvasA: canvasA.koKR, canvasB: canvasB.koKR, canvasC: canvasC.koKR, drama: drama.koKR, ecommerce: ecommerce.koKR };
        }
    }
}

const initialResources: Resource = {
    "zh-CN": { translation: buildZhCNBundle() },
};

/**
 * 应用唯一的 i18next 实例。默认仅同步内联简体中文（兼作回退语言），
 * 其余 5 种语言按当前设备偏好动态分片加载，避免首屏打包 1.1MB 全量词表。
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
    if (locale === "zh-CN" || loadedLocales.has(locale)) {
        if (i18n.language !== locale) await i18n.changeLanguage(locale);
        return;
    }
    let pending = pendingLocaleLoads.get(locale);
    if (!pending) {
        pending = (async () => {
            const messages = await loadNonDefaultLocaleBundle(locale);
            i18n.addResourceBundle(
                locale,
                "translation",
                {
                    ...messages,
                    personalAppearance: personalAppearanceMessages[locale],
                    personalAvatar: personalAvatarMessages[locale],
                    membership: membershipMessages[locale],
                },
                true,
                true,
            );
            loadedLocales.add(locale);
        })().finally(() => {
            pendingLocaleLoads.delete(locale);
        });
        pendingLocaleLoads.set(locale, pending);
    }
    await pending;
    if (useLocaleStore.getState().locale === locale && i18n.language !== locale) {
        await i18n.changeLanguage(locale);
    }
}

// 若初始设备偏好非简体中文，启动后立刻触发按需加载（入口也会 await ensureLocaleLoaded）。
if (useLocaleStore.getState().locale !== "zh-CN") {
    void ensureLocaleLoaded(useLocaleStore.getState().locale);
}

useLocaleStore.subscribe((state, previous) => {
    if (state.locale === previous.locale) return;
    if (loadedLocales.has(state.locale)) {
        void i18n.changeLanguage(state.locale);
    } else {
        void ensureLocaleLoaded(state.locale);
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
