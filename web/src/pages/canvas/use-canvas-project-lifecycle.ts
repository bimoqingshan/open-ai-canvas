import { nanoid } from "nanoid";
import { workspacePath } from "@/lib/workspace-routes";
import { copyCanvasContent, copyCanvasLocalFiles } from "@/lib/canvas/canvas-project-copy";
import { useSkillLibraryAccess } from "@/lib/skill-access";
import { translate } from "@/i18n";
import { markAgentCanvasEntrance } from "@/lib/canvas/agent-canvas-entrance";
import { agentCanvasFocusTargets, type AgentCanvasFocus } from "@/lib/canvas/agent-canvas-focus";
import { mergeAgentCanvasEditor } from "@/lib/canvas/agent-canvas-patch";
import { sameCanvasContent } from "@/lib/canvas/canvas-content";
import { ensureCanvasRichTextMergerLoaded, isCanvasRichTextMergerLoaded, needsCanvasRichTextRebase, rebaseCanvasLocalEdits } from "@/lib/canvas/canvas-sync-rebase";
import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type MutableRefObject, type SetStateAction } from "react";
import { App } from "antd";
import { useLocation, useNavigate } from "react-router";
import { useShallow } from "zustand/react/shallow";

import { canvasAppearanceBaseTheme, canvasAppearanceForTheme, DEFAULT_CANVAS_BACKGROUND_MODE, normalizeCanvasAppearance, type CanvasAppearance } from "@/lib/canvas/canvas-appearance";
import type { CanvasBackgroundMode } from "@/lib/canvas-theme";
import { removeCanvasDrawing } from "@/lib/canvas/canvas-drawing-storage";
import { normalizeCanvasNodeTimestamps } from "@/lib/canvas/canvas-node-timestamps";
import { canvasPersistentNodes } from "@/lib/canvas/canvas-persistent-nodes";
import { hydrateAssistantImages, resetInterruptedGeneration } from "@/lib/canvas/canvas-project-generation";
import { listAddedSkills, type Skill } from "@/services/api/skills";
import { deleteCanvasProjectsWithRemoteSync, loadCanvasProjectForEditing, saveRemoteUserDataNow, prepareCanvasForCloudAction, subscribeAgentCanvasRefresh, refreshCanvasAfterAgent } from "@/services/user-data-sync";
import { getCanvasSyncStatus } from "@/services/api/user-data";
import { canvasEditLeases } from "@/services/canvas-edit-leases";
import { startCanvasSyncPolling } from "@/services/canvas-sync-polling";
import { subscribeCanvasRealtime } from "@/services/canvas-realtime";
import { assertCurrentUserSession, captureUserSession, getActiveUserScope } from "@/lib/user-scope";
import { waitForCanvasSync } from "@/lib/canvas/sync-recovery";
import { canvasDraftNavigationState, flushCanvasPersistenceJournal, flushCanvasStorePersistence, useCanvasStore, type CanvasProject } from "@/stores/canvas/use-canvas-store";
import { useCanvasThemeStore } from "@/stores/canvas/use-canvas-theme-store";
import { useSyncProgressStore } from "@/stores/use-sync-progress-store";
import { useUserStore } from "@/stores/use-user-store";
import type { CanvasAssistantSession, CanvasConnection, CanvasNodeData, ViewportTransform } from "@/types/canvas";
import type { CanvasHistorySnapshot } from "./use-canvas-history";
import { trackSiteTrafficAction } from "@/services/site-traffic";

type UseCanvasProjectLifecycleOptions = {
    projectId: string;
    projectLoaded: boolean;
    nodes: CanvasNodeData[];
    connections: CanvasConnection[];
    chatSessions: CanvasAssistantSession[];
    activeChatId: string | null;
    canvasAppearance: CanvasAppearance;
    backgroundMode: CanvasBackgroundMode;
    showImageInfo: boolean;
    viewport: ViewportTransform;
    nodesRef: MutableRefObject<CanvasNodeData[]>;
    connectionsRef: MutableRefObject<CanvasConnection[]>;
    chatSessionsRef: MutableRefObject<CanvasAssistantSession[]>;
    activeChatIdRef: MutableRefObject<string | null>;
    viewportRef: MutableRefObject<ViewportTransform>;
    historyPausedRef: MutableRefObject<boolean>;
    setNodes: Dispatch<SetStateAction<CanvasNodeData[]>>;
    setConnections: Dispatch<SetStateAction<CanvasConnection[]>>;
    setChatSessions: Dispatch<SetStateAction<CanvasAssistantSession[]>>;
    setActiveChatId: Dispatch<SetStateAction<string | null>>;
    setCanvasAppearance: Dispatch<SetStateAction<CanvasAppearance>>;
    setBackgroundMode: Dispatch<SetStateAction<CanvasBackgroundMode>>;
    setShowImageInfo: Dispatch<SetStateAction<boolean>>;
    setViewport: Dispatch<SetStateAction<ViewportTransform>>;
    setProjectLoaded: Dispatch<SetStateAction<boolean>>;
    resetHistory: (snapshot: CanvasHistorySnapshot) => void;
    syncRemoteHistory?: (nodes: CanvasNodeData[], connections: CanvasConnection[], extra?: Partial<Omit<CanvasHistorySnapshot, "nodes" | "connections">>) => void;
    cleanupAssetImages: (options?: unknown) => void;
    cleanupCanvasFiles: (extra?: unknown) => void;
};

