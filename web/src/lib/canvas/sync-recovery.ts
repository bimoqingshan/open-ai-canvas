import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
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

function stringReferencesMissingResource(value: unknown, ids: Set<string>): boolean {
    if (typeof value !== "string") return false;
    const text = value.trim();
    if (!text) return false;
    if (ids.has(text)) return true;
    const fromStorageKey = text.startsWith("resource:") ? text.slice(9).trim() : text.match(/\/api\/(?:teams\/[\w-]+\/workspace\/)?resources\/([^/?#]+)/)?.[1];
    return Boolean(fromStorageKey && ids.has(fromStorageKey));
}

function objectReferencesMissingResource(value: unknown, ids: Set<string>): boolean {
    if (Array.isArray(value)) return value.some((child) => objectReferencesMissingResource(child, ids));
    if (value && typeof value === "object") {
        for (const [field, child] of Object.entries(value)) {
            if (typeof child === "string" && (idFields.has(field) || locatorFields.has(field)) && stringReferencesMissingResource(child, ids)) {
                return true;
            }
            if (child && typeof child === "object" && objectReferencesMissingResource(child, ids)) return true;
        }
    }
    return false;
}

/**
 * 用户按恢复提示原位替换掉缺失素材节点后，旧缺失素材会被记入 node.metadata.mediaVersions。
 * 若节点当前活跃媒体已不再引用缺失资源，则自动清理 mediaVersions 中残留的缺失条目，避免云同步永久阻塞。
 */
export function pruneMissingMediaVersions(project: CanvasProject, missing: MissingCanvasResource[]): CanvasProject {
    const ids = new Set(missing.filter((ref) => !ref.history).map((ref) => ref.resourceId));
    if (!ids.size) return project;
    let changed = false;
    const nextNodes = project.nodes.map((node) => {
        const versions = node.metadata?.mediaVersions;
        if (!Array.isArray(versions) || !versions.length) return node;
        const { mediaVersions: _ignored, ...activeMetadata } = node.metadata || {};
        // 仅当节点当前活跃媒体已修复（不再引用缺失资源）时，才清理历史版本里残留的失效引用。
        if (objectReferencesMissingResource(activeMetadata, ids)) return node;
        const filtered = versions.filter((entry) => !objectReferencesMissingResource(entry, ids));
        if (filtered.length === versions.length) return node;
        changed = true;
        const currentStillPresent = filtered.some((entry) => entry.id === node.metadata?.currentMediaVersionId);
        return {
            ...node,
            metadata: {
                ...node.metadata,
                mediaVersions: filtered.length ? filtered : undefined,
                currentMediaVersionId: currentStillPresent ? node.metadata?.currentMediaVersionId : filtered[filtered.length - 1]?.id,
            },
        };
    });
    return changed ? { ...project, nodes: nextNodes } : project;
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
const MAX_RECOVERY_COPIES_PER_SCOPE = 20;
const recoveryCopies = new Map<string, Map<string, unknown>>();
export function rememberSyncRecovery(scope: string, key: string, value: unknown) {
    let copies = recoveryCopies.get(scope);
    if (!copies) {
        copies = new Map();
        recoveryCopies.set(scope, copies);
    }
    copies.set(key, value);
    while (copies.size > MAX_RECOVERY_COPIES_PER_SCOPE) {
        const oldestKey = copies.keys().next().value;
        if (oldestKey === undefined) break;
        copies.delete(oldestKey);
    }
}
export function forgetSyncRecovery(scope: string, key: string) {
    recoveryCopies.get(scope)?.delete(key);
}
export function clearSyncRecoveryCopies(scope?: string) {
    if (scope) recoveryCopies.delete(scope);
    else recoveryCopies.clear();
}
export function syncRecoveryCopies(scope: string) {
    return Object.fromEntries(recoveryCopies.get(scope) || []);
}

registerSessionCacheCleaner(() => clearSyncRecoveryCopies());
