import { describe, expect, test } from "bun:test";
import { CreationHistorySync } from "@/services/creation-history-sync";
import type { CreationConversation } from "@/pages/create/creation-types";

describe("CreationHistorySync writeDocument", () => {
    test("passes previous persistable snapshot and keeps unchanged conversation identity", async () => {
        const calls: Array<{ items: CreationConversation[]; previous?: CreationConversation[] }> = [];
        const sync = new CreationHistorySync({
            read: async () => null,
            readLegacy: async () => null,
            write: async () => {},
            writeDocument: async (items, _header, previous) => {
                calls.push({ items, previous });
            },
            api: {
                list: async () => ({ items: [], next: "" }),
                get: async () => {
                    throw new Error("unused");
                },
                sync: async () => {
                    throw new Error("unused");
                },
            },
            prepare: async () => ({}),
            active: () => true,
            cloud: false,
            onChange: () => {},
            onStatus: () => {},
        });

        await sync.load();
        const c1: CreationConversation = {
            id: "c1",
            title: "One",
            messages: [],
            updatedAt: "2026-01-01T00:00:00Z",
        };
        const c2: CreationConversation = {
            id: "c2",
            title: "Two",
            messages: [],
            updatedAt: "2026-01-01T00:00:00Z",
        };

        await sync.save([c1, c2]);
        const c2Updated: CreationConversation = { ...c2, title: "Two updated", updatedAt: "2026-01-01T00:01:00Z" };
        await sync.save([c1, c2Updated]);

        expect(calls.length).toBe(3); // initial migration save + 2 saves
        const prev = calls[1].items;
        const next = calls[2].items;
        expect(calls[2].previous).toBe(prev);
        expect(next[0]).toBe(prev[0]); // unchanged c1 keeps object identity for O(1) saveDocument skip
        expect(next[1]).not.toBe(prev[1]);
        expect(next[1].title).toBe("Two updated");
    });
});
