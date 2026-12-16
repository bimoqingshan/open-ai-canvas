import type { CanvasProject } from "@/stores/canvas/use-canvas-store";

export type MissingCanvasResource = { resourceId: string; nodeId?: string; path?: string; history: boolean };

export function readMissingCanvasResources(details?: Record<string, unknown>): MissingCanvasResource[] {
    const refs: MissingCanvasResource[] = [];
    if (Array.isArray(details?.missingResources)) {
        for (const item of details.missingResources) {
            if (typeof item?.resourceId !== "string" || !item.resourceId) continue;
            refs.push({
                resourceId: item.resourceId,
                nodeId: typeof item.nodeId === "string" ? item.nodeId : undefined,
                path: typeof item.path === "string" ? item.path : undefined,
                history: item.source === "history" || item.referenceType === "snapshot",
            });
        }
    }
    if (Array.isArray(details?.resourceIds)) {
        const known = new Set(refs.map((ref) => ref.resourceId));
        for (const id of details.resourceIds) {
            if (typeof id === "string" && id && !known.has(id)) refs.push({ resourceId: id, history: false });
        }
    }
    return refs;
}

// Match the server's durable locators, not arbitrary text mentioning a resource ID.
const idFields = new Set(["resourceId", "resourceIds", "sourceResourceId", "sampleResourceId", "referenceResourceId", "referenceResourceIds"]);
const locatorFields = new Set([
    "storageKey",
    "content",
    "previewContent",
    "drawingPreviewStorageKey",
    "drawingPreviewUrl",
    "url",
    "dataUrl",
    "dataURL",
    "coverUrl",
    "imageUrl",
    "videoUrl",
    "audioUrl",
    "referenceUrl",
    "referenceUrls",
    "artifactRef",
    "providerArtifactRef",
    "src",
    "coverStorageKey",
    "voiceSampleStorageKey",
    "previewStorageKey",
    "characterCoverUrl",
    "characterVoiceSampleUrl",
]);

export function remainingMissingResources(project: CanvasProject, missing: MissingCanvasResource[]) {
    const ids = new Set(missing.map((ref) => ref.resourceId));
    const remaining = missing.filter((ref) => ref.history);
    function visit(value: unknown, key: string, nodeId?: string) {
        if (Array.isArray(value)) {
            for (const child of value) visit(child, key, nodeId);
        } else if (value && typeof value === "object") {
            if (key === "nodes" && "id" in value && typeof value.id === "string") nodeId = value.id;
            for (const [field, child] of Object.entries(value)) visit(child, field, nodeId);
        } else if (typeof value === "string" && (idFields.has(key) || locatorFields.has(key))) {
            const text = value.trim();
            const id = idFields.has(key) ? text : text.startsWith("resource:") ? text.slice(9).trim() : text.match(/\/api\/(?:teams\/[\w-]+\/workspace\/)?resources\/([^/?#]+)/)?.[1];
            if (id && ids.has(id)) remaining.push({ resourceId: id, nodeId, history: false, path: key });
        }
    }
    visit(project, "");
    return remaining;
}

export function missingResourceNotice(project: CanvasProject, refs: MissingCanvasResource[]) {
    const affected = new Set(refs.filter((ref) => !ref.history).map((ref) => ref.nodeId));
    const nodes = project.nodes.filter((node) => affected.has(node.id));
    const first = nodes[0];
    if (first) {
        const label = `「${first.title || first.id}」${nodes.length > 1 ? `等 ${nodes.length} 个节点` : ""}`;
        return { nodeId: first.id, message: `${label}缺少素材，请点击画布顶部警告图标定位并替换素材。` };
    }
    if (refs.some((ref) => ref.history)) return { message: "画布历史快照缺少素材，请联系管理员恢复后重试。" };
    const location = refs[0]?.path || refs[0]?.resourceId;
    return { message: `画布${location ? `（${location}）` : ""}缺少素材，请修复后重试。` };
}

export class CanvasSyncPendingError extends Error {
    readonly retryable = true;
    constructor(message = "云端仍在处理，当前编辑可继续") {
        super(message);
        this.name = "CanvasSyncPendingError";
    }
}

// A deadline bounds the caller, not the transaction. Never unlock a writer or
// change its mutation identity while its network/storage outcome is unknown.
export function waitForCanvasSync<T>(operation: Promise<T>, timeoutMs = 15_000): Promise<T> {
    return new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new CanvasSyncPendingError()), timeoutMs);
        operation.then(
            (value) => {
                clearTimeout(timer);
                resolve(value);
            },
            (error) => {
                clearTimeout(timer);
                reject(error);
            },
        );
    });
}

export function createSyncSingleFlight() {
    const pending = new Map<string, Promise<void>>();
    return (key: string, start: () => Promise<void>) => {
        const existing = pending.get(key);
        if (existing) return existing;
        const operation = Promise.resolve().then(start);
        pending.set(key, operation);
        const clear = () => {
            if (pending.get(key) === operation) pending.delete(key);
        };
        void operation.then(clear, clear);
        return operation;
    };
}

// Storage failure must not trap the recovery path. Keep displaced work in
// memory until it can be persisted or explicitly exported, isolated by account.
const recoveryCopies = new Map<string, Map<string, unknown>>();
export function rememberSyncRecovery(scope: string, key: string, value: unknown) {
    let copies = recoveryCopies.get(scope);
    if (!copies) {
        copies = new Map();
        recoveryCopies.set(scope, copies);
    }
    copies.set(key, value);
}
export function forgetSyncRecovery(scope: string, key: string) {
    recoveryCopies.get(scope)?.delete(key);
}
export function syncRecoveryCopies(scope: string) {
    return Object.fromEntries(recoveryCopies.get(scope) || []);
}
