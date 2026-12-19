import { canonicalize } from "json-canonicalize";
import { useCallback, useEffect, useRef, useState, type Dispatch, type MutableRefObject, type SetStateAction } from "react";

import type { CanvasAppearance } from "@/lib/canvas/canvas-appearance";
import type { CanvasBackgroundMode } from "@/lib/canvas-theme";
import type { CanvasAssistantSession, CanvasConnection, CanvasNodeData, ContextMenuState } from "@/types/canvas";

export type CanvasHistorySnapshot = {
    nodes: CanvasNodeData[];
    connections: CanvasConnection[];
    chatSessions: CanvasAssistantSession[];
    activeChatId: string | null;
    canvasAppearance: CanvasAppearance;
    backgroundMode: CanvasBackgroundMode;
    showImageInfo: boolean;
};

type EntityChange<T> = {
    id: string;
    before?: T;
    after?: T;
};

type EntityPatch<T> = {
    changes: EntityChange<T>[];
    beforeOrder?: string[];
    afterOrder?: string[];
};

type ValuePatch<T> = {
    before: T;
    after: T;
};

type CanvasHistoryPatch = {
    nodes?: EntityPatch<CanvasNodeData>;
    connections?: EntityPatch<CanvasConnection>;
    chatSessions?: EntityPatch<CanvasAssistantSession>;
    activeChatId?: ValuePatch<string | null>;
    canvasAppearance?: ValuePatch<CanvasAppearance>;
    backgroundMode?: ValuePatch<CanvasBackgroundMode>;
    showImageInfo?: ValuePatch<boolean>;
};

type UseCanvasHistoryOptions = CanvasHistorySnapshot & {
    nodesRef?: MutableRefObject<CanvasNodeData[]>;
    connectionsRef?: MutableRefObject<CanvasConnection[]>;
    onApplyNodeHistory?: (before: CanvasNodeData[], after: CanvasNodeData[]) => void;
    onRetainNodeHistory?: (nodeIds: ReadonlySet<string>) => void;
    projectLoaded: boolean;
    setNodes: Dispatch<SetStateAction<CanvasNodeData[]>>;
    setConnections: Dispatch<SetStateAction<CanvasConnection[]>>;
    setChatSessions: Dispatch<SetStateAction<CanvasAssistantSession[]>>;
    setActiveChatId: Dispatch<SetStateAction<string | null>>;
    applyCanvasAppearance: (appearance: CanvasAppearance) => CanvasAppearance | void;
    setBackgroundMode: Dispatch<SetStateAction<CanvasBackgroundMode>>;
    setShowImageInfo: Dispatch<SetStateAction<boolean>>;
    setSelectedNodeIds: Dispatch<SetStateAction<Set<string>>>;
    setSelectedConnectionId: Dispatch<SetStateAction<string | null>>;
    setContextMenu: Dispatch<SetStateAction<ContextMenuState | null>>;
};

