import { afterAll, expect, test } from "bun:test";
import localforage from "localforage";
import { Window } from "happy-dom";
import React, { act } from "react";
import { createRoot } from "react-dom/client";

const dom = new Window({ url: "http://localhost/" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    HTMLElement: dom.HTMLElement,
    Node: dom.Node,
    Event: dom.Event,
    CustomEvent: dom.CustomEvent,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}

const disk = new Map<string, unknown>();
let setItemHook: ((key: string, value: unknown) => Promise<void> | void) | undefined;

localforage.getItem = (async (key: string) => structuredClone(disk.get(key) ?? null)) as typeof localforage.getItem;
localforage.setItem = (async (key: string, value: unknown) => {
    await setItemHook?.(key, value);
    disk.set(key, structuredClone(value));
    return value;
}) as typeof localforage.setItem;
localforage.removeItem = (async (key: string) => {
    disk.delete(key);
}) as typeof localforage.removeItem;

const { apiClient } = await import("@/services/api/request");
const { applyUserSession, CANVAS_NODES_CLIPBOARD_STORAGE_KEY, suspendUserSession } = await import("@/lib/user-session");
const { getActiveUserScope, scopedStorageKey, setActiveUserScope } = await import("@/lib/user-scope");
const { CANVAS_STORE_KEY, flushCanvasStorePersistence, useCanvasStore } = await import("@/stores/canvas/use-canvas-store");
const { evictAssetStoreScopeCaches, flushAssetStorePersistence, useAssetStore } = await import("@/stores/use-asset-store");
const { useInspirationStore } = await import("@/stores/use-inspiration-store");
const { useSyncProgressStore } = await import("@/stores/use-sync-progress-store");
const { useUserStore } = await import("@/stores/use-user-store");
const { CanvasSyncStatus } = await import("@/pages/canvas/canvas-sync-status");

apiClient.defaults.adapter = async (config) => {
    if (config.url === "/model-catalog") {
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { source: "system", channels: [] }, msg: "ok" } };
    }
    return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: {}, msg: "ok" } };
};

afterAll(async () => {
    setItemHook = undefined;
    suspendUserSession();
    await dom.happyDOM.abort();
});

test("flushAssetStorePersistence isolates generationAssetFailures by scope and applyUserSession never deadlocks when flush fails on logout/switch", async () => {
    disk.clear();
    dom.localStorage.clear();
    dom.sessionStorage.clear();
    setItemHook = undefined;

    await applyUserSession({ user: { id: "user-a", username: "a", displayName: "A", role: "user", status: "active" } });
    expect(useUserStore.getState().hydrated).toBe(true);

    // Seed User A data across canvas, asset, inspiration, and scoped clipboard.
    useCanvasStore.getState().createProject("User A Canvas");
    useInspirationStore.getState().createEntry({
        title: "User A Inspiration",
        description: "desc",
        image: "/cover.png",
        mode: "image",
        prompt: "A secret user A prompt with enough length",
    });
    dom.sessionStorage.setItem(scopedStorageKey(CANVAS_NODES_CLIPBOARD_STORAGE_KEY, "user-a"), JSON.stringify({ scope: "user-a", nodes: [{ id: "n1" }], connections: [] }));
    dom.sessionStorage.setItem(CANVAS_NODES_CLIPBOARD_STORAGE_KEY, JSON.stringify({ nodes: [{ id: "legacy" }], connections: [] }));

    // Force user-a localforage writes to fail so addGenerationAsset records a failure for user-a AND canvas/asset flush fails on logout.
    setItemHook = (key) => {
        if (key.includes(":user:user-a")) throw new Error("IndexedDB quota exceeded");
    };
    await expect(
        useAssetStore.getState().addGenerationAsset("eff-a", {
            kind: "text",
            title: "Gen Asset",
            coverUrl: "",
            tags: [],
            data: { content: "x" },
        }),
    ).rejects.toThrow("IndexedDB quota exceeded");
    await expect(flushAssetStorePersistence()).rejects.toThrow("IndexedDB quota exceeded");

    // Switching scope to user-b directly (before eviction) should NOT fail flush for user-b due to user-a's failure.
    setActiveUserScope("user-b");
    await expect(flushAssetStorePersistence()).resolves.toBeUndefined();
    setActiveUserScope("user-a");

    // Now logout while persistence flush is failing -> must NOT deadlock hydrated=false, must clear User A memory and clipboard!
    const prevWarn = console.warn;
    console.warn = () => undefined;
    try {
        await applyUserSession({ user: null });
    } finally {
        console.warn = prevWarn;
        setItemHook = undefined;
    }

    expect(useUserStore.getState().hydrated).toBe(true);
    expect(useUserStore.getState().user).toBeNull();
    expect(getActiveUserScope()).toBe("guest");
    expect(useCanvasStore.getState().projects).toEqual([]);
    expect(useAssetStore.getState().assets).toEqual([]);
    expect(useInspirationStore.getState().custom).toEqual([]);
    expect(dom.sessionStorage.getItem(scopedStorageKey(CANVAS_NODES_CLIPBOARD_STORAGE_KEY, "user-a"))).toBeNull();
    expect(dom.sessionStorage.getItem(CANVAS_NODES_CLIPBOARD_STORAGE_KEY)).toBeNull();
    // Stale generationAssetFailures from user-a must have been evicted.
    setActiveUserScope("user-a");
    await expect(flushAssetStorePersistence()).resolves.toBeUndefined();
    evictAssetStoreScopeCaches();
});

