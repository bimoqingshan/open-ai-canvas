import localforage from "localforage";
import type { StateStorage } from "zustand/middleware";

import { assertCurrentUserSession, captureUserSession, isUserScopedPersistenceSuppressed, scopedStorageKey } from "@/lib/user-scope";

localforage.config({
    name: "yingce",
    storeName: "app_state",
});

// 签名访问地址使用独立 IndexedDB object store，避免数百条短生命周期签名 URL 混入 app_state 影响画布/素材状态读写。
export const resourceAccessLocalForage = localforage.createInstance({
    name: "yingce",
    storeName: "resource_access",
});

// localforage 需要 localStorage / indexedDB 等浏览器存储驱动；测试进程等环境可能只有 window 而无存储 API，
// 此时直接跳过读写，避免 localforage 内部回退并输出 "No available storage method found"。
function browserStorageAvailable(): boolean {
    if (typeof window === "undefined") return false;
    return typeof window.localStorage !== "undefined" || typeof window.indexedDB !== "undefined";
}

function isMissingGlobalDriverError(error: unknown): boolean {
    return typeof globalThis.localStorage === "undefined" && typeof globalThis.indexedDB === "undefined" && error instanceof Error && error.message === "No available storage method found.";
}

function createScopedForageStorage(instance: typeof localforage, scope?: string): StateStorage & { keys: () => Promise<string[]> } {
    const keyFor = (name: string) => scopedStorageKey(name, scope);
    return {
        getItem: async (name) => {
            if (!browserStorageAvailable()) return null;
            const session = captureUserSession(true);
            try {
                const value = await instance.getItem<string>(scopedStorageKey(name, scope ?? session.scope));
                assertCurrentUserSession(session, true);
                return value || null;
            } catch (error) {
                if (isMissingGlobalDriverError(error)) return null;
                throw error;
            }
        },
        setItem: async (name, value) => {
            if (!browserStorageAvailable()) return;
            if (isUserScopedPersistenceSuppressed()) return;
            try {
                await instance.setItem(keyFor(name), value);
            } catch (error) {
                if (isMissingGlobalDriverError(error)) return;
                throw error;
            }
        },
        removeItem: async (name) => {
            if (!browserStorageAvailable()) return;
            if (isUserScopedPersistenceSuppressed()) return;
            try {
                await instance.removeItem(keyFor(name));
            } catch (error) {
                if (isMissingGlobalDriverError(error)) return;
                throw error;
            }
        },
        keys: async () => {
            if (!browserStorageAvailable()) return [];
            const suffix = scopedStorageKey("", scope);
            try {
                const allKeys = await instance.keys();
                return allKeys.filter((key) => key.endsWith(suffix)).map((key) => key.slice(0, -suffix.length));
            } catch (error) {
                if (isMissingGlobalDriverError(error)) return [];
                throw error;
            }
        },
    };
}

export function localForageStorageForScope(scope?: string): StateStorage {
    return createScopedForageStorage(localforage, scope);
}

export function resourceAccessStorageForScope(scope?: string): StateStorage & { keys?: () => Promise<string[]> } {
    return createScopedForageStorage(resourceAccessLocalForage, scope);
}

export const localForageStorage: StateStorage = localForageStorageForScope();