export function useCanvasHistory({
    nodesRef,
    connectionsRef,
    onApplyNodeHistory,
    onRetainNodeHistory,
    projectLoaded,
    nodes,
    connections,
    chatSessions,
    activeChatId,
    canvasAppearance,
    backgroundMode,
    showImageInfo,
    setNodes,
    setConnections,
    setChatSessions,
    setActiveChatId,
    applyCanvasAppearance,
    setBackgroundMode,
    setShowImageInfo,
    setSelectedNodeIds,
    setSelectedConnectionId,
    setContextMenu,
}: UseCanvasHistoryOptions) {
    const historyRef = useRef<{ past: CanvasHistoryPatch[]; future: CanvasHistoryPatch[] }>({ past: [], future: [] });
    const lastHistoryRef = useRef<CanvasHistorySnapshot | null>(null);
    const historyCommitTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const applyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const applyingHistoryRef = useRef(false);
    const historyPausedRef = useRef(false);
    const latestSnapshotRef = useRef<CanvasHistorySnapshot>({
        nodes,
        connections,
        chatSessions,
        activeChatId,
        canvasAppearance,
        backgroundMode,
        showImageInfo,
    });
    latestSnapshotRef.current = { nodes, connections, chatSessions, activeChatId, canvasAppearance, backgroundMode, showImageInfo };
    const [historyState, setHistoryState] = useState({ canUndo: false, canRedo: false });

    const createHistorySnapshot = useCallback(
        (): CanvasHistorySnapshot => ({ nodes, connections, chatSessions, activeChatId, canvasAppearance, backgroundMode, showImageInfo }),
        [activeChatId, backgroundMode, canvasAppearance, chatSessions, connections, nodes, showImageInfo],
    );

    const getLiveSnapshot = useCallback(
        (): CanvasHistorySnapshot => ({
            ...latestSnapshotRef.current,
            nodes: nodesRef?.current ?? latestSnapshotRef.current.nodes,
            connections: connectionsRef?.current ?? latestSnapshotRef.current.connections,
        }),
        [connectionsRef, nodesRef],
    );

    const clearCommitTimer = useCallback(() => {
        if (!historyCommitTimerRef.current) return;
        clearTimeout(historyCommitTimerRef.current);
        historyCommitTimerRef.current = null;
    }, []);

    const retainNodeHistory = useCallback(() => {
        if (!onRetainNodeHistory) return;
        const nodeIds = new Set<string>();
        for (const patch of [...historyRef.current.past, ...historyRef.current.future]) {
            for (const change of patch.nodes?.changes || []) nodeIds.add(change.id);
        }
        onRetainNodeHistory(nodeIds);
    }, [onRetainNodeHistory]);

    const resetHistory = useCallback(
        (snapshot: CanvasHistorySnapshot) => {
            clearCommitTimer();
            if (applyTimerRef.current) {
                clearTimeout(applyTimerRef.current);
                applyTimerRef.current = null;
            }
            historyRef.current = { past: [], future: [] };
            retainNodeHistory();
            lastHistoryRef.current = snapshot;
            applyingHistoryRef.current = false;
            historyPausedRef.current = false;
            setHistoryState({ canUndo: false, canRedo: false });
        },
        [clearCommitTimer, retainNodeHistory],
    );

    const applyHistorySnapshot = useCallback(
        (snapshot: CanvasHistorySnapshot) => {
            clearCommitTimer();
            onApplyNodeHistory?.(lastHistoryRef.current?.nodes || [], snapshot.nodes);
            applyingHistoryRef.current = true;
            const appliedAppearance = applyCanvasAppearance(snapshot.canvasAppearance) ?? snapshot.canvasAppearance;
            lastHistoryRef.current = appliedAppearance === snapshot.canvasAppearance ? snapshot : { ...snapshot, canvasAppearance: appliedAppearance };
            setNodes(snapshot.nodes);
            setConnections(snapshot.connections);
            setChatSessions(snapshot.chatSessions);
            setActiveChatId(snapshot.activeChatId);
            setBackgroundMode(snapshot.backgroundMode);
            setShowImageInfo(snapshot.showImageInfo);
            setSelectedNodeIds(new Set());
            setSelectedConnectionId(null);
            setContextMenu(null);
            setHistoryState({ canUndo: historyRef.current.past.length > 0, canRedo: historyRef.current.future.length > 0 });
            if (applyTimerRef.current) clearTimeout(applyTimerRef.current);
            // 正常情况下提交后的 useEffect 会同步清理 applyingHistoryRef；此处仅作无状态差异时的兜底。
            applyTimerRef.current = setTimeout(() => {
                applyingHistoryRef.current = false;
                applyTimerRef.current = null;
            }, 0);
        },
        [applyCanvasAppearance, clearCommitTimer, onApplyNodeHistory, setActiveChatId, setBackgroundMode, setChatSessions, setConnections, setContextMenu, setNodes, setSelectedConnectionId, setSelectedNodeIds, setShowImageInfo],
    );

    const undoCanvas = useCallback(() => {
        if (historyCommitTimerRef.current) {
            clearCommitTimer();
            const pendingCurrent = getLiveSnapshot();
            const pendingLast = lastHistoryRef.current;
            if (pendingLast && !snapshotsShareReferences(pendingLast, pendingCurrent)) {
                const pendingPatch = createCanvasHistoryPatch(pendingLast, pendingCurrent);
                lastHistoryRef.current = pendingCurrent;
                if (pendingPatch) {
                    historyRef.current.past = [...historyRef.current.past.slice(-49), pendingPatch];
                    historyRef.current.future = [];
                }
            }
        }
        const patch = historyRef.current.past.pop();
        const current = lastHistoryRef.current;
        if (!patch || !current) return;
        historyRef.current.future.push(patch);
        applyHistorySnapshot(applyCanvasHistoryPatch(current, patch, "before"));
    }, [applyHistorySnapshot, clearCommitTimer, getLiveSnapshot]);

    const redoCanvas = useCallback(() => {
        // 仍有未落栈的新编辑（180ms 防抖内）时，重做栈已失效，不能覆盖刚做的新修改。
        if (historyCommitTimerRef.current) {
            if (historyRef.current.future.length) {
                historyRef.current.future = [];
                retainNodeHistory();
                setHistoryState({ canUndo: historyRef.current.past.length > 0, canRedo: false });
            }
            return;
        }
        const patch = historyRef.current.future.pop();
        const current = lastHistoryRef.current;
        if (!patch || !current) return;
        historyRef.current.past.push(patch);
        applyHistorySnapshot(applyCanvasHistoryPatch(current, patch, "after"));
    }, [applyHistorySnapshot, retainNodeHistory]);

    const getHistoryCleanupContext = useCallback(() => ({ history: historyRef.current, lastHistory: lastHistoryRef.current }), []);

    useEffect(() => {
        if (!projectLoaded || historyPausedRef.current) return;
        const next = createHistorySnapshot();
        const previous = lastHistoryRef.current;
        if (applyingHistoryRef.current) {
            if (previous && snapshotsShareReferences(previous, next)) {
                applyingHistoryRef.current = false;
                if (applyTimerRef.current) {
                    clearTimeout(applyTimerRef.current);
                    applyTimerRef.current = null;
                }
                return;
            }
            // 在快照提交后立刻发生的新编辑：结束 applying 标记并正常记录此次新编辑。
            applyingHistoryRef.current = false;
            if (applyTimerRef.current) {
                clearTimeout(applyTimerRef.current);
                applyTimerRef.current = null;
            }
        }
        if (!previous || snapshotsShareReferences(previous, next)) return;

        // 只要检测到新的本地分叉修改，立即清空 future 重做栈，防止 180ms 内按重做丢失新编辑。
        if (historyRef.current.future.length > 0) {
            historyRef.current.future = [];
            retainNodeHistory();
            setHistoryState((state) => (state.canRedo ? { ...state, canRedo: false } : state));
        }

        clearCommitTimer();
        historyCommitTimerRef.current = setTimeout(() => {
            const current = createHistorySnapshot();
            const last = lastHistoryRef.current;
            if (!last) return;
            const patch = createCanvasHistoryPatch(last, current);
            historyCommitTimerRef.current = null;
            lastHistoryRef.current = current;
            if (!patch) return;
            historyRef.current.past = [...historyRef.current.past.slice(-49), patch];
            historyRef.current.future = [];
            retainNodeHistory();
            setHistoryState({ canUndo: true, canRedo: false });
        }, 180);

        return clearCommitTimer;
    }, [clearCommitTimer, createHistorySnapshot, projectLoaded, retainNodeHistory]);

    useEffect(
        () => () => {
            clearCommitTimer();
            if (applyTimerRef.current) clearTimeout(applyTimerRef.current);
            onRetainNodeHistory?.(new Set());
        },
        [clearCommitTimer, onRetainNodeHistory],
    );

    const commitHistoryNow = useCallback(() => {
        clearCommitTimer();
        const current = getLiveSnapshot();
        const last = lastHistoryRef.current;
        if (!last) {
            lastHistoryRef.current = current;
            return;
        }
        const patch = createCanvasHistoryPatch(last, current);
        lastHistoryRef.current = current;
        if (!patch) return;
        historyRef.current.past = [...historyRef.current.past.slice(-49), patch];
        historyRef.current.future = [];
        retainNodeHistory();
        setHistoryState({ canUndo: true, canRedo: false });
    }, [clearCommitTimer, getLiveSnapshot, retainNodeHistory]);

    const pauseHistory = useCallback(() => {
        historyPausedRef.current = true;
        clearCommitTimer();
    }, [clearCommitTimer]);

    const resumeHistory = useCallback(() => {
        historyPausedRef.current = false;
        commitHistoryNow();
    }, [commitHistoryNow]);
    const syncRemoteHistory = useCallback(
        (nextNodes: CanvasNodeData[], nextConnections: CanvasConnection[], extra?: Partial<Omit<CanvasHistorySnapshot, "nodes" | "connections">>) => {
            if (historyPausedRef.current) return;
            if (historyCommitTimerRef.current) {
                clearCommitTimer();
                const pendingCurrent = latestSnapshotRef.current;
                const pendingLast = lastHistoryRef.current;
                if (pendingLast && !snapshotsShareReferences(pendingLast, pendingCurrent)) {
                    const pendingPatch = createCanvasHistoryPatch(pendingLast, pendingCurrent);
                    lastHistoryRef.current = pendingCurrent;
                    if (pendingPatch) {
                        historyRef.current.past = [...historyRef.current.past.slice(-49), pendingPatch];
                        historyRef.current.future = [];
                        retainNodeHistory();
                        setHistoryState({ canUndo: true, canRedo: false });
                    }
                }
            } else {
                clearCommitTimer();
            }
            if (!lastHistoryRef.current) return;
            lastHistoryRef.current = {
                ...lastHistoryRef.current,
                ...(extra || {}),
                nodes: nextNodes,
                connections: nextConnections,
            };
        },
        [clearCommitTimer, retainNodeHistory],
    );

    return { getHistoryCleanupContext, historyPausedRef, historyState, pauseHistory, redoCanvas, resetHistory, resumeHistory, syncRemoteHistory, undoCanvas, commitHistoryNow };
}

