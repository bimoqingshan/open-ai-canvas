import { create } from "zustand";
import { persist, type PersistStorage, type StorageValue } from "zustand/middleware";

import { nanoid } from "nanoid";
import { migrateCanvasNodeModel } from "@/lib/canvas/migrate-canvas-node-model";
import { sameCanvasContent } from "@/lib/canvas/canvas-content";
import { canvasAppearanceForPreset, DEFAULT_CANVAS_BACKGROUND_MODE, NEW_CANVAS_BACKGROUND_MODE, normalizeCanvasAppearance, readCanvasAppearanceDefault, type CanvasAppearance } from "@/lib/canvas/canvas-appearance";
import { parseCanvasStorageDocument, rebaseCanvasProjects, serializeCanvasStorageDocument, type CanvasStorageDocument } from "@/lib/canvas/canvas-storage-revision";
import { indexOfDocument, loadDocument, saveDocument } from "@/lib/partitioned-document";
import { rawDocumentStorage, localForageStorageForScope } from "@/lib/localforage-storage";
import { getActiveUserScope } from "@/lib/user-scope";
import { DEFAULT_CANVAS_COLOR_THEME, type CanvasBackgroundMode } from "@/lib/canvas-theme";
import type { CanvasStarterMode } from "@/lib/canvas/canvas-starter";
import type { CanvasAssistantSession, CanvasConnection, CanvasNodeData, ViewportTransform } from "@/types/canvas";
import type { PrevisScene } from "@/types/previs";
import type { TimelineProject } from "@/types/timeline";
import { useSyncProgressStore, type SyncProjectProgress } from "@/stores/use-sync-progress-store";
import { useThemeStore } from "@/stores/use-theme-store";
import { recordDiagnosticEvent } from "@/services/diagnostics/client-diagnostics";

export type CanvasProject = {
    id: string;
    revision?: number;
    remoteContentHash?: string;
    projectId?: string;
    title: string;
    createdAt: string;
    updatedAt: string;
    nodes: CanvasNodeData[];
    connections: CanvasConnection[];
    chatSessions: CanvasAssistantSession[];
    activeChatId: string | null;
    starterMode?: CanvasStarterMode;
    appearance?: CanvasAppearance;
    backgroundMode: CanvasBackgroundMode;
    showImageInfo: boolean;
    viewport: ViewportTransform;
    previsScenes: PrevisScene[];
    timeline?: TimelineProject;
};

type CanvasStore = {
    hydrated: boolean;
    projects: CanvasProject[];
    drafts: Record<string, { scope: string; project: CanvasProject }>;
    createDraftProject: (title?: string, id?: string) => string;
    getDraftProject: (id: string) => CanvasProject | null;
    materializeDraft: (id: string) => void;
    createProject: (title?: string, projectId?: string) => string;
    importProject: (project: Partial<CanvasProject>) => string;
    openProject: (id: string) => CanvasProject | null;
    renameProject: (id: string, title: string) => void;
    deleteProjects: (ids: string[]) => void;
    replaceProjects: (projects: CanvasProject[]) => void;
    updateProject: (
        id: string,
        patch: Partial<Pick<CanvasProject, "projectId" | "nodes" | "connections" | "chatSessions" | "activeChatId" | "starterMode" | "appearance" | "backgroundMode" | "showImageInfo" | "viewport" | "previsScenes" | "timeline">>,
    ) => void;
};

const initialViewport: ViewportTransform = { x: 0, y: 0, k: 1 };
export const CANVAS_STORE_KEY = "yingce:canvas_store";

/** Upload placeholders and empty assistant sessions are UI state, not saved work. */
function hasDraftContent(project: CanvasProject) {
    return project.nodes.some((node) => !node.metadata?.fileUpload) || project.connections.length > 0 || project.chatSessions.some((session) => session.messages.length > 0) || project.previsScenes.length > 0 || Boolean(project.timeline?.clips.length);
}

function emptyCanvasProject(id: string, title: string, projectId?: string): CanvasProject {
    const now = new Date().toISOString();
    const appearanceDefault = readCanvasAppearanceDefault();
    return {
        id,
        revision: 0,
        projectId,
        title,
        createdAt: now,
        updatedAt: now,
        nodes: [],
        connections: [],
        chatSessions: [],
        activeChatId: null,
        appearance: appearanceDefault?.appearance ?? canvasAppearanceForPreset(useThemeStore.getState().theme),
        backgroundMode: appearanceDefault?.backgroundMode || NEW_CANVAS_BACKGROUND_MODE,
        showImageInfo: false,
        viewport: initialViewport,
        previsScenes: [],
    };
}

// Only navigation intent survives a refresh in browser history; canvas data stays
// out of persistence until content or an explicit save materializes this ID.
export function canvasDraftNavigationState(id: string) {
    const project = useCanvasStore.getState().getDraftProject(id);
    return project ? { canvasDraft: { id, title: project.title, scope: getActiveUserScope() } } : undefined;
}
type PersistedCanvasState = Pick<CanvasStore, "projects">;
type QueuedCanvasPersist = {
    name: string;
    scope: string;
    baseProjects: CanvasProject[];
    baseRevision: number;
    durableMatchesLocal: boolean;
    state: PersistedCanvasState;
    token: number;
    journal?: CanvasPersistenceJournal;
};

type ObservedCanvasPersist = {
    projects: CanvasProject[];
    revision: number;
    durableMatchesLocal: boolean;
    savedAt?: string;
};

type CanvasPersistenceJournal = {
    version: 1;
    name: string;
    scope: string;
    writerId: string;
    token: number;
    savedAt: string;
    baseRevision: number;
    baseProjects: CanvasProject[];
    projects: CanvasProject[];
};

const CANVAS_PERSISTENCE_JOURNAL_KEY = "yingce:canvas_store_journal";
const CANVAS_VIEWPORTS_KEY = "yingce:canvas_viewports";
const CANVAS_JOURNAL_MAX_BYTES = 450_000;
const canvasJournalWriterId = `tab-${nanoid(10)}`;

function canvasViewportsKey(scope: string) {
    return `${CANVAS_VIEWPORTS_KEY}:user:${encodeURIComponent(scope)}`;
}

function isValidViewportTransform(value: unknown): value is ViewportTransform {
    if (!value || typeof value !== "object" || Array.isArray(value)) return false;
    const record = value as Record<string, unknown>;
    return typeof record.x === "number" && Number.isFinite(record.x) && typeof record.y === "number" && Number.isFinite(record.y) && typeof record.k === "number" && Number.isFinite(record.k) && record.k > 0;
}

function readCanvasViewportMap(scope: string): Record<string, ViewportTransform> {
    try {
        if (typeof window === "undefined" || !window.localStorage) return {};
        const raw = window.localStorage.getItem(canvasViewportsKey(scope));
        if (!raw) return {};
        const parsed: unknown = JSON.parse(raw);
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
        const result: Record<string, ViewportTransform> = {};
        for (const [id, value] of Object.entries(parsed as Record<string, unknown>)) {
            if (isValidViewportTransform(value)) result[id] = value;
        }
        return result;
    } catch {
        return {};
    }
}

function writeCanvasViewportMap(scope: string, updates: Record<string, ViewportTransform | null>) {
    try {
        if (typeof window === "undefined" || !window.localStorage) return false;
        const current = readCanvasViewportMap(scope);
        let changed = false;
        for (const [id, viewport] of Object.entries(updates)) {
            if (viewport === null) {
                if (Object.hasOwn(current, id)) {
                    delete current[id];
                    changed = true;
                }
            } else if (!samePersistenceValue(current[id], viewport)) {
                current[id] = viewport;
                changed = true;
            }
        }
        if (!changed) return true;
        if (!Object.keys(current).length) window.localStorage.removeItem(canvasViewportsKey(scope));
        else window.localStorage.setItem(canvasViewportsKey(scope), JSON.stringify(current));
        return true;
    } catch {
        return false;
    }
}

