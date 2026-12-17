import { describe, expect, test } from "bun:test";

import { resourceAccessLocalForage, resourceAccessStorageForScope } from "@/lib/localforage-storage";
import { scopedStorageKey } from "@/lib/user-scope";

describe("scoped localforage keys", () => {
    test("lists only logical keys belonging to the requested user scope", async () => {
        const previousWindow = globalThis.window;
        const backing = new Map<string, string>();
        const origKeys = resourceAccessLocalForage.keys;
        const origGet = resourceAccessLocalForage.getItem;
        const origSet = resourceAccessLocalForage.setItem;
        const origRemove = resourceAccessLocalForage.removeItem;

        (globalThis as unknown as { window: { localStorage: Record<string, unknown> } }).window = {
            localStorage: {},
        };
        resourceAccessLocalForage.keys = async () => Array.from(backing.keys());
        resourceAccessLocalForage.getItem = async <T>(key: string) => (backing.get(key) ?? null) as T;
        resourceAccessLocalForage.setItem = async <T>(key: string, value: T) => {
            backing.set(key, String(value));
            return value;
        };
        resourceAccessLocalForage.removeItem = async (key: string) => {
            backing.delete(key);
        };

        try {
            const storageA = resourceAccessStorageForScope("user-a");
            const storageB = resourceAccessStorageForScope("user-b");
            await storageA.setItem("resource-access-v1:res-1:original", '{"url":"a"}');
            await storageA.setItem("resource-access-v3:res-2:thumbnail", '{"url":"a2"}');
            await storageB.setItem("resource-access-v1:res-3:original", '{"url":"b"}');

            expect(backing.has(scopedStorageKey("resource-access-v1:res-1:original", "user-a"))).toBe(true);
            const keysA = await storageA.keys?.();
            const keysB = await storageB.keys?.();
            expect(keysA?.sort()).toEqual(["resource-access-v1:res-1:original", "resource-access-v3:res-2:thumbnail"]);
            expect(keysB).toEqual(["resource-access-v1:res-3:original"]);
        } finally {
            resourceAccessLocalForage.keys = origKeys;
            resourceAccessLocalForage.getItem = origGet;
            resourceAccessLocalForage.setItem = origSet;
            resourceAccessLocalForage.removeItem = origRemove;
            (globalThis as unknown as { window: typeof previousWindow }).window = previousWindow;
        }
    });
});