function sameCanvasAppearance(before: CanvasAppearance, after: CanvasAppearance) {
    if (before === after) return true;
    return canonicalize(before) === canonicalize(after);
}

function snapshotsShareReferences(before: CanvasHistorySnapshot, after: CanvasHistorySnapshot) {
    return (
        before.nodes === after.nodes &&
        before.connections === after.connections &&
        before.chatSessions === after.chatSessions &&
        before.activeChatId === after.activeChatId &&
        sameCanvasAppearance(before.canvasAppearance, after.canvasAppearance) &&
        before.backgroundMode === after.backgroundMode &&
        before.showImageInfo === after.showImageInfo
    );
}

function createCanvasHistoryPatch(before: CanvasHistorySnapshot, after: CanvasHistorySnapshot): CanvasHistoryPatch | null {
    const patch: CanvasHistoryPatch = {};
    patch.nodes = createEntityPatch(before.nodes, after.nodes);
    patch.connections = createEntityPatch(before.connections, after.connections);
    patch.chatSessions = createEntityPatch(before.chatSessions, after.chatSessions);
    if (before.activeChatId !== after.activeChatId) patch.activeChatId = { before: before.activeChatId, after: after.activeChatId };
    if (!sameCanvasAppearance(before.canvasAppearance, after.canvasAppearance)) patch.canvasAppearance = { before: before.canvasAppearance, after: after.canvasAppearance };
    if (before.backgroundMode !== after.backgroundMode) patch.backgroundMode = { before: before.backgroundMode, after: after.backgroundMode };
    if (before.showImageInfo !== after.showImageInfo) patch.showImageInfo = { before: before.showImageInfo, after: after.showImageInfo };
    return Object.values(patch).some(Boolean) ? patch : null;
}

