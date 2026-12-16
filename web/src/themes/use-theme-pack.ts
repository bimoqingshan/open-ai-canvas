import { useSyncExternalStore } from "react";
import { useEffectiveSkin } from "@/stores/use-appearance-preferences-store";

import { subscribeThemePacks, themePackFor, themePacksVersion } from "./registry";

/** 个人选定的主题优先，否则使用站点主题；主题包懒加载完成后自动触发重渲染。 */
export function useThemePack() {
    const skinId = useEffectiveSkin().id;
    useSyncExternalStore(subscribeThemePacks, themePacksVersion, themePacksVersion);
    return themePackFor(skinId);
}
