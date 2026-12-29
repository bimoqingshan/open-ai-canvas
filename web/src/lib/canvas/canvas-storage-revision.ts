import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import type { CanvasAssistantSession, CanvasConnection, CanvasNodeData } from "@/types/canvas";
import { normalizeAssetCategory } from "@/lib/asset-category";
import { canvasOrderChanged, sameCanvasContent } from "@/lib/canvas/canvas-content";

export type CanvasStorageTombstones = {
    projects: Record<string, number>;
    nodes: Record<string, Record<string, number>>;
    connections: Record<string, Record<string, number>>;
    sessions: Record<string, Record<string, number>>;
    messages: Record<string, Record<string, Record<string, number>>>;
};

export type CanvasStorageDocument = {
    state: { projects: CanvasProject[] };
    version: number;
    storageRevision: number;
    savedAt?: string;
    journalTokens?: Record<string, number>;
    tombstones: CanvasStorageTombstones;
};

export type CanvasStorageConflict = {
    kind: "project" | "node" | "connection" | "session" | "message";
    id: string;
    projectId?: string;
    sessionId?: string;
    reason?: "concurrent-update";
};

const emptyTombstones = (): CanvasStorageTombstones => ({
    projects: {},
    nodes: {},
    connections: {},
    sessions: {},
    messages: {},
});

function recordOfNumbers(value: unknown) {
    if (!value || typeof value !== "object" || Array.isArray(value)) return {};
    return Object.fromEntries(Object.entries(value).filter((entry): entry is [string, number] => typeof entry[1] === "number" && Number.isFinite(entry[1])));
}

function nestedRecords(value: unknown) {
    if (!value || typeof value !== "object" || Array.isArray(value)) return {};
    return Object.fromEntries(Object.entries(value).map(([key, nested]) => [key, recordOfNumbers(nested)]));
}

function messageRecords(value: unknown) {
    if (!value || typeof value !== "object" || Array.isArray(value)) return {};
    return Object.fromEntries(Object.entries(value).map(([projectId, sessions]) => [projectId, nestedRecords(sessions)]));
}

function normalizeTombstones(value: unknown): CanvasStorageTombstones {
    const source = value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : {};
    return {
        projects: recordOfNumbers(source.projects),
        nodes: nestedRecords(source.nodes),
        connections: nestedRecords(source.connections),
        sessions: nestedRecords(source.sessions),
        messages: messageRecords(source.messages),
    };
}

export function parseCanvasStorageDocument(value: string | null, fallback: CanvasProject[] = []): CanvasStorageDocument {
    if (!value) {
        return {
            state: { projects: normalizeProjectAssetCategories(fallback) },
            version: 0,
            storageRevision: 0,
            tombstones: emptyTombstones(),
        };
    }
    const parsed = JSON.parse(value) as {
        state?: { projects?: unknown };
        version?: unknown;
        storageRevision?: unknown;
        savedAt?: unknown;
        journalTokens?: unknown;
        tombstones?: unknown;
    };
    if (!Array.isArray(parsed.state?.projects)) throw new Error("画布持久状态无效");
    return {
        state: { projects: normalizeProjectAssetCategories(parsed.state.projects as CanvasProject[]) },
        version: typeof parsed.version === "number" ? parsed.version : 0,
        storageRevision: typeof parsed.storageRevision === "number" && Number.isFinite(parsed.storageRevision) ? parsed.storageRevision : 0,
        savedAt: typeof parsed.savedAt === "string" && parsed.savedAt ? parsed.savedAt : undefined,
        journalTokens: recordOfNumbers(parsed.journalTokens),
        tombstones: normalizeTombstones(parsed.tombstones),
    };
}

function normalizeProjectAssetCategories(projects: CanvasProject[]) {
    return projects.map((project) => {
        let changed = false;
        const nodes = project.nodes.map((node) => {
            const category = node.metadata?.assetCategory;
            if (!category) return node;
            const normalized = normalizeAssetCategory(category);
            if (normalized === category) return node;
            changed = true;
            return { ...node, metadata: { ...node.metadata, assetCategory: normalized } };
        });
        return changed ? { ...project, nodes } : project;
    });
}

export function serializeCanvasStorageDocument(document: CanvasStorageDocument) {
    return JSON.stringify(document);
}

