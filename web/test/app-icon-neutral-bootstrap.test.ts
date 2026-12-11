import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const readProjectFile = (relative: string) => readFileSync(new URL(`../${relative}`, import.meta.url), "utf8");

// 首页标题、描述、OG 和图标由后端按后台「站点及外观」替换（见
// backend/internal/handler/site_index.go）。静态 HTML 里的标记块有两个用途：
// 给后端提供可替换的边界，以及后端不可用时回落内置品牌。搜索引擎不执行 JS，
// 所以块内必须是真实可抓取的光栅图标，不能是空的 data URL。
describe("app icon bootstrap", () => {
    const indexHtml = readProjectFile("index.html");
    const appearanceStore = readProjectFile("src/stores/use-appearance-store.ts");

    test("index.html declares crawlable default icons inside the metadata block", () => {
        expect(indexHtml).not.toContain('href="data:,"');
        expect(indexHtml).toContain("<!--site-metadata:start-->");
        expect(indexHtml).toContain("<!--site-metadata:end-->");
        expect(indexHtml).toContain('<link rel="icon" href="/favicon.ico" sizes="any" />');
        expect(indexHtml).toContain('<link rel="icon" href="/favicon-light.png" type="image/png" media="(prefers-color-scheme: light)" />');
        expect(indexHtml).toContain('<link rel="icon" href="/favicon-dark.png" type="image/png" media="(prefers-color-scheme: dark)" />');
        expect(indexHtml).toContain('<link rel="apple-touch-icon" href="/apple-touch-icon.png" />');
    });

    test("the static default never points at the runtime brand logo", () => {
        expect(indexHtml).not.toContain('href="/logo.svg"');
    });

    test("the appearance store keeps writing the configured brand icon", () => {
        expect(appearanceStore).toContain("querySelectorAll<HTMLLinkElement>('link[rel~=\"icon\"]')");
        expect(appearanceStore).toContain("favicon.href = appearanceFaviconURL(");
        expect(appearanceStore).toContain('favicon.removeAttribute("type")');
        expect(appearanceStore).toContain('favicon.removeAttribute("sizes")');
        expect(appearanceStore).toContain('favicon.removeAttribute("media")');
        expect(appearanceStore).toContain("duplicate.remove()");
    });
});