function clearCanvasViewportMap(scope: string) {
    try {
        if (typeof window === "undefined" || !window.localStorage) return;
        window.localStorage.removeItem(canvasViewportsKey(scope));
    } catch {
        // Ignore storage errors when cleaning up viewports.
    }
}

function extractViewportOnlyUpdates(previous: CanvasProject[] | undefined, next: CanvasProject[]): Record<string, ViewportTransform> | null {
    if (!previous || previous.length !== next.length) return null;
    const updates: Record<string, ViewportTransform> = {};
    let changedCount = 0;
    for (let index = 0; index < next.length; index += 1) {
        const before = previous[index];
        const after = next[index];
        if (before === after) continue;
        if (!before || !after || before.id !== after.id) return null;
        const keys = new Set([...Object.keys(before), ...Object.keys(after)]);
        for (const key of keys) {
            if (key === "viewport") continue;
            if ((before as Record<string, unknown>)[key] !== (after as Record<string, unknown>)[key]) return null;
        }
        if (!isValidViewportTransform(after.viewport)) return null;
        updates[after.id] = after.viewport;
        changedCount += 1;
    }
    return changedCount > 0 ? updates : null;
}

function mergeStoredCanvasViewports(scope: string, projects: CanvasProject[]): CanvasProject[] {
    const viewports = readCanvasViewportMap(scope);
    if (!Object.keys(viewports).length) return projects;
    let changed = false;
    const merged = projects.map((project) => {
        const stored = viewports[project.id];
        if (!stored || samePersistenceValue(project.viewport, stored)) return project;
        changed = true;
        return { ...project, viewport: stored };
    });
    return changed ? merged : projects;
}

function canvasPersistenceJournalKey(scope: string, writerId = canvasJournalWriterId) {
    return `${CANVAS_PERSISTENCE_JOURNAL_KEY}:user:${encodeURIComponent(scope)}:${writerId}`;
}

function createCanvasPersistenceJournal(scope: string, name: string, previous: CanvasProject[], next: CanvasProject[], token: number, baseRevision: number): CanvasPersistenceJournal {
    const before = new Map(previous.map((project) => [project.id, project]));
    const after = new Map(next.map((project) => [project.id, project]));
    const changed = new Set([...before.keys(), ...after.keys()].filter((id) => before.get(id) !== after.get(id)));
    return {
        version: 1,
        name,
        scope,
        writerId: canvasJournalWriterId,
        token,
        savedAt: new Date().toISOString(),
        baseRevision,
        baseProjects: previous.filter((project) => changed.has(project.id)),
        projects: next.filter((project) => changed.has(project.id)),
    };
}

function readCanvasPersistenceJournals(scope: string): CanvasPersistenceJournal[] {
    try {
        if (typeof window === "undefined") return [];
        const storage = window.localStorage;
        if (!storage) return [];
        const prefix = canvasPersistenceJournalKey(scope, "");
        const keys = new Set([canvasPersistenceJournalKey(scope)]);
        for (let index = 0; index < storage.length; index += 1) {
            const key = storage.key(index);
            if (key?.startsWith(prefix)) keys.add(key);
        }
        return [...keys].flatMap((key) => {
            const raw = storage.getItem(key);
            if (!raw) return [];
            try {
                const journal = JSON.parse(raw) as CanvasPersistenceJournal;
                return journal.version === 1 &&
                    journal.scope === scope &&
                    journal.name &&
                    typeof journal.writerId === "string" &&
                    key === canvasPersistenceJournalKey(scope, journal.writerId) &&
                    Number.isSafeInteger(journal.token) &&
                    Array.isArray(journal.projects) &&
                    Array.isArray(journal.baseProjects)
                    ? [journal]
                    : [];
            } catch {
                return [];
            }
        });
    } catch {
        return [];
    }
}

function writeCanvasPersistenceJournal(journal: CanvasPersistenceJournal) {
    try {
        if (typeof window === "undefined" || !window.localStorage) return false;
        const serialized = JSON.stringify(journal);
        // UTF-8 字节数必 >= UTF-16 字符数，超长字符串先 O(1) 截断跳过 TextEncoder 分配。
        if (serialized.length > CANVAS_JOURNAL_MAX_BYTES) return false;
        // Large media stays in IndexedDB. Oversized recovery records trigger an
        // immediate full save and remain visibly pending until that write succeeds.
        if (serialized.length > CANVAS_JOURNAL_MAX_BYTES / 3 && new Blob([serialized]).size > CANVAS_JOURNAL_MAX_BYTES) return false;
        const key = canvasPersistenceJournalKey(journal.scope, journal.writerId);
        window.localStorage.setItem(key, serialized);
        writtenCanvasJournalTokens.set(key, journal.token);
        return true;
    } catch {
        return false;
    }
}

const canvasJournalTimers = new Map<string, ReturnType<typeof setTimeout>>();
const pendingCanvasJournals = new Map<string, { scope: string; name: string; baseProjects: CanvasProject[]; projects: CanvasProject[]; token: number; baseRevision: number }>();

function clearCanvasJournalTimer(scope: string) {
    const timer = canvasJournalTimers.get(scope);
    if (timer) {
        clearTimeout(timer);
        canvasJournalTimers.delete(scope);
    }
}

export function flushCanvasPersistenceJournal(scope?: string) {
    const targets = scope ? [scope] : [...pendingCanvasJournals.keys()];
    for (const targetScope of targets) {
        clearCanvasJournalTimer(targetScope);
        const pending = pendingCanvasJournals.get(targetScope);
        if (!pending) continue;
        pendingCanvasJournals.delete(targetScope);
        const queued = queuedCanvasPersists.get(targetScope);
        if (!queued || queued.token !== pending.token) continue;
        const journal = createCanvasPersistenceJournal(pending.scope, pending.name, pending.baseProjects, pending.projects, pending.token, pending.baseRevision);
        const written = writeCanvasPersistenceJournal(journal);
        queued.journal = written ? journal : undefined;
    }
}

if (typeof window !== "undefined") {
    const flushOnPageLeave = () => {
        flushCanvasPersistenceJournal();
        // 大画布（>450KB）超出 localStorage journal 上限，离开页面前必须立即触发 IndexedDB 落盘以免丢失 400ms 防抖内的编辑。
        if (queuedCanvasPersists.size > 0) void flushCanvasStorePersistence().catch(() => undefined);
    };
    const onVisibilityChange = () => {
        if (document.visibilityState === "hidden") flushOnPageLeave();
    };
    window.addEventListener("pagehide", flushOnPageLeave);
    if (typeof document !== "undefined") {
        document.addEventListener("visibilitychange", onVisibilityChange);
    }
    import.meta.hot?.dispose(() => {
        window.removeEventListener("pagehide", flushOnPageLeave);
        if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibilityChange);
    });
}

const writtenCanvasJournalTokens = new Map<string, number>();
const lastSerializedProjectSizes = new Map<string, Map<string, number>>();
const lastCommittedCanvasDocs = new Map<string, { digest: string; doc: CanvasStorageDocument }>();

