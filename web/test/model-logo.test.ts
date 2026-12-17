import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { resolve } from "node:path";

describe("模型 Logo 选择器", () => {
    test("库目录中的 Logo 都有选择器可按需加载的组件，避免升级后静默丢失", () => {
        const toc = JSON.parse(readFileSync(resolve(import.meta.dir, "../node_modules/@lobehub/icons/es/toc.json"), "utf8")) as Array<{ group: string; id: string }>;
        const missingIds = toc
            .filter((item) => ["model", "provider", "application"].includes(item.group))
            .filter((item) => !["Mono", "Color"].some((variant) => existsSync(resolve(import.meta.dir, `../node_modules/@lobehub/icons/es/${item.id}/components/${variant}.js`))))
            .map((item) => item.id);
        expect(missingIds).toEqual([]);
    });

    test("使用 Vite 可识别的直接 glob 并包含前台模型 Logo 数据源，且 ModelLogo 不静态引入目录表", () => {
        const loadersSource = readFileSync(resolve(import.meta.dir, "../src/components/model-logo-loaders.ts"), "utf8");
        const logoSource = readFileSync(resolve(import.meta.dir, "../src/components/model-logo.tsx"), "utf8");
        const pickerSource = readFileSync(resolve(import.meta.dir, "../src/components/model-icon-picker.tsx"), "utf8");
        const toc = JSON.parse(readFileSync(resolve(import.meta.dir, "../node_modules/@lobehub/icons/es/toc.json"), "utf8")) as Array<{ group: string; id: string }>;
        const options = toc.filter((item) => item.group === "model" || item.group === "provider" || item.group === "application");

        expect(loadersSource).toContain('import.meta.glob("../../node_modules/@lobehub/icons/es/*/components/Mono.js"');
        expect(loadersSource).not.toContain("import.meta.glob?.(");
        expect(loadersSource).toContain('"Bun" in globalThis');
        expect(loadersSource).not.toContain("typeof import.meta.glob");
        expect(logoSource).not.toContain("@lobehub/icons/es/toc");
        expect(logoSource).not.toContain("ModelIconPicker");
        expect(pickerSource).toContain("@lobehub/icons/es/toc");
        expect(options.length).toBeGreaterThan(300);
        expect(options.some((item) => item.id === "OpenAI")).toBe(true);
        expect(options.some((item) => item.id === "AgnesAI")).toBe(true);
        expect(existsSync(resolve(import.meta.dir, "../node_modules/@lobehub/icons/es/OpenAI/components/Mono.js"))).toBe(true);
        expect(existsSync(resolve(import.meta.dir, "../node_modules/@lobehub/icons/es/AgnesAI/components/Mono.js"))).toBe(true);
    });
});
