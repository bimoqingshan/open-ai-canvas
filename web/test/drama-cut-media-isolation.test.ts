import { describe, expect, mock, test } from "bun:test";

function fakeStore() {
    const map = new Map<string, unknown>();
    return {
        getItem: async <T>(key: string) => (map.has(key) ? (map.get(key) as T) : null),
        setItem: async <T>(key: string, value: T) => {
            map.set(key, value);
            return value;
        },
        removeItem: async (key: string) => {
            map.delete(key);
        },
        keys: async () => [...map.keys()],
    };
}

mock.module("@/lib/media-metadata", () => ({
    probeMediaDurationMs: async () => 5_000,
}));

mock.module("@/lib/canvas/canvas-video-frame", () => ({
    captureVideoFrames: async () => ({
        frames: [{ timeMs: 0, blob: new Blob(["thumb"]) }],
    }),
}));

const { __setCutMediaStoresForTest, cutAssetBlob, cutLocalThumbnails, importCutFile } = await import("@/services/drama-cut-media");

describe("drama-cut-media storage isolation", () => {
    test("keeps large (>200MB) imported source files and protects sources from derived LRU eviction", async () => {
        __setCutMediaStoresForTest({ sourceFiles: fakeStore(), media: fakeStore() });
        const key = "cut-ep-1";
        const largeFile = new File(["video"], "big.mp4", { type: "video/mp4" });
        Object.defineProperty(largeFile, "size", { value: 250 * 1024 * 1024 });

        const asset = await importCutFile(largeFile, key);
        const saved = await cutAssetBlob(asset, key);
        expect(saved).toBe(largeFile);

        // Generate 25 derived thumbnail entries (> MAX_CUT_MEDIA_ENTRIES = 20).
        for (let i = 0; i < 25; i++) {
            const clip = await importCutFile(new File(["clip"], `clip-${i}.mp4`, { type: "video/mp4" }), key);
            await cutLocalThumbnails(clip, key);
        }

        // Original >200MB source file must remain readable and never evicted by derived cache LRU.
        const stillThere = await cutAssetBlob(asset, key);
        expect(stillThere).toBe(largeFile);
    });
});