function estimateChangedProjectsJournalSize(scope: string, beforeProjects: CanvasProject[], afterProjects: CanvasProject[]): number {
    const before = new Map(beforeProjects.map((project) => [project.id, project]));
    const after = new Map(afterProjects.map((project) => [project.id, project]));
    const sizes = lastSerializedProjectSizes.get(scope);
    let total = 0;
    const ids = new Set<string>([...before.keys(), ...after.keys()]);
    for (const id of ids) {
        if (before.get(id) === after.get(id)) continue;
        const known = sizes?.get(id);
        if (known !== undefined) {
            if (before.has(id)) total += known;
            if (after.has(id)) total += known;
        }
    }
    return total;
}

function pruneJournalTokens(tokens: Record<string, number> | undefined, writerId: string, token: number): Record<string, number> {
    const merged: Record<string, number> = { ...(tokens || {}), [writerId]: token };
    const entries = Object.entries(merged);
    if (entries.length <= 32) return merged;
    entries.sort((left, right) => right[1] - left[1]);
    return Object.fromEntries(entries.slice(0, 32));
}

function clearCanvasPersistenceJournal(scope: string, token: number, writerId = canvasJournalWriterId) {
    try {
        if (typeof window === "undefined") return;
        const key = canvasPersistenceJournalKey(scope, writerId);
        const tracked = writtenCanvasJournalTokens.get(key);
        if (tracked !== undefined) {
            if (tracked <= token) {
                window.localStorage?.removeItem(key);
                writtenCanvasJournalTokens.delete(key);
            }
            return;
        }
        const raw = window.localStorage?.getItem(key);
        // A previous save must never clear edits made while IndexedDB was writing.
        if (raw && (JSON.parse(raw) as CanvasPersistenceJournal).token <= token) window.localStorage.removeItem(key);
    } catch {
        /* The durable receipt makes a leftover journal safe to replay. */
    }
}

function applyCanvasPersistenceJournal(document: CanvasStorageDocument, journal: CanvasPersistenceJournal) {
    if ((document.journalTokens?.[journal.writerId] ?? -1) >= journal.token) return { document, conflicts: [] };
    return rebaseCanvasProjects({ document, baseProjects: journal.baseProjects, localProjects: journal.projects, baseRevision: journal.baseRevision });
}

async function preserveLocalRebaseConflicts(scope: string, projects: CanvasProject[], conflicts: ReturnType<typeof rebaseCanvasProjects>["conflicts"]) {
    if (!conflicts.length || getActiveUserScope() !== scope) return;
    const ids = new Set(conflicts.map((conflict) => conflict.projectId || conflict.id));
    for (const project of projects.filter((item) => ids.has(item.id))) {
        useSyncProgressStore.getState().setProjectProgress(project.id, {
            phase: "pending",
            pendingChanges: 1,
            errorKind: "conflict",
            message: "其他标签页也修改了此画布，未确认操作会按字段重放",
        });
    }
}

function changedCanvasProjects(previous: CanvasProject[] | undefined, next: CanvasProject[]): CanvasProject[] {
    if (!previous || !previous.length) return next;
    const prevById = new Map(previous.map((project) => [project.id, project]));
    const changed = next.filter((project) => prevById.get(project.id) !== project);
    return changed.length ? changed : [];
}

function setCanvasLocalPersistenceProgress(projects: CanvasProject[], buildPatch: (current?: SyncProjectProgress) => Partial<SyncProjectProgress>) {
    if (!projects.length) return;
    const progress = useSyncProgressStore.getState();
    const entries = projects.map((project) => {
        const current = progress.syncingProjects[project.id];
        return {
            projectId: project.id,
            patch: { projectId: project.id, ...(current ? {} : { phase: "local" as const }), ...buildPatch(current) },
        };
    });
    progress.setProjectsProgress(entries);
}

function markCanvasLocalPersistencePending(projects: CanvasProject[], error?: string) {
    setCanvasLocalPersistenceProgress(projects, (current) => ({
        localPhase: error ? "error" : "pending",
        localError: error,
        ...(error ? (!current?.errorKind || current.errorKind === "local" ? { errorKind: "local" as const } : {}) : current?.errorKind === "local" ? { errorKind: undefined } : {}),
        pendingWrites: 1,
    }));
}

function markCanvasLocalPersistenceSaved(projects: CanvasProject[], savedAt: string) {
    setCanvasLocalPersistenceProgress(projects, (current) => ({
        localPhase: "saved",
        localSavedAt: savedAt,
        localError: undefined,
        ...(current?.errorKind === "local" ? { errorKind: undefined } : {}),
        pendingWrites: 0,
    }));
}

function recordCanvasNodePersistenceCounts(before: CanvasProject[], after: CanvasProject[]) {
    const beforeById = new Map(before.map((project) => [project.id, project]));
    const afterById = new Map(after.map((project) => [project.id, project]));
    for (const id of new Set([...beforeById.keys(), ...afterById.keys()])) {
        const nodesBefore = beforeById.get(id)?.nodes.length || 0;
        const nodesAfter = afterById.get(id)?.nodes.length || 0;
        if (nodesBefore === nodesAfter) continue;
        recordDiagnosticEvent({
            level: nodesAfter < nodesBefore ? "error" : "info",
            category: "action",
            code: nodesAfter < nodesBefore ? "canvas.persistence.nodes_decreased" : "canvas.persistence.nodes_changed",
            message: nodesAfter < nodesBefore ? "画布持久化后节点数量减少" : "画布持久化后节点数量变化",
            projectId: id,
            nodes_before: nodesBefore,
            nodes_after: nodesAfter,
        });
    }
}

let suppressCanvasStorePersistence = 0;
const canvasMemoryStates = new Map<string, PersistedCanvasState>();
const observedCanvasPersists = new Map<string, ObservedCanvasPersist>();
const queuedCanvasPersists = new Map<string, QueuedCanvasPersist>();
const canvasSaveTimers = new Map<string, ReturnType<typeof setTimeout>>();
const canvasPersistTokens = new Map<string, number>();
type CanvasGenerationPersistenceAttempt = {
    previousNodes?: CanvasNodeData[];
    nodes?: CanvasNodeData[];
    previousChatSessions?: CanvasAssistantSession[];
    chatSessions?: CanvasAssistantSession[];
};
const pendingCanvasGenerationAttempts = new Map<string, Map<string, CanvasGenerationPersistenceAttempt>>();

type AsyncCanvasStorageLock = {
    request<T>(name: string, callback: () => Promise<T>): Promise<T>;
};

type CanvasStorageLockOptions = {
    requireCrossRealmLock?: boolean;
};

const CANVAS_STORAGE_LOCK_PREFIX = "yingce:canvas-generation-storage-lock:";
const canvasStorageTails = new Map<string, Promise<void>>();

let warnedMissingCanvasStorageLock = false;

function warnMissingCrossRealmCanvasStorageLock() {
    if (warnedMissingCanvasStorageLock) return;
    if (typeof window === "undefined" || typeof document === "undefined") return;
    warnedMissingCanvasStorageLock = true;
    console.warn("当前页面非安全上下文，画布生成持久化已降级为单标签互斥；多标签同时保存可能冲突。建议改用 HTTPS 或 localhost。");
}

function runWithBrowserCanvasStorageLock<T>(scope: string, operation: () => Promise<T>, options: CanvasStorageLockOptions) {
    const locks = typeof window !== "undefined" && typeof navigator !== "undefined" ? (navigator.locks as AsyncCanvasStorageLock | undefined) : undefined;
    const lockName = `${CANVAS_STORAGE_LOCK_PREFIX}${scope}`;
    if (locks) return locks.request(lockName, operation);
    // 外层 withCanvasStorePersistenceLock 已有进程内串行；无 Web Locks 时允许单标签继续。
    if (options.requireCrossRealmLock && typeof window !== "undefined" && typeof document !== "undefined") {
        warnMissingCrossRealmCanvasStorageLock();
    }
    return operation();
}

