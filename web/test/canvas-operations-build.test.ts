import { describe, expect, test } from "bun:test";

import { buildCanvasOperations } from "@/services/user-data-sync";
import type { CanvasProject } from "@/types";

function makeCanvas(overrides: Partial<CanvasProject> = {}): CanvasProject {
    return {
        id: "canvas-1",
        title: "Test Canvas",
        createdAt: "2026-12-01T00:00:00.000Z",
        updatedAt: "2026-12-01T00:00:00.000Z",
        nodes: [],
        connections: [],
        ...overrides,
    };
}

test("reference order changes carry their baseline, including insertion before an existing reference", () => {
    const edge = (id: string) => ({ id, fromNodeId: id, toNodeId: "video" });
    const base = makeCanvas({ connections: [edge("a"), edge("b")] });
    const diff = (...ids: string[]) => buildCanvasOperations(base, makeCanvas({ connections: ids.map(edge) }));
    expect(diff("b", "a")).toEqual([{ type: "reorder_connections", connectionIds: ["b", "a"], expectedConnectionIds: ["a", "b"] }]);
    expect(diff("a", "c", "b")).toEqual([
        { type: "create_connection", connection: edge("c") },
        { type: "reorder_connections", connectionIds: ["a", "c", "b"], expectedConnectionIds: ["a", "b"] },
    ]);
    expect(diff("b", "c").map((operation) => operation.type)).toEqual(["create_connection", "remove_connection"]);
});

describe("buildCanvasOperations reference short-circuits", () => {
    test("skips unchanged object references across nodes, connections, and canvas metadata", () => {
        const sharedMetadata = { prompt: "rainy neon street", status: "success" };
        const unchangedNode = {
            id: "node-1",
            type: "image" as const,
            title: "Frame 1",
            position: { x: 100, y: 120 },
            width: 320,
            height: 240,
            metadata: sharedMetadata,
        };
        const untouchedNode = {
            id: "node-2",
            type: "text" as const,
            title: "Prompt",
            position: { x: 10, y: 20 },
            width: 240,
            height: 120,
            metadata: { content: "scene prompt" },
        };
        const sharedConnection = {
            id: "edge-1",
            fromNodeId: "node-2",
            toNodeId: "node-1",
        };
        const base = makeCanvas({
            nodes: [unchangedNode, untouchedNode],
            connections: [sharedConnection],
        });

        // Clone top-level project and update only node-1's title while keeping
        // untouchedNode, sharedConnection, and sharedMetadata as identical references.
        const next = makeCanvas({
            ...base,
            nodes: [
                {
                    ...unchangedNode,
                    title: "Frame 1 Renamed",
                },
                untouchedNode,
            ],
        });

        const operations = buildCanvasOperations(base, next);
        expect(operations).toEqual([
            {
                type: "patch_node",
                id: "node-1",
                patch: { title: "Frame 1 Renamed" },
                before: { title: "Frame 1" },
            },
        ]);
    });

    test("skips equal nested objects and primitive edge cases (-0 vs 0, NaN)", () => {
        const sharedPosition = { x: 50, y: 80 };
        const base = makeCanvas({
            nodes: [
                {
                    id: "node-a",
                    type: "image",
                    title: "A",
                    position: sharedPosition,
                    width: 200,
                    height: 200,
                    metadata: { ratio: 0 },
                },
            ],
        });
        const next = makeCanvas({
            ...base,
            nodes: [
                {
                    id: "node-a",
                    type: "image",
                    title: "A",
                    position: sharedPosition,
                    width: 200,
                    height: 200,
                    metadata: { ratio: -0 },
                },
            ],
        });

        expect(buildCanvasOperations(base, next)).toEqual([]);
    });
});
