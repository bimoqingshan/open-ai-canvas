import { sameJsonValue } from "@/lib/canvas/canvas-content";
import type { CanvasNodeData, CanvasNodeMetadata } from "@/types/canvas";

const pollingFields: (keyof CanvasNodeMetadata)[] = [
    "taskStatus",
    "taskProgress",
    "taskStage",
    "taskMediaStage",
    "taskCanRecoverMedia",
    "taskProvider",
    "taskStartedAt",
    "taskCompletedAt",
    "taskDurationMs",
    "taskErrorCode",
    "taskOfficialStatus",
    "taskReceiptRecorded",
    "errorDetails",
    "generationErrorCode",
    "resourceReloadAvailable",
    "failedPromptFingerprint",
];
const projections = new WeakMap<CanvasNodeData, CanvasNodeData>();

function persistentNode(node: CanvasNodeData) {
    const cached = projections.get(node);
    if (cached) return cached;
    const metadata = node.metadata;
    if (!metadata?.taskId) return node;
    const transient = metadata.status === "loading" ? [...pollingFields, "taskUpdatedAt" as const] : ["taskUpdatedAt" as const];
    if (!transient.some((key) => key in metadata)) return node;
    const nextMetadata = { ...metadata };
    for (const key of transient) delete nextMetadata[key];
    const next = { ...node, metadata: nextMetadata };
    projections.set(node, next);
    return next;
}

/** Keep task identity and edits durable; recover live progress from the task API. */
export function canvasPersistentNodes(nodes: CanvasNodeData[], previous: CanvasNodeData[] = []): CanvasNodeData[] {
    if (nodes === previous) return nodes;
    const previousById = new Map(previous.map((node) => [node.id, node]));
    const next = nodes.map((node) => {
        const projected = persistentNode(node);
        const old = previousById.get(node.id);
        return old && (old === projected || sameJsonValue(old, projected)) ? old : projected;
    });
    return previous.length === next.length && next.every((node, index) => node === previous[index]) ? previous : next;
}