/**
 * 串行化同一用户作用域的画布持久化，并在一次失败后允许队列继续前进。
 *
 * `pending` 必须把当前写入的真实结果返回给调用方；只有前一个 tail 的失败被
 * 转换成已处理的 void，才不会让一次旧失败永久毒化后续保存队列。
 */
export function withCanvasStorePersistenceLock<T>(scope: string, operation: () => Promise<T>, options: CanvasStorageLockOptions = {}): Promise<T> {
    const previous = canvasStorageTails.get(scope) ?? Promise.resolve();
    const pending = previous
        .then(
            () => undefined,
            () => undefined,
        )
        .then(() => runWithBrowserCanvasStorageLock(scope, operation, options));
    const tail = pending.then(
        () => undefined,
        () => undefined,
    );
    canvasStorageTails.set(scope, tail);
    void tail.finally(() => {
        if (canvasStorageTails.get(scope) === tail) canvasStorageTails.delete(scope);
    });
    return pending;
}

function clearCanvasSaveTimer(scope: string) {
    const timer = canvasSaveTimers.get(scope);
    if (!timer) return;
    clearTimeout(timer);
    canvasSaveTimers.delete(scope);
}

export function canvasStoreStorageRevision(scope: string) {
    return observedCanvasPersists.get(scope)?.revision ?? 0;
}

export function recordCanvasStorageDocument(scope: string, document: CanvasStorageDocument, options?: { localProjects?: CanvasProject[]; durableMatchesLocal?: boolean }) {
    const previousObservedProjects = observedCanvasPersists.get(scope)?.projects;
    const savedAt = document.savedAt || new Date().toISOString();
    const durableMatchesLocal = options?.durableMatchesLocal ?? true;
    observedCanvasPersists.set(scope, {
        projects: durableMatchesLocal ? document.state.projects : (options?.localProjects ?? document.state.projects),
        revision: document.storageRevision,
        durableMatchesLocal,
        savedAt,
    });
    if (getActiveUserScope() !== scope) return;
    const queued = queuedCanvasPersists.get(scope);
    if (queued || failedCanvasJournalRecoveries.has(scope)) {
        if (failedCanvasJournalRecoveries.has(scope)) return;
        markCanvasLocalPersistencePending(changedCanvasProjects(document.state.projects, queued!.state.projects));
    } else {
        const progress = useSyncProgressStore.getState().syncingProjects;
        const targets = document.state.projects.filter(
            (project) => progress[project.id]?.localPhase === "pending" || progress[project.id]?.localPhase === "error" || !previousObservedProjects || previousObservedProjects.find((item) => item.id === project.id) !== project,
        );
        markCanvasLocalPersistenceSaved(targets, savedAt);
    }
}

export async function commitPendingCanvasStorePersistenceLocked(scope: string) {
    const storage = rawDocumentStorage(scope);
    let committed: CanvasStorageDocument | null = null;

    while (true) {
        const queued = queuedCanvasPersists.get(scope);
        if (!queued) return committed;

        const rawDurable = await storage.getItem(queued.name);
        const rawDigest = rawDurable ?? "";
        const cachedDurable = rawDurable ? lastCommittedCanvasDocs.get(scope) : undefined;
        const canSkipThreeWayMerge = Boolean(rawDurable !== null && cachedDurable?.digest === rawDigest && cachedDurable.doc.storageRevision === queued.baseRevision && queued.durableMatchesLocal);
        const durable = rawDurable !== null && cachedDurable?.digest === rawDigest ? cachedDurable.doc : parseCanvasStorageDocument(await loadDocument(storage, queued.name, rawDurable), queued.baseProjects);
        const rebased = rebaseCanvasProjects({
            document: durable,
            baseProjects: queued.baseProjects,
            localProjects: queued.state.projects,
            baseRevision: queued.baseRevision,
            skipThreeWayMerge: canSkipThreeWayMerge,
        });
        await preserveLocalRebaseConflicts(scope, queued.state.projects, rebased.conflicts);
        const savedAt = new Date().toISOString();
        const savedDocument = { ...rebased.document, savedAt, journalTokens: pruneJournalTokens(durable.journalTokens, canvasJournalWriterId, queued.token) };
        const { state, ...header } = savedDocument;
        const { index, partSizes } = await saveDocument(storage, queued.name, rawDurable, "projects", state.projects, header, durable.state.projects);
        lastSerializedProjectSizes.set(scope, partSizes);
        lastCommittedCanvasDocs.set(scope, { digest: index, doc: savedDocument });
        committed = savedDocument;
        if ((pendingCanvasJournals.get(scope)?.token ?? 0) <= queued.token) {
            clearCanvasJournalTimer(scope);
            pendingCanvasJournals.delete(scope);
        }
        clearCanvasPersistenceJournal(scope, queued.token);
        recordCanvasNodePersistenceCounts(durable.state.projects, savedDocument.state.projects);
        recordCanvasNodePersistenceCounts(queued.state.projects, savedDocument.state.projects);
        const mergedForeignChanges = !canSkipThreeWayMerge && savedDocument.state.projects !== queued.state.projects;

        const latest = queuedCanvasPersists.get(scope);
        if (!latest || latest.token === queued.token) {
            if (latest?.token === queued.token) queuedCanvasPersists.delete(scope);
            recordCanvasStorageDocument(scope, savedDocument, {
                localProjects: queued.state.projects,
                durableMatchesLocal: !mergedForeignChanges,
            });
            return committed;
        }

        // 将写入期间到达的本地新编辑 latest 重新 rebase 到已合入跨标签变更的 savedDocument 上，
        // 避免把未含其他标签编辑的 queued.state 误标记为最新 storageRevision 导致覆盖。
        if (mergedForeignChanges) {
            latest.baseProjects = queued.state.projects;
            latest.baseRevision = savedDocument.storageRevision;
            latest.durableMatchesLocal = false;
            recordCanvasStorageDocument(scope, savedDocument, {
                localProjects: queued.state.projects,
                durableMatchesLocal: false,
            });
        } else {
            const previousLatestProjects = latest.state.projects;
            const nextRebased = rebaseCanvasProjects({
                document: savedDocument,
                baseProjects: queued.state.projects,
                localProjects: previousLatestProjects,
                baseRevision: savedDocument.storageRevision,
            });
            latest.baseProjects = savedDocument.state.projects;
            latest.state = { projects: nextRebased.document.state.projects };
            latest.baseRevision = savedDocument.storageRevision;
            latest.durableMatchesLocal = nextRebased.document.state.projects === previousLatestProjects && nextRebased.conflicts.length === 0;
            recordCanvasStorageDocument(scope, savedDocument);
        }
    }
}

// Reuses the partitioned-document cache (lastCommittedCanvasDocs) so generation
// effects avoid whole-workspace JSON stringify/parse passes and redundant IDB reads.
export async function loadCanvasStoreDocumentForGeneration(scope: string, fallbackProjects: CanvasProject[]) {
    const storage = rawDocumentStorage(scope);
    const rawDurable = await storage.getItem(CANVAS_STORE_KEY);
    const rawDigest = rawDurable ?? "";
    const cachedDurable = rawDurable ? lastCommittedCanvasDocs.get(scope) : undefined;
    const document = rawDurable !== null && cachedDurable?.digest === rawDigest ? cachedDurable.doc : parseCanvasStorageDocument(await loadDocument(storage, CANVAS_STORE_KEY, rawDurable), fallbackProjects);
    return { rawDurable, document };
}

