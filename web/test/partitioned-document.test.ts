import { describe, expect, test } from "bun:test";
import type { StateStorage } from "zustand/middleware";
import { loadDocument, saveDocument } from "@/lib/partitioned-document";

function memoryStorage(failOnWriteKey?: string): { storage: StateStorage; writes: string[]; data: Map<string, string> } {
    const data = new Map<string, string>();
    const writes: string[] = [];
    const storage: StateStorage = {
        getItem: async (name) => data.get(name) ?? null,
        setItem: async (name, value) => {
            if (failOnWriteKey && name.includes(failOnWriteKey)) throw new Error("quota exceeded");
            writes.push(name);
            data.set(name, value);
        },
        removeItem: async (name) => {
            data.delete(name);
        },
    };
    return { storage, writes, data };
}

describe("partitioned-document", () => {
    test("saveDocument pairs previous items by id so reordering/dropping does not rewrite unchanged items", async () => {
        const { storage, writes } = memoryStorage();
        const a = { id: "a", title: "Alpha" };
        const b = { id: "b", title: "Beta" };
        const c = { id: "c", title: "Gamma" };
        const first = await saveDocument(storage, "assets", null, "assets", [a, b, c], { version: 1 });
        expect(writes.filter((w) => w.startsWith("assets:part:")).length).toBe(3);

        writes.length = 0;
        // Drop item 'a' and swap 'c' before 'b' while keeping exact object references.
        await saveDocument(storage, "assets", first.index, "assets", [c, b], { version: 1 }, [c, b]);
        expect(writes.filter((w) => w.startsWith("assets:part:")).length).toBe(0);

        const loaded = await loadDocument(storage, "assets", await storage.getItem("assets"));
        expect(JSON.parse(loaded!).state.assets).toEqual([c, b]);
    });

    test("loadDocument bounds retry recursion when index keeps changing", async () => {
        let counter = 0;
        const storage: StateStorage = {
            getItem: async (name) => {
                if (name === "doc") {
                    counter += 1;
                    return JSON.stringify({ partsV1: [{ id: "x", key: `k${counter}`, size: 10 }], field: "assets", header: {} });
                }
                return null;
            },
            setItem: async () => {},
            removeItem: async () => {},
        };
        await expect(loadDocument(storage, "doc", await storage.getItem("doc"))).rejects.toThrow("本地文档缺少分片");
        expect(counter).toBeLessThanOrEqual(7);
    });
});
