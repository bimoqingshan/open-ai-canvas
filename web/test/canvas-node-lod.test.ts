import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { canDeferMediaControls, canvasBatchPreviewChildren, canvasMediaDensity, canvasOverviewMode, compactCanvasImage, resolveCanvasNodeLOD } from "../src/lib/canvas/canvas-node-lod";
import { CanvasNodeType, type CanvasNodeData } from "../src/types/canvas";

describe("canvas overview rendering", () => {
    test("密度只看屏内可精简的媒体，临界缩放和边缘滚动不反复挂载控件", () => {
        const nodes: CanvasNodeData[] = Array.from({ length: 40 }, (_, i) => ({
            id: String(i),
            title: String(i),
            type: CanvasNodeType.Image,
            position: { x: i * 400, y: 0 },
            width: 400,
            height: 240,
            metadata: { storageKey: "resource:" + i },
        }));
        const view = (visible: number) => ({ left: 0, top: 0, right: visible * 400, bottom: 400 });
        const empty = { dense: false, small: new Set<string>() };
        expect(canvasMediaDensity(nodes, view(35), 0.5, empty).dense).toBe(false);
        const dense = canvasMediaDensity(nodes, view(36), 0.5, empty);
        expect(dense.dense).toBe(true);
        expect(dense.small.size).toBe(36);
        const middle = canvasMediaDensity(nodes, view(28), 0.6, dense);
        expect(middle.dense).toBe(true);
        expect(middle.small.size).toBe(28);
        expect(canvasMediaDensity(nodes, view(28), 0.66, middle).small.size).toBe(0);
        expect(canvasMediaDensity(nodes, view(27), 0.5, middle).dense).toBe(false);
        expect(canvasMediaDensity(nodes, view(40), 0.55, empty).small.size).toBe(0);
    });

    test("不延后任务、锁定、图层与没有海报的视频", () => {
        const node: CanvasNodeData = { id: "media", title: "镜头", type: CanvasNodeType.Image, width: 320, height: 180, position: { x: 0, y: 0 }, metadata: { storageKey: "resource:img" } };
        const video = { ...node, type: CanvasNodeType.Video };
        expect(canDeferMediaControls(node)).toBe(true);
        expect(compactCanvasImage(node, 0.39)).toBe(true);
        expect(compactCanvasImage(node, 0.4)).toBe(false);
        expect(compactCanvasImage({ ...node, metadata: {} }, 0.39)).toBe(false);
        expect(compactCanvasImage({ ...video, metadata: { ...video.metadata, previewContent: "/poster.webp" } }, 0.39)).toBe(false);
        expect(canDeferMediaControls(video)).toBe(false);
        expect(canDeferMediaControls({ ...video, metadata: { ...video.metadata, previewContent: "/poster.webp" } })).toBe(true);
        for (const state of [{ status: "loading" }, { status: "error" }, { locked: true }, { isBatchRoot: true }, { batchRootId: "root" }, { imageLayer: { groupId: "group", outputIndex: 0 } }, { fileUpload: "uploading" }] as const) {
            expect(canDeferMediaControls({ ...node, metadata: { ...node.metadata, ...state } })).toBe(false);
            expect(compactCanvasImage({ ...node, metadata: { ...node.metadata, ...state } }, 0.39)).toBe(false);
        }
    });
    test("折叠批图跳过主图、缺失和移组的子图，取到五张就停止查找", () => {
        const root: CanvasNodeData = {
            id: "batch",
            title: "批图",
            type: CanvasNodeType.Image,
            width: 320,
            height: 180,
            position: { x: 0, y: 0 },
            metadata: { isBatchRoot: true, primaryImageId: "primary", batchChildIds: ["primary", "missing", "1", "moved", "2", "3", "4", "5", "6"] },
        };
        const visited: string[] = [];
        const byId = new (class extends Map<string, CanvasNodeData> {
            override get(id: string) {
                visited.push(id);
                return super.get(id);
            }
        })();
        for (const id of ["primary", "moved", "1", "2", "3", "4", "5", "6"]) byId.set(id, { ...root, id, metadata: { batchRootId: id === "moved" ? "another" : root.id } });
        expect(canvasBatchPreviewChildren(root, byId).map((child) => child.id)).toEqual(["1", "2", "3", "4", "5"]);
        expect(visited).toEqual(["missing", "1", "moved", "2", "3", "4", "5"]);
    });
    test("uses hysteresis without retaining full editors at 5%", () => {
        expect(canvasOverviewMode(0.05, false)).toBe(true);
        expect(canvasOverviewMode(0.24, false)).toBe(false);
        expect(canvasOverviewMode(0.24, true)).toBe(true);
        expect(canvasOverviewMode(0.27, true)).toBe(false);
    });
    test("keeps 5000 visible representations without 5000 business editors", () => {
        const levels = Array.from({ length: 5000 }, (_, i) => resolveCanvasNodeLOD(true, true, true, i === 23));
        expect(levels.filter((level) => level === "full")).toHaveLength(1);
        expect(levels.filter((level) => level === "preview")).toHaveLength(4999);
        expect(resolveCanvasNodeLOD(false, true, true, false)).toBe("full");
        expect(resolveCanvasNodeLOD(true, false, false, false)).toBe("shell");
        expect(resolveCanvasNodeLOD(true, false, false, true)).toBe("full");
    });
    test("wires LOD into both node kinds and the memo comparator", () => {
        const world = readFileSync(new URL("../src/pages/canvas/canvas-project-world-layers.tsx", import.meta.url), "utf8");
        const node = readFileSync(new URL("../src/components/canvas/canvas-node.tsx", import.meta.url), "utf8");
        expect(world.match(/renderLOD=\{gestureIds\.has\(node\.id\) \? "preview" : detail\.get\(node\.id\)/g)).toHaveLength(2);
        expect(node).toContain("previous.renderLOD === next.renderLOD");
        expect(node).not.toContain('|| isSelected || Boolean(dragOffset) ? "full"');
    });
});
