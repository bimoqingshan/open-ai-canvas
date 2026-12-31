import { describe, expect, it } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { scopedStorageKey } from "@/lib/user-scope";
import { clearPersistedUserConfigSecrets } from "@/hooks/use-workspace-logout";
import { CONFIG_STORE_KEY } from "@/stores/use-config-store";

describe("release readiness frontend regressions", () => {
    it("clears personal and team persisted config store keys for the signing-out user without touching other users", () => {
        const storage = new Map<string, string>();
        const mockLocalStorage = {
            get length() {
                return storage.size;
            },
            key(index: number) {
                return Array.from(storage.keys())[index] ?? null;
            },
            getItem(key: string) {
                return storage.get(key) ?? null;
            },
            setItem(key: string, value: string) {
                storage.set(key, value);
            },
            removeItem(key: string) {
                storage.delete(key);
            },
            clear() {
                storage.clear();
            },
        };
        const previousWindow = globalThis.window;
        (globalThis as unknown as { window: { localStorage: typeof mockLocalStorage } }).window = {
            localStorage: mockLocalStorage,
        };
        try {
            const personalKey = scopedStorageKey(CONFIG_STORE_KEY, "user-1");
            const teamAKey = scopedStorageKey(CONFIG_STORE_KEY, "user-1:team:team-a");
            const teamBKey = scopedStorageKey(CONFIG_STORE_KEY, "user-1:team:team-b");
            const otherUserKey = scopedStorageKey(CONFIG_STORE_KEY, "user-2");
            const otherUserTeamKey = scopedStorageKey(CONFIG_STORE_KEY, "user-2:team:team-a");

            storage.set(personalKey, '{"state":{"apiKey":"sk-1"}}');
            storage.set(teamAKey, '{"state":{"apiKey":"sk-1a"}}');
            storage.set(teamBKey, '{"state":{"apiKey":"sk-1b"}}');
            storage.set(otherUserKey, '{"state":{"apiKey":"sk-2"}}');
            storage.set(otherUserTeamKey, '{"state":{"apiKey":"sk-2a"}}');

            clearPersistedUserConfigSecrets("user-1:team:team-a");

            expect(storage.has(personalKey)).toBe(false);
            expect(storage.has(teamAKey)).toBe(false);
            expect(storage.has(teamBKey)).toBe(false);
            expect(storage.has(otherUserKey)).toBe(true);
            expect(storage.has(otherUserTeamKey)).toBe(true);
        } finally {
            (globalThis as unknown as { window: typeof previousWindow }).window = previousWindow;
        }
    });

    it("installs @pixi/unsafe-eval before constructing PIXI.Application under strict CSP", () => {
        const source = readFileSync(resolve(import.meta.dir, "../src/components/canvas/live2d-avatar.tsx"), "utf8");
        expect(source).toContain('import("@pixi/unsafe-eval")');
        expect(source).toContain("installPixiUnsafeEval(PIXI)");
        expect(source.indexOf("installPixiUnsafeEval(PIXI)")).toBeLessThan(source.indexOf("new PIXI.Application"));
    });

    it("applies canvas-agent-launcher-media and is-poster-only for builtinIdlePosterOnly state", () => {
        const tsx = readFileSync(resolve(import.meta.dir, "../src/components/canvas/canvas-agent-launcher.tsx"), "utf8");
        const css = readFileSync(resolve(import.meta.dir, "../src/components/canvas/canvas-agent-launcher.css"), "utf8");
        expect(tsx).toContain('(media || staticImage || bundleManifestLoading || builtinIdlePosterOnly) && "canvas-agent-launcher-media"');
        expect(tsx).toContain('keepsAvatarSize && builtinIdlePosterOnly && "is-poster-only"');
        expect(css).toContain(".canvas-agent-launcher-media:not(.is-loading):not(.is-poster-only) > .canvas-agent-launcher-poster");
    });

    it("resolves persisted themeMode (dark/light/system) in index.html boot anti-flash script", () => {
        const html = readFileSync(resolve(import.meta.dir, "../index.html"), "utf8");
        expect(html).toContain("s.state.themeMode");
        expect(html).toContain("prefers-color-scheme: dark");
    });
});
