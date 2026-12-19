import type { ComponentType, SVGProps } from "react";
import { iconLoaders as generatedIconLoaders } from "virtual:model-logo-loaders";

import { createModelLogoResolver } from "@/lib/model-logo-id";

export type LobeIconComponent = ComponentType<SVGProps<SVGSVGElement> & { size?: number | string }>;

// 构建期由 vite 插件生成唯一变体（优先 Color，缺失时回退 Mono），避免 glob 产出双份死代码分包。
export const iconLoaders: Record<string, () => Promise<LobeIconComponent>> = "Bun" in globalThis ? {} : generatedIconLoaders;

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
