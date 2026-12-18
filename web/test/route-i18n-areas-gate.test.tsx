import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

describe("RouteI18nAreasGate and i18n startup resilience", () => {
    test("uses useSyncExternalStore without render-phase side effects or stuck error loops", () => {
        const router = readFileSync(resolve(import.meta.dir, "../src/router.tsx"), "utf8");
        const gateBlock = router.slice(router.indexOf("function RouteI18nAreasGate"), router.indexOf("function deferred"));

        expect(gateBlock).toContain("useSyncExternalStore(subscribeI18nAreas, getI18nAreasVersion, getI18nAreasVersion)");
        expect(gateBlock).toContain("PageResourceErrorState");
        expect(gateBlock).not.toMatch(/if\s*\(!loadedNow\b[^}]*ensureI18nAreas/);
        expect(gateBlock).toContain("if (hasI18nAreasLoaded(areas, locale)) return;");
    });

    test("subscribes to i18n area updates and catches initial locale load rejections", () => {
        const i18nSource = readFileSync(resolve(import.meta.dir, "../src/i18n/index.ts"), "utf8");

        expect(i18nSource).toContain("export function subscribeI18nAreas(");
        expect(i18nSource).toContain("export function getI18nAreasVersion(");
        expect(i18nSource).toContain("notifyI18nAreasChange()");
        expect(i18nSource).toMatch(/ensureLocaleLoaded\(useLocaleStore\.getState\(\)\.locale\)\.catch\(/);
    });

    test("global sidebar uses core nav.sidebar keys instead of lazy create area keys", () => {
        const nav = readFileSync(resolve(import.meta.dir, "../src/components/layout/workspace-sidebar-nav.tsx"), "utf8");
        const history = readFileSync(resolve(import.meta.dir, "../src/components/layout/workspace-sidebar-history.tsx"), "utf8");

        expect(nav).not.toContain('t("create.');
        expect(history).not.toContain('t("create.');
        expect(history).not.toContain("t(`create.");
        expect(nav).toContain('t("nav.sidebar.newProject")');
        expect(nav).toContain('t("nav.sidebar.contactUs")');
        expect(history).toContain('t("nav.sidebar.untitledCanvas")');
        expect(history).toContain("t(`nav.sidebar.mode.${item.mode}`)");
    });
});