function deepEqual(left: unknown, right: unknown): boolean {
    if (Object.is(left, right)) return true;
    if (left === null || right === null || typeof left !== "object" || typeof right !== "object") return false;
    if (Array.isArray(left)) {
        if (!Array.isArray(right) || left.length !== right.length) return false;
        for (let i = 0; i < left.length; i += 1) {
            if (!deepEqual(left[i], right[i])) return false;
        }
        return true;
    }
    if (Array.isArray(right)) return false;
    const a = left as Record<string, unknown>;
    const b = right as Record<string, unknown>;
    for (const key of Object.keys(a)) {
        const av = a[key];
        if (av === undefined) continue;
        if (!Object.prototype.hasOwnProperty.call(b, key) || !deepEqual(av, b[key])) return false;
    }
    for (const key of Object.keys(b)) {
        const bv = b[key];
        if (bv === undefined) continue;
        if (!Object.prototype.hasOwnProperty.call(a, key) || a[key] === undefined) return false;
    }
    return true;
}

function isRecord(value: unknown): value is Record<string, unknown> {
    return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function mergeValue(base: unknown, local: unknown, durable: unknown, key?: string, onConflict?: () => void): unknown {
    if (deepEqual(local, base)) return durable;
    if (deepEqual(durable, base)) return local;
    if (deepEqual(local, durable)) return local;
    if (key === "updatedAt") return durable;
    if (key === "generationEffectKeys" && Array.isArray(local) && Array.isArray(durable)) {
        return [...new Set([...durable, ...local])];
    }
    if (isRecord(base) && isRecord(local) && isRecord(durable)) return mergeRecord(base, local, durable, new Set(), onConflict);
    if (!isRecord(base) && isRecord(local) && isRecord(durable)) return mergeRecord({}, local, durable, new Set(), onConflict);
    onConflict?.();
    return durable;
}

function mergeRecord(base: Record<string, unknown>, local: Record<string, unknown>, durable: Record<string, unknown>, excluded = new Set<string>(), onConflict?: () => void) {
    const merged: Record<string, unknown> = {};
    for (const key of new Set([...Object.keys(base), ...Object.keys(local), ...Object.keys(durable)])) {
        if (excluded.has(key)) continue;
        // JSON 会省略 undefined 字段；内存快照必须按相同的字段存在语义合并。
        const baseHas = Object.prototype.hasOwnProperty.call(base, key) && base[key] !== undefined;
        const localHas = Object.prototype.hasOwnProperty.call(local, key) && local[key] !== undefined;
        const durableHas = Object.prototype.hasOwnProperty.call(durable, key) && durable[key] !== undefined;
        if (!localHas && baseHas) {
            if (durableHas && !deepEqual(durable[key], base[key])) {
                onConflict?.();
                merged[key] = durable[key];
            }
            continue;
        }
        if (!localHas) {
            if (durableHas) merged[key] = durable[key];
            continue;
        }
        if (!baseHas) {
            if (!durableHas) merged[key] = local[key];
            else merged[key] = mergeValue(undefined, local[key], durable[key], key, onConflict);
            continue;
        }
        if (!durableHas) {
            if (!deepEqual(local[key], base[key])) {
                onConflict?.();
                merged[key] = local[key];
            }
            continue;
        }
        merged[key] = mergeValue(base[key], local[key], durable[key], key, onConflict);
    }
    return merged;
}

function concurrentConflictRecorder(conflicts: CanvasStorageConflict[], conflict: Omit<CanvasStorageConflict, "reason">) {
    let recorded = false;
    return () => {
        if (recorded) return;
        recorded = true;
        conflicts.push({ ...conflict, reason: "concurrent-update" });
    };
}

function nestedTombstones(parent: Record<string, Record<string, number>>, id: string) {
    return (parent[id] ||= {});
}

function nestedMessageTombstones(parent: CanvasStorageTombstones["messages"], projectId: string, sessionId: string) {
    const sessions = (parent[projectId] ||= {});
    return (sessions[sessionId] ||= {});
}

function mergeEntities<T extends { id: string }>(input: {
    base: T[];
    local: T[];
    durable: T[];
    tombstones: Record<string, number>;
    baseRevision: number;
    nextRevision: number;
    merge: (base: T | undefined, local: T, durable: T) => T;
    conflict: (id: string) => CanvasStorageConflict;
    conflicts: CanvasStorageConflict[];
    /** 数组顺序本身是语义（连线顺序=参考顺序）时，本地改过顺序就按本地顺序落盘。 */
    preserveLocalOrder?: boolean;
}) {
    const baseById = new Map(input.base.map((item) => [item.id, item]));
    const localById = new Map(input.local.map((item) => [item.id, item]));
    const durableById = new Map(input.durable.map((item) => [item.id, item]));
    const result = [...input.durable];
    const resultPositions = new Map(result.map((item, index) => [item.id, index]));

    const removed = new Set<string>();
    const remove = (id: string) => {
        if (resultPositions.has(id)) {
            removed.add(id);
            resultPositions.delete(id);
        }
    };
    const set = (item: T) => {
        removed.delete(item.id);
        const index = resultPositions.get(item.id);
        if (index === undefined) {
            resultPositions.set(item.id, result.length);
            result.push(item);
        } else {
            result[index] = item;
        }
    };

    for (const id of new Set([...baseById.keys(), ...localById.keys()])) {
        const base = baseById.get(id);
        const local = localById.get(id);
        const durable = durableById.get(id);

        if (base && !local) {
            // A concurrent durable edit must not be erased by a stale local delete.
            // Keep the durable branch and surface a conflict for the caller.
            if (durable && !deepEqual(base, durable)) {
                input.conflicts.push(input.conflict(id));
                continue;
            }
            remove(id);
            input.tombstones[id] = input.nextRevision;
            continue;
        }
        if (!local || (base && deepEqual(base, local))) continue;

        if (!durable) {
            // base 中存在只能证明本地此前读过它；跨写入者删除由更新的墓碑证明。
            if ((input.tombstones[id] ?? 0) > input.baseRevision) {
                // A local recreation is still user work. Record the concurrent
                // deletion, but keep the node and clear the stale tombstone so a
                // later rebase cannot suppress the same ID forever.
                input.conflicts.push(input.conflict(id));
                delete input.tombstones[id];
                set(local);
                continue;
            }
            delete input.tombstones[id];
            set(local);
            continue;
        }

        delete input.tombstones[id];
        set(input.merge(base, local, durable));
    }

    const merged = removed.size ? result.filter((item) => !removed.has(item.id)) : result;
    if (!input.preserveLocalOrder || !canvasOrderChanged(input.base, input.local)) return merged;

    // 只有本地已知的连线参与换位。保留其他窗口新增连线的位置，不恢复已被删除的连线。
    const mergedById = new Map(merged.map((item) => [item.id, item]));
    const ordered = input.local.map(({ id }) => mergedById.get(id)).filter((item) => item !== undefined);
    let cursor = 0;
    return merged.map((item) => localById.has(item.id) ? ordered[cursor++]! : item);
}

function mergeMessages(input: {
    projectId: string;
    sessionId: string;
    base: CanvasAssistantSession["messages"];
    local: CanvasAssistantSession["messages"];
    durable: CanvasAssistantSession["messages"];
    tombstones: CanvasStorageTombstones;
    baseRevision: number;
    nextRevision: number;
    conflicts: CanvasStorageConflict[];
}) {
    return mergeEntities({
        ...input,
        tombstones: nestedMessageTombstones(input.tombstones.messages, input.projectId, input.sessionId),
        merge: (base, local, durable) =>
            mergeRecord(
                (base || {}) as Record<string, unknown>,
                local as unknown as Record<string, unknown>,
                durable as unknown as Record<string, unknown>,
                new Set(),
                concurrentConflictRecorder(input.conflicts, { kind: "message", id: local.id, projectId: input.projectId, sessionId: input.sessionId }),
            ) as CanvasAssistantSession["messages"][number],
        conflict: (id) => ({ kind: "message", id, projectId: input.projectId, sessionId: input.sessionId }),
    });
}

function mergeSessions(input: {
    projectId: string;
    base: CanvasAssistantSession[];
    local: CanvasAssistantSession[];
    durable: CanvasAssistantSession[];
    tombstones: CanvasStorageTombstones;
    baseRevision: number;
    nextRevision: number;
    conflicts: CanvasStorageConflict[];
}) {
    return mergeEntities({
        ...input,
        tombstones: nestedTombstones(input.tombstones.sessions, input.projectId),
        merge: (base, local, durable) => {
            const merged = mergeRecord(
                (base || {}) as unknown as Record<string, unknown>,
                local as unknown as Record<string, unknown>,
                durable as unknown as Record<string, unknown>,
                new Set(["messages"]),
                concurrentConflictRecorder(input.conflicts, { kind: "session", id: local.id, projectId: input.projectId }),
            ) as unknown as CanvasAssistantSession;
            merged.messages = mergeMessages({
                ...input,
                sessionId: local.id,
                base: base?.messages || [],
                local: local.messages,
                durable: durable.messages,
            });
            return merged;
        },
        conflict: (id) => ({ kind: "session", id, projectId: input.projectId }),
    });
}

function mergeProject(base: CanvasProject | undefined, local: CanvasProject, durable: CanvasProject, document: CanvasStorageDocument, baseRevision: number, nextRevision: number, conflicts: CanvasStorageConflict[]) {
    if (local.revision !== durable.revision && local.revision === base?.revision && sameCanvasContent(base, local)) return { ...durable, viewport: local.viewport };
    const common = {
        projectId: local.id,
        tombstones: document.tombstones,
        baseRevision,
        nextRevision,
        conflicts,
    };
    const merged = mergeRecord(
        (base || {}) as unknown as Record<string, unknown>,
        local as unknown as Record<string, unknown>,
        durable as unknown as Record<string, unknown>,
        new Set(["nodes", "connections", "chatSessions", "revision", "remoteContentHash", "viewport"]),
        concurrentConflictRecorder(conflicts, { kind: "project", id: local.id }),
    ) as unknown as CanvasProject;
    merged.nodes = mergeEntities<CanvasNodeData>({
        ...common,
        base: base?.nodes || [],
        local: local.nodes,
        durable: durable.nodes,
        tombstones: nestedTombstones(document.tombstones.nodes, local.id),
        merge: (baseNode, localNode, durableNode) => {
            let conflictRecorded = false;
            return mergeRecord((baseNode || {}) as unknown as Record<string, unknown>, localNode as unknown as Record<string, unknown>, durableNode as unknown as Record<string, unknown>, new Set(), () => {
                if (conflictRecorded) return;
                conflictRecorded = true;
                conflicts.push({ kind: "node", id: localNode.id, projectId: local.id, reason: "concurrent-update" });
            }) as unknown as CanvasNodeData;
        },
        conflict: (id) => ({ kind: "node", id, projectId: local.id }),
    });
    merged.connections = mergeEntities<CanvasConnection>({
        ...common,
        base: base?.connections || [],
        local: local.connections,
        durable: durable.connections,
        tombstones: nestedTombstones(document.tombstones.connections, local.id),
        merge: (baseConnection, localConnection, durableConnection) =>
            mergeRecord(
                (baseConnection || {}) as unknown as Record<string, unknown>,
                localConnection as unknown as Record<string, unknown>,
                durableConnection as unknown as Record<string, unknown>,
                new Set(),
                concurrentConflictRecorder(conflicts, { kind: "connection", id: localConnection.id, projectId: local.id }),
            ) as unknown as CanvasConnection,
        conflict: (id) => ({ kind: "connection", id, projectId: local.id }),
        preserveLocalOrder: true,
    });
    merged.chatSessions = mergeSessions({
        ...common,
        base: base?.chatSessions || [],
        local: local.chatSessions,
        durable: durable.chatSessions,
    });
    if (local.revision !== undefined && durable.revision !== undefined) {
        merged.revision = Math.max(local.revision, durable.revision);
    } else {
        merged.revision = local.revision ?? durable.revision;
    }
    merged.viewport = local.viewport;
    merged.remoteContentHash = undefined;
    return merged;
}

const TOMBSTONE_RETENTION_WINDOW = 200;

function syncFastPathEntityTombstones<T extends { id: string }>(base: T[], local: T[], tombstones: Record<string, number>, nextRevision: number) {
    if (base === local) return;
    const localIds = new Set(local.map((item) => item.id));
    for (const item of base) {
        if (!localIds.has(item.id)) tombstones[item.id] = nextRevision;
    }
    for (const item of local) {
        delete tombstones[item.id];
    }
}

function pruneTombstoneRecord(record: Record<string, number>, minRetainedRevision: number) {
    let remaining = 0;
    for (const [id, rev] of Object.entries(record)) {
        if (rev < minRetainedRevision) delete record[id];
        else remaining += 1;
    }
    return remaining;
}

function pruneCanvasStorageTombstones(tombstones: CanvasStorageTombstones, minRetainedRevision: number) {
    if (minRetainedRevision <= 0) return;
    pruneTombstoneRecord(tombstones.projects, minRetainedRevision);
    for (const [projectId, entries] of Object.entries(tombstones.nodes)) {
        if (pruneTombstoneRecord(entries, minRetainedRevision) === 0) delete tombstones.nodes[projectId];
    }
    for (const [projectId, entries] of Object.entries(tombstones.connections)) {
        if (pruneTombstoneRecord(entries, minRetainedRevision) === 0) delete tombstones.connections[projectId];
    }
    for (const [projectId, entries] of Object.entries(tombstones.sessions)) {
        if (pruneTombstoneRecord(entries, minRetainedRevision) === 0) delete tombstones.sessions[projectId];
    }
    for (const [projectId, sessions] of Object.entries(tombstones.messages)) {
        let projectRemaining = 0;
        for (const [sessionId, entries] of Object.entries(sessions)) {
            const count = pruneTombstoneRecord(entries, minRetainedRevision);
            if (count === 0) delete sessions[sessionId];
            else projectRemaining += count;
        }
        if (projectRemaining === 0) delete tombstones.messages[projectId];
    }
}

export function rebaseCanvasProjects(input: { document: CanvasStorageDocument; baseProjects: CanvasProject[]; localProjects: CanvasProject[]; baseRevision: number; skipThreeWayMerge?: boolean }) {
    const document: CanvasStorageDocument = {
        ...input.document,
        state: { projects: input.document.state.projects },
        storageRevision: input.document.storageRevision,
        tombstones: normalizeTombstones(input.document.tombstones),
    };
    const nextRevision = document.storageRevision + 1;
    const conflicts: CanvasStorageConflict[] = [];

    if (input.skipThreeWayMerge && document.storageRevision === input.baseRevision) {
        // 无并发写入者修改存储版本时跳过 O(N) 递归 deepEqual，仅按 ID 增量维护删除墓碑。
        syncFastPathEntityTombstones(input.baseProjects, input.localProjects, document.tombstones.projects, nextRevision);
        const baseProjectsById = new Map(input.baseProjects.map((project) => [project.id, project]));
        for (const localProject of input.localProjects) {
            const baseProject = baseProjectsById.get(localProject.id);
            if (!baseProject) {
                delete document.tombstones.nodes[localProject.id];
                delete document.tombstones.connections[localProject.id];
                delete document.tombstones.sessions[localProject.id];
                delete document.tombstones.messages[localProject.id];
                continue;
            }
            if (Object.is(baseProject, localProject)) continue;
            syncFastPathEntityTombstones(baseProject.nodes, localProject.nodes, nestedTombstones(document.tombstones.nodes, localProject.id), nextRevision);
            syncFastPathEntityTombstones(baseProject.connections, localProject.connections, nestedTombstones(document.tombstones.connections, localProject.id), nextRevision);
            syncFastPathEntityTombstones(baseProject.chatSessions, localProject.chatSessions, nestedTombstones(document.tombstones.sessions, localProject.id), nextRevision);
            const baseSessionsById = new Map(baseProject.chatSessions.map((session) => [session.id, session]));
            for (const localSession of localProject.chatSessions) {
                const baseSession = baseSessionsById.get(localSession.id);
                if (!baseSession) {
                    if (document.tombstones.messages[localProject.id]) delete document.tombstones.messages[localProject.id][localSession.id];
                    continue;
                }
                if (Object.is(baseSession, localSession)) continue;
                syncFastPathEntityTombstones(
                    baseSession.messages,
                    localSession.messages,
                    nestedMessageTombstones(document.tombstones.messages, localProject.id, localSession.id),
                    nextRevision,
                );
            }
        }
        document.state.projects = input.localProjects;
    } else {
        document.state.projects = mergeEntities<CanvasProject>({
            base: input.baseProjects,
            local: input.localProjects,
            durable: document.state.projects,
            tombstones: document.tombstones.projects,
            baseRevision: input.baseRevision,
            nextRevision,
            merge: (base, local, durable) => mergeProject(base, local, durable, document, input.baseRevision, nextRevision, conflicts),
            conflict: (id) => ({ kind: "project", id }),
            conflicts,
        });
    }
    document.storageRevision = nextRevision;
    pruneCanvasStorageTombstones(document.tombstones, nextRevision - TOMBSTONE_RETENTION_WINDOW);
    return { document, conflicts };
}