test("重新确认同一账号保留其节点剪贴板，切换账号和会话失效时清除", async () => {
    const user = { id: "copy-a", username: "a", displayName: "A", role: "user", status: "active" } as const;
    await applyUserSession({ user });
    const key = scopedStorageKey(CANVAS_NODES_CLIPBOARD_STORAGE_KEY);
    const other = scopedStorageKey(CANVAS_NODES_CLIPBOARD_STORAGE_KEY, "copy-b");
    dom.sessionStorage.setItem(key, "current");
    dom.sessionStorage.setItem(other, "other");
    dom.sessionStorage.setItem(CANVAS_NODES_CLIPBOARD_STORAGE_KEY, "legacy");
    await applyUserSession({ user });
    expect(dom.sessionStorage.getItem(key)).toBe("current");
    expect(dom.sessionStorage.getItem(other)).toBeNull();
    expect(dom.sessionStorage.getItem(CANVAS_NODES_CLIPBOARD_STORAGE_KEY)).toBeNull();
    await applyUserSession({ user: { ...user, id: "copy-b" } });
    expect(dom.sessionStorage.getItem(key)).toBeNull();
    dom.sessionStorage.setItem(other, "fresh");
    suspendUserSession();
    expect(dom.sessionStorage.getItem(other)).toBeNull();
});

test("useInspirationStore isolates and rehydrates per user scope across account switches", async () => {
    disk.clear();
    dom.localStorage.clear();
    dom.sessionStorage.clear();
    setItemHook = undefined;

    await applyUserSession({ user: { id: "insp-a", username: "ia", displayName: "IA", role: "user", status: "active" } });
    useInspirationStore.getState().createEntry({
        title: "Only For A",
        description: "desc",
        image: "/a.png",
        mode: "image",
        prompt: "Prompt for user A",
    });
    await Bun.sleep(20);
    expect(useInspirationStore.getState().custom.map((item) => item.title)).toEqual(["Only For A"]);

    await applyUserSession({ user: { id: "insp-b", username: "ib", displayName: "IB", role: "user", status: "active" } });
    expect(useInspirationStore.getState().custom).toEqual([]);
    expect(useInspirationStore.getState().hydrated).toBe(true);

    await applyUserSession({ user: { id: "insp-a", username: "ia", displayName: "IA", role: "user", status: "active" } });
    expect(useInspirationStore.getState().custom.map((item) => item.title)).toEqual(["Only For A"]);
});