export function useCanvasProjectLifecycle({
    projectId,
    projectLoaded,
    nodes,
    connections,
    chatSessions,
    activeChatId,
    canvasAppearance,
    backgroundMode,
    showImageInfo,
    viewport,
    nodesRef,
    connectionsRef,
    chatSessionsRef,
    activeChatIdRef,
    viewportRef,
    historyPausedRef,
    setNodes,
    setConnections,
    setChatSessions,
    setActiveChatId,
    setCanvasAppearance,
    setBackgroundMode,
    setShowImageInfo,
    setViewport,
    setProjectLoaded,
    resetHistory,
    syncRemoteHistory,
    cleanupAssetImages,
    cleanupCanvasFiles,
}: UseCanvasProjectLifecycleOptions) {
    const { message } = App.useApp();
    const navigate = useNavigate();
    const location = useLocation();
    const draftIntent = location.state?.canvasDraft;
    const hydrated = useCanvasStore((state) => state.hydrated);
    const sessionHydrated = useUserStore((state) => state.hydrated);
    const userId = useUserStore((state) => state.user?.id);
    const canUseSkills = useSkillLibraryAccess();
    const openProject = useCanvasStore((state) => state.openProject);
    const updateProject = useCanvasStore((state) => state.updateProject);
    const renameProject = useCanvasStore((state) => state.renameProject);
    const currentProject = useCanvasStore(
        useShallow((state) => {
            const project = state.projects.find((item) => item.id === projectId) || state.getDraftProject(projectId);
            if (!project) return undefined;
            return {
                id: project.id,
                projectId: project.projectId,
                title: project.title,
                revision: project.revision,
                starterMode: project.starterMode,
                previsScenes: project.previsScenes,
            };
        }),
    );
    const isDraft = useCanvasStore((state) => Boolean(state.getDraftProject(projectId)));
    const [addedSkills, setAddedSkills] = useState<Skill[]>([]);
    const [loadError, setLoadError] = useState("");
    const [loadAttempt, setLoadAttempt] = useState(0);
    const [agentFocus, setAgentFocus] = useState<{ projectId: string; focus: AgentCanvasFocus } | null>(null);
    const viewportSaveTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const pendingEditSyncTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const hasPendingEditSyncRef = useRef(false);

    const observedContentRef = useRef<CanvasHistorySnapshot | null>(null);
    const persistentNodesRef = useRef<CanvasNodeData[]>([]);
    const persistentNodes = useMemo(() => {
        persistentNodesRef.current = canvasPersistentNodes(nodes, persistentNodesRef.current);
        return persistentNodesRef.current;
    }, [nodes]);
    const editorReadyRef = useRef(false);
    const loadedProjectIdRef = useRef<string | null>(null);
    const canvasAppearanceRef = useRef(canvasAppearance);
    const backgroundModeRef = useRef(backgroundMode);
    const showImageInfoRef = useRef(showImageInfo);
    canvasAppearanceRef.current = canvasAppearance;
    backgroundModeRef.current = backgroundMode;
    showImageInfoRef.current = showImageInfo;
    const syncRemoteHistoryRef = useRef(syncRemoteHistory);
    const pendingRemoteSyncRef = useRef<{ project: CanvasProject; previous: CanvasProject | undefined; agentRefresh?: boolean } | null>(null);
    const syncingRemoteTokenRef = useRef(0);
    const remoteSyncRunSeqRef = useRef(0);
    const remoteSyncSeqRef = useRef(0);
    const mountedRef = useRef(true);
    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);
    canvasAppearanceRef.current = canvasAppearance;
    backgroundModeRef.current = backgroundMode;
    showImageInfoRef.current = showImageInfo;
    syncRemoteHistoryRef.current = syncRemoteHistory;

    useEffect(() => {
        const activeScope = getActiveUserScope();
        const projectScopeKey = `${activeScope}:${projectId}`;
        if (!hydrated || !sessionHydrated) {
            loadedProjectIdRef.current = null;
            editorReadyRef.current = false;
            observedContentRef.current = null;
            pendingRemoteSyncRef.current = null;
            syncingRemoteTokenRef.current = 0;
            remoteSyncSeqRef.current += 1;
            setProjectLoaded(false);
            return;
        }
        let cancelled = false;
        if (loadedProjectIdRef.current !== projectScopeKey) {
            editorReadyRef.current = false;
            pendingRemoteSyncRef.current = null;
            syncingRemoteTokenRef.current = 0;
            remoteSyncSeqRef.current += 1;
            loadedProjectIdRef.current = projectScopeKey;
        }
        // Keep load intent on the refs until this attempt finishes. React Strict
        // Mode remounts the effect; consuming the flags here would turn "load
        // latest" into a normal open and immediately recreate the conflict.
        const keepEditor = editorReadyRef.current;
        if (!keepEditor) {
            editorReadyRef.current = false;
            setProjectLoaded(false);
            setLoadError("");
            observedContentRef.current = null;
        }
        const applyRestoredProject = async (targetProject: CanvasProject) => {
            if (cancelled) return;
            const fallbackTheme = useCanvasThemeStore.getState().theme;
            const restoredAppearance = targetProject.appearance ? normalizeCanvasAppearance(targetProject.appearance, fallbackTheme) : canvasAppearanceForTheme(fallbackTheme);
            const initialNodes = normalizeCanvasNodeTimestamps(resetInterruptedGeneration(targetProject.nodes), {
                createdAt: targetProject.createdAt,
                updatedAt: targetProject.updatedAt,
            });
            const hasRichTextDocs = initialNodes.some((node) => (node.type === "text" || node.type === "script") && node.metadata?.richText?.type === "doc");
            const snapshot: CanvasHistorySnapshot = {
                nodes: initialNodes,
                connections: targetProject.connections,
                chatSessions: targetProject.chatSessions || [],
                activeChatId: targetProject.activeChatId || null,
                canvasAppearance: restoredAppearance,
                backgroundMode: targetProject.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                showImageInfo: targetProject.showImageInfo || false,
            };
            if (editorReadyRef.current && observedContentRef.current) {
                const observedProject = projectFromHistorySnapshot(targetProject, observedContentRef.current);
                const remoteProject = projectFromHistorySnapshot(targetProject, snapshot);
                if (sameCanvasContent(observedProject, remoteProject)) {
                    if (hasRichTextDocs) void ensureCanvasRichTextMergerLoaded().catch(() => undefined);
                    // 缓存秒开后远端内容未变：保留当前拖拽、未落盘视口缩放与撤销历史，元数据已由 store 更新。
                    setLoadError("");
                    return;
                }
                const buildEditorProject = (): CanvasProject => {
                    const liveViewport = isValidViewport(viewportRef.current) ? viewportRef.current : resolveSafeViewport(targetProject.viewport);
                    return {
                        ...remoteProject,
                        nodes: nodesRef.current,
                        connections: connectionsRef.current,
                        chatSessions: chatSessionsRef.current,
                        activeChatId: activeChatIdRef.current,
                        appearance: canvasAppearanceRef.current,
                        backgroundMode: backgroundModeRef.current,
                        showImageInfo: showImageInfoRef.current,
                        viewport: liveViewport,
                    };
                };
                if (!isCanvasRichTextMergerLoaded() && needsCanvasRichTextRebase(observedProject, remoteProject, buildEditorProject())) {
                    await ensureCanvasRichTextMergerLoaded().catch(() => undefined);
                    if (cancelled) return;
                }
                const liveViewport = isValidViewport(viewportRef.current) ? viewportRef.current : resolveSafeViewport(targetProject.viewport);
                const editorProject = buildEditorProject();
                const hasLiveLocalEdits = historyPausedRef.current || !sameCanvasContent(observedProject, editorProject);
                const mergedProject = hasLiveLocalEdits ? rebaseCanvasLocalEdits(observedProject, remoteProject, editorProject) : remoteProject;
                const mergedAppearance = mergedProject.appearance ? normalizeCanvasAppearance(mergedProject.appearance, fallbackTheme) : snapshot.canvasAppearance;
                const mergedSnapshot: CanvasHistorySnapshot = hasLiveLocalEdits
                    ? {
                          nodes: mergedProject.nodes,
                          connections: mergedProject.connections,
                          chatSessions: mergedProject.chatSessions || [],
                          activeChatId: mergedProject.activeChatId || null,
                          canvasAppearance: mergedAppearance,
                          backgroundMode: mergedProject.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                          showImageInfo: mergedProject.showImageInfo || false,
                      }
                    : snapshot;
                const historyTarget = historyPausedRef.current ? snapshot : mergedSnapshot;
                observedContentRef.current = snapshot;
                nodesRef.current = mergedSnapshot.nodes;
                connectionsRef.current = mergedSnapshot.connections;
                chatSessionsRef.current = mergedSnapshot.chatSessions;
                activeChatIdRef.current = mergedSnapshot.activeChatId;
                viewportRef.current = liveViewport;
                if (syncRemoteHistoryRef.current) {
                    syncRemoteHistoryRef.current(historyTarget.nodes, historyTarget.connections, {
                        chatSessions: historyTarget.chatSessions,
                        activeChatId: historyTarget.activeChatId,
                        canvasAppearance: historyTarget.canvasAppearance,
                        backgroundMode: historyTarget.backgroundMode,
                        showImageInfo: historyTarget.showImageInfo,
                    });
                } else {
                    resetHistory(historyTarget);
                }
                setNodes(mergedSnapshot.nodes);
                setConnections(mergedSnapshot.connections);
                setChatSessions(mergedSnapshot.chatSessions);
                setActiveChatId(mergedSnapshot.activeChatId);
                setCanvasAppearance(mergedSnapshot.canvasAppearance);
                useCanvasThemeStore.getState().setTheme(canvasAppearanceBaseTheme(mergedSnapshot.canvasAppearance, fallbackTheme));
                setBackgroundMode(mergedSnapshot.backgroundMode);
                setShowImageInfo(mergedSnapshot.showImageInfo);
                setLoadError("");
                return;
            }
            if (hasRichTextDocs) void ensureCanvasRichTextMergerLoaded().catch(() => undefined);
            observedContentRef.current = snapshot;
            chatSessionsRef.current = snapshot.chatSessions;
            activeChatIdRef.current = snapshot.activeChatId;
            const safeViewport = resolveSafeViewport(targetProject.viewport);
            nodesRef.current = snapshot.nodes;
            connectionsRef.current = snapshot.connections;
            viewportRef.current = safeViewport;
            setNodes(snapshot.nodes);
            setConnections(snapshot.connections);
            setChatSessions(snapshot.chatSessions);
            setActiveChatId(snapshot.activeChatId);
            setCanvasAppearance(snapshot.canvasAppearance);
            useCanvasThemeStore.getState().setTheme(canvasAppearanceBaseTheme(snapshot.canvasAppearance, fallbackTheme));
            setBackgroundMode(snapshot.backgroundMode);
            setShowImageInfo(snapshot.showImageInfo);
            setViewport(safeViewport);
            resetHistory(snapshot);
            editorReadyRef.current = true;
            setProjectLoaded(true);
        };

        const load = async () => {
            const store = useCanvasStore.getState();
            if (!store.openProject(projectId) && draftIntent?.id === projectId && draftIntent.scope === getActiveUserScope() && typeof draftIntent.title === "string") {
                store.createDraftProject(draftIntent.title, projectId);
            }
            let applyChain = Promise.resolve();
            const enqueueApply = (targetProject: CanvasProject) => {
                applyChain = applyChain.then(() => applyRestoredProject(targetProject));
                return applyChain;
            };
            const draft = store.getDraftProject(projectId);
            if (draft) {
                await enqueueApply(draft);
                return;
            }
            const cachedProject = store.projects.find((p) => p.id === projectId);
            if (cachedProject) {
                // 本地已有该画布的持久化缓存：先以本地数据秒开渲染，彻底消除白屏与等待
                await enqueueApply(cachedProject);
            }
            const loadedProject = await waitForCanvasSync(loadCanvasProjectForEditing(projectId, { onLoad: (project) => void enqueueApply(project) }));
            await applyChain;
            if (cancelled) return;
            if (!loadedProject) {
                if (!cachedProject) navigate(workspacePath("/canvas"), { replace: true });
                return;
            }
            const project = useCanvasStore.getState().projects.find((p) => p.id === projectId) || loadedProject;

            // 画布媒体由节点自己的视口观察器按需加载；打开时遍历并解析全部节点会让大画布形成 N+1 资源读取。
            void hydrateAssistantImages(project.chatSessions || [])
                .then((hydratedSessions) => {
                    if (!cancelled)
                        setChatSessions((current) => {
                            const merged = mergeHydratedSessions(current, hydratedSessions);
                            if (observedContentRef.current?.chatSessions === current) observedContentRef.current = { ...observedContentRef.current, chatSessions: merged };
                            return merged;
                        });
                })
                .catch(() => {
                    if (!cancelled) message.warning(translate("canvasPage.lifecycle.assistantAssetsRestoreFailed"));
                });
        };
        void load()
            .then(() => {
                if (cancelled) return;
            })
            .catch((error) => {
                if (cancelled) return;
                useSyncProgressStore.getState().setProjectProgress(projectId, {
                    phase: "pending",
                    errorKind: "network",
                    message: error instanceof Error ? translate("canvasPage.lifecycle.syncFailedWithReason", { error: error.message }) : translate("canvasPage.lifecycle.syncFailed"),
                });
                // A cached editor may have become ready during this very load.
                // Do not cover it with the cold-start error screen.
                if (editorReadyRef.current) setLoadError("");
                else setLoadError(error instanceof Error ? error.message : translate("canvasPage.lifecycle.loadFailed"));
            });
        return () => {
            cancelled = true;
        };
    }, [hydrated, sessionHydrated, userId, loadAttempt, message, navigate, openProject, projectId, resetHistory, setActiveChatId, setBackgroundMode, setCanvasAppearance, setChatSessions, setConnections, setNodes, setShowImageInfo, setViewport]);

    useEffect(() => {
        setAddedSkills([]);
        if (!projectLoaded || !canUseSkills) return;
        let cancelled = false;
        listAddedSkills()
            .then(({ skills }) => {
                if (!cancelled) setAddedSkills(skills);
            })
            .catch(() => {
                if (!cancelled) setAddedSkills([]);
            });
        return () => {
            cancelled = true;
        };
    }, [projectLoaded, canUseSkills, userId]);

    // 富文本合并器仅在存在富文本节点（line 159-161）或同步真正触发富文本变基时按需加载，避免无富文本画布同步拉取 356KB TipTap。

    const applySyncedRemoteProject = useCallback(
        async (project: CanvasProject, previous?: CanvasProject, options?: { agentRefresh?: boolean }) => {
            if (!projectLoaded || project.id !== projectId) return;
            if (syncingRemoteTokenRef.current !== 0) {
                pendingRemoteSyncRef.current = {
                    project,
                    previous: pendingRemoteSyncRef.current?.previous ?? previous,
                    agentRefresh: Boolean(pendingRemoteSyncRef.current?.agentRefresh || options?.agentRefresh),
                };
                return;
            }
            const runToken = ++remoteSyncRunSeqRef.current;
            syncingRemoteTokenRef.current = runToken;
            try {
                let currentProjectTarget = project;
                let currentPrevious = previous;
                let currentAgentRefresh = Boolean(options?.agentRefresh);
                while (true) {
                    const seq = ++remoteSyncSeqRef.current;
                    const fallbackTheme = useCanvasThemeStore.getState().theme;
                    const remoteSnapshot: CanvasHistorySnapshot = {
                        nodes: currentProjectTarget.nodes,
                        connections: currentProjectTarget.connections,
                        chatSessions: currentProjectTarget.chatSessions || [],
                        activeChatId: currentProjectTarget.activeChatId || null,
                        canvasAppearance: currentProjectTarget.appearance ? normalizeCanvasAppearance(currentProjectTarget.appearance, fallbackTheme) : canvasAppearanceForTheme(fallbackTheme),
                        backgroundMode: currentProjectTarget.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                        showImageInfo: currentProjectTarget.showImageInfo || false,
                    };
                    const buildEditor = () => ({
                        ...(currentPrevious || currentProjectTarget),
                        nodes: nodesRef.current,
                        connections: connectionsRef.current,
                        chatSessions: chatSessionsRef.current,
                        activeChatId: activeChatIdRef.current,
                        appearance: canvasAppearanceRef.current,
                        backgroundMode: backgroundModeRef.current,
                        showImageInfo: showImageInfoRef.current,
                    });
                    const targetScopeKey = `${getActiveUserScope()}:${currentProjectTarget.id}`;
                    if (currentPrevious && !isCanvasRichTextMergerLoaded() && needsCanvasRichTextRebase(currentPrevious, currentProjectTarget, buildEditor())) {
                        try {
                            await ensureCanvasRichTextMergerLoaded();
                        } catch (error) {
                            if (mountedRef.current && loadedProjectIdRef.current === targetScopeKey && remoteSyncSeqRef.current === seq) {
                                pendingRemoteSyncRef.current = {
                                    project: pendingRemoteSyncRef.current?.project ?? currentProjectTarget,
                                    previous: currentPrevious ?? pendingRemoteSyncRef.current?.previous,
                                    agentRefresh: Boolean(pendingRemoteSyncRef.current?.agentRefresh || currentAgentRefresh),
                                };
                            }
                            throw error;
                        }
                        if (!mountedRef.current || loadedProjectIdRef.current !== targetScopeKey || remoteSyncSeqRef.current !== seq) return;
                    }
                    if (historyPausedRef.current) {
                        pendingRemoteSyncRef.current = {
                            project: pendingRemoteSyncRef.current?.project ?? currentProjectTarget,
                            previous: currentPrevious ?? pendingRemoteSyncRef.current?.previous,
                            agentRefresh: Boolean(pendingRemoteSyncRef.current?.agentRefresh || currentAgentRefresh),
                        };
                        return;
                    }
                    const nextPending = pendingRemoteSyncRef.current;
                    pendingRemoteSyncRef.current = null;
                    observedContentRef.current = remoteSnapshot;
                    const editor = buildEditor();
                    const merged = currentPrevious ? rebaseCanvasLocalEdits(currentPrevious, currentProjectTarget, editor) : currentProjectTarget;
                    const appearance = merged.appearance ? normalizeCanvasAppearance(merged.appearance, fallbackTheme) : canvasAppearanceForTheme(fallbackTheme);
                    const snapshot: CanvasHistorySnapshot = {
                        nodes: merged.nodes,
                        connections: merged.connections,
                        chatSessions: merged.chatSessions || [],
                        activeChatId: merged.activeChatId || null,
                        canvasAppearance: appearance,
                        backgroundMode: merged.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                        showImageInfo: merged.showImageInfo || false,
                    };
                    if (currentAgentRefresh) {
                        const knownNodeIds = new Set(nodesRef.current.map((node) => node.id));
                        const knownConnectionIds = new Set(connectionsRef.current.map((connection) => connection.id));
                        markAgentCanvasEntrance(
                            snapshot.nodes.filter((node) => !knownNodeIds.has(node.id)).map((node) => node.id),
                            snapshot.connections.filter((connection) => !knownConnectionIds.has(connection.id)).map((connection) => connection.id),
                        );
                    }
                    nodesRef.current = snapshot.nodes;
                    connectionsRef.current = snapshot.connections;
                    chatSessionsRef.current = snapshot.chatSessions;
                    activeChatIdRef.current = snapshot.activeChatId;
                    canvasAppearanceRef.current = snapshot.canvasAppearance;
                    backgroundModeRef.current = snapshot.backgroundMode;
                    showImageInfoRef.current = snapshot.showImageInfo;
                    if (syncRemoteHistoryRef.current) {
                        syncRemoteHistoryRef.current(snapshot.nodes, snapshot.connections, {
                            chatSessions: snapshot.chatSessions,
                            activeChatId: snapshot.activeChatId,
                            canvasAppearance: snapshot.canvasAppearance,
                            backgroundMode: snapshot.backgroundMode,
                            showImageInfo: snapshot.showImageInfo,
                        });
                    } else {
                        resetHistory(snapshot);
                    }
                    setNodes(snapshot.nodes);
                    setConnections(snapshot.connections);
                    setChatSessions(snapshot.chatSessions);
                    setActiveChatId(snapshot.activeChatId);
                    setCanvasAppearance(snapshot.canvasAppearance);
                    setBackgroundMode(snapshot.backgroundMode);
                    setShowImageInfo(snapshot.showImageInfo);
                    setLoadError("");
                    if (currentAgentRefresh) {
                        const focus = agentCanvasFocusTargets(currentPrevious, currentProjectTarget);
                        if (focus) {
                            const liveById = new Map(snapshot.nodes.map((node) => [node.id, node]));
                            const focusNodes = focus.nodes.map((node) => liveById.get(node.id)).filter((node): node is CanvasNodeData => Boolean(node));
                            if (focusNodes.length) setAgentFocus({ projectId: currentProjectTarget.id, focus: { ...focus, nodes: focusNodes } });
                        }
                    }
                    if (!nextPending) break;
                    currentProjectTarget = nextPending.project;
                    currentPrevious = nextPending.previous;
                    currentAgentRefresh = Boolean(nextPending.agentRefresh);
                }
            } finally {
                if (syncingRemoteTokenRef.current === runToken) syncingRemoteTokenRef.current = 0;
            }
        },
        [historyPausedRef, nodesRef, connectionsRef, chatSessionsRef, activeChatIdRef, projectId, projectLoaded, resetHistory, setActiveChatId, setBackgroundMode, setCanvasAppearance, setChatSessions, setConnections, setNodes, setShowImageInfo],
    );

    const flushPendingRemoteSync = useCallback(() => {
        if (historyPausedRef.current || syncingRemoteTokenRef.current !== 0) return;
        const pending = pendingRemoteSyncRef.current;
        if (!pending) return;
        pendingRemoteSyncRef.current = null;
        void applySyncedRemoteProject(pending.project, pending.previous, { agentRefresh: pending.agentRefresh }).catch((error) => console.warn("同步远端画布失败", error));
    }, [applySyncedRemoteProject, historyPausedRef]);

    useEffect(() => {
        if (nodes.some((node) => (node.type === "text" || node.type === "script") && node.metadata?.richText?.type === "doc")) {
            void ensureCanvasRichTextMergerLoaded().catch(() => undefined);
        }
    }, [nodes]);

    useEffect(
        () =>
            subscribeAgentCanvasRefresh((project, previous, source) => {
                if (!projectLoaded || project.id !== projectId) return;
                if (historyPausedRef.current || syncingRemoteTokenRef.current !== 0) {
                    // 拖拽/框选/缩放或异步远端同步期间暂存远端同步或 Agent 刷新（保留最早基线），完成后再与本地编辑 rebase。
                    pendingRemoteSyncRef.current = {
                        project,
                        previous: pendingRemoteSyncRef.current?.previous ?? previous,
                        agentRefresh: Boolean(pendingRemoteSyncRef.current?.agentRefresh || source !== "sync"),
                    };
                    return;
                }
                if (source === "sync") {
                    void applySyncedRemoteProject(project, previous).catch((error) => console.warn("同步远端画布失败", error));
                    return;
                }
                // Merge only server-changed fields so dragging/editing other nodes can
                // continue while Agent media tasks complete. Same-field conflicts fail.
                const merged = previous ? mergeAgentCanvasEditor(previous, project, nodesRef.current, connectionsRef.current) : project;
                if (observedContentRef.current) {
                    const observed = observedContentRef.current;
                    // Advance only the observed server fields; edits in live refs still
                    // differ from this baseline and must be persisted by the effect below.
                    const baseline = previous ? mergeAgentCanvasEditor(previous, project, observed.nodes, observed.connections) : project;
                    observedContentRef.current = { ...observed, nodes: baseline.nodes, connections: baseline.connections };
                }
                // 在新节点第一次渲染之前登记入场顺序，节点挂载时直接带着错开的延迟出现。
                const knownNodeIds = new Set(nodesRef.current.map((node) => node.id));
                const knownConnectionIds = new Set(connectionsRef.current.map((connection) => connection.id));
                markAgentCanvasEntrance(
                    merged.nodes.filter((node) => !knownNodeIds.has(node.id)).map((node) => node.id),
                    merged.connections.filter((connection) => !knownConnectionIds.has(connection.id)).map((connection) => connection.id),
                );
                nodesRef.current = merged.nodes;
                connectionsRef.current = merged.connections;
                syncRemoteHistory?.(merged.nodes, merged.connections);
                setNodes(merged.nodes);
                setConnections(merged.connections);
                const focus = agentCanvasFocusTargets(previous, project);
                if (focus) {
                    // 镜头跟随编辑器里的实际位置：用户可能正拖着其中某个节点。
                    const liveById = new Map(merged.nodes.map((node) => [node.id, node]));
                    const nodes = focus.nodes.map((node) => liveById.get(node.id)).filter((node): node is CanvasNodeData => Boolean(node));
                    if (nodes.length) setAgentFocus({ projectId: project.id, focus: { ...focus, nodes } });
                }
            }),
        [applySyncedRemoteProject, connectionsRef, historyPausedRef, nodesRef, projectId, projectLoaded, setConnections, setNodes, syncRemoteHistory],
    );

    useEffect(() => {
        if (isDraft || !currentProject || !draftIntent) return;
        const { canvasDraft: _draft, ...state } = location.state;
        navigate(`${location.pathname}${location.search}${location.hash}`, { replace: true, state });
    }, [currentProject, draftIntent, isDraft, location, navigate]);

    useEffect(() => {
        if (!projectLoaded || !sessionHydrated || isDraft) return;
        const scope = getActiveUserScope();
        let connected = false;
        let agentActive = false;
        // Lease maintenance must continue independently of remote notifications.
        let ticking = false;
        const tick = async () => {
            if (ticking || scope !== getActiveUserScope() || navigator.onLine === false) return;
            if (typeof document !== "undefined" && document.hidden) return;
            if (!canvasEditLeases.hasOwned(projectId)) return;
            ticking = true;
            try {
                await canvasEditLeases.tick(projectId);
            } finally {
                ticking = false;
            }
        };
        const leaseTimer = setInterval(() => {
            void tick();
        }, 2000);
        const onVisibilityChange = () => {
            if (typeof document !== "undefined" && !document.hidden) void tick();
        };
        if (typeof document !== "undefined") document.addEventListener("visibilitychange", onVisibilityChange);
        void tick();
        let sawFirstConnect = false;
        let initialWelcomeInvalidatePending = false;
        let initialPollStarted = false;
        const stop = startCanvasSyncPolling(
            async (signal) => {
                initialPollStarted = true;
                if (scope !== getActiveUserScope()) return;
                const token = canvasEditLeases.statusToken(projectId);
                const status = await getCanvasSyncStatus(projectId, signal);
                if (signal.aborted || scope !== getActiveUserScope()) return;
                agentActive = Boolean(status.agent);
                canvasEditLeases.status(projectId, status, token);
                const current = useCanvasStore.getState().openProject(projectId);
                // Agent 运行时 SSE 增量会先把本地 revision 推前；轮询响应落后时不应再拉整份快照。
                if (current && (!Number.isSafeInteger(current.revision) || status.revision > current.revision!)) await refreshCanvasAfterAgent(projectId, "sync");
            },
            undefined,
            {
                interval: () => (connected && !agentActive ? 30000 : 2000),
                listen: (wake) =>
                    subscribeCanvasRealtime(projectId, (state, event) => {
                        const disconnected = connected && !state.connected;
                        if (!sawFirstConnect && state.connected && event === "connection") {
                            sawFirstConnect = true;
                            initialWelcomeInvalidatePending = true;
                            queueMicrotask(() => {
                                initialWelcomeInvalidatePending = false;
                            });
                        }
                        connected = state.connected;
                        if (event === "invalidate" && initialWelcomeInvalidatePending) {
                            initialWelcomeInvalidatePending = false;
                            if (initialPollStarted) return;
                        }
                        if (event === "invalidate" || disconnected) wake();
                    }),
            },
        );
        return () => {
            stop();
            clearInterval(leaseTimer);
            if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibilityChange);
        };
    }, [isDraft, projectId, projectLoaded, sessionHydrated, userId]);

    const syncPendingEdits = useCallback(
        (options?: { immediate?: boolean }) => {
            const immediate = options?.immediate === true;
            if (pendingEditSyncTimerRef.current) {
                clearTimeout(pendingEditSyncTimerRef.current);
                pendingEditSyncTimerRef.current = null;
            }
            hasPendingEditSyncRef.current = false;
            if (!projectLoaded) return;
            if (!immediate && historyPausedRef.current) return;
            const pendingRemote = pendingRemoteSyncRef.current;
            if (pendingRemote) {
                if (!immediate) {
                    flushPendingRemoteSync();
                    return;
                }
                pendingRemoteSyncRef.current = null;
                const durableLocalNodes = canvasPersistentNodes(nodesRef.current, persistentNodesRef.current);
                persistentNodesRef.current = durableLocalNodes;
                const localEditor: CanvasProject = {
                    ...pendingRemote.project,
                    nodes: durableLocalNodes,
                    connections: connectionsRef.current,
                    chatSessions: chatSessionsRef.current,
                    activeChatId: activeChatIdRef.current,
                    appearance: canvasAppearanceRef.current,
                    backgroundMode: backgroundModeRef.current,
                    showImageInfo: showImageInfoRef.current,
                };
                const merged = pendingRemote.previous ? rebaseCanvasLocalEdits(pendingRemote.previous, pendingRemote.project, localEditor) : localEditor;
                const fallbackTheme = document.documentElement.classList.contains("dark") ? "dark" : "light";
                const appearance = merged.appearance ? normalizeCanvasAppearance(merged.appearance, fallbackTheme) : canvasAppearanceForTheme(fallbackTheme);
                const mergedSnapshot: CanvasHistorySnapshot = {
                    nodes: merged.nodes,
                    connections: merged.connections,
                    chatSessions: merged.chatSessions || [],
                    activeChatId: merged.activeChatId || null,
                    canvasAppearance: appearance,
                    backgroundMode: merged.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE,
                    showImageInfo: merged.showImageInfo || false,
                };
                observedContentRef.current = mergedSnapshot;
                persistentNodesRef.current = mergedSnapshot.nodes;
                if (mountedRef.current) {
                    nodesRef.current = mergedSnapshot.nodes;
                    connectionsRef.current = mergedSnapshot.connections;
                    chatSessionsRef.current = mergedSnapshot.chatSessions;
                    activeChatIdRef.current = mergedSnapshot.activeChatId;
                    canvasAppearanceRef.current = mergedSnapshot.canvasAppearance;
                    backgroundModeRef.current = mergedSnapshot.backgroundMode;
                    showImageInfoRef.current = mergedSnapshot.showImageInfo;
                    if (syncRemoteHistoryRef.current) {
                        syncRemoteHistoryRef.current(mergedSnapshot.nodes, mergedSnapshot.connections, {
                            chatSessions: mergedSnapshot.chatSessions,
                            activeChatId: mergedSnapshot.activeChatId,
                            canvasAppearance: mergedSnapshot.canvasAppearance,
                            backgroundMode: mergedSnapshot.backgroundMode,
                            showImageInfo: mergedSnapshot.showImageInfo,
                        });
                    } else {
                        resetHistory(mergedSnapshot);
                    }
                    setNodes(mergedSnapshot.nodes);
                    setConnections(mergedSnapshot.connections);
                    setChatSessions(mergedSnapshot.chatSessions);
                    setActiveChatId(mergedSnapshot.activeChatId);
                    setCanvasAppearance(mergedSnapshot.canvasAppearance);
                    setBackgroundMode(mergedSnapshot.backgroundMode);
                    setShowImageInfo(mergedSnapshot.showImageInfo);
                }
                const mergedPatch = {
                    nodes: mergedSnapshot.nodes,
                    connections: mergedSnapshot.connections,
                    chatSessions: mergedSnapshot.chatSessions,
                    activeChatId: mergedSnapshot.activeChatId,
                    appearance: mergedSnapshot.canvasAppearance,
                    backgroundMode: mergedSnapshot.backgroundMode,
                    showImageInfo: mergedSnapshot.showImageInfo,
                };
                const stored = useCanvasStore.getState().projects.find((project) => project.id === projectId);
                if (stored && sameCanvasPatch(stored, mergedPatch)) return;
                updateProject(projectId, mergedPatch);
                return;
            }
            const durableNodes = canvasPersistentNodes(nodesRef.current, persistentNodesRef.current);
            persistentNodesRef.current = durableNodes;
            const snapshot = {
                nodes: durableNodes,
                connections: connectionsRef.current,
                chatSessions: chatSessionsRef.current,
                activeChatId: activeChatIdRef.current,
                canvasAppearance: canvasAppearanceRef.current,
                backgroundMode: backgroundModeRef.current,
                showImageInfo: showImageInfoRef.current,
            };
            if (!observedContentRef.current || sameCanvasHistorySnapshot(observedContentRef.current, snapshot)) return;
            observedContentRef.current = snapshot;
            const patch = {
                nodes: durableNodes,
                connections: snapshot.connections,
                chatSessions: snapshot.chatSessions,
                activeChatId: snapshot.activeChatId,
                appearance: snapshot.canvasAppearance,
                backgroundMode: snapshot.backgroundMode,
                showImageInfo: snapshot.showImageInfo,
            };
            const stored = useCanvasStore.getState().projects.find((project) => project.id === projectId);
            // 远端结果投影到编辑器不是一次本地编辑，避免改写时间戳并触发反向保存。
            if (stored && sameCanvasPatch(stored, patch)) return;
            updateProject(projectId, patch);
        },
        [activeChatIdRef, chatSessionsRef, connectionsRef, flushPendingRemoteSync, historyPausedRef, nodesRef, projectId, projectLoaded, updateProject],
    );

    useEffect(() => {
        if (!projectLoaded || historyPausedRef.current) return;
        if (pendingEditSyncTimerRef.current) clearTimeout(pendingEditSyncTimerRef.current);
        hasPendingEditSyncRef.current = true;
        pendingEditSyncTimerRef.current = setTimeout(() => {
            pendingEditSyncTimerRef.current = null;
            syncPendingEdits();
        }, 350);
        return () => {
            if (pendingEditSyncTimerRef.current) {
                clearTimeout(pendingEditSyncTimerRef.current);
                pendingEditSyncTimerRef.current = null;
            }
        };
    }, [activeChatId, backgroundMode, canvasAppearance, chatSessions, connections, historyPausedRef, persistentNodes, projectLoaded, showImageInfo, syncPendingEdits]);

    useEffect(() => {
        if (!projectLoaded) return;
        const flushNow = () => {
            let flushed = false;
            if (pendingEditSyncTimerRef.current || hasPendingEditSyncRef.current || pendingRemoteSyncRef.current || historyPausedRef.current) {
                if (pendingEditSyncTimerRef.current) {
                    clearTimeout(pendingEditSyncTimerRef.current);
                    pendingEditSyncTimerRef.current = null;
                }
                syncPendingEdits({ immediate: true });
                flushed = true;
            }
            if (viewportSaveTimerRef.current) {
                clearTimeout(viewportSaveTimerRef.current);
                viewportSaveTimerRef.current = null;
                updateProject(projectId, { viewport: viewportRef.current });
                flushed = true;
            }
            if (flushed) {
                // Module-level pagehide listener in use-canvas-store.ts runs before this component's
                // listener in DOM FIFO order, so flush the recovery journal and IndexedDB queue again.
                flushCanvasPersistenceJournal(getActiveUserScope());
                void flushCanvasStorePersistence().catch(() => undefined);
            }
        };
        const onVisibility = () => {
            if (document.visibilityState === "hidden") flushNow();
        };
        window.addEventListener("pagehide", flushNow);
        window.addEventListener("blur", flushNow);
        document.addEventListener("visibilitychange", onVisibility);
        return () => {
            window.removeEventListener("pagehide", flushNow);
            window.removeEventListener("blur", flushNow);
            document.removeEventListener("visibilitychange", onVisibility);
        };
    }, [historyPausedRef, projectId, projectLoaded, syncPendingEdits, updateProject, viewportRef]);

    useEffect(() => {
        if (!projectLoaded) return;
        if (viewportSaveTimerRef.current) clearTimeout(viewportSaveTimerRef.current);
        viewportSaveTimerRef.current = setTimeout(() => {
            updateProject(projectId, { viewport: viewportRef.current });
            viewportSaveTimerRef.current = null;
        }, 500);
        return () => {
            if (viewportSaveTimerRef.current) clearTimeout(viewportSaveTimerRef.current);
        };
    }, [projectId, projectLoaded, updateProject, viewport, viewportRef]);

    useEffect(
        () => () => {
            if (!projectLoaded) return;
            if (pendingEditSyncTimerRef.current || hasPendingEditSyncRef.current || pendingRemoteSyncRef.current || historyPausedRef.current) {
                syncPendingEdits({ immediate: true });
            }
            if (viewportSaveTimerRef.current) clearTimeout(viewportSaveTimerRef.current);
            updateProject(projectId, { viewport: viewportRef.current });
        },
        [projectId, projectLoaded, syncPendingEdits, updateProject, viewportRef],
    );

    const deleteCurrentProject = useCallback(async () => {
        const drawingIds = nodesRef.current.flatMap((node) => (node.type === "drawing" && node.metadata?.drawingId ? [node.metadata.drawingId] : []));
        try {
            await deleteCanvasProjectsWithRemoteSync([projectId]);
        } catch (error) {
            message.error(error instanceof Error ? translate("canvasPage.lifecycle.deleteFailedWithReason", { error: error.message }) : translate("canvasPage.lifecycle.deleteFailed"));
            return;
        }
        if (drawingIds.length) {
            void Promise.all(drawingIds.map((drawingId) => removeCanvasDrawing(projectId, drawingId))).catch(() => message.warning(translate("canvasPage.lifecycle.drawingCacheCleanupFailed")));
        }
        cleanupAssetImages();
        navigate(workspacePath("/canvas"));
    }, [cleanupAssetImages, message, navigate, nodesRef, projectId]);

    const renameCurrentProject = useCallback(
        (title: string) => {
            renameProject(projectId, title);
            if (useCanvasStore.getState().getDraftProject(projectId)) return;
            // 标题是画布列表和分享入口的元数据，重命名后立即提交，避免只停留在浏览器缓存。
            void saveRemoteUserDataNow(projectId).catch((error) => {
                // 后台同步状态统一显示在同步面板，避免每次重试都打断编辑。
                void error;
            });
        },
        [message, projectId, renameProject],
    );

    const persistLocalEdits = useCallback(
        async (options: { flush?: boolean } = {}) => {
            const durableNodes = canvasPersistentNodes(nodesRef.current, observedContentRef.current?.nodes);
            const liveChatSessions = chatSessionsRef.current;
            const liveActiveChatId = activeChatIdRef.current;
            const liveAppearance = canvasAppearanceRef.current;
            const liveBackgroundMode = backgroundModeRef.current;
            const liveShowImageInfo = showImageInfoRef.current;
            const snapshot = {
                nodes: durableNodes,
                connections: connectionsRef.current,
                chatSessions: liveChatSessions,
                activeChatId: liveActiveChatId,
                canvasAppearance: liveAppearance,
                backgroundMode: liveBackgroundMode,
                showImageInfo: liveShowImageInfo,
            };
            if (observedContentRef.current && !sameCanvasHistorySnapshot(observedContentRef.current, snapshot)) {
                updateProject(projectId, {
                    nodes: durableNodes,
                    connections: connectionsRef.current,
                    chatSessions: liveChatSessions,
                    activeChatId: liveActiveChatId,
                    appearance: liveAppearance,
                    backgroundMode: liveBackgroundMode,
                    showImageInfo: liveShowImageInfo,
                    viewport: viewportRef.current,
                });
                observedContentRef.current = snapshot;
            } else {
                updateProject(projectId, { viewport: viewportRef.current });
            }
            if (options.flush !== false) await waitForCanvasSync(flushCanvasStorePersistence());
        },
        [activeChatIdRef, chatSessionsRef, connectionsRef, nodesRef, projectId, updateProject, viewportRef],
    );

    const navigationRef = useRef<AbortController | null>(null);
    useEffect(() => () => navigationRef.current?.abort(), [projectId]);
    const navigateCanvas = useCallback(
        async (action: { type: "switch"; id: string } | { type: "library" | "copy" | "create" }) => {
            if (navigationRef.current || !projectLoaded || historyPausedRef.current) return false;
            const controller = new AbortController();
            navigationRef.current = controller;
            const scope = getActiveUserScope();
            try {
                const session = captureUserSession();
                await persistLocalEdits();
                assertCurrentUserSession(session);
                if (controller.signal.aborted) return false;
                if (action.type === "library") {
                    navigate(workspacePath("/canvas"));
                    return true;
                }
                const store = useCanvasStore.getState();
                const id = action.type === "switch" ? action.id : nanoid();
                if (action.type === "create") {
                    const draftCount = Object.values(store.drafts).filter((draft) => draft.scope === scope).length;
                    store.createDraftProject(translate("canvasPage.lifecycle.defaultCanvasName", { index: store.projects.length + draftCount + 1 }), id);
                }
                if (action.type === "copy") {
                    const source = store.openProject(projectId);
                    if (!source) throw new Error("当前画布已关闭");
                    const patch = copyCanvasContent(source);
                    await copyCanvasLocalFiles(source, id, session, controller.signal);
                    assertCurrentUserSession(session);
                    if (controller.signal.aborted) return false;
                    store.createDraftProject(`${source.title.slice(0, 115)} 副本`, id);
                    store.updateProject(id, patch);
                    store.materializeDraft(id);
                    // 先完成副本的持久化，再进入会按 ID 请求远端快照的编辑页。
                    await waitForCanvasSync(flushCanvasStorePersistence());
                    assertCurrentUserSession(session);
                    if (controller.signal.aborted) return false;
                    if (userId) {
                        try {
                            await saveRemoteUserDataNow(id);
                        } catch {
                            assertCurrentUserSession(session);
                            if (!controller.signal.aborted) message.warning("副本已保存在本机，等待同步到云端");
                        }
                        assertCurrentUserSession(session);
                        if (controller.signal.aborted) return false;
                    }
                }
                navigate(workspacePath(`/canvas/${encodeURIComponent(id)}`), { state: store.getDraftProject(id) ? canvasDraftNavigationState(id) : undefined });
                return true;
            } catch (error) {
                if (!controller.signal.aborted && scope === getActiveUserScope()) message.error(error instanceof Error ? `画布操作失败，${error.message}` : "画布操作失败，请重试");
                return false;
            } finally {
                navigationRef.current = null;
            }
        },
        [historyPausedRef, message, navigate, persistLocalEdits, projectId, projectLoaded, userId],
    );

    const createAndOpenProject = useCallback(() => {
        trackSiteTrafficAction("new_canvas");
        return navigateCanvas({ type: "create" });
    }, [navigateCanvas]);

    const saveCanvasProject = useCallback(
        async (options: { requireRemote?: boolean; forPublish?: boolean } = {}): Promise<boolean> => {
            try {
                await persistLocalEdits({ flush: false });
                useCanvasStore.getState().materializeDraft(projectId);
                await waitForCanvasSync(flushCanvasStorePersistence());
            } catch (error) {
                if (options.forPublish) throw error;
                console.warn("画布本地持久化暂未完成", error);
            }
            try {
                if (options.requireRemote === false) {
                    await saveRemoteUserDataNow(projectId, { retryMissingResources: true });
                } else {
                    await prepareCanvasForCloudAction(projectId);
                }
                if (!options.forPublish) message.success(translate("canvasPage.lifecycle.savedToCloud"));
                return true;
            } catch (error) {
                if (options.forPublish) throw error;
                message.error(error instanceof Error ? error.message : "画布保存失败");
                return false;
            }
        },
        [message, persistLocalEdits, projectId],
    );

    const clearCanvasFiles = useCallback(() => {
        cleanupCanvasFiles({ projectId, nodes: [], chatSessions: [] });
    }, [cleanupCanvasFiles, projectId]);

    return {
        loadError,
        retryLoad: () => setLoadAttempt((attempt) => attempt + 1),
        addedSkills: canUseSkills ? addedSkills : [],
        agentFocus: agentFocus?.projectId === projectId ? agentFocus.focus : null,
        clearCanvasFiles,
        createAndOpenProject,
        navigateCanvas,
        currentProject,
        deleteCurrentProject,
        renameCurrentProject,
        saveCanvasProject,
        persistLocalEdits,
        flushPendingRemoteSync,
        syncPendingEdits,
        updateProject,
    };
}