export async function commitCanvasStoreDocumentForGeneration(scope: string, rawDurable: string | null, previousProjects: CanvasProject[], nextDocument: CanvasStorageDocument) {
    const storage = rawDocumentStorage(scope);
    const { state, ...header } = nextDocument;
    const { index, partSizes } = await saveDocument(storage, CANVAS_STORE_KEY, rawDurable, "projects", state.projects, header, previousProjects);
    lastSerializedProjectSizes.set(scope, partSizes);
    lastCommittedCanvasDocs.set(scope, { digest: index, doc: nextDocument });
}

async function writeQueuedCanvasPersist(scope: string, _token: number) {
    try {
        await withCanvasStorePersistenceLock(scope, () => commitPendingCanvasStorePersistenceLocked(scope));
    } catch (error) {
        const queued = queuedCanvasPersists.get(scope);
        if (queued) markCanvasLocalPersistencePending(queued.state.projects, error instanceof Error ? error.message : "本地画布保存失败");
        throw error;
    }
}

export function pendingCanvasStorePersistence(scope: string) {
    const queued = queuedCanvasPersists.get(scope);
    return queued ? { projects: queued.state.projects, token: queued.token } : null;
}

export function rebasePendingCanvasStorePersistenceAfterGenerationCommitLocked(scope: string, committed: CanvasStorageDocument) {
    const queued = queuedCanvasPersists.get(scope);
    if (!queued) return;
    const latestMemory = canvasMemoryStates.get(scope)?.projects ?? queued.state.projects;
    // Dedicated commit 已确认 generation stamp；用同 scope 最新内存重新投影队列，避免同节点普通编辑被旧 durable 快照替换。
    queued.baseProjects = committed.state.projects;
    queued.baseRevision = committed.storageRevision;
    queued.state = ordinaryCanvasPersistenceState(scope, { projects: latestMemory }, committed.state.projects);
}

export function withCanvasStorePersistenceSuppressed<T>(operation: () => T) {
    suppressCanvasStorePersistence += 1;
    try {
        return operation();
    } finally {
        suppressCanvasStorePersistence -= 1;
    }
}

export function registerCanvasGenerationPersistenceAttempt(scope: string, projectId: string, effectKey: string, attempt: CanvasGenerationPersistenceAttempt) {
    const projectKey = `${scope}\0${projectId}`;
    const attempts = pendingCanvasGenerationAttempts.get(projectKey) ?? new Map<string, CanvasGenerationPersistenceAttempt>();
    attempts.set(effectKey, attempt);
    pendingCanvasGenerationAttempts.set(projectKey, attempts);
    const queued = queuedCanvasPersists.get(scope);
    if (queued) {
        const latestMemory = canvasMemoryStates.get(scope)?.projects ?? queued.state.projects;
        const durableProjects = observedCanvasPersists.get(scope)?.projects ?? queued.baseProjects;
        queued.state = ordinaryCanvasPersistenceState(scope, { projects: latestMemory }, durableProjects);
    }
    return () => {
        if (attempts.get(effectKey) !== attempt) return;
        attempts.delete(effectKey);
        if (!attempts.size) pendingCanvasGenerationAttempts.delete(projectKey);
    };
}

function hasUnconfirmedGenerationKey(localKeys?: string[], durableKeys?: string[]) {
    return Boolean(localKeys?.some((key) => !durableKeys?.includes(key)));
}

function isViewportTransform(value: unknown): value is { x: number; y: number; k: number } {
    return Boolean(
        value && typeof value === "object" && "x" in value && "y" in value && "k" in value && typeof (value as { x: unknown }).x === "number" && typeof (value as { y: unknown }).y === "number" && typeof (value as { k: unknown }).k === "number",
    );
}

function samePersistenceValue(left: unknown, right: unknown) {
    if (left === right) return true;
    if (left === null || right === null || typeof left !== "object" || typeof right !== "object") return false;
    if (isViewportTransform(left) && isViewportTransform(right)) {
        return left.x === right.x && left.y === right.y && left.k === right.k;
    }
    return JSON.stringify(left) === JSON.stringify(right);
}

function rollbackGenerationValue(previous: unknown, attempted: unknown, live: unknown, durable: unknown): unknown {
    if (samePersistenceValue(previous, attempted)) return live;
    if (samePersistenceValue(live, attempted)) return durable;
    if (
        !previous ||
        !attempted ||
        !live ||
        !durable ||
        Array.isArray(previous) ||
        Array.isArray(attempted) ||
        Array.isArray(live) ||
        Array.isArray(durable) ||
        typeof previous !== "object" ||
        typeof attempted !== "object" ||
        typeof live !== "object" ||
        typeof durable !== "object"
    )
        return live;

    const previousRecord = previous as Record<string, unknown>;
    const attemptedRecord = attempted as Record<string, unknown>;
    const liveRecord = live as Record<string, unknown>;
    const durableRecord = durable as Record<string, unknown>;
    const result: Record<string, unknown> = { ...durableRecord };
    for (const key of new Set([...Object.keys(previousRecord), ...Object.keys(attemptedRecord), ...Object.keys(liveRecord)])) {
        const previousHasKey = Object.hasOwn(previousRecord, key);
        const attemptedHasKey = Object.hasOwn(attemptedRecord, key);
        const liveHasKey = Object.hasOwn(liveRecord, key);
        if (!previousHasKey && !attemptedHasKey) {
            if (liveHasKey) result[key] = liveRecord[key];
            continue;
        }
        if (!previousHasKey && attemptedHasKey) {
            if (!liveHasKey || samePersistenceValue(liveRecord[key], attemptedRecord[key])) delete result[key];
            else result[key] = liveRecord[key];
            continue;
        }
        if (previousHasKey && !attemptedHasKey) {
            if (liveHasKey) result[key] = liveRecord[key];
            continue;
        }
        if (!liveHasKey) {
            delete result[key];
            continue;
        }
        const value = rollbackGenerationValue(previousRecord[key], attemptedRecord[key], liveRecord[key], durableRecord[key]);
        if (value === undefined) delete result[key];
        else result[key] = value;
    }
    return result;
}

function pendingGenerationAttempt(scope: string, projectId: string, effectKeys?: string[]) {
    const attempts = pendingCanvasGenerationAttempts.get(`${scope}\0${projectId}`);
    if (!attempts) return undefined;
    for (const effectKey of effectKeys || []) {
        const attempt = attempts.get(effectKey);
        if (attempt) return attempt;
    }
    return undefined;
}

