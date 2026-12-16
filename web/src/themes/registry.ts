import type { SkinDefinition } from "@/lib/skin-themes";
import type { ThemePack } from "./types";

export type ThemePackMeta = {
    id: string;
    name: string;
    skin: SkinDefinition;
};

const packs = new Map<string, ThemePack>();
const metas = new Map<string, ThemePackMeta>();
const listeners = new Set<() => void>();
let snapshotVersion = 0;

function notifyThemePackListeners() {
    snapshotVersion += 1;
    for (const listener of listeners) listener();
}

export function subscribeThemePacks(listener: () => void) {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
}

export function themePacksVersion() {
    return snapshotVersion;
}

/** 登记轻量皮肤元数据（不含样式与组件），供外观下拉与皮肤令牌即时解析。 */
export function registerThemePackMeta(meta: ThemePackMeta) {
    metas.set(meta.id, meta);
}

/** 主题包在自己的 index.ts 里调用；同一 id 重复登记时以后一次为准。 */
export function registerThemePack(pack: ThemePack) {
    packs.set(pack.id, pack);
    metas.set(pack.id, { id: pack.id, name: pack.name, skin: pack.skin });
    notifyThemePackListeners();
}

export function themePackFor(skinId: string | null | undefined): ThemePack | undefined {
    return skinId ? packs.get(skinId) : undefined;
}

export function themeSkinFor(skinId: string | null | undefined): SkinDefinition | undefined {
    if (!skinId) return undefined;
    return packs.get(skinId)?.skin ?? metas.get(skinId)?.skin;
}

export function registeredThemePacks(): ThemePackMeta[] {
    const merged = new Map<string, ThemePackMeta>(metas);
    for (const [id, pack] of packs) {
        merged.set(id, { id, name: pack.name, skin: pack.skin });
    }
    return [...merged.values()];
}
