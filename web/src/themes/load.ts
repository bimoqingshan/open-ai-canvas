// 仅预先登记各主题包的轻量皮肤元数据（无 CSS / 字体 / SVG 组件），
// 真正的主题包样式与画布/图标资源按当前选中的 skin.id 懒加载，避免默认经典主题首屏阻塞 300KB+ 样式与字体规则。
import { LONGYING_INK_SKIN, LONGYING_INK_SKIN_ID } from "./longying-ink/skin";
import { YUNHE_XIANGUAN_SKIN, YUNHE_XIANGUAN_SKIN_ID } from "./yunhe-xianguan/skin";
import { registerThemePackMeta, themePackFor } from "./registry";
import type { ThemePack } from "./types";

registerThemePackMeta({ id: LONGYING_INK_SKIN_ID, name: "龙影水墨", skin: LONGYING_INK_SKIN });
registerThemePackMeta({ id: YUNHE_XIANGUAN_SKIN_ID, name: "云鹤仙观", skin: YUNHE_XIANGUAN_SKIN });

const themePackLoaders = import.meta.glob("./*/index.ts");
const pendingLoads = new Map<string, Promise<ThemePack | undefined>>();

export async function ensureThemePackLoaded(skinId: string | null | undefined): Promise<ThemePack | undefined> {
    if (!skinId || skinId === "classic") return undefined;
    const existing = themePackFor(skinId);
    if (existing) return existing;
    const loader = themePackLoaders[`./${skinId}/index.ts`];
    if (!loader) return undefined;
    let pending = pendingLoads.get(skinId);
    if (!pending) {
        pending = loader()
            .then(() => themePackFor(skinId))
            .finally(() => {
                pendingLoads.delete(skinId);
            });
        pendingLoads.set(skinId, pending);
    }
    return pending;
}