function ordinaryCanvasProjectSnapshot(scope: string, project: CanvasProject, durableProject: CanvasProject | undefined) {
    if (!hasGenerationEffectKeys(project) && !hasGenerationEffectKeys(durableProject)) return project;
    const durableNodes = new Map((durableProject?.nodes || []).map((node) => [node.id, node]));
    const durableSessions = new Map((durableProject?.chatSessions || []).map((session) => [session.id, session]));
    let changed = false;
    let hasUnconfirmedGeneration = false;
    const nodes: CanvasNodeData[] = [];
    for (const node of project.nodes) {
        const durableNode = durableNodes.get(node.id);
        const durableKeys = durableNode?.metadata?.generationEffectKeys;
        const localKeys = node.metadata?.generationEffectKeys;
        if (durableProject && hasUnconfirmedGenerationKey(localKeys, durableKeys)) {
            hasUnconfirmedGeneration = true;
            changed = true;
            if (durableNode) {
                const attempt = pendingGenerationAttempt(scope, project.id, localKeys);
                const previousNode = attempt?.previousNodes?.find((candidate) => candidate.id === node.id);
                const attemptedNode = attempt?.nodes?.find((candidate) => candidate.id === node.id);
                // durableNode comes from the observed storage snapshot. Never mutate that snapshot while
                // rebuilding a failed generation, otherwise a later retry observes a partially rolled-back base.
                const rolledBack = previousNode && attemptedNode ? (rollbackGenerationValue(previousNode, attemptedNode, node, durableNode) as CanvasNodeData) : { ...durableNode, metadata: durableNode.metadata ? { ...durableNode.metadata } : undefined };
                const metadata = { ...(rolledBack.metadata || {}) };
                if (durableKeys?.length) metadata.generationEffectKeys = [...durableKeys];
                else delete metadata.generationEffectKeys;
                nodes.push({ ...rolledBack, metadata });
            } else {
                // There is no durable ancestor for a locally-created result.
                // Preserve it in the recovery snapshot; the effect key makes a
                // later replay idempotent and the user must not lose the node.
                nodes.push(node);
            }
            continue;
        }
        if (sameGenerationEffectKeys(localKeys, durableKeys)) {
            nodes.push(node);
            continue;
        }
        changed = true;
        const metadata = { ...(node.metadata || {}) };
        if (durableKeys?.length) metadata.generationEffectKeys = [...durableKeys];
        else delete metadata.generationEffectKeys;
        nodes.push({ ...node, metadata });
    }
    const chatSessions: CanvasAssistantSession[] = [];
    for (const session of project.chatSessions) {
        const durableSession = durableSessions.get(session.id);
        const durableKeys = durableSession?.generationEffectKeys;
        if (durableProject && hasUnconfirmedGenerationKey(session.generationEffectKeys, durableKeys)) {
            hasUnconfirmedGeneration = true;
            changed = true;
            if (durableSession) {
                const attempt = pendingGenerationAttempt(scope, project.id, session.generationEffectKeys);
                const previousSession = attempt?.previousChatSessions?.find((candidate) => candidate.id === session.id);
                const attemptedSession = attempt?.chatSessions?.find((candidate) => candidate.id === session.id);
                const rolledBack =
                    previousSession && attemptedSession
                        ? (rollbackGenerationValue(previousSession, attemptedSession, session, durableSession) as CanvasAssistantSession)
                        : { ...durableSession, generationEffectKeys: durableSession.generationEffectKeys ? [...durableSession.generationEffectKeys] : undefined };
                if (durableKeys?.length) rolledBack.generationEffectKeys = [...durableKeys];
                else delete rolledBack.generationEffectKeys;
                chatSessions.push(rolledBack);
            }
            continue;
        }
        if (sameGenerationEffectKeys(session.generationEffectKeys, durableKeys)) {
            chatSessions.push(session);
            continue;
        }
        changed = true;
        const nextSession = { ...session };
        if (durableKeys?.length) nextSession.generationEffectKeys = [...durableKeys];
        else delete nextSession.generationEffectKeys;
        chatSessions.push(nextSession);
    }
    if (durableProject && hasUnconfirmedGeneration) {
        const localConnectionIds = new Set(project.connections.map((connection) => connection.id));
        return {
            ...project,
            nodes,
            // Connection/active-chat records carry no effect stamp provenance. Keep
            // local connections and append durable-only ones instead of replacing
            // the whole list and dropping edits made during generation.
            connections: [...project.connections, ...durableProject.connections.filter((connection) => !localConnectionIds.has(connection.id))],
            chatSessions,
            activeChatId: durableProject.activeChatId,
        };
    }
    return changed ? { ...project, nodes, chatSessions } : project;
}

function hasGenerationEffectKeys(value: CanvasProject | undefined) {
    if (!value) return false;
    return value.nodes.some((node) => Boolean(node.metadata?.generationEffectKeys?.length)) || value.chatSessions.some((session) => Boolean(session.generationEffectKeys?.length));
}

function sameGenerationEffectKeys(left?: readonly string[], right?: readonly string[]) {
    if (left === right) return true;
    if (!left?.length && !right?.length) return true;
    if (!left || !right || left.length !== right.length) return false;
    return left.every((value, index) => value === right[index]);
}

function ordinaryCanvasPersistenceState(scope: string, state: PersistedCanvasState, durableProjects: CanvasProject[]) {
    const durableById = new Map(durableProjects.map((project) => [project.id, project]));
    return {
        projects: state.projects.map((project) => ordinaryCanvasProjectSnapshot(scope, project, durableById.get(project.id))),
    };
}

export function reconcileCanvasGenerationFailure(scope: string, durableProjects: CanvasProject[]) {
    if (getActiveUserScope() !== scope) return;
    const projects = ordinaryCanvasPersistenceState(scope, { projects: useCanvasStore.getState().projects }, durableProjects).projects;
    withCanvasStorePersistenceSuppressed(() => {
        useCanvasStore.setState({ projects });
    });
}

const failedCanvasJournalRecoveries = new Map<string, string>();

async function recoverCanvasPersistenceJournalLocked(scope: string, name: string, initial: CanvasStorageDocument) {
    const journals = readCanvasPersistenceJournals(scope)
        .filter((journal) => journal.name === name)
        .sort((left, right) => left.savedAt.localeCompare(right.savedAt) || left.writerId.localeCompare(right.writerId) || left.token - right.token);
    const storage = rawDocumentStorage(scope);
    let rawDurable = await storage.getItem(name);
    let durable = parseCanvasStorageDocument(await loadDocument(storage, name, rawDurable), initial.state.projects);
    for (const journal of journals) {
        const rebased = applyCanvasPersistenceJournal(durable, journal);
        await preserveLocalRebaseConflicts(scope, journal.projects, rebased.conflicts);
        const saved: CanvasStorageDocument = {
            ...rebased.document,
            savedAt: new Date().toISOString(),
            journalTokens: pruneJournalTokens(rebased.document.journalTokens, journal.writerId, Math.max(journal.token, durable.journalTokens?.[journal.writerId] ?? 0)),
        };
        const { state, ...header } = saved;
        const { index, partSizes } = await saveDocument(storage, name, rawDurable, "projects", state.projects, header, durable.state.projects);
        rawDurable = index;
        lastSerializedProjectSizes.set(scope, partSizes);
        lastCommittedCanvasDocs.set(scope, { digest: index, doc: saved });
        clearCanvasPersistenceJournal(scope, journal.token, journal.writerId);
        recordCanvasNodePersistenceCounts(durable.state.projects, saved.state.projects);
        durable = saved;
    }
    const previousProjects = durable.state.projects;
    const projects = previousProjects.map(migrateCanvasNodeModel);
    if (projects.some((project, index) => project !== previousProjects[index])) {
        durable = { ...durable, state: { projects }, storageRevision: durable.storageRevision + 1, savedAt: new Date().toISOString() };
        const { state, ...header } = durable;
        const { index, partSizes } = await saveDocument(storage, name, rawDurable, "projects", state.projects, header, previousProjects);
        lastSerializedProjectSizes.set(scope, partSizes);
        lastCommittedCanvasDocs.set(scope, { digest: index, doc: durable });
    }
    failedCanvasJournalRecoveries.delete(scope);
    return durable;
}

