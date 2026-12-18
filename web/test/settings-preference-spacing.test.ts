import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

test("settings page drops the page header copy and audio preference blocks", () => {
    const shell = readFileSync(resolve(import.meta.dir, "../src/pages/settings/index.tsx"), "utf8");
    const preferences = readFileSync(resolve(import.meta.dir, "../src/pages/settings/preferences-pane.tsx"), "utf8");
    for (const source of [shell, preferences]) {
        expect(source).not.toContain("创作偏好");
        expect(source).not.toContain("配置默认模型、生成参数和素材存储。");
        expect(source).not.toContain("音频默认值");
        expect(source).not.toContain("音频指令");
        expect(source).not.toContain("默认音频指令");
    }
    expect(shell).toContain("<PreferencesPane />");
    expect(preferences).toContain('t("settings.preferences.imageCount")');
    expect(preferences).toContain("settings-preference-heading");
});

test("wallet tabs and preference blocks keep a visible gap from neighboring surfaces", () => {
    const css = readFileSync(resolve(import.meta.dir, "../src/styles/features/settings-page.css"), "utf8");
    const walletCss = readFileSync(resolve(import.meta.dir, "../src/styles/features/workspace-wallet-modal.css"), "utf8");
    // 钱包页面在受限宽度内居中，标签栏与内容区各自管理垂直间距。
    const rule = (source: string, selector: string) => source.split(`${selector} {`)[1]?.split("}")[0] ?? "";
    expect(rule(walletCss, ".workspace-wallet-header")).toContain("width: min(calc(100% - 48px), 760px);");
    expect(rule(walletCss, ".workspace-wallet-header")).toContain("padding: 20px 0 12px;");
    expect(rule(walletCss, ".workspace-wallet-tabs")).toContain("margin: 0 auto;");
    expect(rule(walletCss, ".workspace-wallet-content")).toContain("margin: 12px auto 20px;");
    expect(rule(css, ".settings-preference-heading")).toContain("margin-bottom: var(--space-5);");
    expect(css).toContain(".app-user-workspace.settings-page .settings-preference-block {\n    padding: 20px 20px 12px;");
});