test("canvas local persistence preserves newer crash-recovery journal queued while an older IndexedDB write is in flight", async () => {
    disk.clear();
    dom.localStorage.clear();
    setItemHook = undefined;

    await applyUserSession({ user: { id: "journal-race-user", username: "jr", displayName: "JR", role: "user", status: "active" } });
    const projectId = useCanvasStore.getState().createProject("Initial");
    await flushCanvasStorePersistence();

    let releaseFirstWrite!: () => void;
    let firstWriteStarted!: () => void;
    const firstStartedPromise = new Promise<void>((resolve) => {
        firstWriteStarted = resolve;
    });
    const firstGate = new Promise<void>((resolve) => {
        releaseFirstWrite = resolve;
    });
    let writeCalls = 0;
    let secondWriteStarted!: () => void;
    const secondStartedPromise = new Promise<void>((resolve) => {
        secondWriteStarted = resolve;
    });
    let releaseSecondWrite!: () => void;
    const secondGate = new Promise<void>((resolve) => {
        releaseSecondWrite = resolve;
    });

    setItemHook = async (key) => {
        if (!key.startsWith(CANVAS_STORE_KEY)) return;
        writeCalls += 1;
        if (writeCalls === 1) {
            firstWriteStarted();
            await firstGate;
        } else if (writeCalls === 2) {
            secondWriteStarted();
            await secondGate;
        }
    };

    try {
        // Edit #1 triggers debounced save; flush starts write #1 immediately and blocks inside storage.setItem.
        useCanvasStore.getState().renameProject(projectId, "Edit 1");
        const flushPromise = flushCanvasStorePersistence();
        await firstStartedPromise;

        // Edit #2 arrives while write #1 is in flight (queues token+1 in pendingCanvasJournals with 150ms timer).
        useCanvasStore.getState().renameProject(projectId, "Edit 2");

        // Let write #1 finish. Write #2 begins and blocks inside storage.setItem.
        releaseFirstWrite();
        await secondStartedPromise;

        // Simulate abrupt tab close/pagehide while write #2 has not finished IndexedDB yet.
        dom.dispatchEvent(new dom.Event("pagehide"));

        const journalKey = Array.from({ length: dom.localStorage.length }, (_, i) => dom.localStorage.key(i)).find((key) => key?.startsWith(`yingce:canvas_store_journal:user:${encodeURIComponent("journal-race-user")}:`));
        expect(journalKey).toBeDefined();
        const savedJournal = JSON.parse(dom.localStorage.getItem(journalKey!) || "{}") as { projects?: Array<{ title?: string }> };
        expect(savedJournal.projects?.[0]?.title).toBe("Edit 2");

        releaseSecondWrite();
        await flushPromise;
    } finally {
        setItemHook = undefined;
    }
});

test("local canvas persistence transitions do not erase cloud errorKind and CanvasSyncStatus renders error indicator", async () => {
    disk.clear();
    dom.localStorage.clear();
    setItemHook = undefined;

    await applyUserSession({ user: { id: "sync-status-user", username: "ss", displayName: "SS", role: "user", status: "active" } });
    const projectId = useCanvasStore.getState().createProject("Status Canvas");
    await flushCanvasStorePersistence();

    useSyncProgressStore.getState().setProjectProgress(projectId, {
        phase: "error",
        errorKind: "resources",
        missingNodeId: "node-missing",
        message: "画布缺少素材，云端保存已暂停",
    });

    // Trigger local persistence pending -> saved cycle.
    useCanvasStore.getState().renameProject(projectId, "Status Canvas Edited");
    expect(useSyncProgressStore.getState().syncingProjects[projectId]?.errorKind).toBe("resources");
    await flushCanvasStorePersistence();
    expect(useSyncProgressStore.getState().syncingProjects[projectId]?.errorKind).toBe("resources");
    expect(useSyncProgressStore.getState().syncingProjects[projectId]?.localPhase).toBe("saved");

    // Verify CanvasSyncStatus renders static error icon (NOT endless spinner) on phase="error" and localPhase="error".
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        useSyncProgressStore.getState().setProjectProgress(projectId, {
            phase: "error",
            errorKind: "network",
            message: "云端同步失败：网关超时",
            localPhase: "saved",
        });
        await act(async () => {
            root.render(React.createElement(CanvasSyncStatus, { projectId }));
        });
        expect(host.innerHTML).toContain("canvas-sync-status-trigger--error");
        expect(host.innerHTML).toContain("云端同步失败：网关超时");
        expect(host.innerHTML).not.toContain("animate-spin");

        await act(async () => {
            useSyncProgressStore.getState().setProjectProgress(projectId, {
                phase: "local",
                errorKind: "local",
                localPhase: "error",
                localError: "本地存储空间已满",
                message: undefined,
            });
        });
        expect(host.innerHTML).toContain("canvas-sync-status-trigger--error");
        expect(host.innerHTML).toContain("本地存储空间已满");
        expect(host.innerHTML).not.toContain("animate-spin");
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
