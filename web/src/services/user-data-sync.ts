import { canonicalize } from "json-canonicalize";
import { resourceFileUrl, resourceIdFromStorageKey } from "@/services/api/resources";
import { deleteRemoteAssets, deleteRemoteCanvasProject, applyRemoteCanvasOperations, getRemoteAsset, getRemoteAssetsByIds, getRemoteCanvasProject, getRemoteUserDataSnapshot, listRemoteAssetsPage, upsertRemoteAsset } from "@/services/api/user-data";
import type { CanvasOperation, CanvasOperationsRequest } from "@/services/api/user-data";
import { ApiError } from "@/services/api/request";
import { canvasContentHash, canvasOrderChanged, sameCanvasContent } from "@/lib/canvas/canvas-content";
import { ensureCanvasRichTextMergerLoaded, isCanvasRichTextMergerLoaded, needsCanvasRichTextRebase, rebaseCanvasLocalEdits } from "@/lib/canvas/canvas-sync-rebase";
import { fenceRejectedTaskTimestampMutation, repairLegacyTaskIdFence } from "@/lib/canvas/canvas-task-mutation";
import { getActiveUserScope } from "@/lib/user-scope";
import { localForageStorageForScope } from "@/lib/localforage-storage";
import { appQueryClient } from "@/lib/query-client";
import { parseAssetRecordList } from "@/lib/asset-record";
import { rebaseAssetSnapshot } from "@/lib/asset-storage-revision";
import { assetForRemoteSync } from "@/lib/asset-remote-sync";
import type { Asset } from "@/stores/use-asset-store";
import { flushAssetStorePersistence, getGenerationAssetDefaults, useAssetStore } from "@/stores/use-asset-store";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { flushCanvasStorePersistence, useCanvasStore } from "@/stores/canvas/use-canvas-store";
import { useSyncProgressStore } from "@/stores/use-sync-progress-store";
import { useCanvasHistoryStore } from "@/stores/canvas/use-canvas-history-store";
import { repairMissingCanvasAssets, rebindInconsistentCanvasAssets } from "@/services/canvas-asset-repair";
import { canvasNodeToAsset } from "@/lib/canvas/canvas-node-asset";
import { canvasPromptAssetMentionIds } from "@/lib/canvas/canvas-resource-references";
import { applyAgentCanvasPatch, mergeThreeWayValue, type AgentCanvasPatch } from "@/lib/canvas/agent-canvas-patch";
import { clearPermanentMediaUploadFailures, collectLocalMediaKeys, ensureRemoteResourceReferences, restoreRemoteTextNodeContents } from "./user-data-sync-media";
import { submitCanvasMutationBatches, type CanvasMutationBatchState } from "./canvas-mutation-batches";
import { canvasEditLeases } from "./canvas-edit-leases";
import {
    CanvasSyncPendingError,
    createSyncSingleFlight,
    waitForCanvasSync,
    rememberSyncRecovery,
    readMissingCanvasResources,
    remainingMissingResources,
    missingResourceNotice,
    pruneMissingMediaVersions,
    type MissingCanvasResource,
} from "@/lib/canvas/sync-recovery";

const syncSingleFlight = createSyncSingleFlight();

export { numberValue } from "./user-data-sync-media";

let activeRemoteUserId = "";
type RemoteUserDataPhase = "inactive" | "hydrating" | "ready" | "failed";

let remoteUserDataPhase: RemoteUserDataPhase = "inactive";
let syncTimer: number | null = null;
let syncPromise: Promise<void> | null = null;
let activeSyncCount = 0;
let syncQueued = false;
let autoSyncQueued = false;
let syncRetryAttempt = 0;
let syncRetryDeferred = false;
let remoteOperationTail: Promise<void> = Promise.resolve();
let backgroundSessionInitPromise: Promise<void> | null = null;
let subscriptionsInstalled = false;

export function registerRemoteUserDataBackgroundInit(promise: Promise<void>) {
    backgroundSessionInitPromise = promise;
    void promise.finally(() => {
        if (backgroundSessionInitPromise === promise) backgroundSessionInitPromise = null;
    });
}

async function waitForBackgroundSessionInit() {
    while (backgroundSessionInitPromise) {
        const pending = backgroundSessionInitPromise;
        await pending.catch(() => undefined);
    }
}
const remoteUserDataReadyListeners = new Set<() => void | Promise<void>>();
let acknowledgedAssets = new Map<string, Asset>();
let acknowledgedProjects = new Map<string, CanvasProject>();
const knownBaselineIds = new Set<string>();
const removedBaselineIds = new Set<string>();
const baselineLoadPromises = new Map<string, Promise<CanvasProject | undefined>>();
const initialLocalBaselines = new Map<string, CanvasProject>();
type PendingCanvasMutation = CanvasMutationBatchState & {
    projectId: string;
    missingResources?: MissingCanvasResource[];
    baseline?: CanvasProject;
    prepared: CanvasProject;
    localPrepared?: CanvasProject;
    rebaseSource?: CanvasProject;
    editVersions?: Record<string, number>;
    editSession?: string;
    createdAt: string;
};
const pendingCanvasMutations = new Map<string, PendingCanvasMutation>();
const pendingCanvasMutationKey = "yingce:canvas-mutation-journal";
const confirmedCanvasBaselineKey = "yingce:canvas-confirmed-baselines";
const confirmedCanvasBaselineItemPrefix = "yingce:canvas-confirmed-baselines:item:";
function confirmedCanvasBaselineItemKey(id: string) {
    return `${confirmedCanvasBaselineItemPrefix}${id}`;
}
const unbasedProjects = new Set<string>();
let syncFirstQueuedAt = 0;
let pendingJournalScope = "";
let pendingJournalLoaded = false;
let incrementalSession = false;
let sessionEpoch = 0;
const verifiedProjects = new Set<string>();
const remoteDeletedProjects = new Set<string>();
const verifiedAssets = new Set<string>();
type RemoteProjectLoad = { mode: "normal"; promise: Promise<CanvasProject | undefined> };
const remoteProjectLoadPromises = new Map<string, RemoteProjectLoad>();
const REMOTE_SYNC_RETRY_DELAYS_MS = [2_000, 4_000, 8_000, 16_000, 30_000] as const;

export function remoteUserDataRetryDelay(attempt: number, retryAfterMs = 0) {
    const normalizedAttempt = Number.isFinite(attempt) ? Math.max(0, Math.floor(attempt)) : 0;
    const delay = REMOTE_SYNC_RETRY_DELAYS_MS[Math.min(normalizedAttempt, REMOTE_SYNC_RETRY_DELAYS_MS.length - 1)];
    return Math.max(delay, retryAfterMs);
}

async function loadPendingCanvasMutationJournal(scope = getActiveUserScope()) {
    if (pendingJournalLoaded && pendingJournalScope === scope) return;
    pendingJournalScope = scope;
    pendingJournalLoaded = false;
    pendingCanvasMutations.clear();
    const epoch = sessionEpoch;
    const storage = localForageStorageForScope(scope);
    const raw = await storage.getItem(pendingCanvasMutationKey);
    if (epoch !== sessionEpoch || scope !== getActiveUserScope()) return;
    if (!raw) {
        pendingJournalLoaded = true;
        return;
    }
    let repaired = false;
    try {
        const entries = JSON.parse(raw) as PendingCanvasMutation[];
        if (!Array.isArray(entries)) throw new Error("画布待同步记录格式无效，已保留原记录");
        for (const entry of entries) {
            if (!(entry?.projectId && entry.request?.mutationId && Array.isArray(entry.request.operations))) throw new Error("画布待同步请求格式无效，已保留原记录");
            const request = prepareJournalRequestForReplay(entry.request, entry.baseline, entry.prepared);
            repaired ||= request !== entry.request;
            pendingCanvasMutations.set(entry.projectId, request === entry.request ? entry : { ...entry, request });
        }
    } catch {
        // 同一份记录不能只重放解析成功的前半段。备份未落盘前保留原件。
        pendingCanvasMutations.clear();
        await preserveSyncRecovery("journal-corrupt", { raw });
        if (epoch !== sessionEpoch || scope !== getActiveUserScope()) return;
        await storage.removeItem(pendingCanvasMutationKey);
        if (epoch !== sessionEpoch || scope !== getActiveUserScope()) return;
        pendingJournalLoaded = true;
        console.warn("画布待同步记录损坏，已在当前账号的本地恢复副本中保留原文并重置队列");
        return;
    }
    // 修复后的写入失败属于存储故障，原请求仍可重试。
    if (repaired) await persistPendingCanvasMutationJournal();
    if (epoch === sessionEpoch && scope === getActiveUserScope()) pendingJournalLoaded = true;
}

/**
 * 修复旧版生成器写入 journal 的无效请求，这些请求服务端必然拒绝：
 * 1. 新画布请求在 create_canvas.patch 之后又追加了同字段 set_field（beforeValue 缺失或为 null），
 *    服务端先创建字段再校验基线，必然冲突；这些 set_field 与 patch 重复，直接移除。
 * 2. 已有画布的 set_field 因 undefined 被 JSON 丢弃属性，补回 JSON null 还原原始意图。
 * 3. 节点补丁的 undefined 被序列化丢弃，造成空 patch/before；只从 journal 原始快照恢复，不能使用当前云端值替代基线。
 * 服务端校验失败会整笔回滚、不写 receipt，因此沿用原 mutationId 不会触发 canvas_mutation_id_reused。
 */
export function repairPendingCanvasMutationRequest(request: CanvasOperationsRequest, baseline?: CanvasProject, prepared?: CanvasProject): CanvasOperationsRequest {
    let changed = false;
    const create = request.operations.find((operation) => operation.type === "create_canvas");
    const createdFields = new Set(create && create.type === "create_canvas" ? Object.keys(create.patch || {}) : []);
    const kept = request.operations.filter((operation) => {
        if (operation.type === "set_field" && operation.field === "projectId" && (operation.value === null || operation.value === undefined) && operation.beforeValue === "") {
            // 空字符串和缺省 projectId 都表示未关联项目。旧版本把这次语义上的 no-op
            // 记录成 set_field，服务端按字面字段比较时会误报冲突；移除它不会丢弃编辑。
            changed = true;
            return false;
        }
        if (!create || operation.type !== "set_field" || !createdFields.has(operation.field)) return true;
        changed = true;
        return false;
    });
    const operations = kept
        .map((operation) => {
            if (operation.type === "patch_node" && (!Object.keys(operation.patch).length || !Object.keys(operation.before || {}).length)) {
                const beforeNode = baseline?.nodes.find((node) => node.id === operation.id);
                const afterNode = prepared?.nodes.find((node) => node.id === operation.id);
                // 空补丁或空基线必然被服务端拒绝且没有成功回执，沿用原 mutationId 安全重试。
                // 缺少原快照时不猜测旧值；有效请求不重新生成，以免改变已确认请求的摘要。
                if (beforeNode && afterNode) {
                    const diff = diffCanvasObject(beforeNode as unknown as Record<string, unknown>, afterNode as unknown as Record<string, unknown>);
                    changed = true;
                    if (!Object.keys(diff.patch).length) return undefined;
                    return { ...operation, patch: diff.patch, before: diff.previous };
                }
            }
            if (operation.type !== "set_field") return operation;
            const hasBefore = Object.prototype.hasOwnProperty.call(operation, "beforeValue") && operation.beforeValue !== undefined;
            const hasValue = Object.prototype.hasOwnProperty.call(operation, "value") && operation.value !== undefined;
            if (hasBefore && hasValue) return operation;
            changed = true;
            return {
                ...operation,
                value: hasValue ? operation.value : canvasOperationValue(prepared?.[operation.field]),
                beforeValue: hasBefore ? operation.beforeValue : canvasOperationValue(baseline?.[operation.field]),
            };
        })
        .filter((operation): operation is CanvasOperation => operation !== undefined);
    return changed ? { ...request, operations } : request;
}

const SERVER_OPTIONAL_OPERATION_FIELDS = new Set<string>(["projectId", "starterMode", "appearance", "timeline"]);

function isGuaranteedServerRejectedRequest(request: CanvasOperationsRequest): boolean {
    const firstOp = request.operations[0];
    const create = firstOp && firstOp.type === "create_canvas" ? firstOp : undefined;
    const simulatedFields: Record<string, unknown> = create?.patch ? { ...create.patch } : {};
    for (let index = 0; index < request.operations.length; index++) {
        const operation = request.operations[index]!;
        if (operation.type === "create_canvas" && index > 0) {
            return true;
        }
        if (operation.type === "patch_node") {
            if (Object.keys(operation.patch || {}).length === 0 || Object.keys(operation.before || {}).length === 0) {
                return true;
            }
            continue;
        }
        if (operation.type === "set_field") {
            const hasBefore = Object.prototype.hasOwnProperty.call(operation, "beforeValue") && operation.beforeValue !== undefined;
            const hasValue = Object.prototype.hasOwnProperty.call(operation, "value") && operation.value !== undefined;
            if ((!hasBefore || !hasValue) && !SERVER_OPTIONAL_OPERATION_FIELDS.has(operation.field)) {
                return true;
            }
            if (create) {
                const exists = Object.prototype.hasOwnProperty.call(simulatedFields, operation.field) && simulatedFields[operation.field] !== undefined;
                const currentVal = exists ? canvasOperationValue(simulatedFields[operation.field]) : null;
                const effectiveBefore = hasBefore ? canvasOperationValue(operation.beforeValue) : null;
                const effectiveValue = hasValue ? canvasOperationValue(operation.value) : null;
                if (!canvasOperationValueEqual(currentVal, effectiveBefore) && !canvasOperationValueEqual(currentVal, effectiveValue)) {
                    return true;
                }
                if (effectiveValue === null) {
                    delete simulatedFields[operation.field];
                } else {
                    simulatedFields[operation.field] = effectiveValue;
                }
            }
        }
    }
    return false;
}

export function prepareJournalRequestForReplay(request: CanvasOperationsRequest, baseline?: CanvasProject, prepared?: CanvasProject): CanvasOperationsRequest {
    const candidate = repairPendingCanvasMutationRequest(request, baseline, prepared);
    if (candidate === request || !candidate.operations.length) return candidate;
    return isGuaranteedServerRejectedRequest(request) ? candidate : request;
}

async function persistPendingCanvasMutationJournal() {
    if (!pendingJournalScope) return;
    const storage = localForageStorageForScope(pendingJournalScope);
    if (!pendingCanvasMutations.size) {
        await storage.removeItem(pendingCanvasMutationKey);
        return;
    }
    await storage.setItem(pendingCanvasMutationKey, JSON.stringify([...pendingCanvasMutations.values()]));
}

