import { describe, expect, test } from "bun:test";

import { ensureMediaNodeMinimumSize, fitVideoNodeToSource } from "../src/lib/canvas/canvas-node-size";
import { resetInterruptedGeneration } from "../src/lib/canvas/canvas-project-generation";
import { CanvasNodeType, type CanvasNodeData } from "../src/types/canvas";

function videoNode(overrides: Partial<CanvasNodeData> = {}, metadata: CanvasNodeData["metadata"] = {}): CanvasNodeData {
    return {
        id: "video-1",
        type: CanvasNodeType.Video,
        title: "视频",
        position: { x: 0, y: 0 },
        width: 720,
        height: 405,
        metadata: { content: "https://example.com/a.mp4", status: "success", ...metadata },
        ...overrides,
    };
}

describe("canvas video node sizing", () => {
    test("非默认的已保存视频框在恢复、首帧和原视频加载时都保持位置和尺寸", () => {
        const saved = videoNode({ width: 240, height: 135, position: { x: 38, y: -120 } }, { videoPreview: { content: "p.png", width: 225, height: 400 } });
        const nodes = [saved, videoNode({ width: 170, height: 300, metadata: { size: "16:9" } })];
        expect(resetInterruptedGeneration(nodes)).toBe(nodes);
        expect(fitVideoNodeToSource(saved, 225, 400)).toBe(saved);
        expect(fitVideoNodeToSource(saved, 1080, 1920)).toBe(saved);
        const horizontal = videoNode({}, { naturalWidth: 1920, naturalHeight: 800 });
        expect(ensureMediaNodeMinimumSize(horizontal)).toBe(horizontal);
    });

    test("缺少视频框尺寸时按首帧恢复并保持左上角，重复加载不再改变排版", () => {
        const node = videoNode({ width: 0, height: 0, position: { x: 55, y: -12 } }, { videoPreview: { content: "poster", width: 225, height: 400 } });
        const restored = ensureMediaNodeMinimumSize(node);
        expect(restored.position).toEqual(node.position);
        expect(restored.width / restored.height).toBeCloseTo(9 / 16);
        expect(ensureMediaNodeMinimumSize(restored)).toBe(restored);
    });

    test("重新打开画布保留竖屏分镜、自由拉伸和锁定视频的尺寸及位置，包括空占位框", () => {
        for (const flag of ["manualSize", "freeResize", "locked"] as const) {
            const portrait = videoNode({ width: 270, height: 480, position: { x: 91, y: -20 } }, { [flag]: true, naturalWidth: 1080, naturalHeight: 1920 });
            const placeholder = videoNode({ ...portrait, title: "Video", metadata: { [flag]: true, size: "16:9" } });
            expect(resetInterruptedGeneration([portrait])).toEqual([portrait]);
            expect(resetInterruptedGeneration([placeholder])).toEqual([{ ...placeholder, title: "视频" }]);
        }
    });

    test("turns a default 16:9 box into a portrait box for a 9:16 video", () => {
        const fitted = fitVideoNodeToSource(videoNode(), 432, 768);
        expect(fitted.width).toBeLessThan(fitted.height);
        expect(fitted.width / fitted.height).toBeCloseTo(432 / 768, 3);
        // 保持中心点不变。
        expect(fitted.position.x + fitted.width / 2).toBeCloseTo(360, 3);
        expect(fitted.position.y + fitted.height / 2).toBeCloseTo(202.5, 3);
    });

    test("keeps nodes whose ratio already matches, and respects manual, free and locked sizes", () => {
        const node = videoNode();
        expect(fitVideoNodeToSource(node, 1280, 720)).toBe(node);
        for (const flag of ["manualSize", "freeResize", "locked"] as const) {
            const pinned = videoNode({}, { [flag]: true });
            expect(fitVideoNodeToSource(pinned, 432, 768)).toBe(pinned);
        }
        expect(fitVideoNodeToSource(node, 0, 0)).toBe(node);
    });

    test("a small first-frame poster yields the same box as the full video", () => {
        const fromPoster = fitVideoNodeToSource(videoNode(), 225, 400);
        const fromVideo = fitVideoNodeToSource(videoNode(), 1080, 1920);
        expect(fromPoster.width).toBeCloseTo(fromVideo.width, 6);
        expect(fromPoster.height).toBeCloseTo(fromVideo.height, 6);
    });

    test("reload normalisation uses recorded natural size, falling back to the first-frame size", () => {
        const fromNatural = ensureMediaNodeMinimumSize(videoNode({}, { naturalWidth: 768, naturalHeight: 1366 }));
        expect(fromNatural.width).toBeLessThan(fromNatural.height);
        const fromPoster = ensureMediaNodeMinimumSize(videoNode({}, { videoPreview: { content: "p.png", width: 225, height: 400 } }));
        expect(fromPoster.width).toBeLessThan(fromPoster.height);
        const unknown = videoNode();
        expect(ensureMediaNodeMinimumSize(unknown)).toBe(unknown);
    });
});