function createEntityPatch<T extends { id: string }>(before: T[], after: T[]): EntityPatch<T> | undefined {
    if (before === after) return undefined;
    const beforeById = new Map(before.map((item) => [item.id, item]));
    const afterById = new Map(after.map((item) => [item.id, item]));
    const ids = new Set([...beforeById.keys(), ...afterById.keys()]);
    const changes: EntityChange<T>[] = [];
    ids.forEach((id) => {
        const beforeItem = beforeById.get(id);
        const afterItem = afterById.get(id);
        if (beforeItem !== afterItem) changes.push({ id, before: beforeItem, after: afterItem });
    });

    const beforeOrder = before.map((item) => item.id);
    const afterOrder = after.map((item) => item.id);
    const orderChanged = beforeOrder.length !== afterOrder.length || beforeOrder.some((id, index) => id !== afterOrder[index]);
    if (!changes.length && !orderChanged) return undefined;
    return {
        changes,
        beforeOrder: orderChanged ? beforeOrder : undefined,
        afterOrder: orderChanged ? afterOrder : undefined,
    };
}

function applyCanvasHistoryPatch(snapshot: CanvasHistorySnapshot, patch: CanvasHistoryPatch, side: "before" | "after"): CanvasHistorySnapshot {
    return {
        nodes: patch.nodes ? applyNodeEntityPatch(snapshot.nodes, patch.nodes, side) : snapshot.nodes,
        connections: patch.connections ? applyEntityPatch(snapshot.connections, patch.connections, side) : snapshot.connections,
        chatSessions: patch.chatSessions ? applyEntityPatch(snapshot.chatSessions, patch.chatSessions, side) : snapshot.chatSessions,
        activeChatId: patch.activeChatId ? patch.activeChatId[side] : snapshot.activeChatId,
        canvasAppearance: patch.canvasAppearance ? patch.canvasAppearance[side] : snapshot.canvasAppearance,
        backgroundMode: patch.backgroundMode ? patch.backgroundMode[side] : snapshot.backgroundMode,
        showImageInfo: patch.showImageInfo ? patch.showImageInfo[side] : snapshot.showImageInfo,
    };
}

