import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { applyGenerationTaskResultToNodes, buildGenerationTaskNodeResult } from "../src/lib/canvas/canvas-generation-task-sync";
import { reconcileImageBatchRoot } from "../src/lib/canvas/canvas-image-batch-retry";
import { applyBatchPrimaryImage } from "../src/lib/canvas/canvas-project-domain";
import { resetGenerationTaskMetadata } from "../src/lib/canvas/canvas-task-state";
import { apiClient } from "../src/services/api/request";
import { clearResourceAccessCache } from "../src/services/api/resources";
import { CanvasNodeType, type CanvasNodeData } from "../src/types/canvas";
import type { GenerationTask } from "../src/services/api/task-center";

function baseImageNode(): CanvasNodeData {
    return {
        id: "img-grid-1",
        type: CanvasNodeType.Image,
        title: "测试图",
        position: { x: 0, y: 0 },
        width: 320,
        height: 320,
        metadata: {
            prompt: "test prompt",
            status: "loading",
        },
    };
}

function makeTask(result: unknown): GenerationTask {
    return {
        id: "task-grid-1",
        type: "canvas_image",
        status: "succeeded",
        model: "mj-v8",
        prompt: "test prompt",
        progress: 100,
        resultJson: JSON.stringify(result),
        createdAt: "2026-12-30T00:00:00Z",
        updatedAt: "2026-12-30T00:00:00Z",
    };
}

describe("canvas image grid metadata sync", () => {
    let adapter: typeof apiClient.defaults.adapter;
    beforeEach(() => {
        adapter = apiClient.defaults.adapter;
        clearResourceAccessCache();
        apiClient.defaults.adapter = async (config) => {
            if (config.url !== "/resources/access") throw new Error(`Unexpected request: ${config.url}`);
            return { config, headers: {}, status: 200, statusText: "OK", data: { code: 0, data: { items: [{ access: { url: "/api/resources/resolved/file" } }] } } };
        };
    });
    afterEach(() => {
        apiClient.defaults.adapter = adapter;
        clearResourceAccessCache();
    });

    test("多输出恢复、切换主图及重试只投影当前主图的拼图提示和来源", async () => {
        const first = { imageGrid: { mode: "detect-panels", status: "not-detected", notice: "请选择行列" } };
        const second = { imageGrid: { mode: "detect-panels", status: "tile", index: 1 }, sourceGrid: { resourceId: "src", storageKey: "resource:src" } };
        const task = makeTask({ mode: "image", images: [first, second, undefined].map((metadata, index) => ({ dataUrl: `/api/resources/im-${index}/file`, storageKey: `resource:im-${index}`, width: 512, height: 512, metadata })) });
        const base = baseImageNode();
        base.metadata = { ...base.metadata, primaryImageId: `${base.id}:task:${task.id}:image:1` };
        const applied = await applyGenerationTaskResultToNodes([base], task, base.id);
        const root = applied.node!;
        const [unresolved, tile, ordinary] = applied.additionalNodes!;
        expect(root.metadata).toMatchObject({ ...second, storageKey: "resource:im-1" });
        const selected = applyBatchPrimaryImage(root, unresolved);
        expect(selected.metadata?.imageGrid).toEqual(first.imageGrid);
        expect(selected.metadata?.sourceGrid).toBeUndefined();
        const cleared = applyBatchPrimaryImage(selected, ordinary);
        expect(cleared.metadata?.imageGrid).toBeUndefined();
        expect(cleared.metadata?.sourceGrid).toBeUndefined();
        const recovered = reconcileImageBatchRoot(cleared, [cleared, tile]);
        expect(recovered.metadata).toMatchObject(second);
        const failed = { ...tile, metadata: { batchRootId: root.id, status: "error" as const } };
        const empty = reconcileImageBatchRoot(recovered, [recovered, failed]);
        expect(empty.metadata?.imageGrid).toBeUndefined();
        expect(empty.metadata?.sourceGrid).toBeUndefined();
    });

    test("forwards unresolved grid notice and tile sourceGrid, and clears stale grid metadata on regeneration", async () => {
        const notice = "图片已保存，但拼图边界无法可靠确认；请使用图片工具栏的分割功能选择行列，原图未被裁切。";
        const unresolved = await buildGenerationTaskNodeResult(
            baseImageNode(),
            makeTask({
                mode: "image",
                images: [
                    {
                        dataUrl: "/api/resources/res-1/file",
                        storageKey: "resource:res-1",
                        width: 1024,
                        height: 1024,
                        bytes: 12345,
                        mimeType: "image/png",
                        metadata: {
                            imageGrid: { mode: "detect-panels", status: "not-detected", notice },
                        },
                    },
                ],
            }),
        );
        expect(unresolved.metadata?.imageGrid).toEqual({ mode: "detect-panels", status: "not-detected", notice });

        const tile = await buildGenerationTaskNodeResult(
            baseImageNode(),
            makeTask({
                mode: "image",
                images: [
                    {
                        dataUrl: "/api/resources/res-tile/file",
                        storageKey: "resource:res-tile",
                        width: 512,
                        height: 512,
                        bytes: 5432,
                        mimeType: "image/png",
                        metadata: {
                            imageGrid: { mode: "detect-panels", status: "tile", rows: 2, columns: 2, index: 0 },
                            sourceGrid: { resourceId: "src-1", storageKey: "resource:src-1" },
                        },
                    },
                ],
            }),
        );
        expect(tile.metadata?.imageGrid).toEqual({ mode: "detect-panels", status: "tile", rows: 2, columns: 2, index: 0 });
        expect(tile.metadata?.sourceGrid).toEqual({ resourceId: "src-1", storageKey: "resource:src-1" });

        const reset = resetGenerationTaskMetadata(unresolved.metadata, "loading");
        expect(reset.imageGrid).toBeUndefined();
        expect(reset.sourceGrid).toBeUndefined();

        const regenerated = await buildGenerationTaskNodeResult(
            unresolved,
            makeTask({
                mode: "image",
                images: [
                    {
                        dataUrl: "/api/resources/res-2/file",
                        storageKey: "resource:res-2",
                        width: 1024,
                        height: 1024,
                        bytes: 12345,
                        mimeType: "image/png",
                    },
                ],
            }),
        );
        expect(regenerated.metadata?.imageGrid).toBeUndefined();
        expect(regenerated.metadata?.sourceGrid).toBeUndefined();
    });
});