function newCanvasMutationId() {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
    return `${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

async function loadSingleConfirmedCanvasBaseline(id: string, expectedEpoch = sessionEpoch, expectedScope = getActiveUserScope()): Promise<CanvasProject | undefined> {
    const existing = acknowledgedProjects.get(id);
    if (existing) return existing;
    const inflight = baselineLoadPromises.get(id);
    if (inflight) return inflight;
    let promise: Promise<CanvasProject | undefined> | undefined;
    promise = (async () => {
        try {
            let project: CanvasProject | undefined;
            if (knownBaselineIds.has(id)) {
                const storage = localForageStorageForScope(expectedScope);
                const rawItem = await storage.getItem(confirmedCanvasBaselineItemKey(id));
                if (expectedScope !== getActiveUserScope() || expectedEpoch !== sessionEpoch) return undefined;
                if (rawItem) {
                    try {
                        const parsed = JSON.parse(rawItem) as CanvasProject;
                        if (parsed?.id && Array.isArray(parsed.nodes) && Array.isArray(parsed.connections) && parsed.remoteContentHash) {
                            const hash = await canvasContentHash(parsed);
                            if (expectedScope !== getActiveUserScope() || expectedEpoch !== sessionEpoch) return undefined;
                            if (parsed.remoteContentHash === hash) project = parsed;
                        }
                    } catch {
                        // Ignore corrupted per-project baseline entry.
                    }
                }
            }
            if (!project) {
                const candidate = initialLocalBaselines.get(id) ?? useCanvasStore.getState().projects.find((item) => item.id === id);
                if (candidate?.remoteContentHash) {
                    const hash = await canvasContentHash(candidate);
                    if (expectedScope !== getActiveUserScope() || expectedEpoch !== sessionEpoch) return undefined;
                    if (candidate.remoteContentHash === hash) {
                        knownBaselineIds.add(id);
                        project = candidate;
                    }
                }
                initialLocalBaselines.delete(id);
            }
            if (project && expectedScope === getActiveUserScope() && expectedEpoch === sessionEpoch) {
                acknowledgedProjects.set(id, project);
                initialLocalBaselines.delete(id);
                return project;
            }
            return undefined;
        } finally {
            if (promise && baselineLoadPromises.get(id) === promise) baselineLoadPromises.delete(id);
        }
    })();
    baselineLoadPromises.set(id, promise);
    return promise;
}

async function ensureConfirmedCanvasBaseline(id: string): Promise<CanvasProject | undefined> {
    const existing = acknowledgedProjects.get(id);
    if (existing) return existing;
    if (!knownBaselineIds.has(id) && !initialLocalBaselines.has(id)) {
        const local = useCanvasStore.getState().projects.find((item) => item.id === id);
        if (!local?.remoteContentHash) return undefined;
    }
    return loadSingleConfirmedCanvasBaseline(id);
}

async function ensureConfirmedCanvasBaselines(ids: Iterable<string>) {
    const pending: Promise<CanvasProject | undefined>[] = [];
    for (const id of new Set(ids)) {
        if (!id || acknowledgedProjects.has(id)) continue;
        if (!knownBaselineIds.has(id) && !initialLocalBaselines.has(id)) {
            const local = useCanvasStore.getState().projects.find((item) => item.id === id);
            if (!local?.remoteContentHash) continue;
        }
        pending.push(loadSingleConfirmedCanvasBaseline(id));
    }
    if (pending.length) await Promise.all(pending);
}

async function loadConfirmedCanvasBaselines(options: { all?: boolean; onlyIds?: Iterable<string> } = { all: true }) {
    const scope = getActiveUserScope();
    const epoch = sessionEpoch;
    const storage = localForageStorageForScope(scope);
    const raw = await storage.getItem(confirmedCanvasBaselineKey);
    if (!raw || scope !== getActiveUserScope() || epoch !== sessionEpoch) return;
    let legacyProjects: CanvasProject[] | null = null;
    try {
        const parsed: unknown = JSON.parse(raw);
        if (Array.isArray(parsed)) {
            legacyProjects = parsed as CanvasProject[];
        } else if (parsed && typeof parsed === "object" && (parsed as { v?: unknown }).v === 2 && Array.isArray((parsed as { ids?: unknown }).ids)) {
            const ids = (parsed as { ids: unknown[] }).ids.filter((id): id is string => typeof id === "string" && id.length > 0);
            for (const id of ids) knownBaselineIds.add(id);
        } else {
            return;
        }
    } catch {
        return;
    }
    if (legacyProjects) {
        const verified = await Promise.all(
            legacyProjects.map(async (project) => {
                if (!project?.id || !Array.isArray(project.nodes) || !Array.isArray(project.connections) || !project.remoteContentHash) return null;
                const hash = await canvasContentHash(project);
                return project.remoteContentHash === hash ? project : null;
            }),
        );
        if (scope !== getActiveUserScope() || epoch !== sessionEpoch) return;
        for (const project of verified) {
            if (project) {
                knownBaselineIds.add(project.id);
                acknowledgedProjects.set(project.id, project);
            }
        }
        return;
    }
    const targetIds = options.all ? [...knownBaselineIds] : options.onlyIds ? [...new Set(options.onlyIds)] : [];
    if (!targetIds.length) return;
    await Promise.all(targetIds.map((id) => loadSingleConfirmedCanvasBaseline(id, epoch, scope)));
}

async function persistConfirmedCanvasBaselines(changedIds?: readonly string[], expectedEpoch = sessionEpoch, expectedScope = getActiveUserScope()) {
    if (expectedEpoch !== sessionEpoch || expectedScope !== getActiveUserScope()) return;
    const storage = localForageStorageForScope(expectedScope);
    const idsToPersist = changedIds ? [...new Set(changedIds)] : [...acknowledgedProjects.keys()];
    for (const id of acknowledgedProjects.keys()) {
        if (!removedBaselineIds.has(id)) knownBaselineIds.add(id);
    }
    const allAcknowledgedIds = [...knownBaselineIds].filter((id) => !removedBaselineIds.has(id));
    const entries = idsToPersist.map((id) => {
        const project = acknowledgedProjects.get(id);
        return { id, serialized: project ? JSON.stringify(project) : null };
    });
    await Promise.all(
        entries.map(({ id, serialized }) => {
            if (expectedEpoch !== sessionEpoch || expectedScope !== getActiveUserScope()) return Promise.resolve();
            return serialized !== null ? storage.setItem(confirmedCanvasBaselineItemKey(id), serialized) : storage.removeItem(confirmedCanvasBaselineItemKey(id));
        }),
    );
    if (expectedEpoch !== sessionEpoch || expectedScope !== getActiveUserScope()) return;
    await storage.setItem(confirmedCanvasBaselineKey, JSON.stringify({ v: 2, ids: allAcknowledgedIds }));
}

async function rebaseCanvasEditsWithRichText(baseline: CanvasProject | undefined, remote: CanvasProject, local: CanvasProject) {
    if (!isCanvasRichTextMergerLoaded() && needsCanvasRichTextRebase(baseline, remote, local)) {
        await ensureCanvasRichTextMergerLoaded();
    }
    return rebaseCanvasLocalEdits(baseline, remote, local);
}

async function rebaseCanvas(baseline: CanvasProject | undefined, remote: CanvasProject, local: CanvasProject) {
    if (sameCanvasContent(local, remote)) return { ...remote, viewport: local.viewport };
    if (!baseline) throw new Error("缺少可信的画布同步基线，已保留本地草稿并暂停提交");
    return rebaseCanvasEditsWithRichText(baseline, remote, local);
}

export async function initializeRemoteUserDataSession(userId: string, options?: { preserveRetryAttempt?: boolean }) {
    const callerEpoch = sessionEpoch;
    const scope = getActiveUserScope();
    await withRemoteUserDataSyncExclusive(async () => {
        if (callerEpoch !== sessionEpoch || scope !== getActiveUserScope()) return;
        const preservedRetryAttempt = options?.preserveRetryAttempt && activeRemoteUserId === userId ? syncRetryAttempt : 0;
        resetRemoteUserDataSyncState();
        syncRetryAttempt = preservedRetryAttempt;
        const epoch = sessionEpoch;
        activeRemoteUserId = userId;
        incrementalSession = true;
        try {
            await loadPendingCanvasMutationJournal();
            const eagerBaselineIds = new Set<string>(pendingCanvasMutations.keys());
            for (const project of useCanvasStore.getState().projects) {
                if (project.nodes.some((node) => node.metadata?.importSource && node.metadata.assetId)) {
                    eagerBaselineIds.add(project.id);
                }
            }
            await loadConfirmedCanvasBaselines({ all: false, onlyIds: eagerBaselineIds });
            if (epoch !== sessionEpoch || scope !== getActiveUserScope()) return;
            // 启动阶段保留未编辑的本地快照引用而不立即计算哈希；首次保存/rebase 时按需验证 remoteContentHash，
            // 避免用户先编辑后再保存时丢失可信基线。
            for (const project of useCanvasStore.getState().projects) {
                if (acknowledgedProjects.has(project.id) || pendingCanvasMutations.has(project.id) || !project.remoteContentHash) continue;
                initialLocalBaselines.set(project.id, project);
            }
            for (const pending of pendingCanvasMutations.values()) {
                if (pending.baseline) {
                    knownBaselineIds.add(pending.projectId);
                    acknowledgedProjects.set(pending.projectId, pending.baseline);
                }
            }
            // 导入等待素材上传时刷新，缓存中已有 assetId，但远端可能尚无记录。
            // 只重放已确认画布基线之后新增、且明确属于该导入节点的素材。
            const unconfirmedImportAssets = new Map<string, Array<{ canvasId: string; nodeId: string }>>();
            for (const project of useCanvasStore.getState().projects) {
                const baseline = acknowledgedProjects.get(project.id);
                if (!baseline) continue;
                const confirmedNodes = new Set(baseline.nodes.map((node) => node.id));
                for (const node of project.nodes) {
                    if (node.metadata?.importSource && node.metadata.assetId && !confirmedNodes.has(node.id)) {
                        const owners = unconfirmedImportAssets.get(node.metadata.assetId) || [];
                        owners.push({ canvasId: project.id, nodeId: node.id });
                        unconfirmedImportAssets.set(node.metadata.assetId, owners);
                    }
                }
            }
            acknowledgedAssets = new Map(
                useAssetStore
                    .getState()
                    .assets.filter((asset) => {
                        const pending = unconfirmedImportAssets.get(asset.id);
                        return !pending?.some((owner) => asset.metadata?.canvasId === owner.canvasId && asset.metadata?.nodeId === owner.nodeId);
                    })
                    .map((asset) => [asset.id, asset]),
            );
            remoteUserDataPhase = "ready";
            syncRetryAttempt = 0;
            notifyRemoteUserDataReady();
            if (pendingCanvasMutations.size) scheduleRemoteUserDataSync();
        } catch (error) {
            if (epoch !== sessionEpoch || scope !== getActiveUserScope()) return;
            remoteUserDataPhase = "failed";
            scheduleRemoteUserDataHydrationRetry(error);
            throw error;
        }
    });
}

function liveCanvasIfUnchanged(id: string, snapshot: CanvasProject | null | undefined) {
    const live = useCanvasStore.getState().openProject(id);
    if (live === snapshot) return live;
    if (!snapshot) return live ? undefined : null;
    return live && sameCanvasContent(live, snapshot) ? live : undefined;
}

export async function loadCanvasProjectForEditing(id: string, options: { onLoad?: (project: CanvasProject) => void } = {}) {
    const draft = useCanvasStore.getState().getDraftProject(id);
    if (draft) {
        options.onLoad?.(draft);
        return draft;
    }
    const mode = "normal";
    const existing = remoteProjectLoadPromises.get(id);
    const existingRequest = existing?.promise;
    if (existingRequest) {
        return existingRequest.then(async (loaded) => {
            if (loaded) options.onLoad?.(loaded);
            return loaded;
        });
    }
    const epoch = sessionEpoch;
    const request = waitForBackgroundSessionInit().then(() =>
        withRemoteUserDataSyncExclusive(async () => {
            if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新打开画布");
            requireRemoteUserDataBaseline();
            const journal = pendingCanvasMutations.get(id);
            const pendingLocal = useCanvasStore.getState().openProject(id);
            if (journal && pendingLocal) {
                options.onLoad?.(pendingLocal);
                scheduleRemoteUserDataSync();
                return pendingLocal;
            }
            const scope = getActiveUserScope();
            await ensureConfirmedCanvasBaseline(id);
            if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
            const requireUnchangedLocal = (snapshot: CanvasProject | null | undefined, message: string) => {
                if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
                const live = liveCanvasIfUnchanged(id, snapshot);
                if (live === undefined) throw new Error(message);
                return live;
            };
            let remote: CanvasProject;
            try {
                const knownRemote = verifiedProjects.has(id) ? acknowledgedProjects.get(id) : undefined;
                remote = await restoreRemoteTextNodeContents((await getRemoteCanvasProject(id, knownRemote)).project);
            } catch (error) {
                if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新打开画布");
                const local = useCanvasStore.getState().openProject(id);
                if (error instanceof ApiError && error.status === 404 && local?.revision === 0) {
                    options.onLoad?.(local);
                    return local;
                }
                throw error;
            }
            if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新打开画布");
            await loadReferencedAssets(collectCanvasLoadAssetIds(remote));
            const hash = await canvasContentHash(remote);
            if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
            const local = useCanvasStore.getState().openProject(id);
            const cachedClean = local?.remoteContentHash && local.remoteContentHash === (await canvasContentHash(local));
            const dirty = local && (!verifiedProjects.has(id) && incrementalSession ? !cachedClean : !sameCanvasContent(acknowledgedProjects.get(id), local));
            let projected = remote;
            if (dirty && !sameCanvasContent(local, remote)) {
                const live = requireUnchangedLocal(local, "画布仍在更新，未确认操作已保留");
                const baseline = acknowledgedProjects.get(id) ?? pendingCanvasMutations.get(id)?.baseline;
                let merged: CanvasProject;
                try {
                    if (!baseline) {
                        if (incrementalSession && !verifiedProjects.has(id)) {
                            const storage = localForageStorageForScope(scope);
                            const key = `yingce:canvas-unverified-recovery:${id}`;
                            const raw = await storage.getItem(key);
                            const previous: unknown = raw ? JSON.parse(raw) : [];
                            const copies = Array.isArray(previous) ? previous : [];
                            await storage.setItem(key, JSON.stringify([...copies.slice(-2), { project: live || local, savedAt: new Date().toISOString(), cloudRevision: remote.revision }]));
                        }
                        merged = { ...(await rebaseCanvasEditsWithRichText(undefined, remote, local)), remoteContentHash: hash };
                    } else if (!pendingCanvasMutations.get(id) && incrementalSession && !verifiedProjects.has(id) && !sameCanvasContent(baseline, remote) && baseline.remoteContentHash !== (await canvasContentHash(baseline))) {
                        const storage = localForageStorageForScope(scope);
                        const key = `yingce:canvas-unverified-recovery:${id}`;
                        const raw = await storage.getItem(key);
                        const previous: unknown = raw ? JSON.parse(raw) : [];
                        const copies = Array.isArray(previous) ? previous : [];
                        await storage.setItem(key, JSON.stringify([...copies.slice(-2), { project: live || local, savedAt: new Date().toISOString(), cloudRevision: remote.revision }]));
                        merged = { ...(await rebaseCanvasEditsWithRichText(baseline, remote, live || local)), remoteContentHash: hash };
                    } else {
                        merged = { ...(await rebaseCanvasEditsWithRichText(baseline, remote, live || local)), remoteContentHash: hash };
                    }
                } catch (error) {
                    unbasedProjects.add(id);
                    throw error;
                }
                const currentLive = requireUnchangedLocal(local, "画布仍在更新，正在同步最新编辑");
                merged = { ...merged, viewport: currentLive?.viewport || merged.viewport };
                unbasedProjects.delete(id);
                options.onLoad?.(merged);
                withAutoSyncSuppressed(() => {
                    useCanvasStore.setState((state) => ({ projects: state.projects.map((item) => (item.id === id ? merged : item)) }));
                });
                acknowledgedProjects.set(id, { ...remote, remoteContentHash: hash });
                verifiedProjects.add(id);
                await flushCanvasStorePersistence();
                if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
                await persistConfirmedCanvasBaselines([id], epoch, scope);
                if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
                useSyncProgressStore.getState().setProjectProgress(id, { phase: "pending", cloudRevision: remote.revision, pendingChanges: 1, message: "保留本地未确认操作，等待自动重放" });
                scheduleRemoteUserDataSync();
                return merged;
            }
            // Editing/generation may continue during the network request or draft write.
            // Viewport-only updates are not document edits and must not block adopting cloud content.
            const currentLive = requireUnchangedLocal(local, "画布仍在更新，已保留本地内容");
            const project = { ...remote, viewport: currentLive?.viewport || local?.viewport || remote.viewport || { x: 0, y: 0, k: 1 }, remoteContentHash: hash };
            options.onLoad?.(project);
            acknowledgedProjects.set(id, { ...remote, viewport: project.viewport, remoteContentHash: hash });
            verifiedProjects.add(id);
            withAutoSyncSuppressed(() => {
                useCanvasStore.setState((state) => ({ projects: local ? state.projects.map((item) => (item.id === id ? project : item)) : [...state.projects, project] }));
            });
            await flushCanvasStorePersistence();
            if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
            await persistConfirmedCanvasBaselines([id], epoch, scope);
            if (epoch !== sessionEpoch || getActiveUserScope() !== scope) throw new Error("账号已切换，请重新打开画布");
            const pending = pendingCanvasMutations.has(id) || !sameCanvasContent(remote, project);
            useSyncProgressStore.getState().setProjectProgress(id, { phase: pending ? "pending" : "done", cloudRevision: project.revision, pendingChanges: pending ? 1 : 0, message: pending ? "云端更新已合并，保留本地未确认操作" : "已确认云端画布基线" });
            if (pending) scheduleRemoteUserDataSync();
            return project;
        }),
    );
    const pending = { mode, promise: request } as RemoteProjectLoad;
    remoteProjectLoadPromises.set(id, pending);
    const clearPending = () => {
        if (remoteProjectLoadPromises.get(id) === pending) remoteProjectLoadPromises.delete(id);
    };
    void request.then(clearPending, clearPending);
    return request;
}

// Project remote changes into the live editor while retaining authored edits.
const agentCanvasListeners = new Set<(project: CanvasProject, previous: CanvasProject | undefined, source?: "sync" | "agent") => void>();

export function subscribeAgentCanvasRefresh(listener: (project: CanvasProject, previous: CanvasProject | undefined, source?: "sync" | "agent") => void) {
    agentCanvasListeners.add(listener);
    return () => {
        agentCanvasListeners.delete(listener);
    };
}

export async function refreshCanvasAfterAgent(id: string, source: "sync" | "agent" = "agent") {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    return withRemoteUserDataSyncExclusive(async () => {
        if (!activeRemoteUserId) throw new Error("请先登录再刷新 Agent 画布结果");
        // A lost response may already include our submitted text. Resolve its
        // receipt before merging snapshots, or its insertion could be applied twice.
        if (pendingCanvasMutations.has(id)) {
            scheduleRemoteUserDataSync();
            return useCanvasStore.getState().openProject(id) || undefined;
        }
        await ensureConfirmedCanvasBaseline(id);
        if (epoch !== sessionEpoch) throw new Error("账号已切换");
        const knownRemote = verifiedProjects.has(id) ? acknowledgedProjects.get(id) : undefined;
        const project = await restoreRemoteTextNodeContents((await getRemoteCanvasProject(id, knownRemote)).project);
        if (epoch !== sessionEpoch) throw new Error("账号已切换");
        const current = useCanvasStore.getState().projects.find((candidate) => candidate.id === id);
        const baseline = acknowledgedProjects.get(id);
        const cachedDirty = current && incrementalSession && !verifiedProjects.has(id) && current.remoteContentHash !== (await canvasContentHash(current));
        const baselineClean = baseline && baseline.remoteContentHash === (await canvasContentHash(baseline));
        if (epoch !== sessionEpoch) throw new Error("账号已切换");

        let projected = project;
        if (current && (cachedDirty || !sameCanvasContent(baseline, current)) && !sameCanvasContent(current, project)) {
            // A missing/out-of-order Agent delta is recoverable when local and remote
            // edits touch different fields. Rebase the cloud snapshot onto the live
            // editor before escalating to a user-visible conflict.
            if (!cachedDirty && current.revision === project.revision && baseline?.revision === project.revision && sameCanvasContent(baseline, project)) {
                useSyncProgressStore.getState().setProjectProgress(id, { phase: "pending", message: "本地修改等待保存到云端" });
                scheduleRemoteUserDataSync();
                return current;
            }
            try {
                if (!baseline || (cachedDirty && !baselineClean)) throw new Error("缺少画布合并基线");
                projected = await rebaseCanvasEditsWithRichText(baseline, project, current);
            } catch (error) {
                await preserveAgentConflict(current);
                throw error instanceof Error ? error : new Error("Agent 更新与本地编辑存在不可自动合并的冲突");
            }
        }

        const hash = await canvasContentHash(project);
        const validViewport = (viewport: CanvasProject["viewport"] | null | undefined) =>
            viewport &&
            typeof viewport === "object" &&
            typeof viewport.x === "number" &&
            Number.isFinite(viewport.x) &&
            typeof viewport.y === "number" &&
            Number.isFinite(viewport.y) &&
            typeof viewport.k === "number" &&
            Number.isFinite(viewport.k) &&
            viewport.k > 0
                ? viewport
                : null;
        projected = { ...projected, viewport: validViewport(current?.viewport) || validViewport(project.viewport) || { x: 0, y: 0, k: 1 }, remoteContentHash: hash };
        if (epoch !== sessionEpoch || useCanvasStore.getState().openProject(id) !== (current || null)) throw new Error("画布仍在更新，请重新同步 Agent 结果");
        try {
            if (!sameCanvasContent(current, projected)) {
                for (const listener of agentCanvasListeners) listener(projected, current, source);
            }
        } catch (error) {
            if (current) await preserveAgentConflict(current);
            throw error;
        }
        const refreshScope = getActiveUserScope();
        acknowledgedProjects.set(id, { ...project, viewport: projected.viewport, remoteContentHash: hash });
        verifiedProjects.add(id);
        withAutoSyncSuppressed(() => {
            useCanvasStore.setState((state) => ({
                projects: state.projects.some((candidate) => candidate.id === id) ? state.projects.map((candidate) => (candidate.id === id ? projected : candidate)) : [...state.projects, projected],
            }));
        });
        await flushCanvasStorePersistence();
        if (epoch !== sessionEpoch || getActiveUserScope() !== refreshScope) throw new Error("账号已切换");
        await persistConfirmedCanvasBaselines([id], epoch, refreshScope);
        if (epoch !== sessionEpoch || getActiveUserScope() !== refreshScope) throw new Error("账号已切换");
        const pending = !sameCanvasContent(project, projected);
        useSyncProgressStore.getState().setProjectProgress(id, { phase: pending ? "pending" : "done", message: pending ? "Agent 结果已合并，本地修改等待保存" : "已同步 Agent 画布结果" });
        if (pending) scheduleRemoteUserDataSync();
        return projected;
    });
}

export async function applyAgentCanvasPatches(id: string, patches: AgentCanvasPatch[]) {
    const epoch = sessionEpoch;
    return withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch || !activeRemoteUserId) throw new Error("账号已切换或未登录，已停止 Agent 画布同步");
        await ensureConfirmedCanvasBaseline(id);
        if (epoch !== sessionEpoch || !activeRemoteUserId) throw new Error("账号已切换或未登录，已停止 Agent 画布同步");
        const baseline = acknowledgedProjects.get(id);
        const current = useCanvasStore.getState().projects.find((project) => project.id === id);
        if (!baseline || !current) throw new Error("缺少画布同步基线，需要重新读取画布");
        if (pendingCanvasMutations.has(id)) {
            scheduleRemoteUserDataSync();
            throw new CanvasSyncPendingError("等待确认本地保存后再同步 Agent 结果");
        }
        let remote = baseline;
        let projected = current;
        // A rejected delta requests a snapshot through createAgentCanvasSync.
        // Only that reconciliation can distinguish stale replay from a conflict.
        if (incrementalSession && !verifiedProjects.has(id) && baseline.remoteContentHash !== (await canvasContentHash(baseline))) throw new Error("本地画布基线尚未核对，等待自动校准");
        if (current.revision !== baseline.revision || !Number.isSafeInteger(baseline.revision)) throw new Error("画布同步基线已变化");
        const orderedPatches: AgentCanvasPatch[] = [];
        const seenRevisions = new Set<number>();
        for (const patch of [...patches].sort((left, right) => (left.revision ?? 0) - (right.revision ?? 0))) {
            if (!Number.isSafeInteger(patch.revision) || !Number.isSafeInteger(patch.baseRevision)) throw new Error("Agent 增量缺少版本，请重新读取画布");
            if (seenRevisions.has(patch.revision!)) continue;
            seenRevisions.add(patch.revision!);
            orderedPatches.push(patch);
        }
        for (const patch of orderedPatches) {
            if (patch.revision! <= remote.revision!) continue;
            if (patch.baseRevision !== remote.revision || patch.revision !== patch.baseRevision! + 1) throw new Error("Agent 画布增量版本不连续，请重新读取画布");
            remote = { ...applyAgentCanvasPatch(remote, patch), revision: patch.revision };
            projected = { ...applyAgentCanvasPatch(projected, patch), revision: patch.revision };
        }
        if (projected === current) return current;
        const hash = await canvasContentHash(remote);
        if (epoch !== sessionEpoch || useCanvasStore.getState().openProject(id) !== current) throw new Error("画布仍在更新，请重新同步 Agent 结果");
        remote = { ...remote, remoteContentHash: hash };
        projected = { ...projected, remoteContentHash: hash };
        if (!sameCanvasContent(projected, current)) {
            for (const listener of agentCanvasListeners) listener(projected, current);
        }
        const patchScope = getActiveUserScope();
        acknowledgedProjects.set(id, remote);
        verifiedProjects.add(id);
        const pending = !sameCanvasContent(remote, projected);
        withAutoSyncSuppressed(() => {
            useCanvasStore.setState((state) => ({ projects: state.projects.map((project) => (project.id === id ? projected : project)) }));
        });
        if (pending) scheduleRemoteUserDataSync();
        await persistConfirmedCanvasBaselines([id], epoch, patchScope);
        if (epoch !== sessionEpoch || getActiveUserScope() !== patchScope) throw new Error("账号已切换");
        // Zustand persistence already coalesces store writes behind a short timer.
        // Agent output can arrive in bursts; waiting here would serialize every
        // patch batch behind a full-canvas IndexedDB write and compete with paint.
        useSyncProgressStore.getState().setProjectProgress(id, { phase: pending ? "pending" : "done", message: "已同步 Agent 画布结果" });
        return projected;
    });
}

async function preserveAgentConflict(project: CanvasProject) {
    useSyncProgressStore.getState().setProjectProgress(project.id, { phase: "pending", pendingChanges: 1, message: "Agent 修改等待按原操作自动重放" });
    scheduleRemoteUserDataSync();
}

function pendingMutationCreatesCanvas(mutation: PendingCanvasMutation | undefined) {
    return mutation?.request.operations[0]?.type === "create_canvas";
}

export function mergeRemoteAssetsWithLocalPending(remoteAssets: Asset[], localAssets: Asset[]) {
    const merged = new Map(remoteAssets.map((asset) => [asset.id, asset]));
    for (const local of localAssets) {
        const remote = merged.get(local.id);
        // A local asset absent from the snapshot is an unacknowledged create.
        // A same-ID difference is an unconfirmed edit. Keep both kinds visible;
        // the normal save path will validate/rebase them against the server.
        if (!remote || !sameEntitySnapshot(remote, local)) merged.set(local.id, local);
    }
    return [...merged.values()];
}

async function waitForRemoteProjectLoads(projectIds?: string | readonly string[]) {
    const selected = projectIds === undefined ? undefined : new Set(typeof projectIds === "string" ? [projectIds] : projectIds);
    const pending = [...remoteProjectLoadPromises].filter(([id]) => selected === undefined || selected.has(id)).map(([, item]) => item.promise);
    if (pending.length) await Promise.all(pending);
}

export async function loadAssetLibraryPage(options: Parameters<typeof listRemoteAssetsPage>[0]) {
    const result = await listRemoteAssetsPage(options);
    // 分页列表是展示数据，不是同步快照。不要把每一页都合并进全局
    // asset store，否则滚动/翻页会不断重建并持久化整个素材数组。
    // 真正被画布引用的素材仍由 loadAssetsForUse 按 ID 拉取并写入 store。
    return { ...result, assets: parseAssetRecordList(result.assets) };
}

let suppressAutoSyncDepth = 0;

function withAutoSyncSuppressed(action: () => void) {
    suppressAutoSyncDepth += 1;
    try {
        action();
    } finally {
        suppressAutoSyncDepth -= 1;
    }
}

function acceptRemoteAssets(remoteAssets: Asset[], refresh = false) {
    const assets = parseAssetRecordList(remoteAssets);
    if (!assets.length) return;
    const current = new Map(useAssetStore.getState().assets.map((asset) => [asset.id, asset]));
    for (const asset of assets) {
        const local = current.get(asset.id);
        const baseline = acknowledgedAssets.get(asset.id);
        const dirty = local && !sameEntitySnapshot(baseline, local);
        if (dirty && !refresh) continue;
        const next =
            dirty && local
                ? parseAssetRecordList(
                      rebaseAssetSnapshot({
                          document: { state: { assets: [asset] }, version: 0, storageRevision: 0, tombstones: { assets: {} } },
                          baseAssets: baseline ? [baseline] : [],
                          localAssets: [local],
                          baseRevision: 0,
                      }).state.assets,
                  )[0]
                : asset;
        acknowledgedAssets.set(asset.id, asset);
        verifiedAssets.add(asset.id);
        current.set(asset.id, next);
    }
    withAutoSyncSuppressed(() => {
        useAssetStore.setState({ assets: [...current.values()] });
    });
}

function collectAssetIds(value: unknown, ids = new Set<string>()): Set<string> {
    if (!value || typeof value !== "object") return ids;
    for (const [key, child] of Object.entries(value)) {
        if (key === "assetId" && typeof child === "string" && child) ids.add(child);
        else if (child && typeof child === "object") collectAssetIds(child, ids);
    }
    return ids;
}

function collectPromptAssetMentionIds(value: unknown, ids = new Set<string>()): Set<string> {
    if (typeof value === "string") canvasPromptAssetMentionIds(value).forEach((id) => ids.add(id));
    else if (value && typeof value === "object") Object.values(value).forEach((child) => collectPromptAssetMentionIds(child, ids));
    return ids;
}

/**
 * 打开画布时要读取的素材：字段绑定的 assetId 加上提示词里的 @[asset:ID]。
 * 登录走增量会话，素材 store 只有本机缓存；不补提示词引用，换设备或清缓存后生成必然找不到素材。
 * 同步依赖校验仍只用 collectAssetIds，提示词引用不阻塞画布保存。
 */
function collectCanvasLoadAssetIds(project: unknown) {
    return collectPromptAssetMentionIds(project, collectAssetIds(project));
}

async function loadReferencedAssets(ids: Iterable<string>, refresh = false) {
    const epoch = sessionEpoch;
    const loadedIds = new Set(useAssetStore.getState().assets.map((asset) => asset.id));
    const pending = [...new Set(ids)].filter((id) => refresh || !loadedIds.has(id) || !verifiedAssets.has(id));
    const records: Asset[] = [];
    for (let offset = 0; offset < pending.length; offset += 100) {
        const { assets } = await getRemoteAssetsByIds(pending.slice(offset, offset + 100));
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新读取素材");
        acceptRemoteAssets(assets, refresh);
        records.push(...assets);
    }
    return records;
}

export async function loadAssetsForUse(ids: Iterable<string>, options?: { refresh?: boolean }) {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    const requestedIds = [...new Set(ids)];
    await withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新读取素材");
        if (options?.refresh && !activeRemoteUserId) throw new Error("请登录后刷新素材");
        if (activeRemoteUserId) await loadReferencedAssets(requestedIds, options?.refresh);
        const available = new Set(useAssetStore.getState().assets.map((asset) => asset.id));
        if (requestedIds.some((id) => !available.has(id) || (activeRemoteUserId && !verifiedAssets.has(id)))) throw new Error("部分素材不存在或无权访问，请重新选择素材");
    });
}

/**
 * 生成前补齐提示词 @[asset:ID] 引用的素材并返回最新素材列表。
 * 画布可能从本地日志打开而未经过远端加载；素材确实不存在时由 loadAssetsForUse 报错。
 */
export async function loadPromptMentionedAssets(prompt: string): Promise<Asset[]> {
    const loadedIds = new Set(useAssetStore.getState().assets.map((asset) => asset.id));
    const missingIds = canvasPromptAssetMentionIds(prompt).filter((id) => !loadedIds.has(id));
    if (missingIds.length) await loadAssetsForUse(missingIds);
    return useAssetStore.getState().assets;
}

export async function syncRemoteUserData(userId?: string | null) {
    const epoch = sessionEpoch;
    const scope = getActiveUserScope();
    const ensureSession = () => {
        if (epoch !== sessionEpoch || scope !== getActiveUserScope()) throw new Error("账号已切换，已停止旧会话恢复");
    };
    // 登录/切换账号时，服务端快照建立新的远端基线；本地 IndexedDB 只负责首屏缓存，
    // 不能把服务端已经删除或当前用户无权访问的实体重新补回去。后续增量保存必须基于这份基线做冲突校验。
    await withRemoteUserDataSyncExclusive(async () => {
        ensureSession();
        incrementalSession = false;
        if (activeRemoteUserId !== (userId || "")) acknowledgedProjects.clear();
        activeRemoteUserId = userId || "";
        if (activeRemoteUserId) await loadPendingCanvasMutationJournal();
        await loadConfirmedCanvasBaselines();
        acknowledgedAssets = new Map();
        if (!activeRemoteUserId) {
            remoteUserDataPhase = "inactive";
            return;
        }
        remoteUserDataPhase = "hydrating";
        try {
            // 登录只拉一次聚合快照。摘要列表再逐条请求详情会把 N 条数据放大成 2N+2 个请求，
            // 并且会在登录阶段同时触发大量媒体解析，任何一项失败都会污染登录结果。
            const snapshot = await getRemoteUserDataSnapshot();
            ensureSession();
            const localProjects = useCanvasStore.getState().projects;
            const localAssets = useAssetStore.getState().assets;
            const remoteById = new Map(snapshot.projects.map((project) => [project.id, project]));
            // Convert cached local edits into the same durable operation journal before replacing the cache.
            for (const local of localProjects) {
                const pending = pendingCanvasMutations.get(local.id);
                const remote = remoteById.get(local.id);
                if (!remote) {
                    if (pending && !pendingMutationCreatesCanvas(pending)) {
                        remoteDeletedProjects.add(local.id);
                        useSyncProgressStore.getState().setProjectProgress(local.id, { phase: "error", errorKind: "conflict", pendingChanges: 1, message: "云端画布已删除，无法保存" });
                        continue;
                    }
                    if (!pending && (local.revision ?? 0) > 0) {
                        remoteDeletedProjects.add(local.id);
                        useSyncProgressStore.getState().setProjectProgress(local.id, { phase: "error", errorKind: "conflict", pendingChanges: 1, message: "云端画布已删除，无法保存" });
                        continue;
                    }
                }
                if (remote) remoteDeletedProjects.delete(local.id);
                if (pending) continue;
                const clean = local.remoteContentHash && local.remoteContentHash === (await canvasContentHash(local));
                if (clean || sameCanvasContent(local, remote)) continue;
                const baseline = acknowledgedProjects.get(local.id);
                if (remote && !baseline) {
                    unbasedProjects.add(local.id);
                    useSyncProgressStore.getState().setProjectProgress(local.id, { phase: "pending", errorKind: "conflict", pendingChanges: 1, message: "正在获取云端基线，当前内容可继续编辑" });
                    continue;
                }
                const operations = buildCanvasOperations(baseline, local);
                if (operations.length) {
                    pendingCanvasMutations.set(local.id, {
                        projectId: local.id,
                        request: { mutationId: newCanvasMutationId(), ...(baseline ? { baseRevision: baseline.revision } : {}), operations },
                        baseline,
                        prepared: local,
                        localPrepared: local,
                        createdAt: new Date().toISOString(),
                    });
                }
            }
            await persistPendingCanvasMutationJournal();
            const remoteProjects = await Promise.all(
                snapshot.projects.map(async (project) => {
                    const local = localProjects.find((item) => item.id === project.id);
                    const remoteContentHash = await canvasContentHash(project);
                    const pending = pendingCanvasMutations.has(project.id);
                    if (!unbasedProjects.has(project.id))
                        useSyncProgressStore
                            .getState()
                            .setProjectProgress(project.id, { phase: pending ? "pending" : "done", cloudRevision: project.revision, pendingChanges: pending ? 1 : 0, message: pending ? "保留未确认画布操作，等待重放" : "已保存到云端" });
                    return { ...project, viewport: local?.viewport || project.viewport || { x: 0, y: 0, k: 1 }, remoteContentHash };
                }),
            );
            const orphanProjects = localProjects.filter((project) => remoteDeletedProjects.has(project.id)).map((project) => ({ ...project, remoteContentHash: project.remoteContentHash }));
            // A revision-0 project can be absent from the cloud snapshot because its
            // create mutation has not been acknowledged yet. Keep it visible so the
            // pending journal can replay against the next session.
            const pendingProjects = localProjects
                .filter((project) => {
                    const pending = pendingCanvasMutations.get(project.id);
                    return Boolean(pending && pendingMutationCreatesCanvas(pending) && !remoteById.has(project.id));
                })
                .map((project) => ({ ...project, remoteContentHash: project.remoteContentHash }));
            const projects = [
                ...remoteProjects.map((project) => {
                    const pending = pendingCanvasMutations.get(project.id);
                    const local = localProjects.find((item) => item.id === project.id);
                    return (pending || unbasedProjects.has(project.id)) && local ? local : project;
                }),
                ...orphanProjects,
                ...pendingProjects.filter((project) => !remoteDeletedProjects.has(project.id)),
            ];
            const remoteAssets = parseAssetRecordList(snapshot.assets);
            const assets = mergeRemoteAssetsWithLocalPending(remoteAssets, localAssets);
            ensureSession();
            if (useCanvasStore.getState().projects !== localProjects || useAssetStore.getState().assets !== localAssets) throw new CanvasSyncPendingError("当前编辑已保留，后台重新对齐云端");
            useCanvasStore.getState().replaceProjects(projects);
            useAssetStore.getState().replaceAssets(assets);
            await waitForCanvasSync(Promise.all([flushCanvasStorePersistence(), flushAssetStorePersistence()]));
            ensureSession();
            for (const project of remoteProjects) {
                // Unconfirmed drafts keep their original comparison baseline until replay succeeds.
                if (!pendingCanvasMutations.has(project.id) && !unbasedProjects.has(project.id)) acknowledgedProjects.set(project.id, project);
            }
            await waitForCanvasSync(persistConfirmedCanvasBaselines());
            ensureSession();
            acknowledgedAssets = new Map(remoteAssets.map((asset) => [asset.id, asset]));
            remoteUserDataPhase = "ready";
            syncRetryAttempt = 0;
            notifyRemoteUserDataReady();
            if (pendingCanvasMutations.size || unbasedProjects.size) scheduleRemoteUserDataSync();
        } catch (error) {
            ensureSession();
            remoteUserDataPhase = "failed";
            scheduleRemoteUserDataHydrationRetry(error);
            throw error;
        }
    });
}

export function installRemoteUserDataAutoSync() {
    if (subscriptionsInstalled) return;
    subscriptionsInstalled = true;
    const onOnline = () => {
        syncRetryAttempt = 0;
        const shouldResume = syncRetryDeferred;
        syncRetryDeferred = false;
        if (remoteUserDataPhase === "ready") {
            if (shouldResume || pendingCanvasMutations.size > 0 || syncQueued || autoSyncQueued) scheduleRemoteUserDataSync();
        } else if (activeRemoteUserId && remoteUserDataPhase === "failed") {
            const retry = incrementalSession ? initializeRemoteUserDataSession(activeRemoteUserId) : syncRemoteUserData(activeRemoteUserId);
            void retry.catch(() => undefined);
        }
    };
    const onVisibilityChange = () => {
        if (document.visibilityState !== "visible") return;
        syncRetryAttempt = 0;
        const shouldResume = syncRetryDeferred;
        syncRetryDeferred = false;
        if (remoteUserDataPhase === "ready" && (shouldResume || pendingCanvasMutations.size > 0 || syncQueued || autoSyncQueued)) scheduleRemoteUserDataSync();
        else if (activeRemoteUserId && remoteUserDataPhase === "failed" && shouldResume) {
            const retry = incrementalSession ? initializeRemoteUserDataSession(activeRemoteUserId) : syncRemoteUserData(activeRemoteUserId);
            void retry.catch(() => undefined);
        }
    };
    if (typeof window !== "undefined") {
        window.addEventListener("online", onOnline);
    }
    if (typeof document !== "undefined") {
        document.addEventListener("visibilitychange", onVisibilityChange);
    }
    import.meta.hot?.dispose(() => {
        if (typeof window !== "undefined") window.removeEventListener("online", onOnline);
        if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibilityChange);
        subscriptionsInstalled = false;
    });
    useCanvasStore.subscribe((state, previous) => {
        if (suppressAutoSyncDepth > 0) return;
        if (state.projects === previous.projects) return;
        const before = new Map(previous.projects.map((project) => [project.id, project]));
        const changed = state.projects.filter((project) => !sameCanvasContent(before.get(project.id), project));
        // Viewport writes are local persistence only. They must never enqueue a
        // cloud sync, even while the local persistence queue is being flushed.
        if (!changed.length) return;
        if (remoteUserDataPhase === "ready") {
            for (const project of changed) {
                if (pendingCanvasMutations.get(project.id)?.missingResources) continue;
                if (sameCanvasContent(acknowledgedProjects.get(project.id), project)) continue;
                useSyncProgressStore.getState().setProjectProgress(project.id, { phase: "pending", message: "有修改等待保存" });
            }
        }
        scheduleRemoteUserDataSync();
    });
    useAssetStore.subscribe((state, previous) => {
        if (suppressAutoSyncDepth > 0) return;
        if (state.assets !== previous.assets) scheduleRemoteUserDataSync();
    });
}

export function resetRemoteUserDataSyncState() {
    sessionEpoch += 1;
    activeSyncCount = 0;
    syncPromise = null;
    backgroundSessionInitPromise = null;
    canvasEditLeases.reset();
    incrementalSession = false;
    verifiedProjects.clear();
    remoteDeletedProjects.clear();
    verifiedAssets.clear();
    remoteProjectLoadPromises.clear();
    activeRemoteUserId = "";
    remoteUserDataPhase = "inactive";
    acknowledgedAssets.clear();
    clearPermanentMediaUploadFailures();
    acknowledgedProjects.clear();
    knownBaselineIds.clear();
    removedBaselineIds.clear();
    baselineLoadPromises.clear();
    initialLocalBaselines.clear();
    unbasedProjects.clear();
    syncFirstQueuedAt = 0;
    pendingCanvasMutations.clear();
    pendingJournalScope = "";
    pendingJournalLoaded = false;
    if (syncTimer) {
        window.clearTimeout(syncTimer);
        syncTimer = null;
    }
    syncRetryAttempt = 0;
    syncRetryDeferred = false;
    syncQueued = false;
    autoSyncQueued = false;
    useSyncProgressStore.getState().clearAll();
}

export function resetRemoteUserDataSync() {
    resetRemoteUserDataSyncState();
    // Old operations retain their epoch guards, but must never hold the next
    // account behind a stalled IndexedDB/network promise.
    remoteOperationTail = Promise.resolve();
}

export function hasRemoteUserDataSyncSession() {
    return Boolean(activeRemoteUserId) && remoteUserDataPhase === "ready";
}

export function subscribeRemoteUserDataReady(listener: () => void | Promise<void>) {
    remoteUserDataReadyListeners.add(listener);
    if (hasRemoteUserDataSyncSession())
        void Promise.resolve()
            .then(listener)
            .catch((error) => console.warn("云端同步就绪回调失败", error));
    return () => {
        remoteUserDataReadyListeners.delete(listener);
    };
}

function notifyRemoteUserDataReady() {
    for (const listener of remoteUserDataReadyListeners) {
        void Promise.resolve()
            .then(listener)
            .catch((error) => console.warn("云端同步就绪回调失败", error));
    }
}

/**
 * 串行执行用户数据同步、账号切换和登出相关的远端操作。
 *
 * 前一个操作失败只影响它自己，不能让后续操作永远停在 rejected tail；当前操作的
 * 结果仍原样返回，由调用方决定如何提示或重试，避免同步层把写入失败伪装成成功。
 */
export function withRemoteUserDataSyncExclusive<T>(operation: () => Promise<T>): Promise<T> {
    const pending = remoteOperationTail
        .then(
            () => undefined,
            () => undefined,
        )
        .then(operation);
    remoteOperationTail = pending.then(
        () => undefined,
        () => undefined,
    );
    return pending;
}

export function scheduleRemoteUserDataSync() {
    if (!activeRemoteUserId || remoteUserDataPhase !== "ready") return;
    if (syncPromise) {
        autoSyncQueued = true;
        return;
    }
    autoSyncQueued = false;
    if (syncTimer) window.clearTimeout(syncTimer);
    if (!syncFirstQueuedAt) syncFirstQueuedAt = Date.now();
    syncTimer = window.setTimeout(
        () => {
            syncTimer = null;
            syncFirstQueuedAt = 0;
            void saveRemoteUserDataNow().catch((error) => console.warn("云端自动同步失败", error));
        },
        Math.min(1200, Math.max(0, 5000 - (Date.now() - syncFirstQueuedAt))),
    );
}

function isRetryableRemoteSyncError(error: unknown) {
    if (error instanceof ApiError) return error.retryable || error.status === undefined || error.reason === "canvas_concurrent_write" || canReconcileCanvasRejection(error);
    if (error instanceof DOMException && error.name === "AbortError") return false;
    if (typeof error === "object" && error !== null && "permanent" in error) {
        return (error as { permanent?: unknown }).permanent !== true;
    }
    // Local storage and reconciliation can recover after space is freed or the
    // next cloud observation. Retry with bounded backoff, never a hot loop.
    return true;
}

const MAX_AUTO_SYNC_RETRIES = 12;

function isSyncEnvironmentPaused() {
    return (typeof navigator !== "undefined" && navigator.onLine === false) || (typeof document !== "undefined" && document.visibilityState === "hidden");
}

function scheduleRemoteUserDataRetry(error: unknown) {
    if (!activeRemoteUserId || remoteUserDataPhase !== "ready") return false;
    if (isSyncEnvironmentPaused() || syncRetryAttempt >= MAX_AUTO_SYNC_RETRIES) {
        if (syncTimer) {
            window.clearTimeout(syncTimer);
            syncTimer = null;
        }
        syncRetryDeferred = true;
        return false;
    }
    syncRetryDeferred = false;
    const delayMs = error instanceof ApiError && error.reason === "canvas_edit_lease_conflict" ? 1200 : remoteUserDataRetryDelay(syncRetryAttempt, error instanceof ApiError ? error.retryAfterMs || 0 : 0);
    syncRetryAttempt += 1;
    if (syncTimer) window.clearTimeout(syncTimer);
    syncTimer = window.setTimeout(() => {
        syncTimer = null;
        void saveRemoteUserDataNow().catch((retryError) => console.warn("云端自动重试失败", retryError));
    }, delayMs);
    return true;
}

function scheduleRemoteUserDataHydrationRetry(error: unknown) {
    if (!isRetryableRemoteSyncError(error) || !activeRemoteUserId || remoteUserDataPhase !== "failed") return false;
    if (isSyncEnvironmentPaused() || syncRetryAttempt >= MAX_AUTO_SYNC_RETRIES) {
        if (syncTimer) {
            window.clearTimeout(syncTimer);
            syncTimer = null;
        }
        syncRetryDeferred = true;
        return false;
    }
    syncRetryDeferred = false;
    const delayMs = remoteUserDataRetryDelay(syncRetryAttempt, error instanceof ApiError ? error.retryAfterMs || 0 : 0);
    syncRetryAttempt += 1;
    if (syncTimer) window.clearTimeout(syncTimer);
    syncTimer = window.setTimeout(() => {
        syncTimer = null;
        const retry = incrementalSession ? initializeRemoteUserDataSession(activeRemoteUserId, { preserveRetryAttempt: true }) : syncRemoteUserData(activeRemoteUserId);
        void retry.catch((retryError) => console.warn("云端数据基线自动恢复失败", retryError));
    }, delayMs);
    return true;
}

export function formatLocalSavedRemotePending(localAction: string, error: unknown): string {
    if (error instanceof ApiError && error.status === 401) return `${localAction}，请重新登录以继续云端同步。`;
    if (error instanceof ApiError && error.status === 403) return `${localAction}，当前没有云端写入权限。`;
    return `${localAction}，正在自动同步。`;
}

/** 本地写已成功、云端同步失败：排队同一幂等重试，并返回可直接展示的 warning。不得回滚本地写，也不得说成已保存到云端。 */
export function localSavedRemotePendingMessage(localAction: string, error: unknown): string {
    scheduleRemoteUserDataSync();
    return formatLocalSavedRemotePending(localAction, error);
}

export async function createCanvasProjectWithRemoteSync(title: string, projectId?: string, initialContent?: Partial<Pick<CanvasProject, "nodes" | "connections" | "chatSessions" | "activeChatId">>) {
    await waitForBackgroundSessionInit();
    const id = useCanvasStore.getState().createProject(title, projectId);
    if (initialContent) useCanvasStore.getState().updateProject(id, initialContent);
    remoteDeletedProjects.delete(id);
    if (!activeRemoteUserId) return { id };
    try {
        await saveRemoteUserDataNow(id);
        return { id };
    } catch (syncError) {
        scheduleRemoteUserDataSync();
        return { id, syncError };
    }
}

/**
 * 服务端直接改写素材文件夹（移入文件夹 / 删除文件夹）后，同步本机缓存并更新已确认基线，
 * 避免本机再用旧时间戳触发冗余回写与 AssetSyncConflictError 冲突副本风暴。
 */
export async function acknowledgeRemoteAssetFolderChange(assetIds: readonly string[], folderId?: string) {
    await waitForBackgroundSessionInit();
    const uniqueIds = [...new Set(assetIds.map((id) => id.trim()).filter(Boolean))];
    if (!uniqueIds.length) return;
    const epoch = sessionEpoch;
    await withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch) return;
        const localById = new Map(useAssetStore.getState().assets.map((asset) => [asset.id, asset]));
        const presentIds = uniqueIds.filter((id) => localById.has(id));
        if (!presentIds.length) return;
        const normalizedFolderId = folderId || undefined;
        let syncedIds = new Set<string>();
        if (activeRemoteUserId) {
            try {
                const refreshed = await loadReferencedAssets(presentIds, true);
                if (epoch !== sessionEpoch) return;
                syncedIds = new Set(refreshed.map((asset) => asset.id));
            } catch (error) {
                if (epoch !== sessionEpoch) return;
                console.warn("文件夹变更后刷新远端素材基线失败，已本地对齐文件夹字段", error);
            }
        }
        const remainingIds = presentIds.filter((id) => !syncedIds.has(id));
        if (remainingIds.length) {
            const remainingSet = new Set(remainingIds);
            withAutoSyncSuppressed(() => {
                useAssetStore.setState((state) => ({
                    assets: state.assets.map((asset) => {
                        if (!remainingSet.has(asset.id)) return asset;
                        const updated = parseAssetRecordList([{ ...asset, folderId: normalizedFolderId }])[0];
                        const baseline = acknowledgedAssets.get(asset.id);
                        if (baseline && sameEntitySnapshot(baseline, asset)) {
                            acknowledgedAssets.set(asset.id, updated);
                        }
                        return updated;
                    }),
                }));
            });
        }
        await flushAssetStorePersistence();
    });
}

/** 登记画布包导入已在服务端提交的资产快照，避免自动同步把刚导入资产误判为本地未同步修改。 */
export async function acknowledgeImportedAssets(importedAssets: readonly Asset[]) {
    if (!importedAssets.length) return;
    const epoch = sessionEpoch;
    await withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch) return;
        const normalized = parseAssetRecordList([...importedAssets]);
        if (!normalized.length) return;
        withAutoSyncSuppressed(() => {
            useAssetStore.setState((state) => {
                const byId = new Map(state.assets.map((asset) => [asset.id, asset]));
                for (const asset of normalized) {
                    byId.set(asset.id, asset);
                    acknowledgedAssets.set(asset.id, asset);
                    verifiedAssets.add(asset.id);
                }
                return { assets: [...byId.values()] };
            });
        });
        await flushAssetStorePersistence();
    });
}

export async function deleteAssetWithRemoteSync(id: string) {
    return deleteAssetsWithRemoteSync([id]);
}

export async function deleteAssetsWithRemoteSync(ids: string[]) {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    if (!ids.length || ids.length > 1000) throw new Error("每次请选择 1–1000 个素材删除");
    const assetIds = [...new Set(ids.map((id) => id.trim()))];
    if (assetIds.some((id) => !id)) throw new Error("素材 ID 不能为空");
    await withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新选择要删除的素材");
        if (activeRemoteUserId) {
            requireRemoteUserDataBaseline();
            await deleteRemoteAssets(assetIds);
            if (epoch !== sessionEpoch) throw new Error("账号已切换，请刷新原账号素材库确认删除结果");
            for (const id of assetIds) acknowledgedAssets.delete(id);
        }
        await useAssetStore.getState().removeAssets(assetIds);
        await flushAssetStorePersistence();
    });
    if (epoch !== sessionEpoch) throw new Error("账号已切换，请刷新原账号素材库确认删除结果");
    // 列表查询也会进入同步队列，必须在退出删除队列后触发，不能在队列内等待刷新。
    // 刷新慢或失败不应阻塞确认弹窗关闭，也不能把已完成的删除报告为失败。
    void Promise.all([appQueryClient.invalidateQueries({ queryKey: ["asset-library"] }, { throwOnError: true }), appQueryClient.invalidateQueries({ queryKey: ["asset-picker"] }, { throwOnError: true })]).catch((error) => {
        console.warn("素材删除后列表刷新失败", error);
    });
}

export async function deleteCanvasProjectsWithRemoteSync(ids: string[]) {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    const requestedIds = [...new Set(ids.map((id) => id.trim()).filter(Boolean))];
    const draftIds = requestedIds.filter((id) => useCanvasStore.getState().getDraftProject(id));
    if (draftIds.length) {
        useCanvasStore.getState().deleteProjects(draftIds);
        void import("@/lib/canvas/canvas-drawing-storage").then(({ removeCanvasDrawingsForProjects }) => removeCanvasDrawingsForProjects(draftIds));
    }
    const projectIds = requestedIds.filter((id) => !draftIds.includes(id));
    if (!projectIds.length) return;
    // 删除只依赖画布 ID，跳过编辑加载，避免关联素材的合同校验阻塞删除。
    await withRemoteUserDataSyncExclusive(async () => {
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新选择要删除的画布");
        if (activeRemoteUserId) requireRemoteUserDataBaseline();
        const currentProjects = useCanvasStore.getState().projects;
        const projectById = new Map(currentProjects.map((project) => [project.id, project]));
        const deletedProjectIds: string[] = [];
        const deletedProjectObjects: CanvasProject[] = [];
        let deletionError: unknown;
        let pendingJournalDirty = false;
        for (const id of projectIds) {
            try {
                if (activeRemoteUserId) {
                    await deleteRemoteCanvasProject(id);
                    if (epoch !== sessionEpoch) throw new Error("账号已切换，请刷新原账号画布列表确认删除结果");
                    acknowledgedProjects.delete(id);
                    initialLocalBaselines.delete(id);
                    knownBaselineIds.delete(id);
                    removedBaselineIds.add(id);
                    remoteDeletedProjects.delete(id);
                    unbasedProjects.delete(id);
                    verifiedProjects.delete(id);
                    if (pendingCanvasMutations.delete(id)) pendingJournalDirty = true;
                }
                if (epoch !== sessionEpoch) throw new Error("账号已切换，请刷新原账号画布列表确认删除结果");
                useCanvasStore.getState().deleteProjects([id]);
                // 批量删除允许部分成功；每个已成功远端删除的实体都立即落实到本地 durable cache。
                await flushCanvasStorePersistence();
                deletedProjectIds.push(id);
                const project = projectById.get(id);
                if (project) deletedProjectObjects.push(project);
            } catch (error) {
                deletionError = error;
                break;
            }
        }
        if (epoch !== sessionEpoch) {
            throw deletionError ?? new Error("账号已切换，请刷新原账号画布列表确认删除结果");
        }
        if (deletedProjectIds.length > 0 && activeRemoteUserId) {
            await persistConfirmedCanvasBaselines(deletedProjectIds).catch(() => undefined);
            if (pendingJournalDirty) await persistPendingCanvasMutationJournal().catch(() => undefined);
        }
        if (deletedProjectIds.length > 0) {
            void import("@/lib/canvas/canvas-drawing-storage").then(({ removeCanvasDrawingsForProjects }) => removeCanvasDrawingsForProjects(deletedProjectIds));
        }
        if (deletedProjectObjects.length > 0) useCanvasHistoryStore.getState().recordDeletedProjects(deletedProjectObjects);

        if (incrementalSession) {
            void appQueryClient.invalidateQueries({ queryKey: ["canvas-library"] });
            if (deletionError) throw deletionError;
            return;
        }

        // 将属于被删除画布的所有媒体节点安全归档至素材库回收站 (status = "archived")
        const currentAssets = useAssetStore.getState().assets;
        const remainingProjects = useCanvasStore.getState().projects;
        const activeAssetIds = new Set<string>();
        for (const proj of remainingProjects) {
            for (const node of proj.nodes) {
                if (node.metadata?.assetId) activeAssetIds.add(node.metadata.assetId);
            }
            for (const clip of proj.timeline?.clips || []) {
                if (clip.directMedia?.assetId) activeAssetIds.add(clip.directMedia.assetId);
            }
        }
        let assetChanged = false;
        // 1. 已存在的关联素材标记为 archived
        const assetsToArchive = currentAssets.filter((asset) => {
            const canvasId = asset.metadata?.canvasId as string | undefined;
            return canvasId && deletedProjectIds.includes(canvasId) && !activeAssetIds.has(asset.id) && asset.status !== "archived";
        });
        for (const asset of assetsToArchive) {
            useAssetStore.getState().updateAsset(asset.id, { status: "archived" });
            assetChanged = true;
        }

        // 2. 对于画布中尚未入库的媒体节点，直接归档为回收站素材。
        // 素材字段统一交给 canvasNodeToAsset 组装，避免删除路径另起一套尺寸、MIME 和资源定位规则。
        for (const project of deletedProjectObjects) {
            for (const node of project.nodes || []) {
                const isMedia = node.type === "image" || node.type === "video" || node.type === "audio";
                if (!isMedia) continue;

                const existingAsset = node.metadata?.assetId ? currentAssets.find((a) => a.id === node.metadata?.assetId) : undefined;
                if (existingAsset) {
                    const owningCanvasId = existingAsset.metadata?.canvasId as string | undefined;
                    if (owningCanvasId === project.id && !activeAssetIds.has(existingAsset.id) && existingAsset.status !== "archived") {
                        useAssetStore.getState().updateAsset(existingAsset.id, { status: "archived" });
                        assetChanged = true;
                    }
                    continue;
                }

                const archivedAsset = canvasNodeToAsset(node, { canvasId: project.id, source: "canvas-manual" });
                if (!archivedAsset) continue;

                const title = node.title || `${project.title} - ${node.type === "image" ? "图片" : node.type === "video" ? "视频" : "音频"}`;
                const prompt = typeof node.metadata?.prompt === "string" ? node.metadata.prompt : "";
                useAssetStore.getState().addAsset({
                    ...archivedAsset,
                    title,
                    tags: node.type === "audio" ? ["画布音频"] : prompt ? [prompt.slice(0, 16)] : [node.type === "video" ? "画布视频" : "画布生成"],
                    category: "other",
                    status: "archived",
                    source: `已删除画布：${project.title}`,
                    metadata: {
                        ...archivedAsset.metadata,
                        canvasId: project.id,
                        sourceNodeId: node.id,
                    },
                });
                assetChanged = true;
            }
        }

        if (assetChanged) {
            await flushAssetStorePersistence();
            if (activeRemoteUserId) {
                try {
                    await drainRemoteUserDataChanges();
                } catch (syncErr) {
                    scheduleRemoteUserDataSync();
                    console.warn("回收站素材云端同步警告:", syncErr);
                }
            }
        }
        if (deletionError) throw deletionError;
    });
}

/** Persist asset records without replaying unrelated pending canvas edits. */
export async function saveRemoteAssetsNow() {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    if (!activeRemoteUserId) throw new Error("云端同步会话尚未建立，当前素材已保留在本地");
    requireRemoteUserDataBaseline();
    return withRemoteUserDataSyncExclusive(async () => {
        requireRemoteUserDataBaseline();
        if (epoch !== sessionEpoch) throw new Error("账号已切换，已停止旧会话保存");
        await saveRemoteUserDataBatch(new Map<string, string>(), { projectId: [] });
    });
}

/** Explicitly save a selected local-only asset before submitting it for review. */
export async function ensureAssetAvailableForRecommendation(assetId: string) {
    await waitForBackgroundSessionInit();
    const epoch = sessionEpoch;
    if (!activeRemoteUserId) throw new Error("请先登录后再推荐素材");
    requireRemoteUserDataBaseline();
    return withRemoteUserDataSyncExclusive(async () => {
        requireRemoteUserDataBaseline();
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新提交推荐");
        try {
            const { asset: remote } = await getRemoteAsset(assetId);
            if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新提交推荐");
            if (remote.status === "archived") throw new Error("素材不存在或已移入回收站，请刷新后重试");
            return;
        } catch (error) {
            if (!(error instanceof ApiError) || error.status !== 404) throw error;
        }
        const asset = useAssetStore.getState().assets.find((item) => item.id === assetId);
        if (!asset || asset.status === "archived") throw new Error("素材不存在或已移入回收站，请刷新后重试");
        const prepared = await ensureRemoteResourceReferences(assetForRemoteSync(asset), new Map<string, string>());
        if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新提交推荐");
        if (useAssetStore.getState().assets.find((item) => item.id === assetId) !== asset) throw new Error("素材正在更新，请稍后重新提交");
        // Check again in case another sync created the record during upload.
        try {
            await getRemoteAsset(assetId);
        } catch (error) {
            if (!(error instanceof ApiError) || error.status !== 404) throw error;
            await upsertRemoteAsset(prepared);
            if (epoch !== sessionEpoch) throw new Error("账号已切换，请重新提交推荐");
            acknowledgedAssets.set(assetId, asset);
            verifiedAssets.add(assetId);
        }
    });
}

export async function saveRemoteUserDataNow(input?: string | readonly string[], options: { retryMissingResources?: boolean } = {}) {
    await waitForBackgroundSessionInit();
    const retry = options.retryMissingResources && typeof input === "string" ? pendingCanvasMutations.get(input) : undefined;
    const key = `${sessionEpoch}:${getActiveUserScope()}:${input === undefined ? "all" : JSON.stringify(typeof input === "string" ? [input] : [...input].sort())}`;
    await waitForCanvasSync(syncSingleFlight(retry?.missingResources ? `${key}:repair` : key, () => performRemoteUserDataSave(input, retry)));
}

// 新画布第一次生成可能早于自动保存。已在云端存在过的画布交给任务接口判定，避免重建已删除内容。
export async function prepareCanvasDraftForTask(id: string) {
    const local = useCanvasStore.getState().openProject(id);
    if (local?.revision !== 0 || local.remoteContentHash || acknowledgedProjects.has(id) || knownBaselineIds.has(id) || removedBaselineIds.has(id) || remoteDeletedProjects.has(id)) return;
    await prepareCanvasForCloudAction(id);
}

export async function prepareCanvasForCloudAction(id: string) {
    try {
        await waitForBackgroundSessionInit();
        useCanvasStore.getState().materializeDraft(id);
        await flushCanvasStorePersistence();
        await saveRemoteUserDataNow(id);
    } catch (error) {
        // Callers retain their input without adding sync errors to task UI.
        throw new CanvasSyncPendingError(error instanceof Error ? error.message : undefined);
    }
}

async function performRemoteUserDataSave(input?: string | readonly string[], retry?: PendingCanvasMutation) {
    const projectId = input;
    const epoch = sessionEpoch;
    if (!activeRemoteUserId) throw new Error("云端同步会话尚未建立，当前内容已保留在本地");
    requireRemoteUserDataBaseline();
    await waitForRemoteProjectLoads(projectId);
    const failedAssets = new Map<string, unknown>();
    // Share serialization, not outcomes: a foreground save must run its own
    // selected canvas even when a background save of another canvas failed.
    const operation = withRemoteUserDataSyncExclusive(async () => {
        requireRemoteUserDataBaseline();
        if (epoch !== sessionEpoch) throw new Error("账号已切换，已停止旧会话保存");
        if (projectId === undefined) autoSyncQueued = false;
        await drainRemoteUserDataChanges({ projectId, retry, failedAssets });
    });
    syncPromise = operation;
    activeSyncCount += 1;
    let syncFailed = false;
    let syncError: unknown;
    try {
        await operation;
        if (epoch === sessionEpoch) {
            syncRetryAttempt = 0;
            syncRetryDeferred = false;
        }
    } catch (error) {
        syncFailed = true;
        syncError = error;
    } finally {
        if (epoch === sessionEpoch) activeSyncCount -= 1;
        if (syncPromise === operation) {
            syncPromise = null;
        }
    }
    if (syncFailed) {
        if (epoch === sessionEpoch) {
            // 首错仍交给调用方。并发素材的失败顺序不应决定整批是否重试。
            const retryError = [syncError, ...failedAssets.values()].find(isRetryableRemoteSyncError);
            if (retryError !== undefined) scheduleRemoteUserDataRetry(retryError);
            else if (activeSyncCount === 0 && (autoSyncQueued || syncQueued)) scheduleRemoteUserDataSync();
        }
        throw syncError;
    }
    if (activeSyncCount === 0 && epoch === sessionEpoch && (autoSyncQueued || syncQueued)) {
        scheduleRemoteUserDataSync();
    }
}

function isFiniteJSONPrimitive(value: unknown) {
    if (value === null || typeof value === "string" || typeof value === "boolean") return true;
    return typeof value === "number" && Number.isFinite(value);
}

function canvasOperationValueEqual(left: unknown, right: unknown) {
    if (left === right) return true;
    if (isFiniteJSONPrimitive(left) && isFiniteJSONPrimitive(right)) return false;
    return canonicalize(left) === canonicalize(right);
}

function diffCanvasObject(before: Record<string, unknown>, after: Record<string, unknown>, prefix = "") {
    if (before === after) return { patch: {}, previous: {} };
    const patch: Record<string, unknown> = {};
    const previous: Record<string, unknown> = {};
    const keys = [...new Set([...Object.keys(before), ...Object.keys(after)])].sort();
    for (const key of keys) {
        const path = prefix ? `${prefix}.${key}` : key;
        const hasBefore = Object.prototype.hasOwnProperty.call(before, key);
        const hasAfter = Object.prototype.hasOwnProperty.call(after, key);
        const oldValue = before[key];
        const newValue = after[key];
        if (oldValue === newValue) continue;
        if (hasBefore && hasAfter && oldValue && newValue && typeof oldValue === "object" && typeof newValue === "object" && !Array.isArray(oldValue) && !Array.isArray(newValue)) {
            const nested = diffCanvasObject(oldValue as Record<string, unknown>, newValue as Record<string, unknown>, path);
            Object.assign(patch, nested.patch);
            Object.assign(previous, nested.previous);
            continue;
        }
        // undefined 在对象 JSON 中会被丢弃，导致 before 或 patch 为空。
        // 服务端用 null 表示不存在/删除；缺省字段与 undefined 之间不需要发送修改。
        if (canvasOperationValueEqual(canvasOperationValue(oldValue), canvasOperationValue(newValue))) continue;
        previous[path] = canvasOperationValue(oldValue);
        patch[path] = canvasOperationValue(newValue);
    }
    return { patch, previous };
}

function canvasOperationValue(value: unknown) {
    return value === undefined ? null : value;
}

const CANVAS_OPERATION_FIELDS = ["title", "projectId", "chatSessions", "activeChatId", "starterMode", "appearance", "backgroundMode", "showImageInfo", "previsScenes", "timeline"] as const;

export function buildCanvasOperations(base: CanvasProject | undefined, next: CanvasProject): CanvasOperation[] {
    const operations: CanvasOperation[] = [];
    if (!base) {
        operations.push({
            type: "create_canvas",
            id: next.id,
            patch: {
                title: next.title,
                projectId: next.projectId,
                chatSessions: next.chatSessions,
                activeChatId: next.activeChatId,
                starterMode: next.starterMode,
                appearance: next.appearance,
                backgroundMode: next.backgroundMode,
                showImageInfo: next.showImageInfo,
                previsScenes: next.previsScenes,
                timeline: next.timeline,
            },
        });
    }
    const baseNodes = new Map((base?.nodes || []).map((node) => [node.id, node]));
    const nextNodes = new Map(next.nodes.map((node) => [node.id, node]));
    for (const node of next.nodes) {
        const previous = baseNodes.get(node.id);
        if (!previous) {
            operations.push({ type: "create_node", node });
            continue;
        }
        if (previous === node) continue;
        const diff = diffCanvasObject(previous as unknown as Record<string, unknown>, node as unknown as Record<string, unknown>);
        if (Object.keys(diff.patch).length) {
            const taskTime = diff.patch["metadata.taskUpdatedAt"];
            const taskId = previous.metadata?.taskId;
            if (typeof taskTime === "string" && taskTime.trim() && typeof taskId === "string" && taskId.trim() && taskId === node.metadata?.taskId && !Object.hasOwn(diff.previous, "metadata.taskId")) {
                diff.previous["metadata.taskId"] = taskId;
            }
            operations.push({ type: "patch_node", id: node.id, patch: diff.patch, before: diff.previous });
        }
    }
    for (const node of base?.nodes || []) {
        if (!nextNodes.has(node.id)) operations.push({ type: "remove_node", id: node.id, expected: node });
    }
    const baseConnections = new Map((base?.connections || []).map((connection) => [connection.id, connection]));
    const nextConnections = new Map(next.connections.map((connection) => [connection.id, connection]));
    for (const connection of next.connections) {
        const previous = baseConnections.get(connection.id);
        if (previous === connection) continue;
        if (previous && !canvasOperationValueEqual(previous, connection)) {
            operations.push({ type: "update_connection", id: connection.id, connection, expected: previous });
        } else if (!previous) {
            operations.push({ type: "create_connection", connection });
        }
    }
    for (const connection of base?.connections || []) {
        if (!nextConnections.has(connection.id)) operations.push({ type: "remove_connection", id: connection.id, expected: connection });
    }
    // 参考顺序就是 connections 数组顺序；纯排序不产生增删改操作，必须显式同步，
    // 否则服务端仍是旧顺序，轮询回拉后顺序回退。
    if (base && canvasOrderChanged(base.connections, next.connections)) {
        operations.push({ type: "reorder_connections", connectionIds: next.connections.map((connection) => connection.id), expectedConnectionIds: base.connections.map((connection) => connection.id) });
    }
    // 新画布的字段已由 create_canvas.patch 写入；再追加 set_field(beforeValue=null)
    // 会在服务端看到刚创建的字段而判定冲突，所以只有已有基线时才生成字段操作。
    if (!base) return operations;
    for (const field of CANVAS_OPERATION_FIELDS) {
        if (base[field] === next[field]) continue;
        // 服务端用 "" 或缺省表示空值，本地可能是 undefined、null 或空数组；语义相同时不生成写操作。
        if ((field === "projectId" || field === "activeChatId" || field === "starterMode") && !base[field] && !next[field]) continue;
        if ((field === "previsScenes" || field === "chatSessions") && (!base[field] || base[field]?.length === 0) && (!next[field] || next[field]?.length === 0)) continue;
        const previousValue = canvasOperationValue(base[field]);
        const nextValue = canvasOperationValue(next[field]);
        if (!canvasOperationValueEqual(previousValue, nextValue)) {
            operations.push({ type: "set_field", field, value: nextValue, beforeValue: previousValue });
        }
    }
    return operations;
}

class CanvasMutationRejectedError extends Error {
    constructor(
        readonly rejection: ApiError,
        readonly entry: PendingCanvasMutation,
    ) {
        super(rejection.message);
    }
}

async function submitPendingCanvasMutation(entry: PendingCanvasMutation) {
    const finish = canvasEditLeases.beginSave?.(entry.projectId, entry.request.editProofs);
    try {
        return await submitCanvasMutation(entry);
    } catch (error) {
        if (error instanceof ApiError && error.status === 409 && error.reason === "canvas_history_resources_missing" && pendingCanvasMutations.get(entry.projectId) === entry) {
            entry.missingResources = readMissingCanvasResources(error.details);
            await persistPendingCanvasMutationJournal();
        }
        if (canReconcileCanvasRejection(error)) throw new CanvasMutationRejectedError(error as ApiError, pendingCanvasMutations.get(entry.projectId) ?? entry);
        throw error;
    } finally {
        finish?.();
    }
}

async function submitCanvasMutation(entry: PendingCanvasMutation) {
    const epoch = sessionEpoch;
    const scope = getActiveUserScope();
    const assertSession = () => {
        if (epoch !== sessionEpoch || scope !== getActiveUserScope()) throw new Error("账号已切换，已停止旧会话保存");
    };
    return submitCanvasMutationBatches(entry, {
        persist: persistPendingCanvasMutationJournal,
        assertSession,
        newId: newCanvasMutationId,
        send: async (request) => {
            try {
                return await applyCanvasOperationsReplayingConcurrentWrites(entry.projectId, request, assertSession);
            } catch (error) {
                assertSession();
                // Only an explicit rejection permits a new request ID/body.
                if (!(error instanceof ApiError) || error.status !== 409 || error.reason !== "canvas_field_conflict") throw error;
                if (entry.createdCanvas) throw error;
                const candidate = repairPendingCanvasMutationRequest(request, entry.baseline, entry.prepared);
                const baseRepaired = candidate !== request ? candidate : undefined;
                const repaired = repairLegacyTaskIdFence(baseRepaired ?? request, entry.baseline, entry.prepared) ?? baseRepaired;
                const fenced = fenceRejectedTaskTimestampMutation(repaired ?? request, entry.baseline, entry.prepared) ?? repaired;
                if (!fenced) throw error;
                entry.request = { ...fenced, mutationId: newCanvasMutationId() };
                try {
                    await persistPendingCanvasMutationJournal();
                } catch (storageError) {
                    if (epoch === sessionEpoch && pendingCanvasMutations.get(entry.projectId) === entry) entry.request = request;
                    throw storageError;
                }
                assertSession();
                return applyCanvasOperationsReplayingConcurrentWrites(entry.projectId, entry.request, assertSession);
            }
        },
    });
}

const CANVAS_CONCURRENT_WRITE_REPLAY_DELAYS_MS = [250, 600, 1200];

// canvas_concurrent_write 表示事务已回滚、写入身份未被占用：按原 mutationId 和原请求体短暂重放，
// 不重建基线，也不把这种瞬时并发上报成画布冲突。
async function applyCanvasOperationsReplayingConcurrentWrites(projectId: string, request: CanvasOperationsRequest, assertSession: () => void) {
    for (let attempt = 0; ; attempt++) {
        try {
            return await applyRemoteCanvasOperations(projectId, request);
        } catch (error) {
            if (!(error instanceof ApiError) || error.reason !== "canvas_concurrent_write" || attempt >= CANVAS_CONCURRENT_WRITE_REPLAY_DELAYS_MS.length) throw error;
            await new Promise((resolve) => setTimeout(resolve, CANVAS_CONCURRENT_WRITE_REPLAY_DELAYS_MS[attempt]));
            assertSession();
        }
    }
}

type SyncBatchOptions = { projectId?: string | readonly string[]; retry?: PendingCanvasMutation; failedAssets?: Map<string, unknown> };

async function drainRemoteUserDataChanges(options: SyncBatchOptions = {}) {
    const uploaded = new Map<string, string>();
    let reconciliationPassAvailable = true;
    // A continuously edited canvas must yield the shared writer to other work.
    for (let pass = 0; pass < 2; pass++) {
        syncQueued = false;
        const reconciled = await saveRemoteUserDataBatch(uploaded, options);
        if (!syncQueued) return;
        // Rebuilding a rejected journal is preparation, not a completed save.
        // Allow it one extra pass so edits during that preparation can finish,
        // while repeated rejection/continuous input still yields the writer.
        if (reconciled && reconciliationPassAvailable) {
            reconciliationPassAvailable = false;
            pass--;
        }
    }
    autoSyncQueued = true;
    throw new CanvasSyncPendingError("新修改已保留，后台继续保存");
}

// Only a definitive rejection may discard a journal; unknown network outcomes
// must keep their mutation ID for receipt replay. canvas_mutation_id_reused
// means the ID already has a receipt for another body: replaying can never
// succeed, while a three-way rebase from the journal baseline applies the
// committed part only once.
function canReconcileCanvasRejection(error: unknown) {
    return error instanceof ApiError && [400, 409].includes(error.status || 0) && ["canvas_field_conflict", "canvas_object_missing", "canvas_edit_lease_conflict", "canvas_media_assets_pending", "canvas_mutation_id_reused"].includes(error.reason || "");
}

const MAX_PERSISTED_RECOVERY_KEYS = 20;
const syncRecoveryIndexKey = "yingce:canvas-recovery-index";

async function preserveSyncRecovery(identity: string, value: object) {
    const scope = getActiveUserScope();
    const key = `yingce:canvas-recovery:${identity}:${newCanvasMutationId()}`;
    rememberSyncRecovery(scope, key, value);
    const storage = localForageStorageForScope(scope);
    const write = Promise.resolve().then(async () => {
        await storage.setItem(key, JSON.stringify({ ...value, savedAt: new Date().toISOString() }));
        let index: string[] = [];
        try {
            const raw = await storage.getItem(syncRecoveryIndexKey);
            const parsed: unknown = raw ? JSON.parse(raw) : [];
            if (Array.isArray(parsed)) index = parsed.filter((item): item is string => typeof item === "string");
        } catch {
            index = [];
        }
        index.push(key);
        const evicted = index.length > MAX_PERSISTED_RECOVERY_KEYS ? index.splice(0, index.length - MAX_PERSISTED_RECOVERY_KEYS) : [];
        await storage.setItem(syncRecoveryIndexKey, JSON.stringify(index));
        await Promise.all(evicted.map((oldKey) => Promise.resolve(storage.removeItem(oldKey)).catch(() => undefined)));
    });
    // 仅有内存副本时刷新会丢失本地编辑，必须等副本落盘后才能替换原件。
    await waitForCanvasSync(write, 2_000);
}

async function reconcileCanvasLocalEdits(id: string, rejected?: PendingCanvasMutation) {
    const epoch = sessionEpoch;
    const scope = getActiveUserScope();
    const ensureSession = () => {
        if (epoch !== sessionEpoch || scope !== getActiveUserScope()) throw new Error("账号已切换，已停止画布恢复");
    };
    useSyncProgressStore.getState().setProjectProgress(id, { phase: "saving", errorKind: undefined, message: "正在对齐云端画布" });
    const remote = await restoreRemoteTextNodeContents((await getRemoteCanvasProject(id)).project);
    ensureSession();
    await loadReferencedAssets(collectCanvasLoadAssetIds(remote));
    const hash = await canvasContentHash(remote);
    ensureSession();
    const local = useCanvasStore.getState().openProject(id);
    if (!local) throw new Error("画布已关闭");
    if (!rejected?.baseline) {
        await ensureConfirmedCanvasBaseline(id);
        ensureSession();
    }
    const baseline = rejected?.baseline ?? acknowledgedProjects.get(id);
    let project = { ...(await rebaseCanvasEditsWithRichText(baseline, remote, local)), remoteContentHash: hash };
    const acknowledged = { ...remote, remoteContentHash: hash };
    // A known rollback permits a replacement, but never an empty journal gap:
    // persist its new baseline and payload before projecting the merged cache.
    // Reload can then distinguish remote fields from actual local edits.
    if (rejected) {
        const editVersions = canvasEditLeases.versions(id);
        const prepared = await ensureRemoteResourceReferences(project, new Map());
        ensureSession();
        const replacement: PendingCanvasMutation = {
            projectId: id,
            request: { mutationId: newCanvasMutationId(), baseRevision: remote.revision, operations: buildCanvasOperations(acknowledged, prepared) },
            baseline: acknowledged,
            prepared,
            localPrepared: project,
            rebaseSource: local,
            editVersions,
            editSession: canvasEditLeases.session(),
            createdAt: new Date().toISOString(),
        };
        pendingCanvasMutations.set(id, replacement);
        try {
            await persistPendingCanvasMutationJournal();
        } catch (error) {
            if (epoch === sessionEpoch) pendingCanvasMutations.set(id, rejected);
            throw error;
        }
    }
    ensureSession();
    const latestLocal = useCanvasStore.getState().openProject(id);
    if (!latestLocal) throw new Error("画布已关闭");
    if (latestLocal !== local) {
        const rebased = { ...(await rebaseCanvasEditsWithRichText(local, project, latestLocal)), remoteContentHash: hash };
        ensureSession();
        if (useCanvasStore.getState().openProject(id) !== latestLocal) throw new CanvasSyncPendingError();
        project = rebased;
    }
    ensureSession();
    const currentBeforeApply = useCanvasStore.getState().openProject(id);
    if (!currentBeforeApply) throw new Error("画布已关闭");
    acknowledgedProjects.set(id, acknowledged);
    for (const listener of agentCanvasListeners) listener(project, currentBeforeApply, "sync");
    withAutoSyncSuppressed(() => {
        useCanvasStore.setState((state) => ({ projects: state.projects.map((item) => (item === currentBeforeApply ? project : item)) }));
    });
    await flushCanvasStorePersistence();
    ensureSession();
    await persistConfirmedCanvasBaselines([id]);
    ensureSession();
    verifiedProjects.add(id);
    unbasedProjects.delete(id);
    const latest = useCanvasStore.getState().openProject(id);
    const pending = pendingCanvasMutations.has(id) || Boolean(latest && !sameCanvasContent(remote, latest));
    useSyncProgressStore.getState().setProjectProgress(id, { phase: pending ? "pending" : "done", pendingChanges: pending ? 1 : 0, errorKind: undefined, cloudRevision: remote.revision, message: pending ? "正在保存画布修改" : "已保存到云端" });
    if (pending) syncQueued = true;
    return project;
}

async function prefetchRemoteAssetsMap(ids: string[], epoch: number): Promise<Map<string, Asset | null>> {
    const result = new Map<string, Asset | null>();
    if (ids.length <= 1) return result;
    const unique = Array.from(new Set(ids));
    for (let offset = 0; offset < unique.length; offset += 100) {
        const chunk = unique.slice(offset, offset + 100);
        try {
            const { assets } = await getRemoteAssetsByIds(chunk);
            if (epoch !== sessionEpoch) return result;
            const byId = new Map(assets.map((item) => [item.id, item]));
            for (const id of chunk) {
                result.set(id, byId.get(id) ?? null);
            }
        } catch {
            // 批量预取失败时由单项逻辑回退 getRemoteAsset。
            break;
        }
    }
    return result;
}

async function syncRemoteAssetBatch(dirtyAssets: Asset[], uploaded: Map<string, string>, prefetchedRemoteAssets?: Map<string, Asset | null>) {
    const epoch = sessionEpoch;
    const requireCurrentSession = () => {
        if (epoch !== sessionEpoch) throw new Error("账号已切换，已停止旧会话保存");
    };
    const adoptedAssetIds = new Set<string>();
    const mergedAssets = new Map<string, Asset>();
    const assetSyncEpoch = sessionEpoch;
    for (const source of dirtyAssets) {
        const baseline = acknowledgedAssets.get(source.id);
        if (!baseline) {
            // 空缓存重建后也可能已有用户编辑；用实际生成默认值三方合并，不能整笔覆盖。
            let remote: Asset;
            const prefetched = prefetchedRemoteAssets?.get(source.id);
            if (prefetched === null) {
                continue;
            }
            if (prefetched) {
                remote = prefetched;
            } else {
                try {
                    remote = (await getRemoteAsset(source.id)).asset;
                } catch (error) {
                    if (assetSyncEpoch !== sessionEpoch) throw new Error("账号已切换，已停止保存素材");
                    if (error instanceof ApiError && error.status === 404) continue;
                    throw error;
                }
            }
            if (assetSyncEpoch !== sessionEpoch) throw new Error("账号已切换，已停止保存素材");
            const current = useAssetStore.getState().assets.find((asset) => asset.id === source.id);
            if (!sameEntitySnapshot(current, source)) throw new Error("素材仍在编辑，请重新同步");
            const [asset] = parseAssetRecordList([remote]);
            const defaults = getGenerationAssetDefaults(source.id);
            let merged: Asset;
            let edited: boolean;
            try {
                const contextKeys = ["clientContext", "conversationId", "messageId", "batchIndex"];
                // 创建/更新时间是各端记账信息，不属于用户编辑的字段。
                const content = (value: Asset): Asset => {
                    let result = { ...value, createdAt: asset.createdAt, updatedAt: asset.updatedAt };
                    if (!defaults) return result;
                    // 客户端上下文不是素材编辑；保留 projectIds 等业务元数据参与合并。
                    const metadata = { ...result.metadata };
                    for (const key of contextKeys) delete metadata[key];
                    result = { ...result, metadata };
                    if (result.kind === "image" || result.kind === "video" || result.kind === "audio") {
                        const resourceId = resourceIdFromStorageKey(result.data.storageKey);
                        if (resourceId) {
                            // 同一不可变资源的授权/缓存 URL 不代表编辑；独立封面仍参与比较。
                            const url = resourceFileUrl(resourceId);
                            const displayUrl = result.kind === "image" ? result.data.dataUrl : result.data.url;
                            const coverUrl = result.coverUrl === displayUrl ? (result.kind === "image" ? url : "") : result.coverUrl;
                            result =
                                result.kind === "image"
                                    ? { ...result, coverUrl, data: { ...result.data, dataUrl: url } }
                                    : result.kind === "video"
                                      ? { ...result, coverUrl, data: { ...result.data, url } }
                                      : { ...result, coverUrl, data: { ...result.data, url } };
                        }
                    }
                    return result;
                };
                // 无法证明生成默认值时保持保守；刷新后的旧缓存不能充当编辑基线。
                const remoteContent = content(asset);
                const mergedContent = mergeThreeWayValue(content(source), defaults ? content(defaults) : undefined, remoteContent) as Asset;
                edited = canonicalize(remoteContent) !== canonicalize(mergedContent);
                // 投影只用于判断编辑；未改字段保留远端原值，改动字段取本机真实 payload。
                const applyEdits = (stored: unknown, local: unknown, before: unknown, after: unknown): unknown => {
                    if (canonicalize(before) === canonicalize(after)) return stored;
                    if (before && after && typeof before === "object" && typeof after === "object" && !Array.isArray(before) && !Array.isArray(after)) {
                        const result = { ...(stored as Record<string, unknown>) };
                        for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
                            const value = applyEdits(result[key], (local as Record<string, unknown>)?.[key], (before as Record<string, unknown>)[key], (after as Record<string, unknown>)[key]);
                            if (value === undefined) delete result[key];
                            else result[key] = value;
                        }
                        return result;
                    }
                    return local;
                };
                merged = applyEdits(asset, source, remoteContent, mergedContent) as Asset;
                if (defaults) {
                    const metadata = { ...merged.metadata };
                    for (const key of contextKeys) {
                        if (metadata[key] === undefined && source.metadata?.[key] !== undefined) metadata[key] = source.metadata[key];
                    }
                    merged = { ...merged, metadata };
                }
            } catch {
                throw assetRemoteVersionConflict();
            }
            acknowledgedAssets.set(source.id, edited ? asset : merged);
            verifiedAssets.add(source.id);
            if (!edited) adoptedAssetIds.add(source.id);
            else {
                merged = { ...merged, updatedAt: source.updatedAt };
                mergedAssets.set(source.id, merged);
            }
            withAutoSyncSuppressed(() => {
                useAssetStore.setState((state) => ({ assets: state.assets.map((item) => (item.id === source.id ? merged : item)) }));
            });
        }
    }

    if (incrementalSession) {
        for (const source of dirtyAssets) {
            const baseline = acknowledgedAssets.get(source.id);
            if (!baseline || verifiedAssets.has(source.id)) continue;
            let asset: Asset | null;
            if (prefetchedRemoteAssets?.has(source.id)) {
                asset = prefetchedRemoteAssets.get(source.id) ?? null;
            } else {
                try {
                    asset = (await getRemoteAsset(source.id)).asset;
                } catch (error) {
                    requireCurrentSession();
                    if (error instanceof ApiError && error.status === 404) {
                        asset = null;
                    } else {
                        throw error;
                    }
                }
            }
            requireCurrentSession();
            if (asset === null) {
                verifiedAssets.add(source.id);
                continue;
            }
            if (Date.parse(asset.updatedAt) !== Date.parse(baseline.updatedAt)) throw assetRemoteVersionConflict();
            verifiedAssets.add(source.id);
        }
    }

    // 转换后的 resource: 引用只属于发往服务端的 payload，不能反写整份实时 store。
    // 已确认快照记录的是本次上传所依据的本地实体；上传期间的新编辑会在下一轮继续提交。
    // 素材先于画布提交。这样画布中的 resource: 引用一旦成为远端事实，
    // 对应 Asset 已经存在，刷新或换设备不会出现只占容量、不见素材的窗口。
    for (const dirty of dirtyAssets) {
        if (adoptedAssetIds.has(dirty.id)) continue;
        const source = mergedAssets.get(dirty.id) ?? dirty;
        const remotePayload = await ensureRemoteResourceReferences(assetForRemoteSync(source), uploaded);
        requireCurrentSession();
        await upsertRemoteAsset(remotePayload);
        requireCurrentSession();
        acknowledgedAssets.set(source.id, source);
        verifiedAssets.add(source.id);
    }
}

function reportMissingResources(project: CanvasProject, missing: MissingCanvasResource[], details?: Record<string, unknown>) {
    const resolved = remainingMissingResources(project, missing);
    const notice = missingResourceNotice(project, resolved.length ? resolved : missing);
    useSyncProgressStore.getState().setProjectProgress(project.id, { phase: "error", errorKind: "resources", missingNodeId: notice.nodeId, pendingChanges: 1, message: notice.message });
    return new ApiError(notice.message, { status: 409, code: 40902, reason: "canvas_history_resources_missing", details });
}

async function saveRemoteUserDataBatch(uploaded: Map<string, string>, options: SyncBatchOptions = {}) {
    const epoch = sessionEpoch;
    const requireCurrentSession = () => {
        if (epoch !== sessionEpoch) throw new Error("账号已切换，已停止旧会话保存");
    };
    // 中央兜底：任何调用方只要把持久媒体写进画布，提交前都会先补齐素材记录与 assetId。
    // 页面级入口仍主动入库，以便立即反馈；这里负责阻止遗漏入口形成远端幽灵资源。
    const projectsBeforeRepair = useCanvasStore.getState().projects;
    const selectedProjectIds = options.projectId === undefined ? undefined : new Set(typeof options.projectId === "string" ? [options.projectId] : options.projectId);
    if (selectedProjectIds && [...selectedProjectIds].some((id) => remoteDeletedProjects.has(id))) throw new ApiError("云端画布已删除，无法保存", { status: 404 });
    const syncProjectIds = selectedProjectIds === undefined ? undefined : new Set([...selectedProjectIds].filter((id) => projectsBeforeRepair.some((project) => project.id === id)));
    const baselineCandidateIds = syncProjectIds ? [...syncProjectIds] : projectsBeforeRepair.map((project) => project.id);
    await ensureConfirmedCanvasBaselines(baselineCandidateIds);
    requireCurrentSession();
    const changedProjectIds = new Set(
        projectsBeforeRepair
            .filter((project) => !remoteDeletedProjects.has(project.id) && (syncProjectIds === undefined || syncProjectIds.has(project.id)) && (pendingCanvasMutations.has(project.id) || !sameCanvasContent(acknowledgedProjects.get(project.id), project)))
            .map((project) => project.id),
    );
    repairMissingCanvasAssets(changedProjectIds, incrementalSession);
    const currentProjects = useCanvasStore.getState().projects;
    const currentAssets = useAssetStore.getState().assets;
    const dirtyProjects = currentProjects
        .filter((project) => {
            const dirty = !remoteDeletedProjects.has(project.id) && (pendingCanvasMutations.has(project.id) || !sameCanvasContent(acknowledgedProjects.get(project.id), project));
            const selected = selectedProjectIds === undefined || selectedProjectIds.has(project.id);
            return selected && dirty;
        })
        .map((source) => ({ source, editVersions: canvasEditLeases.versions(source.id) }));
    const canvasAssetIds = selectedProjectIds?.size ? new Set(currentProjects.filter((project) => selectedProjectIds.has(project.id)).flatMap((project) => [...collectAssetIds(project)])) : undefined;
    const dirtyAssets = currentAssets.filter((asset) => {
        const selected = !canvasAssetIds || canvasAssetIds.has(asset.id) || (typeof asset.metadata?.canvasId === "string" && selectedProjectIds!.has(asset.metadata.canvasId));
        if (!selected) return false;
        return !sameEntitySnapshot(acknowledgedAssets.get(asset.id), asset);
    });
    if (!dirtyProjects.length && !dirtyAssets.length) return;

    let reconciled = false;
    const assetSyncEpoch = sessionEpoch;
    const failedAssets = options.failedAssets ?? new Map<string, unknown>();
    const assetIdsToPrefetch = dirtyAssets.filter((asset) => !acknowledgedAssets.get(asset.id) || (incrementalSession && !verifiedAssets.has(asset.id))).map((asset) => asset.id);
    const prefetchedRemoteAssets = await prefetchRemoteAssetsMap(assetIdsToPrefetch, epoch);
    requireCurrentSession();
    const assetConcurrency = Math.min(5, dirtyAssets.length);
    let nextAssetIndex = 0;
    await Promise.all(
        Array.from({ length: assetConcurrency }, async () => {
            while (nextAssetIndex < dirtyAssets.length) {
                if (epoch !== sessionEpoch) return;
                const asset = dirtyAssets[nextAssetIndex++];
                try {
                    await syncRemoteAssetBatch([asset], uploaded, prefetchedRemoteAssets);
                } catch (error) {
                    requireCurrentSession();
                    if (error instanceof AssetSyncConflictError) {
                        try {
                            const { asset: remote } = await getRemoteAsset(asset.id);
                            requireCurrentSession();
                            const current = useAssetStore.getState().assets.find((item) => item.id === asset.id);
                            if (current) await preserveSyncRecovery(`asset:${asset.id}`, { asset: current });
                            requireCurrentSession();
                            if (useAssetStore.getState().assets.find((item) => item.id === asset.id) !== current) {
                                failedAssets.set(asset.id, new CanvasSyncPendingError());
                                continue;
                            }
                            acknowledgedAssets.set(asset.id, remote);
                            verifiedAssets.add(asset.id);
                            withAutoSyncSuppressed(() => {
                                useAssetStore.setState((state) => ({ assets: state.assets.map((item) => (item.id === asset.id ? remote : item)) }));
                            });
                            continue;
                        } catch (recoveryError) {
                            error = recoveryError;
                        }
                    }
                    failedAssets.set(asset.id, error);
                }
            }
        }),
    );
    requireCurrentSession();
    const dirtyProjectAssetIds = new Set<string>();
    for (const item of dirtyProjects) {
        collectAssetIds(item.source, dirtyProjectAssetIds);
    }
    const errors: unknown[] = [];
    for (const [assetId, error] of failedAssets) {
        if (!dirtyProjectAssetIds.has(assetId)) errors.push(error);
    }
    for (const item of dirtyProjects) {
        let { source } = item;
        const { editVersions } = item;
        const journal = pendingCanvasMutations.get(source.id);
        if (journal?.missingResources && options.retry !== journal) {
            let liveAfterPrune: CanvasProject | undefined;
            withAutoSyncSuppressed(() => {
                useCanvasStore.setState((state) => {
                    let changed = false;
                    const projects = state.projects.map((project) => {
                        if (project.id !== source.id) return project;
                        const pruned = pruneMissingMediaVersions(project, journal.missingResources!);
                        liveAfterPrune = pruned;
                        if (pruned !== project) changed = true;
                        return pruned;
                    });
                    return changed ? { projects } : state;
                });
            });
            if (liveAfterPrune) {
                source = liveAfterPrune;
            }
            const remaining = remainingMissingResources(source, journal.missingResources);
            // A server-only reference cannot be verified from the draft. Only an explicit save may retry it.
            if (remaining.length || !remainingMissingResources(journal.localPrepared ?? journal.prepared, journal.missingResources).length) {
                errors.push(reportMissingResources(source, remaining.length ? remaining : journal.missingResources));
                continue;
            }
        }
        const keysToUpload = collectLocalMediaKeys(source);
        const total = keysToUpload.length;
        useSyncProgressStore.getState().setProjectProgress(source.id, {
            projectId: source.id,
            total,
            completed: 0,
            phase: total > 0 ? "uploading" : "saving",
            errorKind: undefined,
            missingNodeId: undefined,
            pendingChanges: 1,
            message: total > 0 ? "正在同步媒体至云端" : "正在保存画布",
        });
        const onMediaUploaded = () => {
            if (total > 0) {
                useSyncProgressStore.getState().incrementProjectCompleted(source.id);
            }
        };
        try {
            requireCurrentSession();
            const dependencyError = [...collectAssetIds(source)].map((id) => failedAssets.get(id)).find((error) => error !== undefined);
            if (dependencyError) throw dependencyError;
            if (unbasedProjects.has(source.id)) {
                await reconcileCanvasLocalEdits(source.id);
                reconciled = true;
                continue;
            }
            let current = useCanvasStore.getState().openProject(source.id);
            if (!current) throw new Error("画布已关闭，停止提交操作");
            // A rejected create has no remote baseline. Build it again from the latest draft.
            if (journal?.missingResources && !pendingMutationCreatesCanvas(journal)) {
                await reconcileCanvasLocalEdits(source.id, journal);
                reconciled = true;
                continue;
            }
            const pendingJournal = journal?.missingResources ? undefined : journal;
            if (pendingJournal?.rebaseSource && pendingJournal.localPrepared?.remoteContentHash && current.remoteContentHash !== pendingJournal.localPrepared.remoteContentHash) {
                // The replacement journal commits before the projected cache.
                // A reload in that gap still has the pre-merge draft. Reapply
                // its staged projection once, preserving later local input.
                const projected = await rebaseCanvasEditsWithRichText(pendingJournal.rebaseSource, pendingJournal.localPrepared, current);
                requireCurrentSession();
                if (useCanvasStore.getState().openProject(source.id) !== current) throw new CanvasSyncPendingError();
                for (const listener of agentCanvasListeners) listener(projected, current, "sync");
                withAutoSyncSuppressed(() => {
                    useCanvasStore.setState((state) => ({ projects: state.projects.map((item) => (item === current ? projected : item)) }));
                });
                await flushCanvasStorePersistence();
                requireCurrentSession();
                current = useCanvasStore.getState().openProject(source.id);
                if (!current) throw new Error("画布已关闭，停止提交操作");
            }
            const base = acknowledgedProjects.get(source.id);
            // 新请求与素材同步使用同一份本地快照；上传期间加入的媒体随下一批提交。
            const localSnapshot = pendingJournal ? current : source;
            const prepared = await ensureRemoteResourceReferences(localSnapshot, uploaded, onMediaUploaded);
            requireCurrentSession();
            let acknowledgedEditVersions = editVersions;
            // Compare live edits with the local snapshot used to prepare the request.
            // Its CDN/blob URLs can differ from the normalized resource payload.
            let preparedForMutation = localSnapshot;
            let savedRevision: number | undefined;
            let remoteSnapshot: CanvasProject | undefined;
            let expectedRemote: CanvasProject | undefined;
            if (pendingJournal) {
                acknowledgedEditVersions = pendingJournal.editSession === canvasEditLeases.session() ? pendingJournal.editVersions || {} : {};
                preparedForMutation = pendingJournal.localPrepared ?? (sameCanvasContent(prepared, pendingJournal.prepared) ? current : pendingJournal.prepared);
                const repairedRequest = prepareJournalRequestForReplay(pendingJournal.request, pendingJournal.baseline, pendingJournal.prepared);
                if (repairedRequest !== pendingJournal.request) {
                    pendingJournal.request = repairedRequest;
                    await persistPendingCanvasMutationJournal();
                }
                useSyncProgressStore.getState().setProjectProgress(source.id, { phase: "saving", message: "正在重放未确认的画布操作" });
                // 旧队列可能只记录了 undefined 与缺省值之间的无效变化，没有需要发送的修改。
                if (pendingJournal.request.operations.length) {
                    const ids = new Set([...pendingJournal.request.operations, ...(pendingJournal.remainingOperations || [])].flatMap((operation) => (operation.type === "create_node" ? [operation.node.id] : "id" in operation ? [operation.id] : [])));
                    const ownedVersions = canvasEditLeases.versions(source.id);
                    if (pendingJournal.editSession !== canvasEditLeases.session()) {
                        acknowledgedEditVersions = Object.fromEntries((pendingJournal.request.editProofs || []).filter((proof) => ids.has(proof.nodeId) && !(proof.nodeId in ownedVersions)).map((proof) => [proof.nodeId, 1]));
                    }
                    const proofs = await canvasEditLeases.proofs(source.id, ids, pendingJournal.request.editProofs);
                    if (proofs.length) {
                        const replaced = new Set(proofs.map((proof) => proof.nodeId));
                        pendingJournal.request.editProofs = [...(pendingJournal.request.editProofs || []).filter((proof) => !replaced.has(proof.nodeId)), ...proofs];
                        await persistPendingCanvasMutationJournal();
                    }
                    requireCurrentSession();
                    const response = await submitPendingCanvasMutation(pendingJournal);
                    requireCurrentSession();
                    savedRevision = Number(response.project.revision);
                } else {
                    savedRevision = Number(current.revision);
                }
            } else {
                const operations = buildCanvasOperations(base, prepared);
                if (!operations.length) {
                    // No cloud write is needed, but local persistence and progress
                    // still need the same completion path as a submitted mutation.
                    remoteSnapshot = { ...prepared, revision: localSnapshot.revision };
                } else {
                    const request: CanvasOperationsRequest = {
                        mutationId: newCanvasMutationId(),
                        ...(base ? { baseRevision: base.revision } : {}),
                        operations,
                    };
                    if (base) {
                        const ids = new Set(operations.flatMap((operation) => (operation.type === "create_node" ? [operation.node.id] : "id" in operation ? [operation.id] : [])));
                        request.editProofs = await canvasEditLeases.proofs(source.id, ids);
                    }
                    requireCurrentSession();
                    const entry: PendingCanvasMutation = { projectId: source.id, request, baseline: base, prepared, localPrepared: localSnapshot, editVersions, editSession: canvasEditLeases.session(), createdAt: new Date().toISOString() };
                    pendingCanvasMutations.set(source.id, entry);
                    await persistPendingCanvasMutationJournal();
                    requireCurrentSession();
                    useSyncProgressStore.getState().setProjectProgress(source.id, { phase: "saving", message: base ? "正在提交画布操作" : "正在创建画布" });
                    const response = await submitPendingCanvasMutation(entry);
                    if (assetSyncEpoch !== sessionEpoch) throw new Error("账号已切换，已停止旧会话保存");
                    savedRevision = Number(response.project.revision);
                    if (base && typeof base.revision === "number" && Number.isSafeInteger(base.revision) && response.project.cleanLinearWrite && savedRevision === base.revision + 1) {
                        expectedRemote = {
                            ...prepared,
                            revision: savedRevision,
                            createdAt: response.project.createdAt ?? prepared.createdAt,
                            updatedAt: response.project.updatedAt ?? prepared.updatedAt,
                        };
                    }
                }
            }
            if (!remoteSnapshot && !Number.isSafeInteger(savedRevision)) throw new Error("服务端未返回有效画布版本");
            const remote = remoteSnapshot ?? (await restoreRemoteTextNodeContents((await getRemoteCanvasProject(source.id, expectedRemote)).project));
            const remoteHash = await canvasContentHash(remote);
            requireCurrentSession();
            let latest = useCanvasStore.getState().openProject(source.id);
            if (!latest) throw new Error("画布已关闭，停止提交操作");
            const acknowledged = { ...remote, viewport: latest.viewport || remote.viewport, remoteContentHash: remoteHash };
            // 提前按需加载富文本合并器，使后续读取 live 快照 → 变基 → 写回 store 全程同步、零 await 漂移窗口。
            if (!isCanvasRichTextMergerLoaded() && !sameCanvasContent(latest, preparedForMutation) && needsCanvasRichTextRebase(preparedForMutation, acknowledged, latest)) {
                await ensureCanvasRichTextMergerLoaded();
                requireCurrentSession();
            }
            let appliedAck = acknowledged;
            let appliedProjection = false;
            for (let rebaseAttempt = 0; rebaseAttempt < 3; rebaseAttempt += 1) {
                const target = useCanvasStore.getState().openProject(source.id);
                if (!target) throw new Error("画布已关闭，停止提交操作");
                latest = target;
                const nextAck = { ...remote, viewport: target.viewport || remote.viewport, remoteContentHash: remoteHash };
                let projected: CanvasProject;
                if (sameCanvasContent(target, preparedForMutation)) {
                    projected = nextAck;
                } else {
                    if (!isCanvasRichTextMergerLoaded() && needsCanvasRichTextRebase(preparedForMutation, nextAck, target)) {
                        await ensureCanvasRichTextMergerLoaded();
                        requireCurrentSession();
                        continue;
                    }
                    projected = { ...rebaseCanvasLocalEdits(preparedForMutation, nextAck, target), remoteContentHash: remoteHash };
                }
                if (useCanvasStore.getState().openProject(source.id) !== target) continue;
                acknowledgedProjects.set(source.id, nextAck);
                appliedAck = nextAck;
                if (!sameCanvasContent(target, projected)) {
                    for (const listener of agentCanvasListeners) listener(projected, target, "sync");
                }
                withAutoSyncSuppressed(() => {
                    useCanvasStore.setState((state) => ({ projects: state.projects.map((project) => (project === target ? projected : project)) }));
                });
                appliedProjection = true;
                break;
            }
            if (!appliedProjection) {
                // 服务端已确认落盘当前 mutationId，先清理该条 pending 变更日志并释放编辑租约，
                // 防止下一轮同步重放已提交的旧 mutation；同时保留 unbasedProjects 且不推进 acknowledgedProjects 基线，
                // 确保下次同步基于最新远端版本安全重新合并本地编辑。
                pendingCanvasMutations.delete(source.id);
                await persistPendingCanvasMutationJournal();
                requireCurrentSession();
                canvasEditLeases.acknowledged(source.id, acknowledgedEditVersions);
                await canvasEditLeases.yield(source.id, new Set(Object.keys(acknowledgedEditVersions)));
                requireCurrentSession();
                unbasedProjects.add(source.id);
                syncQueued = true;
                useSyncProgressStore.getState().setProjectProgress(source.id, {
                    phase: "pending",
                    cloudRevision: Number(remote.revision),
                    pendingChanges: 1,
                    errorKind: undefined,
                    message: "检测到并发更新，等待重新合并保存",
                });
                continue;
            }
            unbasedProjects.delete(source.id);
            await flushCanvasStorePersistence();
            requireCurrentSession();
            verifiedProjects.add(source.id);
            await persistConfirmedCanvasBaselines([source.id]);
            requireCurrentSession();
            pendingCanvasMutations.delete(source.id);
            await persistPendingCanvasMutationJournal();
            requireCurrentSession();
            canvasEditLeases.acknowledged(source.id, acknowledgedEditVersions);
            // Release even when newer local input exists. Another device must
            // get a write turn while both users keep typing continuously.
            await canvasEditLeases.yield(source.id, new Set(Object.keys(acknowledgedEditVersions)));
            requireCurrentSession();
            const currentAfterSave = useCanvasStore.getState().openProject(source.id);
            const pending = Boolean(currentAfterSave && !sameCanvasContent(appliedAck, currentAfterSave));
            if (pending) syncQueued = true;
            useSyncProgressStore.getState().setProjectProgress(source.id, {
                phase: pending ? "pending" : "done",
                cloudRevision: Number(remote.revision),
                pendingChanges: pending ? 1 : 0,
                errorKind: undefined,
                message: pending ? "有新修改等待保存" : "已保存到云端",
            });
        } catch (error) {
            if (epoch !== sessionEpoch) throw error;
            if (error instanceof CanvasMutationRejectedError) {
                try {
                    const rejected = error.entry;
                    if (error.rejection.reason === "canvas_edit_lease_conflict") {
                        canvasEditLeases.invalidate(source.id, new Set(rejected.request.editProofs?.map((proof) => proof.nodeId)));
                    }
                    if (error.rejection.reason === "canvas_media_assets_pending") {
                        const assets = await loadReferencedAssets(collectAssetIds(source), true);
                        requireCurrentSession();
                        rebindInconsistentCanvasAssets(assets, new Set([source.id]));
                    }
                    await reconcileCanvasLocalEdits(source.id, rejected);
                    reconciled = true;
                    syncQueued = true;
                    continue;
                } catch (recoveryError) {
                    error = recoveryError;
                }
            }
            if (error instanceof ApiError && error.reason === "canvas_history_resources_missing") {
                errors.push(reportMissingResources(source, pendingCanvasMutations.get(source.id)?.missingResources ?? [], error.details));
                continue;
            }
            if (assetSyncEpoch !== sessionEpoch) throw error;
            const waitingForWriter = error instanceof ApiError && error.reason === "canvas_edit_lease_conflict";
            const transient = error instanceof ApiError && (error.retryable || error.reason === "canvas_concurrent_write");
            const errorKind = waitingForWriter ? undefined : transient ? "network" : error instanceof ApiError && error.status === 409 ? "conflict" : "local";
            useSyncProgressStore.getState().setProjectProgress(source.id, {
                phase: "pending",
                errorKind,
                pendingChanges: 1,
                message: waitingForWriter ? "正在同步画布" : error instanceof Error ? `画布同步失败：${error.message}` : "画布同步失败",
            });
            errors.push(error);
        }
    }
    if (failedAssets.size && !errors.length) {
        errors.push([...failedAssets.values()][0]);
    }
    if (errors.length) throw errors[0];
    if (dirtyProjects.length) void appQueryClient.invalidateQueries({ queryKey: ["canvas-library"] });
    return reconciled;
}

class AssetSyncConflictError extends Error {}

function assetRemoteVersionConflict() {
    return new AssetSyncConflictError("素材远端基线已变化，未确认修改会在下一轮同步中重新校验");
}

function requireRemoteUserDataBaseline() {
    if (remoteUserDataPhase !== "ready") throw new Error("云端数据基线尚未建立，已停止写入");
}

function sameEntitySnapshot<T>(acknowledged: T | undefined, current: T) {
    return acknowledged !== undefined && (acknowledged === current || JSON.stringify(acknowledged) === JSON.stringify(current));
}