const GENERATION_RESULT_METADATA_KEYS = ["content", "storageKey", "assetId", "taskId", "status", "mediaVersions", "currentMediaVersionId", "naturalWidth", "naturalHeight", "videoPreview", "errorDetails", "generationErrorCode"] as const;

function sameGenerationResultFields(left?: CanvasNodeData["metadata"], right?: CanvasNodeData["metadata"]) {
    return GENERATION_RESULT_METADATA_KEYS.every((key) => left?.[key] === right?.[key]);
}

function mergeLiveGenerationResult(target: CanvasNodeData, live: CanvasNodeData): CanvasNodeData {
    const targetMeta = target.metadata || {};
    const liveMeta = live.metadata || {};
    const nextMeta = { ...targetMeta };
    for (const key of GENERATION_RESULT_METADATA_KEYS) {
        if (liveMeta[key] !== undefined) {
            (nextMeta as Record<string, unknown>)[key] = liveMeta[key];
        } else {
            delete (nextMeta as Record<string, unknown>)[key];
        }
    }
    return { ...target, metadata: nextMeta };
}

function applyNodeEntityPatch(current: CanvasNodeData[], patch: EntityPatch<CanvasNodeData>, side: "before" | "after") {
    const liveById = new Map(current.map((item) => [item.id, item]));
    const adaptedPatch: EntityPatch<CanvasNodeData> =
        side !== "before"
            ? patch
            : {
                  ...patch,
                  changes: patch.changes.map((change) => {
                      const beforeNode = change.before;
                      const afterNode = change.after;
                      const liveNode = liveById.get(change.id);
                      // Preserve newer completed generation outputs when undoing a pure geometry/layout/title edit.
                      if (!beforeNode || !afterNode || !liveNode) return change;
                      if (!sameGenerationResultFields(beforeNode.metadata, afterNode.metadata)) return change;
                      if (sameGenerationResultFields(liveNode.metadata, beforeNode.metadata)) return change;
                      if (liveNode.metadata?.status !== "success" && beforeNode.metadata?.status !== "loading") return change;
                      return { ...change, before: mergeLiveGenerationResult(beforeNode, liveNode) };
                  }),
              };
    return applyEntityPatch(current, adaptedPatch, side);
}

function applyEntityPatch<T extends { id: string }>(current: T[], patch: EntityPatch<T>, side: "before" | "after") {
    const byId = new Map(current.map((item) => [item.id, item]));
    patch.changes.forEach((change) => {
        const value = change[side];
        if (value) byId.set(change.id, value);
        else byId.delete(change.id);
    });

    // 成员增删时按补丁记录恢复精确顺序；仅内容变化时保留当前顺序，避免无意义数组抖动。
    const order = side === "before" ? patch.beforeOrder : patch.afterOrder;
    if (!order) return current.map((item) => byId.get(item.id)).filter((item): item is T => Boolean(item));
    const ordered: T[] = [];
    const placed = new Set<string>();
    for (const id of order) {
        const item = byId.get(id);
        if (!item || placed.has(id)) continue;
        placed.add(id);
        ordered.push(item);
    }
    // 保留补丁记录之后由远端同步或 Agent 插入的实体，按当前顺序追加而不静默丢弃。
    for (const item of current) {
        if (placed.has(item.id)) continue;
        const live = byId.get(item.id);
        if (!live) continue;
        placed.add(item.id);
        ordered.push(live);
    }
    return ordered;
}