async function recoverCanvasPersistenceJournal(scope: string, name: string, initial: CanvasStorageDocument) {
    const pendingJournals = readCanvasPersistenceJournals(scope).filter((journal) => journal.name === name);
    if (pendingJournals.length === 0) {
        const projects = initial.state.projects.map(migrateCanvasNodeModel);
        if (!projects.some((project, index) => project !== initial.state.projects[index])) {
            failedCanvasJournalRecoveries.delete(scope);
            return initial;
        }
    }
    try {
        return await withCanvasStorePersistenceLock(scope, () => recoverCanvasPersistenceJournalLocked(scope, name, initial));
    } catch (error) {
        failedCanvasJournalRecoveries.set(scope, name);
        const projects = new Map(initial.state.projects.map((project) => [project.id, project]));
        // Keep unsaved branches visible when recovery itself cannot be persisted.
        // Journals stay intact; a later flush retries their original three-way merge.
        for (const journal of readCanvasPersistenceJournals(scope).filter((item) => item.name === name)) {
            if ((initial.journalTokens?.[journal.writerId] ?? -1) >= journal.token) continue;
            for (const project of journal.projects) projects.set(project.id, project);
        }
        const recoveredProjects = [...projects.values()].map(migrateCanvasNodeModel);
        if (getActiveUserScope() === scope) markCanvasLocalPersistencePending(recoveredProjects, error instanceof Error ? error.message : "本地恢复记录写入失败");
        return { ...initial, state: { projects: recoveredProjects } };
    }
}

const canvasStorage: PersistStorage<CanvasStore> = {
    getItem: async (name) => {
        const scope = getActiveUserScope();
        const rawStorage = rawDocumentStorage(scope);
        const rawIndex = await rawStorage.getItem(name);
        const parsedIndex = indexOfDocument(rawIndex);
        if (parsedIndex?.partsV1) {
            lastSerializedProjectSizes.set(scope, new Map(parsedIndex.partsV1.map((part) => [part.id, part.size])));
        }
        const value = await loadDocument(rawStorage, name, rawIndex);
        let document = parseCanvasStorageDocument(value);
        document = await recoverCanvasPersistenceJournal(scope, name, document);
        if (!value && !document.state.projects.length) {
            canvasMemoryStates.set(scope, { projects: [] });
            observedCanvasPersists.set(scope, { projects: [], revision: document.storageRevision, durableMatchesLocal: true });
            return null;
        }
        const hydratedProjects = mergeStoredCanvasViewports(scope, document.state.projects);
        const hydratedDocument = hydratedProjects === document.state.projects ? document : { ...document, state: { ...document.state, projects: hydratedProjects } };
        const state = hydratedDocument.state as PersistedCanvasState;
        canvasMemoryStates.set(scope, state);
        recordCanvasStorageDocument(scope, hydratedDocument);
        return hydratedDocument as unknown as StorageValue<CanvasStore>;
    },
    setItem: (name, value) => {
        const scope = getActiveUserScope();
        const nextState = value.state as PersistedCanvasState;
        const previousState = canvasMemoryStates.get(scope);
        if (previousState?.projects === nextState.projects) return;
        const viewportOnlyUpdates = extractViewportOnlyUpdates(previousState?.projects, nextState.projects);
        canvasMemoryStates.set(scope, nextState);
        if (suppressCanvasStorePersistence) return;
        if (viewportOnlyUpdates && writeCanvasViewportMap(scope, viewportOnlyUpdates)) {
            const observed = observedCanvasPersists.get(scope);
            if (observed) {
                observed.projects = observed.projects.map((project) => (viewportOnlyUpdates[project.id] ? { ...project, viewport: viewportOnlyUpdates[project.id] } : project));
            }
            const queued = queuedCanvasPersists.get(scope);
            if (queued) {
                queued.state = { projects: queued.state.projects.map((project) => (viewportOnlyUpdates[project.id] ? { ...project, viewport: viewportOnlyUpdates[project.id] } : project)) };
            }
            return;
        }

        const queued = queuedCanvasPersists.get(scope);
        const observed = observedCanvasPersists.get(scope);
        const token = (canvasPersistTokens.get(scope) || 0) + 1;
        canvasPersistTokens.set(scope, token);
        const baseProjects = queued?.baseProjects ?? observed?.projects ?? previousState?.projects ?? [];
        const baseRevision = queued?.baseRevision ?? observed?.revision ?? 0;
        const durableMatchesLocal = queued ? queued.durableMatchesLocal : (observed?.durableMatchesLocal ?? true);
        const queuedState = ordinaryCanvasPersistenceState(scope, nextState, observed?.projects ?? baseProjects);
        const journalBaseProjects = queued?.baseProjects ?? observed?.projects ?? previousState?.projects ?? [];
        queuedCanvasPersists.set(scope, {
            name,
            scope,
            baseProjects,
            baseRevision,
            durableMatchesLocal,
            state: queuedState,
            token,
        });
        // 按本次变更项目的估算体积决定是否写 localStorage 恢复日志（journal 仅包含变更项目），
        // 避免大工作区编辑小画布时丢失崩溃恢复日志，也避免编辑超大单画布时触发同步多 MB 序列化。
        const estimatedJournalSize = estimateChangedProjectsJournalSize(scope, journalBaseProjects, queuedState.projects);
        if (estimatedJournalSize <= CANVAS_JOURNAL_MAX_BYTES) {
            // 合并高频按键/拖拽后的 localStorage 恢复日志写入（150ms 防抖 + pagehide/hidden 立即刷盘），
            // 避免每次敲字都在主线程同步 JSON.stringify 整张画布并阻塞输入。
            pendingCanvasJournals.set(scope, { scope, name, baseProjects: journalBaseProjects, projects: queuedState.projects, token, baseRevision });
            clearCanvasJournalTimer(scope);
            const journalTimer = setTimeout(() => {
                if (canvasJournalTimers.get(scope) === journalTimer) canvasJournalTimers.delete(scope);
                flushCanvasPersistenceJournal(scope);
            }, 150);
            canvasJournalTimers.set(scope, journalTimer);
        } else {
            clearCanvasJournalTimer(scope);
            pendingCanvasJournals.delete(scope);
        }
        markCanvasLocalPersistencePending(changedCanvasProjects(previousState?.projects ?? observed?.projects, nextState.projects));
        clearCanvasSaveTimer(scope);
        const timer = setTimeout(
            () => {
                if (canvasSaveTimers.get(scope) === timer) canvasSaveTimers.delete(scope);
                void writeQueuedCanvasPersist(scope, token).catch((error) => {
                    // 自动保存无法把异常返回给原始状态更新调用方，但失败队列和 journal 会保留给下一次写入或显式 flush 重试。
                    console.warn("画布本地持久化失败，已保留待写队列", { scope, error });
                });
            },
            // 即使大画布超出 localStorage journal 上限，也保留 400ms 合并防抖，避免每次微编辑都 0ms 触发全库 IndexedDB 重写。
            400,
        );
        canvasSaveTimers.set(scope, timer);
    },
    removeItem: (name) => {
        const scope = getActiveUserScope();
        for (const journal of readCanvasPersistenceJournals(scope)) clearCanvasPersistenceJournal(scope, journal.token, journal.writerId);
        clearCanvasViewportMap(scope);
        return localForageStorageForScope(scope).removeItem(name);
    },
};