function isValidViewport(rawViewport: unknown): rawViewport is ViewportTransform {
    return Boolean(
        rawViewport &&
        typeof rawViewport === "object" &&
        typeof (rawViewport as ViewportTransform).x === "number" &&
        Number.isFinite((rawViewport as ViewportTransform).x) &&
        typeof (rawViewport as ViewportTransform).y === "number" &&
        Number.isFinite((rawViewport as ViewportTransform).y) &&
        typeof (rawViewport as ViewportTransform).k === "number" &&
        Number.isFinite((rawViewport as ViewportTransform).k) &&
        (rawViewport as ViewportTransform).k > 0,
    );
}

function resolveSafeViewport(rawViewport: ViewportTransform | null | undefined): ViewportTransform {
    return isValidViewport(rawViewport) ? rawViewport : { x: 0, y: 0, k: 1 };
}

function projectFromHistorySnapshot(base: CanvasProject, snapshot: CanvasHistorySnapshot): CanvasProject {
    return {
        ...base,
        nodes: snapshot.nodes,
        connections: snapshot.connections,
        chatSessions: snapshot.chatSessions,
        activeChatId: snapshot.activeChatId,
        appearance: snapshot.canvasAppearance,
        backgroundMode: snapshot.backgroundMode,
        showImageInfo: snapshot.showImageInfo,
    };
}

