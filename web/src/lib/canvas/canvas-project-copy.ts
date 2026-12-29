import { cloneCanvasDrawing, removeCanvasDrawing } from "./canvas-drawing-storage";
import { canvasCutKey } from "./canvas-cut";
import { resetGenerationTaskMetadata } from "./canvas-task-state";
import { assertCurrentUserSession, getActiveUserScope, type UserSessionSnapshot } from "@/lib/user-scope";
import { cloneCutDraft, removeCutDraft } from "@/services/drama-cut-media";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { CanvasNodeType } from "@/types/canvas";

export function copyCanvasContent(source: CanvasProject) {
    const { nodes, connections, viewport, appearance, backgroundMode, showImageInfo, starterMode, previsScenes, timeline, projectId } = source;
    const copy = structuredClone({ nodes, connections, viewport, appearance, backgroundMode, showImageInfo, starterMode, previsScenes, timeline, projectId });
    // 资源可以复用，但任务和样片成片权限属于原画布。
    for (const node of copy.nodes) {
        if (!node.metadata) continue;
        const metadata = node.metadata;
        if (metadata.taskId || metadata.taskClientOperationId || metadata.status === "loading") {
            node.metadata = resetGenerationTaskMetadata(metadata, metadata.content || metadata.storageKey ? "success" : "idle");
        }
        delete node.metadata.generationBatches;
        delete node.metadata.videoDraftStage;
        delete node.metadata.videoDraftSourceTaskId;
        delete node.metadata.videoDraftResolution;
        delete node.metadata.videoDraftError;
        for (const version of node.metadata.mediaVersions ?? []) {
            if (!version.generation) continue;
            delete version.generation.taskId;
            delete version.generation.videoDraft;
        }
    }
    return copy;
}

export async function copyCanvasLocalFiles(source: CanvasProject, targetId: string, session: UserSessionSnapshot, signal: AbortSignal) {
    const drawings = new Set(source.nodes.flatMap((node) => (node.type === CanvasNodeType.Drawing && node.metadata?.drawingId ? [node.metadata.drawingId] : [])));
    const cuts = source.nodes.filter((node) => node.type === CanvasNodeType.Cut);
    try {
        for (const drawingId of drawings) {
            if (!(await cloneCanvasDrawing(source.id, drawingId, drawingId, targetId))) throw new Error("画板原稿尚未就绪，请同步后再复制");
            assertCurrentUserSession(session);
            signal.throwIfAborted();
        }
        for (const node of cuts) {
            await cloneCutDraft(canvasCutKey(session.scope, source.id, node.id), canvasCutKey(session.scope, targetId, node.id));
            assertCurrentUserSession(session);
            signal.throwIfAborted();
        }
    } catch (error) {
        if (session.scope === getActiveUserScope()) {
            await Promise.allSettled([...Array.from(drawings, (drawingId) => removeCanvasDrawing(targetId, drawingId)), ...cuts.map((node) => removeCutDraft(canvasCutKey(session.scope, targetId, node.id)))]);
        }
        throw error;
    }
}