export function evictCanvasStoreScopeCaches(scope?: string) {
    if (scope) {
        clearCanvasJournalTimer(scope);
        pendingCanvasJournals.delete(scope);
        lastSerializedProjectSizes.delete(scope);
        lastCommittedCanvasDocs.delete(scope);
        clearCanvasSaveTimer(scope);
        canvasMemoryStates.delete(scope);
        observedCanvasPersists.delete(scope);
        queuedCanvasPersists.delete(scope);
        failedCanvasJournalRecoveries.delete(scope);
        const attemptPrefix = `${scope}\0`;
        for (const key of [...pendingCanvasGenerationAttempts.keys()]) {
            if (key === scope || key.startsWith(attemptPrefix)) pendingCanvasGenerationAttempts.delete(key);
        }
        return;
    }
    for (const key of [...canvasJournalTimers.keys()]) clearCanvasJournalTimer(key);
    pendingCanvasJournals.clear();
    lastSerializedProjectSizes.clear();
    lastCommittedCanvasDocs.clear();
    for (const key of [...canvasSaveTimers.keys()]) clearCanvasSaveTimer(key);
    canvasMemoryStates.clear();
    observedCanvasPersists.clear();
    queuedCanvasPersists.clear();
    failedCanvasJournalRecoveries.clear();
    pendingCanvasGenerationAttempts.clear();
}

export async function flushCanvasStorePersistence() {
    flushCanvasPersistenceJournal();
    while (canvasStorageTails.size || queuedCanvasPersists.size || canvasSaveTimers.size) {
        for (const scope of [...canvasSaveTimers.keys()]) clearCanvasSaveTimer(scope);
        const writes = [...queuedCanvasPersists.values()].map(({ scope, token }) => writeQueuedCanvasPersist(scope, token));
        if (writes.length) await Promise.all(writes);
        else if (canvasStorageTails.size) await Promise.all([...canvasStorageTails.values()]);
    }
}

export async function ensureCanvasStoreHydrated(timeoutMs = 15_000): Promise<void> {
    if (useCanvasStore.getState().hydrated) return;
    await new Promise<void>((resolve) => {
        let settled = false;
        const finish = () => {
            if (settled) return;
            settled = true;
            clearTimeout(timer);
            unsubscribe();
            resolve();
        };
        const unsubscribe = useCanvasStore.subscribe((state) => {
            if (state.hydrated) finish();
        });
        const timer = setTimeout(finish, timeoutMs);
        if (useCanvasStore.getState().hydrated) {
            finish();
            return;
        }
        if (!useCanvasStore.persist.hasHydrated()) {
            void Promise.resolve(useCanvasStore.persist.rehydrate()).then(
                () => {
                    if (useCanvasStore.getState().hydrated) finish();
                },
                () => finish(),
            );
        }
    });
}

export const useCanvasStore = create<CanvasStore>()(
    persist(
        (set, get) => ({
            hydrated: false,
            projects: [],
            drafts: {},
            createDraftProject: (title = "未命名画布", id = nanoid()) => {
                if (get().openProject(id)) return id;
                set((state) => ({ drafts: { ...state.drafts, [id]: { scope: getActiveUserScope(), project: emptyCanvasProject(id, title) } } }));
                return id;
            },
            getDraftProject: (id) => {
                if (get().projects.some((project) => project.id === id)) return null;
                const draft = get().drafts[id];
                return draft?.scope === getActiveUserScope() ? draft.project : null;
            },
            materializeDraft: (id) => {
                const draft = get().getDraftProject(id);
                if (!draft) return;
                set((state) => {
                    const drafts = { ...state.drafts };
                    delete drafts[id];
                    return { drafts, projects: state.projects.some((project) => project.id === id) ? state.projects : [draft, ...state.projects] };
                });
            },
            createProject: (title = "未命名画布", projectId) => {
                const id = nanoid();
                const project = emptyCanvasProject(id, title, projectId);
                set((state) => ({ projects: [project, ...state.projects] }));
                return id;
            },
            importProject: (source) => {
                source = migrateCanvasNodeModel({ ...source, nodes: source.nodes || [], connections: source.connections || [] });
                const now = new Date().toISOString();
                const project: CanvasProject = {
                    id: nanoid(),
                    revision: 0,
                    projectId: source.projectId,
                    title: source.title || "导入画布",
                    createdAt: source.createdAt || now,
                    updatedAt: now,
                    nodes: source.nodes || [],
                    connections: source.connections || [],
                    chatSessions: source.chatSessions || [],
                    activeChatId: source.activeChatId || null,
                    starterMode: source.starterMode,
                    appearance: source.appearance ? normalizeCanvasAppearance(source.appearance, "dark") : undefined,
                    backgroundMode: source.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                    showImageInfo: source.showImageInfo || false,
                    viewport: source.viewport || initialViewport,
                    previsScenes: source.previsScenes || [],
                };
                set((state) => ({ projects: [project, ...state.projects] }));
                return project.id;
            },
            openProject: (id) => {
                return get().projects.find((item) => item.id === id) || get().getDraftProject(id);
            },
            renameProject: (id, title) =>
                set((state) => {
                    const draft = get().getDraftProject(id);
                    if (draft) return { drafts: { ...state.drafts, [id]: { scope: getActiveUserScope(), project: { ...draft, title: title.trim() || draft.title } } } };
                    const current = state.projects.find((project) => project.id === id);
                    const nextTitle = title.trim() || current?.title;
                    if (!current || current.title === nextTitle) return state;
                    return { projects: state.projects.map((project) => (project === current ? { ...project, title: nextTitle!, updatedAt: new Date().toISOString() } : project)) };
                }),
            deleteProjects: (ids) =>
                set((state) => {
                    const drafts = { ...state.drafts };
                    const viewportCleanup: Record<string, null> = {};
                    for (const id of ids) {
                        delete drafts[id];
                        viewportCleanup[id] = null;
                    }
                    if (ids.length) writeCanvasViewportMap(getActiveUserScope(), viewportCleanup);
                    const projects = state.projects.filter((project) => !ids.includes(project.id));
                    return { drafts, projects: projects.length === state.projects.length ? state.projects : projects };
                }),
            replaceProjects: (projects) => set({ projects }),
            updateProject: (id, patch) =>
                set((state) => {
                    const draft = get().getDraftProject(id);
                    if (draft && !state.projects.some((project) => project.id === id)) {
                        const next = { ...draft, ...patch };
                        if (Object.keys(patch).every((key) => samePersistenceValue(draft[key as keyof CanvasProject], next[key as keyof CanvasProject]))) return state;
                        const drafts = { ...state.drafts, [id]: { scope: getActiveUserScope(), project: next } };
                        if (!hasDraftContent(next)) return { drafts };
                        delete drafts[id];
                        return { drafts, projects: [{ ...next, updatedAt: new Date().toISOString() }, ...state.projects] };
                    }
                    const current = state.projects.find((project) => project.id === id);
                    if (!current) return state;
                    const next = { ...current, ...patch };
                    if (Object.keys(patch).every((key) => key === "viewport")) {
                        if (samePersistenceValue(current.viewport, next.viewport)) return state;
                        return { projects: state.projects.map((project) => (project === current ? next : project)) };
                    }
                    const contentChanged = !sameCanvasContent(current, next);
                    if (!contentChanged && samePersistenceValue(current.viewport, next.viewport)) return state;
                    if (contentChanged) next.updatedAt = new Date().toISOString();
                    return { projects: state.projects.map((project) => (project === current ? next : project)) };
                }),
        }),
        {
            name: CANVAS_STORE_KEY,
            storage: canvasStorage,
            partialize: (state) =>
                ({
                    projects: state.projects,
                }) as StorageValue<CanvasStore>["state"],
            onRehydrateStorage: () => () => {
                useCanvasStore.setState({ hydrated: true });
            },
        },
    ),
);
