import type { ComponentType, SVGProps } from "react";

import { createModelLogoResolver } from "@/lib/model-logo-id";

export type LobeIconComponent = ComponentType<SVGProps<SVGSVGElement> & { size?: number | string }>;

// 优先使用品牌原色，缺少彩色版本时使用 Mono。不能使用 eager glob：目录有数百个模块，
// eager 会让每次进入工作区都发起数百个开发模块请求，即使用户从未打开 Logo 选择器。
const iconModules = "Bun" in globalThis ? {} : import.meta.glob("../../node_modules/@lobehub/icons/es/*/components/Mono.js", { import: "default" });
const colorIconModules = "Bun" in globalThis ? {} : import.meta.glob("../../node_modules/@lobehub/icons/es/*/components/Color.js", { import: "default" });

export const iconLoaders = Object.fromEntries(
    [...Object.entries(iconModules), ...Object.entries(colorIconModules)]
        .map(([path, loader]) => [path.match(/\/([^/]+)\/components\/(?:Mono|Color)\.js$/)?.[1], loader])
        .filter((entry): entry is [string, () => Promise<LobeIconComponent>] => Boolean(entry[0] && entry[1])),
) as Record<string, () => Promise<LobeIconComponent>>;

export const resolveModelLogoId = createModelLogoResolver(Object.keys(iconLoaders));

const iconRegistry = new Map<string, LobeIconComponent>();
const iconLoadPromises = new Map<string, Promise<LobeIconComponent | undefined>>();

export function getCachedModelLogo(rawIcon?: string): LobeIconComponent | undefined {
    const icon = resolveModelLogoId(rawIcon);
    return icon ? iconRegistry.get(icon) : undefined;
}

export function loadModelLogo(rawIcon?: string): Promise<LobeIconComponent | undefined> {
    const icon = resolveModelLogoId(rawIcon);
    if (!icon) return Promise.resolve(undefined);
    const cached = iconRegistry.get(icon);
    if (cached) return Promise.resolve(cached);
    const existing = iconLoadPromises.get(icon);
    if (existing) return existing;
    const loader = iconLoaders[icon];
    if (!loader) return Promise.resolve(undefined);
    const promise = loader()
        .then((module) => {
            const loaded = (module as unknown as { default?: LobeIconComponent }).default || module;
            iconRegistry.set(icon, loaded);
            return loaded;
        })
        .catch(() => {
            // 加载失败后移出缓存，允许后续渲染重试（避免一次网络抖动永久降级为占位图标）。
            iconLoadPromises.delete(icon);
            return undefined;
        });
    iconLoadPromises.set(icon, promise);
    return promise;
}