function sameCanvasHistorySnapshot(left: CanvasHistorySnapshot, right: CanvasHistorySnapshot) {
    return (
        left.nodes === right.nodes &&
        left.connections === right.connections &&
        left.chatSessions === right.chatSessions &&
        left.activeChatId === right.activeChatId &&
        left.canvasAppearance === right.canvasAppearance &&
        left.backgroundMode === right.backgroundMode &&
        left.showImageInfo === right.showImageInfo
    );
}

function sameCanvasPatch(project: CanvasProject, patch: Pick<CanvasProject, "nodes" | "connections" | "chatSessions" | "activeChatId" | "backgroundMode" | "showImageInfo"> & { appearance: CanvasProject["appearance"] }) {
    return (
        project.nodes === patch.nodes &&
        project.connections === patch.connections &&
        project.chatSessions === patch.chatSessions &&
        project.activeChatId === patch.activeChatId &&
        project.appearance === patch.appearance &&
        project.backgroundMode === patch.backgroundMode &&
        project.showImageInfo === patch.showImageInfo
    );
}

function mergeHydratedSessions(currentSessions: CanvasAssistantSession[], hydratedSessions: CanvasAssistantSession[]) {
    const hydratedById = new Map(hydratedSessions.map((session) => [session.id, session]));
    return currentSessions.map((session) => {
        const hydrated = hydratedById.get(session.id);
        if (!hydrated) return session;
        const hydratedMessages = new Map(hydrated.messages.map((message) => [message.id, message]));
        return {
            ...session,
            messages: session.messages.map((message) => {
                const hydratedMessage = hydratedMessages.get(message.id);
                if (!hydratedMessage || !message.references?.length) return message;
                const hydratedReferences = new Map((hydratedMessage.references || []).map((reference) => [reference.id, reference]));
                return {
                    ...message,
                    references: message.references.map((reference) => {
                        const hydratedReference = hydratedReferences.get(reference.id);
                        return hydratedReference ? { ...reference, dataUrl: hydratedReference.dataUrl, storageKey: hydratedReference.storageKey } : reference;
                    }),
                };
            }),
        };
    });
}
