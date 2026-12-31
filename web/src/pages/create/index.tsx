import { workspacePath, workspaceTeamId } from "@/lib/workspace-routes";
import { useCreationSkills } from "./use-creation-skills";
import { creationVideoIssue, creationVideoMetadata, creationVideoRequirements, useCreationFrames, type FrameSlot, type FrameSelection } from "./creation-video-frames";
import { lazy, memo, Suspense, useCallback, useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";
import { App, Button, Spin } from "antd";
import { Tooltip } from "@/components/ui/base/tooltip";
import { History, Maximize2, PenLine } from "lucide-react";
import { AnimatePresence, motion, useReducedMotion } from "motion/react";
import { useLocation, useNavigate } from "react-router";
import { useTranslation } from "react-i18next";

import type { AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import type { CanvasAudioSettingKey } from "@/components/canvas/canvas-audio-settings-popover";
import { generationErrorCode, generationErrorMessage } from "@/lib/generation-error";
import { creationMessageMayHaveExternalMediaResult } from "@/lib/creation-message-recovery";
import { useGenerationBatchLimit } from "@/lib/generation-batch-limit";
import { isGenerationCostUncertainError } from "@/lib/canvas/canvas-generation-batch";
import { imageParameterRequest } from "@/lib/image-parameters";
import { creationResultAssetIds, creationResultStorageKeysForMessage } from "@/lib/canvas/canvas-asset-handoff";
import { getActiveUserScope, GUEST_SCOPE, scopedStorageKey } from "@/lib/user-scope";
import { audioUploadTitleFromFileName } from "@/lib/audio-upload-title";
import { continueCreationConversationOnCanvas } from "@/services/creation-canvas-conversation";
import { useAuthEntry } from "@/hooks/use-auth-entry";
import { useExternalAssetSources } from "@/hooks/use-external-asset-sources";
import { LEGACY_TEXT_THINKING_CONFIG, isThinkingLevel, resolveThinkingLevel, thinkingLevelsFor, type ThinkingLevel, type ThinkingRequest } from "@/lib/text-thinking";
import { modelCapabilityConfigFor, videoDurationAllowed, videoDurationOptions } from "@/lib/model-capabilities";
import { preserveImageSettings as normalizeImageValue, mediaSettingIssues } from "@/lib/media-settings";
import { modelGroupReferenceLimits, resolveCompatibleModel, mergedImageCapabilityConfig, type ModelRequirements } from "@/lib/model-selection";
import type { BackendGenerationResult } from "@/services/api/generation-task";
import type { GenerationTask } from "@/services/api/task-center";
import { loadCreationConversations, pendingCreationTaskIds, removeCreationConversationSnapshot, updateCreationConversationSnapshot } from "@/services/creation-conversation-store";
import { readCreationConversationSnapshot, writeCreationConversationSnapshot } from "@/services/creation-conversation-snapshot";
import { localForageStorageForScope, rawDocumentStorage } from "@/lib/localforage-storage";
import { saveDocument } from "@/lib/partitioned-document";
import { creationHistoryAPI } from "@/services/api/creation-history";
import { CreationHistorySync, CREATION_HISTORY_SYNC_KEY, type HistorySyncStatus } from "@/services/creation-history-sync";
import { creationHistoryMedia, restoreHistoryMedia } from "@/services/creation-history-media";
import { resolveModelChannel, resolveModelRequestConfig, selectableModelsByCapability, useConfigStore, useEffectiveConfig } from "@/stores/use-config-store";
import { useCreationPreferencesStore } from "@/stores/use-creation-preferences-store";
import { flushAssetStorePersistence, useAssetStore } from "@/stores/use-asset-store";
import { loadAssetsForUse, localSavedRemotePendingMessage, saveRemoteUserDataNow } from "@/services/user-data-sync";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useThemePack } from "@/themes/use-theme-pack";
import { cn } from "@/lib/utils";
import { useUserStore } from "@/stores/use-user-store";
import type { PromptOptimizerProvider } from "@/lib/plugins/plugin-types";
import { promptOptimizerPlugin, PROMPT_OPTIMIZER_PLUGIN_ID } from "@/lib/plugins/builtin/prompt-optimizer";
import { createPluginHostContext } from "@/services/plugin-host";
import { usePluginStore } from "@/stores/use-plugin-store";
import {
    buildCreationMentionReferences,
    expandCreationPrompt,
    creationReferenceIssue,
    removeCreationReferenceTokens,
    replaceCreationAttachmentReference,
    selectedCreationReferences,
    creationSkillIssue,
    pinnedCreationSkills,
    creationHistoryReferences,
    type CreationReference,
} from "./creation-references";
import {
    creationAttachmentFromAudio,
    creationAttachmentFromDocument,
    creationAttachmentFromImage,
    creationAttachmentFromVideo,
    creationAttachmentKind,
    creationAudioAsset,
    creationImageAsset,
    creationMediaAspectRatio,
    creationVideoAsset,
    removeCreationAttachment,
    splitCreationAttachments,
    type CreationAttachment,
} from "./creation-assets";
import { creationLibraryDisabledReason, creationLibrarySelectionToAttachments, creationPickerMediaKinds, creationPickerMode } from "./creation-library";
import { defaultCreationMode, modeLabels, type CreationConversation, type CreationMessage, type CreationMode, type CreationRetryContext, type CreationSettings, type CreationShotRailEntry, type CreationStatus } from "./creation-types";
import {
    attachCreationTaskContexts,
    completedCreationGenerationTask,
    conversationTimestamp,
    creationMessageNeedsResultSync,
    creationShotRail,
    creationVideoShotOrdinal,
    isImageAttachment,
    isVideoAttachment,
    materializeCreationTaskResults,
    newConversation,
    newMessage,
    reconcileCreationTaskMessages,
    type PersistedCreationTask,
} from "./creation-conversations";
import "@/styles/features/creation-workspace.css";
import { CreationComposer, CreationModeCard, CreationModeDropdown, CreationWorkspaceToolbar, creationAssetCategoryLabels } from "./creation-workspace";
import { CreationEmptySuggest, CreationInputChoice, type CreationInputChange } from "./creation-workspace-empty";
import { CreationHistoryDrawer } from "./creation-workspace-history";
import { buildCreationAssetIndex, CreationMessageView, type CreationAssetIndex } from "./creation-workspace-messages";
import { appendCreationReference, creationAttachmentFromResult, type CreationImageDrag, type CreationReferenceDrop } from "./creation-reference-drop";
import { declaredInspirationSources } from "@/lib/inspirations/catalog";
import { fillablePrompt } from "@/lib/inspirations/resolve";
import { CreationRecentCanvases } from "./creation-recent-canvases";
import { CreationAgentEntry } from "./creation-agent-entry";
import { CreationHistoryConflicts } from "./creation-history-conflicts";
import { createCreationSubmitGate } from "./creation-submit-gate";
import { useCreationConversationRoute } from "./use-creation-conversation-route";
import { useCreationDraftSession } from "./use-creation-draft-session";
import { creationVideoConfig, creationVideoSettings } from "./creation-generation-config";
import { takeHomeCreation } from "./creation-home-launch";
import { trackSiteTrafficAction } from "@/services/site-traffic";

const AssetLibraryPickerModal = lazy(() => import("@/components/assets/asset-library-picker-modal").then((module) => ({ default: module.AssetLibraryPickerModal })));
const InspirationHall = lazy(() => import("@/pages/inspirations"));
const loadCreationRuntime = () => import("./creation-runtime");
type CreationRuntime = Awaited<ReturnType<typeof loadCreationRuntime>>;

const TEXT_STREAMING_PREF_KEY = "creation.composer.text-streaming";
// 思考档位按模型分别记住：{ [model]: level }。只存小型 UI 偏好。
const TEXT_THINKING_LEVELS_PREF_KEY = "creation.composer.text-thinking-levels";

function readThinkingLevelPrefs(): Record<string, ThinkingLevel> {
    try {
        const raw = window.localStorage.getItem(scopedStorageKey(TEXT_THINKING_LEVELS_PREF_KEY)) ?? window.localStorage.getItem(TEXT_THINKING_LEVELS_PREF_KEY);
        const parsed = JSON.parse(raw || "{}") as Record<string, unknown>;
        return Object.fromEntries(Object.entries(parsed).filter((entry): entry is [string, ThinkingLevel] => isThinkingLevel(entry[1])));
    } catch {
        return {};
    }
}

function writeThinkingLevelPrefs(value: Record<string, ThinkingLevel>) {
    try {
        window.localStorage.setItem(scopedStorageKey(TEXT_THINKING_LEVELS_PREF_KEY), JSON.stringify(value));
    } catch {
        // 存储不可用：仅当前会话生效
    }
}

function readComposerPref(key: string, fallback: boolean): boolean {
    try {
        const stored = window.localStorage.getItem(scopedStorageKey(key)) ?? window.localStorage.getItem(key);
        return stored === null ? fallback : stored === "1";
    } catch {
        return fallback;
    }
}
function writeComposerPref(key: string, value: boolean) {
    try {
        window.localStorage.setItem(scopedStorageKey(key), value ? "1" : "0");
    } catch {
        // 存储不可用（隐私模式/禁用）：仅当前会话生效，忽略
    }
}

const conversationDrafts = new WeakMap<AbortSignal, { conversationId: string; mode: CreationMode; prompt: string; attachments: CreationAttachment[]; references: CreationReference[]; frames: FrameSelection; skillIDs: string[] }>();

function inputConflicts(change: CreationInputChange, mode: CreationMode, prompt: string, attachments: CreationAttachment[]) {
    const changesPrompt = change.prompt !== undefined && Boolean(prompt.trim()) && change.prompt !== prompt;
    const changesReferences = change.mode !== mode && attachments.length > 0;
    return { changesPrompt, changesReferences, needsChoice: changesPrompt || changesReferences };
}

export default function CreatePage() {
    const { t } = useTranslation();
    const location = useLocation();
    const inspirationLaunch = location.state as { inspirationPrompt?: unknown; inspirationMode?: unknown; homeCreationId?: unknown } | null;
    const launchMode =
        inspirationLaunch?.inspirationMode === "image" || inspirationLaunch?.inspirationMode === "video" || inspirationLaunch?.inspirationMode === "audio" || inspirationLaunch?.inspirationMode === "text" ? inspirationLaunch.inspirationMode : undefined;
    const launchPrompt = typeof inspirationLaunch?.inspirationPrompt === "string" ? inspirationLaunch.inspirationPrompt : undefined;
    const homeCreationId = typeof inspirationLaunch?.homeCreationId === "string" ? inspirationLaunch.homeCreationId : "";
    const [agentMode, setAgentMode] = useState(false);
    const { message: toast, modal } = App.useApp();
    const navigate = useNavigate();
    const [openingCanvas, setOpeningCanvas] = useState(false);
    const openingCanvasRef = useRef(false);
    const brandName = useAppearanceStore((state) => state.appearance.brandName);
    const themeHomeHeading = useThemePack()?.copy?.homeHeading;
    const config = useEffectiveConfig();
    const composerPreferencesHydrated = useCreationPreferencesStore((state) => state.hydrated);
    const rememberMode = useCreationPreferencesStore((state) => state.rememberMode);
    const rememberImageSettings = useCreationPreferencesStore((state) => state.rememberImageSettings);
    const rememberVideoSettings = useCreationPreferencesStore((state) => state.rememberVideoSettings);
    const initialComposerPreferences = useCreationPreferencesStore.getState().preferences;
    const promptOptimizerInstallation = usePluginStore((state) => state.installations.find((item) => item.manifest.id === PROMPT_OPTIMIZER_PLUGIN_ID));
    const promptOptimizerEnabled = usePluginStore((state) => state.pluginStates[PROMPT_OPTIMIZER_PLUGIN_ID]?.effectiveEnabled ?? Boolean(state.installations.find((item) => item.manifest.id === PROMPT_OPTIMIZER_PLUGIN_ID)?.enabled));
    const promptOptimizerProvider = useMemo<PromptOptimizerProvider | null>(() => {
        if (!promptOptimizerEnabled || !promptOptimizerInstallation || !promptOptimizerPlugin.createPromptOptimizer) return null;
        return promptOptimizerPlugin.createPromptOptimizer(createPluginHostContext(promptOptimizerPlugin, promptOptimizerInstallation, config));
    }, [config, promptOptimizerEnabled, promptOptimizerInstallation]);
    const updateConfig = useConfigStore((state) => state.updateConfig);
    const assets = useAssetStore((state) => state.assets);
    const creationAssetIndex = useMemo(() => buildCreationAssetIndex(assets), [assets]);
    const addAsset = useAssetStore((state) => state.addAsset);
    const userId = useUserStore((state) => state.user?.id || null);
    const userSessionHydrated = useUserStore((state) => state.hydrated);
    // 一次可选张数按账号同时任务数，硬上限仍为 15；每张图仍拆成独立任务提交。
    const imageBatchLimit = Math.min(15, useGenerationBatchLimit());
    const activeConversationScope = getActiveUserScope();
    const initialConversationSnapshot = userSessionHydrated ? readCreationConversationSnapshot<CreationConversation>(activeConversationScope) : null;
    const draftSession = useCreationDraftSession();
    const requestedConversation = new URLSearchParams(location.search).get("conversation");
    const [initialDraft] = useState(() => {
        if (!draftSession || homeCreationId) return;
        const draft = conversationDrafts.get(draftSession.signal);
        if (!draft || (requestedConversation && requestedConversation !== draft.conversationId)) return;
        if (!initialConversationSnapshot?.some((item) => item.id === draft.conversationId)) return;
        if (launchPrompt === undefined) return { ...draft, pending: null };
        // 从独立灵感大厅返回时，先恢复草稿，再确认是否应用新的提示和模式。
        const incoming = { mode: launchMode || draft.mode, prompt: launchPrompt };
        if (inputConflicts(incoming, draft.mode, draft.prompt, draft.attachments).needsChoice) return { ...draft, pending: incoming };
        return { ...draft, ...incoming, pending: null };
    });
    const [conversations, setConversations] = useState<CreationConversation[]>(() => initialConversationSnapshot || []);
    const conversationsRef = useRef<CreationConversation[]>(initialConversationSnapshot || []);
    const conversationsScopeRef = useRef<string | null>(initialConversationSnapshot ? activeConversationScope : null);
    const [activeId, setActiveId] = useState(() => initialDraft?.conversationId || initialConversationSnapshot?.[0]?.id || "");
    const activeIdRef = useRef(activeId);
    const [hydrated, setHydrated] = useState(() => Boolean(initialConversationSnapshot?.length));
    const [conversationStorageReady, setConversationStorageReady] = useState(false);
    const [conversationStorageError, setConversationStorageError] = useState("");
    const [conversationLoadAttempt, setConversationLoadAttempt] = useState(0);
    const historySessionRef = useRef<CreationHistorySync | null>(null);
    const historyTimerRef = useRef<number | null>(null);
    const persistHistoryTimerRef = useRef<number | null>(null);
    const lastSavedConversationsRef = useRef<CreationConversation[] | null>(null);
    const mountedRef = useRef(true);
    const remoteHistorySnapshots = useRef(new WeakSet<CreationConversation[]>());
    const [historySync, setHistorySync] = useState<HistorySyncStatus>({ phase: "local" });
    const inspirationSourcesVisible = useUserStore((state) => state.features.inspirationSourcesVisible);
    const [conversationScope, setConversationScope] = useState<string | null>(() => (initialConversationSnapshot ? activeConversationScope : null));
    const [mode, setMode] = useState<CreationMode>(() => initialDraft?.mode || launchMode || (workspaceTeamId ? "text" : initialComposerPreferences.mode || defaultCreationMode));
    const [prompt, setPrompt] = useState(() => initialDraft?.prompt ?? launchPrompt ?? "");
    const [attachments, setAttachments] = useState<CreationAttachment[]>(initialDraft?.attachments || []);
    const promptRef = useRef(prompt);
    const attachmentsRef = useRef(attachments);
    const [draftReferences, setDraftReferences] = useState<CreationReference[]>(initialDraft?.references || []);
    const skills = useCreationSkills(initialDraft?.skillIDs);
    const { enabled: canUseSkills, installed: addedSkills, selectedIDs, setSelectedIDs } = skills;
    const frames = useCreationFrames(mode, attachments, initialDraft?.frames);
    const { selection: frameSelection, setSelection: setFrameSelection, setPicker: setFramePicker } = frames;
    const [ratio, setRatio] = useState("16:9");
    const [seconds, setSeconds] = useState("6");
    const [quality, setQuality] = useState("auto");
    const [imageResolution, setImageResolution] = useState("auto");
    const [imageParameters, setImageParameters] = useState("{}");
    const [videoQuality, setVideoQuality] = useState(config.vquality || "720");
    const [count, setCount] = useState(String(Math.max(1, Math.min(4, Number(config.count) || 1))));
    const countRef = useRef(count);
    countRef.current = count;
    const [textStreaming, setTextStreaming] = useState(() => readComposerPref(TEXT_STREAMING_PREF_KEY, true));
    const [textThinkingPrefs, setTextThinkingPrefs] = useState(readThinkingLevelPrefs);
    const [busy, setBusy] = useState(false);
    const [referenceReplacementBusy, setReferenceReplacementBusy] = useState(false);
    const [referenceDropBusy, setReferenceDropBusy] = useState(false);
    const referenceDropLock = useRef(false);
    const [historyOpen, setHistoryOpen] = useState(false);
    const { openAuth } = useAuthEntry();
    const [libraryOpen, setLibraryOpen] = useState(false);
    const [pendingInputChange, setPendingInputChange] = useState<CreationInputChange | null>(initialDraft?.pending ?? null);
    const teamTextLibrary = Boolean(workspaceTeamId) && mode === "text";
    const requireCreationLogin = useCallback(() => {
        if (useUserStore.getState().user) return true;
        setLibraryOpen(false);
        openAuth({ preferDialog: true });
        return false;
    }, [openAuth]);
    const openReferenceLibrary = () => {
        if (!requireCreationLogin()) return;
        setLibraryOpen(true);
    };
    const externalAssetSources = useExternalAssetSources(libraryOpen && !workspaceTeamId);
    const activeAbortControllersRef = useRef(new Set<AbortController>());
    const submittingControllerRef = useRef<AbortController | null>(null);
    const composerFocusRef = useRef<HTMLTextAreaElement>(null);
    const threadScrollRef = useRef<HTMLElement>(null);
    const launchpadRef = useRef<HTMLElement>(null);
    const reducedMotion = useReducedMotion();
    const [launchpadCondensed, setLaunchpadCondensed] = useState(false);
    const followLatestMessageRef = useRef(true);
    const taskSyncWarningRef = useRef(false);
    const activeGenerationTaskIdsRef = useRef(new Set<string>());
    const retryPreparingRef = useRef(new Set<string>());
    const submitGateRef = useRef(createCreationSubmitGate());
    const pendingRetryRef = useRef<{ context: CreationRetryContext; lockKey: string } | null>(null);
    const [retrySequence, setRetrySequence] = useState(0);
    const [homeSubmission, setHomeSubmission] = useState<{ conversationId: string; scope: string; model: string; thinking: ThinkingRequest } | null>(null);
    // 递增即重建恢复监听：订阅服务会缓存已结束的任务快照，任务被重新拉起或交接时需要重新订阅。
    const [recoveryEpoch, setRecoveryEpoch] = useState(0);
    const resultRefreshIdsRef = useRef(new Set<string>());
    const [resultRefreshIds, setResultRefreshIds] = useState<ReadonlySet<string>>(() => new Set());
    const resultRefreshControllersRef = useRef(new Set<AbortController>());
    const [composerPreferencesInitialized, setComposerPreferencesInitialized] = useState(false);
    const composerPrefScopeRef = useRef(activeConversationScope);
    const skipNextStreamingPrefWriteRef = useRef(false);
    const textStreamingRef = useRef(textStreaming);
    textStreamingRef.current = textStreaming;
    promptRef.current = prompt;
    attachmentsRef.current = attachments;

    const activeConversation = useMemo(() => (conversationScope === activeConversationScope ? conversations.find((item) => item.id === activeId) || conversations[0] : undefined), [activeConversationScope, activeId, conversationScope, conversations]);
    const DEFAULT_VISIBLE_THREAD_MESSAGES = 40;
    const [visibleMessageCount, setVisibleMessageCount] = useState(DEFAULT_VISIBLE_THREAD_MESSAGES);
    useEffect(() => {
        setVisibleMessageCount(DEFAULT_VISIBLE_THREAD_MESSAGES);
    }, [activeConversation?.id]);
    const totalMessages = activeConversation?.messages.length || 0;
    const visibleMessageStart = Math.max(0, totalMessages - visibleMessageCount);
    const historyConversations = useMemo(
        () => conversations.filter((conversation) => conversation.id === activeId || conversation.messages.length > 0).sort((left, right) => conversationTimestamp(right.updatedAt) - conversationTimestamp(left.updatedAt)),
        [activeId, conversations],
    );
    const preferredModel = homeSubmission?.model ?? (mode === "text" ? config.textModel : mode === "image" ? config.imageModel : mode === "audio" ? config.audioModel : config.videoModel);
    const hasPrompt = Boolean(prompt.trim());
    const modelRequirements = useMemo<ModelRequirements>(() => {
        if (mode === "video")
            return {
                ...creationVideoRequirements(frameSelection.mode, attachments, hasPrompt),
                videoSeconds: seconds,
                options: { size: ratio, videoSeconds: Number(seconds), vquality: videoQuality },
            };
        const imageCount = attachments.filter(isImageAttachment).length;
        return {
            capability: mode,
            input: {
                textCount: hasPrompt ? 1 : 0,
                imageCount,
                videoCount: attachments.filter(isVideoAttachment).length,
                audioCount: attachments.filter((attachment) => creationAttachmentKind(attachment) === "audio").length,
                characterCount: 0,
            },
            imageSize: mode === "image" ? ratio : undefined,
            options:
                mode === "image"
                    ? (imageParameterRequest(modelCapabilityConfigFor(config, preferredModel).image!, { ...config, size: ratio, imageResolution, quality, count, imageParameters }) ?? {
                          size: ratio,
                          imageResolution,
                          quality,
                          count: Number(count),
                          transparentBackground: config.transparentBackground === "true",
                      })
                    : {},
        };
    }, [attachments, config, preferredModel, count, hasPrompt, imageResolution, imageParameters, mode, quality, ratio, seconds, videoQuality, frameSelection.mode]);
    const selectedModel = resolveCompatibleModel(config, preferredModel, modelRequirements) || preferredModel;
    const generationConfig = useMemo(
        () =>
            mode === "video"
                ? creationVideoConfig(config, selectedModel, { ratio, seconds, videoQuality })
                : mode === "image"
                  ? { ...config, model: selectedModel, imageModel: selectedModel, size: ratio, quality, imageResolution, imageParameters, count }
                  : config,
        [config, mode, ratio, seconds, selectedModel, videoQuality, quality, imageResolution, imageParameters, count],
    );
    const imageProfile = useMemo(() => modelCapabilityConfigFor(config, selectedModel).image!, [config, selectedModel]);
    const videoProfile = useMemo(() => modelCapabilityConfigFor(config, selectedModel).video!, [config, selectedModel]);
    const textThinkingConfig = useMemo(() => (mode === "text" ? modelCapabilityConfigFor(config, selectedModel).text?.thinking || LEGACY_TEXT_THINKING_CONFIG : undefined), [config, mode, selectedModel]);
    const textThinkingLevels = useMemo(() => thinkingLevelsFor(textThinkingConfig), [textThinkingConfig]);
    // 记住的档位已不被模型支持时按后端同一规则就近取档；没记住时用模型默认值。
    const textThinkingLevel = resolveThinkingLevel(textThinkingConfig, textThinkingPrefs[selectedModel] || "auto");
    const textThinkingRequest = textThinkingPrefs[selectedModel] || "auto";
    const setTextThinkingLevel = (level: ThinkingRequest) => {
        setTextThinkingPrefs((current) => {
            const next = { ...current };
            if (isThinkingLevel(level)) next[selectedModel] = level;
            else delete next[selectedModel];
            writeThinkingLevelPrefs(next);
            return next;
        });
    };
    // 同名逻辑模型可能把文生视频、图生视频和全模态参考拆到不同路由。
    // 入口需要展示整个模型组的引用能力，添加素材后再由兼容路由选择具体模型。
    const videoReferenceLimits = useMemo(() => (mode === "video" ? modelGroupReferenceLimits(config, preferredModel || selectedModel, "video") || { maxImages: 0, maxVideos: 0, maxAudios: 0 } : undefined), [config, mode, preferredModel, selectedModel]);
    const maxReferences = mode === "video" ? (videoReferenceLimits?.maxImages || 0) + (videoReferenceLimits?.maxVideos || 0) + (videoReferenceLimits?.maxAudios || 0) : mode === "image" ? imageProfile.references.maxImages : 6;
    const referenceImageSize = useMemo(() => {
        const imageAttachments = attachments.filter(isImageAttachment);
        if (imageAttachments.length !== 1) return undefined;
        const { width, height } = imageAttachments[0];
        if (typeof width !== "number" || typeof height !== "number" || width <= 0 || height <= 0) return undefined;
        return { width, height };
    }, [attachments]);
    const mentionReferences = useMemo(
        () =>
            buildCreationMentionReferences(
                canUseSkills ? addedSkills : [],
                frames.ordered,
                draftReferences.filter((reference) => canUseSkills || (reference.kind !== "skill" && !reference.skill)),
            ),
        [addedSkills, frames.ordered, draftReferences, canUseSkills],
    );
    const isEmpty = !activeConversation?.messages.length;

    const draftOwner = useRef(draftSession);
    useLayoutEffect(() => {
        const previous = draftOwner.current;
        draftOwner.current = draftSession;
        if (previous !== draftSession || activeIdRef.current !== activeId) setPendingInputChange(null);
        if (previous && previous.userId !== GUEST_SCOPE && previous.signal !== draftSession?.signal) {
            setPrompt("");
            setAttachments([]);
            setDraftReferences([]);
            setFrameSelection({ mode: "auto" });
            setFramePicker(undefined);
            setLibraryOpen(false);
            return;
        }
        if (!draftSession || draftSession.signal.aborted || !conversationStorageReady || !activeId || conversationScope !== activeConversationScope) return;
        if (homeCreationId || (requestedConversation && requestedConversation !== activeId)) return;
        if (prompt || attachments.length || draftReferences.length || selectedIDs.length || frameSelection.mode !== "auto") {
            conversationDrafts.set(draftSession.signal, { conversationId: activeId, mode, prompt, attachments, references: draftReferences, skillIDs: selectedIDs, frames: frameSelection });
        } else {
            conversationDrafts.delete(draftSession.signal);
        }
    }, [draftSession, conversationStorageReady, activeId, conversationScope, activeConversationScope, homeCreationId, requestedConversation, mode, prompt, attachments, draftReferences, selectedIDs, frameSelection]);

    // 空首页从顶部开始；有消息的对话由跟随消息逻辑管理滚动。
    useLayoutEffect(() => {
        if (!hydrated || !isEmpty) return;
        const frame = window.requestAnimationFrame(() => {
            threadScrollRef.current?.scrollTo({ top: 0, behavior: "auto" });
        });
        return () => window.cancelAnimationFrame(frame);
    }, [activeId, hydrated, isEmpty]);
    const pendingTaskIds = useMemo(() => pendingCreationTaskIds(conversations), [conversations]);
    const recoveryTaskKey = useMemo(() => {
        const ids = pendingTaskIds.filter((id) => !activeGenerationTaskIdsRef.current.has(id));
        return ids.length ? `${recoveryEpoch}:${ids.join("|")}` : "";
    }, [pendingTaskIds, recoveryEpoch]);
    const videoShots = useMemo(() => creationShotRail(activeConversation?.messages || []), [activeConversation]);
    const jumpToShot = (shot: CreationShotRailEntry) => {
        const id = shot.result?.id;
        if (!id || !activeConversation) return;
        const targetIndex = activeConversation.messages.findIndex((item) => item.id === id);
        if (targetIndex >= 0 && targetIndex < visibleMessageStart) {
            setVisibleMessageCount(Math.max(DEFAULT_VISIBLE_THREAD_MESSAGES, activeConversation.messages.length - targetIndex));
            window.requestAnimationFrame(() => {
                window.requestAnimationFrame(() => {
                    document.getElementById(`creation-shot-${id}`)?.scrollIntoView({ block: "start", behavior: "smooth" });
                });
            });
            return;
        }
        document.getElementById(`creation-shot-${id}`)?.scrollIntoView({ block: "start", behavior: "smooth" });
    };

    useEffect(() => {
        if (composerPrefScopeRef.current === activeConversationScope) return;
        composerPrefScopeRef.current = activeConversationScope;
        const nextStreaming = readComposerPref(TEXT_STREAMING_PREF_KEY, true);
        skipNextStreamingPrefWriteRef.current = nextStreaming !== textStreamingRef.current;
        setTextStreaming(nextStreaming);
        setTextThinkingPrefs(readThinkingLevelPrefs());
        setComposerPreferencesInitialized(false);
    }, [activeConversationScope]);

    useEffect(() => {
        if (skipNextStreamingPrefWriteRef.current) {
            skipNextStreamingPrefWriteRef.current = false;
            return;
        }
        writeComposerPref(TEXT_STREAMING_PREF_KEY, textStreaming);
    }, [textStreaming]);
    useEffect(() => {
        if (!composerPreferencesHydrated || composerPreferencesInitialized) return;
        const saved = useCreationPreferencesStore.getState().preferences;
        const nextMode = initialDraft?.conversationId === activeId ? mode : launchMode || (workspaceTeamId ? saved.mode || "text" : saved.mode || defaultCreationMode);
        setMode(nextMode);
        if (nextMode === "image" && saved.image) {
            if (saved.image.ratio) setRatio(saved.image.ratio);
            if (saved.image.quality) setQuality(saved.image.quality);
            if (saved.image.count) setCount(saved.image.count);
        }
        if (nextMode === "video" && saved.video) {
            if (saved.video.ratio) setRatio(saved.video.ratio);
            if (saved.video.seconds) setSeconds(saved.video.seconds);
            if (saved.video.videoQuality) setVideoQuality(saved.video.videoQuality);
        }
        setComposerPreferencesInitialized(true);
    }, [composerPreferencesHydrated, composerPreferencesInitialized]);

    useEffect(() => {
        if (!composerPreferencesHydrated || !composerPreferencesInitialized || homeSubmission || mode !== "image") return;
        const saved = useCreationPreferencesStore.getState().preferences.image;
        // 优先恢复用户上次选择；只有当前模型不支持该值时，normalizeImageValue 才回退到模型默认值。
        const normalized = normalizeImageValue(
            imageProfile,
            {
                size: saved?.ratio || imageProfile.size.default,
                quality: saved?.quality || imageProfile.quality.default,
                imageResolution: saved?.imageResolution,
                imageParameters: saved?.imageParameters,
                count: saved?.count || countRef.current,
            },
            resolveModelRequestConfig(config, selectedModel).interfaceType,
        );
        setRatio(normalized.size);
        setQuality(normalized.quality);
        setImageResolution(normalized.imageResolution || imageProfile.resolution.default);
        setImageParameters(normalized.imageParameters || "{}");
        // 恢复上次张数时按账号同时任务数 clamp，不再被单模型 maxOutputs(=1) 压回 1。
        setCount(String(Math.max(1, Math.min(imageBatchLimit, Math.floor(Number(saved?.count || countRef.current)) || 1))));
    }, [composerPreferencesHydrated, composerPreferencesInitialized, mode, selectedModel, imageProfile]);

    useEffect(() => {
        if (!composerPreferencesHydrated || !composerPreferencesInitialized || homeSubmission || mode !== "video") return;
        const saved = useCreationPreferencesStore.getState().preferences.video;
        // 恢复旧消息或偏好时使用与最终提交相同的目标协议适配。
        const normalized = creationVideoSettings(config, selectedModel, saved);
        setSeconds(normalized.seconds);
        setRatio(normalized.ratio);
        setVideoQuality(normalized.videoQuality);
    }, [composerPreferencesHydrated, composerPreferencesInitialized, mode, selectedModel, videoProfile]);

    const selectedReferences = selectedCreationReferences(prompt, mentionReferences, selectedIDs);
    const referenceIssue =
        creationReferenceIssue(attachments, mode, maxReferences, videoReferenceLimits, Boolean(workspaceTeamId)) ||
        creationVideoIssue(config, selectedModel, modelRequirements, frames) ||
        creationSkillIssue(prompt, selectedReferences, selectedIDs, addedSkills, skills.ready);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    useEffect(() => {
        if (!userSessionHydrated) return;
        const scope = getActiveUserScope();
        const controller = new AbortController();
        const active = () => !controller.signal.aborted && getActiveUserScope() === scope && (useUserStore.getState().user?.id || null) === userId;
        const storage = localForageStorageForScope(scope);
        const docStorage = rawDocumentStorage(scope);
        const writeHistoryDocument = async (items: CreationConversation[], header: Record<string, unknown>, previous?: CreationConversation[]) => {
            const run = async () => {
                await saveDocument(docStorage, CREATION_HISTORY_SYNC_KEY, await docStorage.getItem(CREATION_HISTORY_SYNC_KEY), "conversations", items, header, previous);
            };
            if (typeof navigator !== "undefined" && navigator.locks) {
                await navigator.locks.request(scopedStorageKey(CREATION_HISTORY_SYNC_KEY, scope), run);
            } else {
                await run();
            }
        };
        setConversationStorageReady(false);
        setConversationStorageError("");
        setHydrated(false);
        const display = (items: CreationConversation[]) => {
            if (!mountedRef.current || !active()) return;
            const next = items.map((item) => ({ ...item, messages: item.messages.map(restoreHistoryMedia) }));
            // 未发过消息的对话不会进入云端历史，恢复列表时保留仍在编辑的对话身份。
            const current = conversationsRef.current.find((item) => item.id === activeIdRef.current);
            if (current && conversationsScopeRef.current === scope && !next.some((item) => item.id === current.id)) {
                if (!current.messages.length && (!next.length || (draftSession && conversationDrafts.get(draftSession.signal)?.conversationId === current.id))) {
                    next.unshift(current);
                } else if (current.messages.length) {
                    setPrompt("");
                    setAttachments([]);
                    setDraftReferences([]);
                    setSelectedIDs([]);
                    setFrameSelection({ mode: "auto" });
                }
            }
            if (!next.length) next.push(newConversation());
            remoteHistorySnapshots.current.add(next);
            lastSavedConversationsRef.current = next;
            conversationsRef.current = next;
            conversationsScopeRef.current = scope;
            writeCreationConversationSnapshot(scope, next);
            setConversations(next);
            setActiveId((current) => (next.some((item) => item.id === current) ? current : next[0].id));
            setConversationScope(scope);
        };
        const session = new CreationHistorySync({
            read: async () => await storage.getItem(CREATION_HISTORY_SYNC_KEY),
            readLegacy: () => loadCreationConversations<CreationConversation>(scope),
            write: async (value) => {
                await storage.setItem(CREATION_HISTORY_SYNC_KEY, value);
            },
            writeDocument: writeHistoryDocument,
            api: creationHistoryAPI(scope, controller.signal),
            prepare: creationHistoryMedia(scope, controller.signal, active),
            cloud: Boolean(userId),
            active,
            onChange: display,
            onStatus: (status) => {
                if (mountedRef.current && active()) setHistorySync(status);
            },
        });
        historySessionRef.current = session;
        void session
            .load()
            .then((items) => {
                if (!mountedRef.current || !active()) return;
                display(items);
                setConversationStorageReady(true);
                setHydrated(true);
                void session.sync();
            })
            .catch((error: unknown) => {
                if (mountedRef.current && active()) setConversationStorageError(error instanceof Error ? error.message : "读取本地创作记录失败");
            });
        const refresh = () => {
            if (mountedRef.current && active() && !document.hidden && document.visibilityState !== "hidden") void session.sync();
        };
        window.addEventListener("online", refresh);
        window.addEventListener("focus", refresh);
        document.addEventListener("visibilitychange", refresh);
        return () => {
            if (persistHistoryTimerRef.current) {
                window.clearTimeout(persistHistoryTimerRef.current);
                persistHistoryTimerRef.current = null;
                const latest = conversationsRef.current;
                if (active() && conversationsScopeRef.current === scope && latest.length && !remoteHistorySnapshots.current.has(latest) && lastSavedConversationsRef.current !== latest) {
                    lastSavedConversationsRef.current = latest;
                    void session.save(latest).catch(() => {});
                }
            }
            controller.abort();
            session.dispose();
            if (historySessionRef.current === session) historySessionRef.current = null;
            if (historyTimerRef.current) window.clearTimeout(historyTimerRef.current);
            historyTimerRef.current = null;
            window.removeEventListener("online", refresh);
            window.removeEventListener("focus", refresh);
            document.removeEventListener("visibilitychange", refresh);
        };
    }, [userId, userSessionHydrated, conversationLoadAttempt, draftSession]);

    // 仅在存在进行中的生成任务时开启 15s 周期同步；无活跃任务或页面隐藏时暂停轮询。
    const hasActiveCreationTasks = useMemo(() => conversations.some((conversation) => conversation.messages.some((entry) => entry.status === "pending" || entry.status === "streaming")), [conversations]);
    useEffect(() => {
        if (!hasActiveCreationTasks || !userId || !userSessionHydrated) return;
        const poll = window.setInterval(() => {
            if (!mountedRef.current || document.hidden || document.visibilityState === "hidden") return;
            void historySessionRef.current?.sync();
        }, 15000);
        return () => window.clearInterval(poll);
    }, [hasActiveCreationTasks, userId, userSessionHydrated]);

    const saveConversationHistory = useCallback(async (items: CreationConversation[]) => {
        const session = historySessionRef.current;
        if (!session) throw new Error("创作历史尚未就绪");
        if (persistHistoryTimerRef.current) {
            window.clearTimeout(persistHistoryTimerRef.current);
            persistHistoryTimerRef.current = null;
        }
        lastSavedConversationsRef.current = items;
        try {
            await session.save(items);
        } catch (error) {
            if (lastSavedConversationsRef.current === items) lastSavedConversationsRef.current = null;
            throw error;
        }
        if (session !== historySessionRef.current) return;
        if (!historyTimerRef.current)
            historyTimerRef.current = window.setTimeout(() => {
                historyTimerRef.current = null;
                if (session === historySessionRef.current) void session.sync();
            }, 700);
    }, []);

    useEffect(
        () => () => {
            for (const controller of activeAbortControllersRef.current) controller.abort();
            activeAbortControllersRef.current.clear();
            submittingControllerRef.current = null;
            for (const controller of resultRefreshControllersRef.current) controller.abort();
            resultRefreshControllersRef.current.clear();
        },
        [activeConversationScope, userId],
    );

    useEffect(() => {
        activeIdRef.current = activeId;
    }, [activeId]);

    useEffect(() => {
        conversationsRef.current = conversations;
        conversationsScopeRef.current = conversationScope;
        if (!userSessionHydrated || !hydrated || !conversationStorageReady || conversationScope !== getActiveUserScope()) return;
        writeCreationConversationSnapshot(conversationScope, conversations);
        if (remoteHistorySnapshots.current.has(conversations) || lastSavedConversationsRef.current === conversations) return;
        if (persistHistoryTimerRef.current) window.clearTimeout(persistHistoryTimerRef.current);
        const pendingConversations = conversations;
        const session = historySessionRef.current;
        const scope = conversationScope;
        persistHistoryTimerRef.current = window.setTimeout(() => {
            persistHistoryTimerRef.current = null;
            if (!mountedRef.current || session !== historySessionRef.current || scope !== getActiveUserScope()) return;
            void saveConversationHistory(pendingConversations).catch((error) => {
                if (mountedRef.current && session === historySessionRef.current) {
                    setHistorySync({ phase: "error", message: error instanceof Error ? error.message : "本地缓存写入失败" });
                }
            });
        }, 500);
    }, [conversations, conversationScope, conversationStorageReady, hydrated, saveConversationHistory, userSessionHydrated]);

    useEffect(() => {
        if (isEmpty || !followLatestMessageRef.current) return;
        const frame = window.requestAnimationFrame(() => {
            const container = threadScrollRef.current;
            if (container) container.scrollTop = container.scrollHeight;
        });
        return () => window.cancelAnimationFrame(frame);
    }, [activeConversation?.id, activeConversation?.messages, isEmpty]);

    const updateActive = useCallback(
        (updater: (conversation: CreationConversation) => CreationConversation) => {
            const next = updateCreationConversationSnapshot(conversationsRef.current, activeId, updater);
            conversationsRef.current = next;
            setConversations(next);
        },
        [activeId],
    );

    const updateConversationMessage = useCallback(
        (conversationId: string, id: string, updater: (item: CreationMessage) => CreationMessage, options?: { flush?: boolean }) => {
            if (!mountedRef.current) return Promise.resolve();
            const next = updateCreationConversationSnapshot(conversationsRef.current, conversationId, (conversation) => ({
                ...conversation,
                updatedAt: new Date().toISOString(),
                messages: conversation.messages.map((item) => (item.id === id ? updater(item) : item)),
            }));
            conversationsRef.current = next;
            setConversations(next);
            if (!options?.flush) return Promise.resolve();
            return saveConversationHistory(next);
        },
        [saveConversationHistory],
    );

    /**
     * 把后端任务快照接回创作消息：成功的任务先资源化再挂到对应消息上。
     * 刷新恢复、断线重连和“重新获取结果”共用这一条链路，只读取原任务，从不创建新任务。
     */
    const applyCreationTaskSnapshots = useCallback(
        async (runtime: CreationRuntime, tasks: GenerationTask[], signal: AbortSignal): Promise<PersistedCreationTask[]> => {
            const session = historySessionRef.current;
            const scope = getActiveUserScope();
            const active = () => !signal.aborted && session === historySessionRef.current && scope === getActiveUserScope();
            const contextual = attachCreationTaskContexts(tasks, conversationsRef.current);
            const persistedTasks = await materializeCreationTaskResults(runtime, contextual, signal);
            if (!active()) return persistedTasks;
            const assetsAlreadyInLibrary = useAssetStore.getState().assets;
            const recoveredTasks = persistedTasks.map((task) => {
                const messageId = task.clientContext?.messageId;
                if (task.status !== "succeeded" || !messageId || task.creationResultStorageKeys?.length || task.creationResultUrls?.length) return task;
                const existingStorageKeys = creationResultStorageKeysForMessage(assetsAlreadyInLibrary, { messageId, taskIds: [task.id] });
                return existingStorageKeys.length ? { ...task, creationResultStorageKeys: existingStorageKeys } : task;
            });
            for (const task of recoveredTasks.filter(
                (candidate) => candidate.status === "succeeded" && Boolean(candidate.clientContext?.conversationId && candidate.clientContext.messageId) && Boolean(candidate.creationResultUrls?.length || candidate.creationResultStorageKeys?.length),
            )) {
                const conversationId = task.clientContext!.conversationId!;
                const messageId = task.clientContext!.messageId!;
                try {
                    await runtime.consumeGenerationTaskMessage(
                        task,
                        messageId,
                        async ({ effectKey, resultUrls, resultStorageKeys }) => {
                            if (!active()) return;
                            await updateConversationMessage(
                                conversationId,
                                messageId,
                                (item) =>
                                    runtime.applyGenerationConsumerEffect(item, effectKey, (current) => ({
                                        ...current,
                                        status: current.mode === "image" ? current.status : ("done" as const),
                                        content: current.mode === "video" ? t("create.status.videoGenerated") : current.mode === "audio" ? t("create.status.audioGenerated") : t("create.status.imageGenerated"),
                                        error: undefined,
                                        errorKind: undefined,
                                        syncInterrupted: undefined,
                                        mediaRecoverable: undefined,
                                        generationStatus: "succeeded" as const,
                                        ...(resultUrls.length ? { resultUrls: Array.from(new Set([...(current.resultUrls || []), ...resultUrls])) } : {}),
                                        ...(resultStorageKeys.length ? { resultStorageKeys: Array.from(new Set([...(current.resultStorageKeys || []), ...resultStorageKeys])) } : {}),
                                    })).value,
                                { flush: true },
                            );
                        },
                        { signal, materialize: async () => task, materializedUrls: runtime.generationTaskMaterializedUrls, materializedStorageKeys: runtime.generationTaskMaterializedStorageKeys },
                    );
                } catch (error) {
                    if (signal.aborted) return persistedTasks;
                    console.warn("创作任务结果挂载失败，将使用已物化结果收敛消息状态", error);
                }
            }
            return recoveredTasks;
        },
        [updateConversationMessage],
    );

    useEffect(() => {
        if (!hydrated || !recoveryTaskKey || !pendingTaskIds.length) return;
        // 当前页面主动提交的任务由 submit 自己等待并收尾；恢复监听只接管刷新前遗留、或 submit 交接过来的任务，避免同一任务被双重轮询。
        const recoverableTaskIds = pendingTaskIds.filter((id) => !activeGenerationTaskIdsRef.current.has(id));
        if (!recoverableTaskIds.length) return;
        let cancelled = false;
        const observationController = new AbortController();
        // 一条消息可能对应多张图的多个任务：保留每个任务的最新快照一起收敛，不会只看到其中一个就提前定论。
        const knownTasks = new Map<string, PersistedCreationTask>();
        const applyTasks = async (tasks: GenerationTask[]) => {
            const runtime = await loadCreationRuntime();
            const persistedTasks = await applyCreationTaskSnapshots(runtime, tasks, observationController.signal);
            if (cancelled) return;
            taskSyncWarningRef.current = false;
            for (const task of persistedTasks) knownTasks.set(task.id, task);
            setConversations((current) => reconcileCreationTaskMessages(runtime, current, [...knownTasks.values()]));
        };
        const warnSync = (error: unknown) => {
            if (cancelled || observationController.signal.aborted) return;
            console.warn("创作任务状态同步失败", error);
            if (!taskSyncWarningRef.current) {
                taskSyncWarningRef.current = true;
                toast.warning(t("create.page.taskSyncFailed"));
            }
        };
        let applyChain = Promise.resolve();
        let unsubscribe: () => void = () => {};
        void loadCreationRuntime()
            .then((runtime) => {
                if (cancelled) return;
                unsubscribe = runtime.subscribeGenerationTasks(
                    recoverableTaskIds,
                    (task) => {
                        applyChain = applyChain.then(() => applyTasks([task])).catch(warnSync);
                    },
                    {
                        onError(error, taskId) {
                            applyChain = applyChain
                                .then(() => {
                                    if (cancelled) return;
                                    setConversations((current) =>
                                        current.map((conversation) => ({
                                            ...conversation,
                                            messages: conversation.messages.map((message) =>
                                                message.role === "assistant" && message.taskIds?.includes(taskId) && (message.status === "pending" || message.status === "streaming")
                                                    ? { ...message, status: "error" as const, errorKind: "task" as const, error: generationErrorMessage(error), syncInterrupted: true }
                                                    : message,
                                            ),
                                        })),
                                    );
                                })
                                .catch(warnSync);
                        },
                    },
                );
            })
            .catch(warnSync);
        return () => {
            cancelled = true;
            observationController.abort();
            unsubscribe();
        };
    }, [applyCreationTaskSnapshots, hydrated, recoveryTaskKey, toast]);

    useEffect(() => {
        const remountRecovery = () => {
            if (document.visibilityState === "hidden") return;
            const hasExternallyRecoverableTask = conversationsRef.current.some((conversation) => conversation.messages.some((message) => creationMessageMayHaveExternalMediaResult(message)));
            if (hasExternallyRecoverableTask) setRecoveryEpoch((value) => value + 1);
        };
        window.addEventListener("focus", remountRecovery);
        document.addEventListener("visibilitychange", remountRecovery);
        return () => {
            window.removeEventListener("focus", remountRecovery);
            document.removeEventListener("visibilitychange", remountRecovery);
        };
    }, []);

    const beginResultRefresh = (messageId: string) => {
        if (resultRefreshIdsRef.current.has(messageId)) return null;
        resultRefreshIdsRef.current.add(messageId);
        setResultRefreshIds(new Set(resultRefreshIdsRef.current));
        const controller = new AbortController();
        resultRefreshControllersRef.current.add(controller);
        return {
            signal: controller.signal,
            finish() {
                resultRefreshControllersRef.current.delete(controller);
                resultRefreshIdsRef.current.delete(messageId);
                if (mountedRef.current) setResultRefreshIds(new Set(resultRefreshIdsRef.current));
            },
        };
    };

    // 重新查询原任务并接回结果：任务仍在进行就回到生成中继续跟进，已成功就补回作品；不会提交新任务。
    const refreshMessageResult = async (item: CreationMessage) => {
        const taskIds = item.taskIds || [];
        if (!taskIds.length) return;
        const refresh = beginResultRefresh(item.id);
        if (!refresh) return;
        const scope = getActiveUserScope();
        try {
            const runtime = await loadCreationRuntime();
            const snapshots = await Promise.all(taskIds.map((id) => runtime.queryGenerationTask(id, { signal: refresh.signal })));
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            const queries = await Promise.allSettled(snapshots.map((task) => runtime.recoverMissingVideoResult(task, refresh.signal)));
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            const tasks = queries.map((query, index) => (query.status === "fulfilled" && query.value ? query.value.task : snapshots[index]));
            const persistedTasks = await applyCreationTaskSnapshots(runtime, tasks, refresh.signal);
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            setConversations((current) => reconcileCreationTaskMessages(runtime, current, persistedTasks, { reviveMessageIds: new Set([item.id]) }));
            const rejected = queries.find((query) => query.status === "rejected");
            if (rejected) throw rejected.reason;
            if (queries.some((query) => query.status === "fulfilled" && query.value?.recovered === false)) {
                toast.info(t("library.tasks.page.upstreamPending"));
            } else if (tasks.some((task) => task.status === "queued" || task.status === "running")) {
                setRecoveryEpoch((value) => value + 1);
                toast.info(t("create.page.taskStillRunning"));
            } else if (persistedTasks.some((task) => task.status === "succeeded" && !task.creationResultUrls?.length && !task.creationResultStorageKeys?.length)) {
                toast.warning(t("create.page.resultNotLoaded"));
            }
        } catch (error) {
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            toast.error(t("create.page.resultFetchFailed", { reason: generationErrorMessage(error) }));
        } finally {
            refresh.finish();
        }
    };

    // 作品已生成但后端保存失败：重放保存检查点，不重新生成、不重复扣费，随后回到生成中跟进保存结果。
    const recoverMessageMedia = async (item: CreationMessage) => {
        const taskIds = item.taskIds || [];
        if (!taskIds.length) return;
        const refresh = beginResultRefresh(item.id);
        if (!refresh) return;
        const scope = getActiveUserScope();
        try {
            const runtime = await loadCreationRuntime();
            const recovered = await Promise.allSettled(taskIds.map((id) => runtime.recoverGenerationTaskMedia(id)));
            if (!recovered.some((entry) => entry.status === "fulfilled")) {
                const rejected = recovered.find((entry): entry is PromiseRejectedResult => entry.status === "rejected");
                throw rejected?.reason instanceof Error ? rejected.reason : new Error(t("create.page.resaveUnavailable"));
            }
            const tasks = await Promise.all(taskIds.map((id) => runtime.queryGenerationTask(id, { signal: refresh.signal })));
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            const persistedTasks = await applyCreationTaskSnapshots(runtime, tasks, refresh.signal);
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            setConversations((current) => reconcileCreationTaskMessages(runtime, current, persistedTasks, { reviveMessageIds: new Set([item.id]) }));
            setRecoveryEpoch((value) => value + 1);
        } catch (error) {
            if (refresh.signal.aborted || scope !== getActiveUserScope()) return;
            toast.error(t("create.page.resaveFailed", { reason: generationErrorMessage(error) }));
        } finally {
            refresh.finish();
        }
    };

    const selectMode = (next: CreationMode) => {
        setMode(next);
        rememberMode(next);
        const nextModels = selectableModelsByCapability(config, next).filter((model) => !workspaceTeamId || resolveModelChannel(config, model).scope === "system");
        const current = next === "text" ? config.textModel : next === "image" ? config.imageModel : next === "audio" ? config.audioModel : config.videoModel;
        if (!nextModels.includes(current) && nextModels[0]) {
            updateConfig(next === "text" ? "textModel" : next === "image" ? "imageModel" : next === "audio" ? "audioModel" : "videoModel", nextModels[0]);
        }
    };

    const setComposerRatio = (value: string) => {
        setRatio(value);
        if (mode === "image") rememberImageSettings({ ratio: value });
        if (mode === "video") rememberVideoSettings({ ratio: value });
    };
    const setComposerSeconds = (value: string) => {
        setSeconds(value);
        if (mode === "video") rememberVideoSettings({ seconds: value });
    };
    const setComposerQuality = (value: string) => {
        setQuality(value);
        if (mode === "image") rememberImageSettings({ quality: value });
    };
    const setComposerImageResolution = (value: string) => {
        setImageResolution(value);
        if (mode === "image") rememberImageSettings({ imageResolution: value });
    };
    const setComposerVideoQuality = (value: string) => {
        setVideoQuality(value);
        if (mode === "video") rememberVideoSettings({ videoQuality: value });
    };
    const setComposerCount = (value: string) => {
        setCount(value);
        if (mode === "image") rememberImageSettings({ count: value });
    };

    const pickerMode = creationPickerMode(mode, frames.active, Boolean(workspaceTeamId));
    const externalLibraryItems = useMemo<AssetLibraryPickerItem[]>(
        () =>
            externalAssetSources.items.map((item) => ({
                ...item,
                disabledReason: item.disabledReason || creationLibraryDisabledReason(pickerMode, item.external?.item.kind, videoReferenceLimits, Boolean(workspaceTeamId)),
            })),
        [externalAssetSources.items, pickerMode, videoReferenceLimits, workspaceTeamId],
    );
    const libraryItems = useMemo<AssetLibraryPickerItem[]>(() => {
        if (!libraryOpen) return [];
        return [
            ...assets
                .filter((asset) => {
                    if (teamTextLibrary) return asset.kind === "text";
                    return asset.kind === "image" || asset.kind === "video" || (asset.kind === "audio" && (!workspaceTeamId || mode === "audio"));
                })
                .map((asset) => ({
                    id: asset.id,
                    title: asset.title,
                    category: asset.category || "other",
                    kindLabel: asset.kind === "text" ? t("library.picker.kind.text") : asset.kind === "video" ? t("create.kind.video") : asset.kind === "audio" ? t("create.kind.audio") : t("create.kind.image"),
                    archived: asset.status === "archived",
                    asset,
                    searchText: (asset.tags || []).join(" "),
                    disabledReason: creationLibraryDisabledReason(pickerMode, asset.kind, videoReferenceLimits, Boolean(workspaceTeamId)),
                })),
            ...externalLibraryItems,
        ];
    }, [assets, externalLibraryItems, libraryOpen, mode, pickerMode, t, teamTextLibrary, videoReferenceLimits, workspaceTeamId]);
    const uploadCreationAsset = async (file: File) => {
        const { uploadImage, uploadMediaFile } = await loadCreationRuntime();
        if (file.type.startsWith("video/")) {
            const uploaded = await uploadMediaFile(file, "create-upload");
            return {
                asset: creationVideoAsset({ title: file.name, uploaded, metadata: { source: "create-upload", fileName: file.name } }),
                attachment: creationAttachmentFromVideo(file, uploaded),
            };
        }
        if (file.type.startsWith("audio/")) {
            const uploaded = await uploadMediaFile(file, "create-upload");
            return {
                asset: creationAudioAsset({ title: audioUploadTitleFromFileName(file.name), uploaded, metadata: { source: "create-upload", fileName: file.name } }),
                attachment: creationAttachmentFromAudio(file, uploaded),
            };
        }
        if (!file.type.startsWith("image/")) {
            const uploaded = await uploadMediaFile(file, "create-upload");
            return { attachment: creationAttachmentFromDocument(file, uploaded) };
        }
        const uploaded = await uploadImage(file);
        return {
            asset: creationImageAsset({ title: file.name, uploaded, metadata: { source: "create-upload", fileName: file.name } }),
            attachment: creationAttachmentFromImage(file, uploaded),
        };
    };
    const libraryUploadKinds = libraryOpen ? creationPickerMediaKinds(pickerMode, videoReferenceLimits, Boolean(workspaceTeamId)) : [];
    const uploadLibraryAssets = async (files: FileList) => {
        if (!requireCreationLogin()) return [];
        const next = Array.from(files).filter((file) => libraryUploadKinds.some((kind) => file.type.startsWith(`${kind}/`)));
        if (next.length !== files.length) toast.warning(t("create.composer.unsupportedFiles"));
        if (!next.length) return [];
        const settled = await Promise.allSettled(
            next.map(async (file) => {
                const { asset } = await uploadCreationAsset(file);
                return asset ? addAsset(asset) : "";
            }),
        );
        const assetIds = settled.flatMap((entry) => (entry.status === "fulfilled" && entry.value ? [entry.value] : []));
        const failed = settled.filter((entry) => entry.status === "rejected");
        if (failed.length) toast.error(t("create.page.uploadFailed", { count: failed.length }));
        if (assetIds.length) {
            // 弹窗在回调返回后重新查询分页，先保存本次新增的素材，避免读回上传前的空列表。
            await flushAssetStorePersistence();
            try {
                await saveRemoteUserDataNow([]);
                toast.success(t("create.page.uploadSucceeded", { count: assetIds.length }));
            } catch (error) {
                toast.warning(localSavedRemotePendingMessage(t("library.assets.savedLocal"), error));
            }
        }
        return assetIds;
    };

    const handleLibrarySelect = async (selectedIds: string[], pickedItems = libraryItems) => {
        if (!requireCreationLogin()) return;
        if (teamTextLibrary) {
            await loadAssetsForUse(selectedIds, { refresh: true });
            const byId = new Map(useAssetStore.getState().assets.map((asset) => [asset.id, asset]));
            const passages = selectedIds.map((id) => {
                const asset = byId.get(id);
                if (asset?.kind !== "text" || asset.status === "archived") throw new Error(t("create.library.selectTeamText"));
                return asset.data.content;
            });
            setPrompt((current) => [current, ...passages].filter(Boolean).join("\n\n"));
            setLibraryOpen(false);
            return;
        }
        const next = creationLibrarySelectionToAttachments(selectedIds, pickedItems, pickerMode, videoReferenceLimits, Boolean(workspaceTeamId));
        if (!next.length) return;
        const selected = new Set(selectedIds);
        const cachedIds = new Set(useAssetStore.getState().assets.map((asset) => asset.id));
        const uncachedAssetIds = pickedItems.filter((item) => item.asset && selected.has(item.id) && !cachedIds.has(item.id)).map((item) => item.id);
        if (uncachedAssetIds.length) await loadAssetsForUse(uncachedAssetIds);
        if (frames.picker) {
            applyFrame(frames.picker, next[0]);
            frames.setPicker(undefined);
        } else setAttachments((current) => [...current, ...next.filter((candidate) => !current.some((item) => item.id === candidate.id))]);
        setLibraryOpen(false);
    };

    const addComposerReferences = async (drop: CreationReferenceDrop, slot?: FrameSlot) => {
        if (!requireCreationLogin() || busy || referenceReplacementBusy || referenceDropLock.current) return;
        const maxImages = pickerMode === "media" ? Infinity : mode === "video" ? Math.min(frames.active ? 2 : Infinity, videoReferenceLimits?.maxImages || 0) : maxReferences;
        const maxAttachments = pickerMode === "media" || mode === "video" ? Infinity : maxReferences;
        if (maxImages <= 0 || (drop.kind === "result" && mode === "audio")) {
            toast.warning("当前模型或模式不支持参考图");
            return;
        }
        const scope = getActiveUserScope();
        const conversationId = activeId;
        const active = () => mountedRef.current && scope === getActiveUserScope() && conversationId === activeIdRef.current;
        referenceDropLock.current = true;
        setReferenceDropBusy(true);
        try {
            if (drop.kind === "result") {
                const attachment = await creationAttachmentFromResult(
                    drop.image,
                    conversationsRef.current.flatMap((conversation) => conversation.messages),
                    useAssetStore.getState().assets,
                );
                if (!active()) return;
                if (slot) return applyFrame(slot, attachment);
                const next = appendCreationReference(attachmentsRef.current, attachment, maxImages, maxAttachments);
                attachmentsRef.current = next;
                setAttachments(next);
                window.requestAnimationFrame(() => {
                    if (active()) composerFocusRef.current?.focus({ preventScroll: true });
                });
                return;
            }
            const acceptedKinds = pickerMode === "media" || pickerMode === "audio" ? creationPickerMediaKinds(pickerMode) : ["image"];
            const files = drop.files.filter((file) => acceptedKinds.some((kind) => file.type.startsWith(`${kind}/`)));
            if (files.length !== drop.files.length) toast.warning(t("create.composer.unsupportedFiles"));
            // 逐张上传，先检查容量；多文件保留原始顺序，失败不阻止后续合法图片。
            for (const file of files) {
                if (!active()) break;
                if ((!slot || !frames[slot]) && (attachmentsRef.current.length >= maxAttachments || attachmentsRef.current.filter((item) => item.type.startsWith("image/")).length >= maxImages)) {
                    toast.warning(t("create.page.referenceLimitExceeded"));
                    break;
                }
                try {
                    const { asset, attachment } = await uploadCreationAsset(file);
                    if (!active()) break;
                    if (asset) addAsset(asset);
                    if (slot) return applyFrame(slot, attachment);
                    const next = appendCreationReference(attachmentsRef.current, attachment, maxImages, maxAttachments);
                    attachmentsRef.current = next;
                    setAttachments(next);
                } catch (error) {
                    if (active()) toast.error(error instanceof Error ? error.message : t("create.composer.referenceUnreadable"));
                }
            }
        } catch (error) {
            if (active()) toast.error(error instanceof Error ? error.message : "添加参考图失败");
        } finally {
            referenceDropLock.current = false;
            if (mountedRef.current) setReferenceDropBusy(false);
        }
    };

    const removeAttachment = (id: string) => {
        const reference = mentionReferences.find((item) => item.attachmentId === id);
        setAttachments((current) => removeCreationAttachment(current, id));
        if (reference) setPrompt((current) => removeCreationReferenceTokens(current, [reference]));
    };

    const clearAttachments = () => {
        const attachmentIds = new Set(attachments.map((item) => item.id));
        const references = mentionReferences.filter((item) => item.attachmentId && attachmentIds.has(item.attachmentId));
        setAttachments([]);
        if (references.length) setPrompt((current) => removeCreationReferenceTokens(current, references));
    };

    const clearComposer = () => {
        promptRef.current = "";
        attachmentsRef.current = [];
        setPrompt("");
        setAttachments([]);
        setDraftReferences([]);
        setSelectedIDs([]);
        window.requestAnimationFrame(() => composerFocusRef.current?.focus());
    };

    const reorderAttachments = useCallback((next: CreationAttachment[]) => {
        attachmentsRef.current = next;
        setAttachments(next);
    }, []);

    const replaceAttachmentReference = useCallback((targetAttachmentId: string, replacement: CreationAttachment) => {
        const currentAttachments = attachmentsRef.current;
        const target = currentAttachments.find((attachment) => attachment.id === targetAttachmentId);
        if (!target) throw new Error(t("create.page.replaceTargetMissing"));
        if (creationAttachmentKind(target) !== "image" || creationAttachmentKind(replacement) !== "image") throw new Error(t("create.page.replaceImageOnly"));
        if (target.id === replacement.id) return false;

        const result = replaceCreationAttachmentReference(promptRef.current, currentAttachments, targetAttachmentId, replacement);
        promptRef.current = result.prompt;
        attachmentsRef.current = result.attachments;
        setPrompt(result.prompt);
        setAttachments(result.attachments);
        return true;
    }, []);

    const applyFrame = (slot: FrameSlot, attachment: CreationAttachment) => {
        frames.assign(slot, attachment);
        const target = frames[slot];
        if (target) replaceAttachmentReference(target.id, attachment);
        else reorderAttachments(slot === "first" ? [attachment, ...attachmentsRef.current] : [...attachmentsRef.current, attachment]);
    };

    const replaceReferenceFromTrack = useCallback(
        (targetAttachmentId: string, replacement: CreationAttachment) => {
            try {
                if (replaceAttachmentReference(targetAttachmentId, replacement)) toast.success(t("create.page.referenceReplaced"));
            } catch (error) {
                toast.error(error instanceof Error ? error.message : t("create.page.replaceFailed"));
            }
        },
        [replaceAttachmentReference, toast],
    );

    const replaceReferenceFromFiles = useCallback(
        async (targetAttachmentId: string, files: File[]) => {
            if (!requireCreationLogin()) return;
            if (busy || referenceReplacementBusy) return;
            const file = files.find((item) => item.type.startsWith("image/"));
            if (!file) {
                toast.warning(t("create.page.dropImageToReplace"));
                return;
            }
            const scope = getActiveUserScope();
            setReferenceReplacementBusy(true);
            try {
                const { asset, attachment } = await uploadCreationAsset(file);
                if (!mountedRef.current || scope !== getActiveUserScope()) return;
                if (creationAttachmentKind(attachment) !== "image") throw new Error(t("create.page.uploadNotImage"));
                if (asset) addAsset(asset);
                if (replaceAttachmentReference(targetAttachmentId, attachment)) toast.success(t("create.page.referenceReplaced"));
            } catch (error) {
                if (mountedRef.current && scope === getActiveUserScope()) toast.error(error instanceof Error ? error.message : t("create.page.uploadReplaceFailed"));
            } finally {
                if (mountedRef.current) setReferenceReplacementBusy(false);
            }
        },
        [addAsset, busy, referenceReplacementBusy, replaceAttachmentReference, requireCreationLogin, toast],
    );

    const submit = async (retryContext?: CreationRetryContext, retryLockKey?: string, thinking: ThinkingRequest = textThinkingRequest) => {
        const releaseRetryLock = () => {
            if (retryLockKey) retryPreparingRef.current.delete(retryLockKey);
        };
        const submitToken = submitGateRef.current.tryAcquire();
        if (!submitToken) {
            // 以前这里是静默返回：上一条还在生成时点发送毫无反应，只能靠猜。
            releaseRetryLock();
            toast.warning(t("create.page.submitInProgress"));
            return;
        }
        const releaseSubmitGate = () => submitGateRef.current.release(submitToken);
        const text = prompt.trim();
        if (!text || busy || referenceReplacementBusy || referenceDropLock.current || !activeConversation) {
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        if (!useUserStore.getState().user) {
            // 未发送的提示词只保存在本页内存里，跳转登录页会丢失；两种登录模式都改用弹窗。
            openAuth({ preferDialog: true });
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        if (!selectedModel) {
            toast.warning(t("create.page.configureModel", { mode: modeLabels[mode] }));
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        const settingsError =
            referenceIssue ||
            mediaSettingIssues(generationConfig, mode, selectedModel)
                .map((item) => item.message)
                .join("；");
        if (settingsError) {
            toast.error(settingsError);
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        if (mode === "video" && videoProfile.durationSupported !== false && !videoDurationAllowed(videoProfile, Number(generationConfig.videoSeconds))) {
            toast.error(t("create.page.durationUnsupported"));
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        const settings: CreationSettings = { ratio, seconds, quality, videoQuality, count, ...(mode === "image" ? { imageResolution, imageParameters } : {}), ...(mode === "video" ? { videoReferenceMode: frameSelection.mode } : {}) };
        const submittedAttachments = frames.ordered;
        // 后端对图片和视频使用不同的参考字段；这里先拆分，避免媒体类型在写入任务时被误判。
        const { referenceImages, referenceVideos, referenceAudios } = splitCreationAttachments(submittedAttachments);
        const videoMetadata = mode === "video" ? creationVideoMetadata(config, selectedModel, modelRequirements, submittedAttachments) : undefined;
        const submitSession = historySessionRef.current;
        const submitScope = getActiveUserScope();
        const isSubmitActive = () => mountedRef.current && historySessionRef.current === submitSession && getActiveUserScope() === submitScope;
        let runtime: CreationRuntime;
        try {
            runtime = await loadCreationRuntime();
        } catch (error) {
            if (isSubmitActive()) toast.error(error instanceof Error ? error.message : t("create.page.runtimeLoadFailed"));
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        if (!isSubmitActive()) {
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        let skillExecution: Awaited<ReturnType<typeof runtime.skillRuntime.prepare>>;
        let references = selectedReferences;
        try {
            const needsSkills = selectedIDs.length || text.includes("@[skill:") || selectedReferences.some((item) => item.kind === "skill");
            if (needsSkills && !skills.ready) {
                const installed = await skills.read();
                references = selectedCreationReferences(text, buildCreationMentionReferences(installed, submittedAttachments, draftReferences), selectedIDs);
                const issue = creationSkillIssue(text, references, selectedIDs, installed, true);
                if (issue) throw new Error(issue);
            }
            const skillReferences = references.flatMap((reference) => (reference.skill ? [reference.skill] : []));
            skillExecution = await runtime.skillRuntime.prepare({
                profile: "creation",
                prompt: expandCreationPrompt(text, references, submittedAttachments),
                skills: skillReferences,
                selectedSkillIds: skillReferences.map((skill) => skill.skillId),
            });
        } catch (error) {
            if (isSubmitActive()) toast.error(error instanceof Error ? error.message : t("create.page.skillContextFailed"));
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        if (!isSubmitActive()) {
            releaseRetryLock();
            releaseSubmitGate();
            return;
        }
        const expandedPrompt = skillExecution.prompt;
        const referenceMetadata = skillExecution.metadata;
        followLatestMessageRef.current = true;
        const userMessage = newMessage("user", text, { mode, model: selectedModel, attachments: submittedAttachments, references: creationHistoryReferences(references), settings });
        const assistantMessage = newMessage("assistant", "", { mode, model: selectedModel, status: mode === "text" && textStreaming ? "streaming" : "pending", settings, ...retryContext });
        const originConversationId = activeConversation.id;
        const updateOriginAssistant = (updater: (item: CreationMessage) => CreationMessage, options?: { flush?: boolean }) => {
            if (!isSubmitActive()) return Promise.resolve();
            return updateConversationMessage(originConversationId, assistantMessage.id, updater, options);
        };
        const flushOriginAssistant = (updater: (item: CreationMessage) => CreationMessage) =>
            void updateOriginAssistant(updater, { flush: true }).catch((error) => {
                if (isSubmitActive()) {
                    setHistorySync({ phase: "error", message: error instanceof Error ? error.message : "本地缓存写入失败" });
                }
            });
        const boundTaskIds = new Set<string>();
        const boundTaskIdsByBatchIndex = new Map<number, string>();
        const boundTasks = new Map<string, GenerationTask>();
        const bindTask = (task: GenerationTask) => {
            if (!isSubmitActive()) return;
            if (typeof task.clientContext?.batchIndex === "number") boundTaskIdsByBatchIndex.set(task.clientContext.batchIndex, task.id);
            boundTaskIds.add(task.id);
            activeGenerationTaskIdsRef.current.add(task.id);
            boundTasks.set(task.id, task);
            const claimedTaskIds = new Set(boundTaskIdsByBatchIndex.values());
            const orderedTaskIds =
                boundTaskIdsByBatchIndex.size > 0
                    ? [
                          ...Array.from(boundTaskIdsByBatchIndex.entries())
                              .sort(([a], [b]) => a - b)
                              .map(([, id]) => id),
                          ...Array.from(boundTaskIds).filter((id) => !claimedTaskIds.has(id)),
                      ]
                    : Array.from(boundTaskIds);
            void updateOriginAssistant((item) => ({
                ...item,
                generationStage: task.stage,
                generationStatus: task.status,
                generationMediaStage: task.mediaStage,
                generationProgress: typeof task.progress === "number" && Number.isFinite(task.progress) ? Math.round(task.progress) : undefined,
                syncInterrupted: undefined,
                generationOperation: task.operation,
                generationErrorCode: task.errorCode,
                taskIds: Array.from(new Set([...orderedTaskIds, ...(item.taskIds || [])])),
                clientOperationId: task.clientOperationId,
                retryOf: task.retryOf,
                attemptGroupId: task.attemptGroupId,
            }));
            if (submittingControllerRef.current === controller) {
                submittingControllerRef.current = null;
                setBusy(false);
                // 任务已经建出来了：提交阶段到此结束。立刻放闸，这样上一条还在生成时
                // 也能继续提交下一条，不必等它跑完；controller 保留在 activeAbortControllersRef 中，
                // 直到轮询/流式结束或页面卸载/切换账号时统一中止。
                releaseSubmitGate();
            }
        };
        updateActive((conversation) => ({
            ...conversation,
            title: conversation.messages.length ? conversation.title : text.slice(0, 24),
            updatedAt: new Date().toISOString(),
            messages: [...conversation.messages, userMessage, assistantMessage],
        }));
        setPrompt("");
        setAttachments([]);
        setDraftReferences([]);
        setSelectedIDs([]);
        setBusy(true);
        const controller = new AbortController();
        const requestLifecycle = runtime.beginGenerationConsumer(controller.signal);
        activeAbortControllersRef.current.add(controller);
        submittingControllerRef.current = controller;
        const normalizedImage =
            mode === "image"
                ? imageProfile.parameters
                    ? { size: ratio, quality, imageResolution, imageParameters, count }
                    : normalizeImageValue(imageProfile, { size: ratio, quality, imageResolution, imageParameters, count }, resolveModelRequestConfig(config, selectedModel).interfaceType)
                : undefined;
        const requestConfig = {
            ...generationConfig,
            model: selectedModel,
            imageModel: selectedModel,
            imageResolution: normalizedImage?.imageResolution || imageResolution,
            imageParameters: normalizedImage?.imageParameters || imageParameters,
            videoModel: selectedModel,
            textModel: selectedModel,
            audioModel: selectedModel,
            ...(mode === "image" ? { size: normalizedImage?.size || ratio, quality: normalizedImage?.quality || quality, count: normalizedImage?.count || count, videoSeconds: config.videoSeconds } : {}),
        };
        let handedOverToRecovery = false;
        try {
            if (mode === "text") {
                let pendingTextDelta: string | null = null;
                let textDeltaFrame = 0;
                const flushTextDelta = () => {
                    if (textDeltaFrame) {
                        cancelAnimationFrame(textDeltaFrame);
                        textDeltaFrame = 0;
                    }
                    if (pendingTextDelta === null) return;
                    const value = pendingTextDelta;
                    pendingTextDelta = null;
                    void updateOriginAssistant((item) => ({ ...item, content: value }));
                };
                const scheduleTextDelta = (value: string) => {
                    pendingTextDelta = value;
                    if (textDeltaFrame) return;
                    textDeltaFrame = requestAnimationFrame(() => {
                        textDeltaFrame = 0;
                        if (pendingTextDelta === null) return;
                        const latest = pendingTextDelta;
                        pendingTextDelta = null;
                        void updateOriginAssistant((item) => ({ ...item, content: latest }));
                    });
                };
                const result = await runtime.runGenerationOperationOnce(retryContext?.clientOperationId, () =>
                    runtime
                        .runBackendGenerationTask({
                            mode: "text",
                            prompt: expandedPrompt,
                            config: requestConfig,
                            referenceImages,
                            referenceVideos,
                            referenceAudios,
                            textHistory: (activeConversation.messages || []).filter((item) => item.content.trim()).map((item) => ({ role: item.role, content: item.content })),
                            signal: requestLifecycle.signal,
                            metadata: { source: "create-page", conversationId: activeConversation.id, messageId: assistantMessage.id, ...referenceMetadata },
                            onTaskUpdate: bindTask,
                            streamText: textStreaming,
                            thinkingLevel: thinking,
                            onTextDelta: textStreaming ? scheduleTextDelta : undefined,
                            ...retryContext,
                        })
                        .finally(flushTextDelta),
                );
                if (!result.text?.trim()) throw new Error(t("create.page.noTextResult"));
                void updateOriginAssistant((item) => ({ ...item, content: result.text || "", reasoning: result.reasoning }));
            } else if (mode === "image") {
                const taskCount = Math.max(1, Math.min(imageBatchLimit, Math.floor(Number(count) || 1)));
                const settled = await runtime.runGenerationOperationOnce(retryContext?.clientOperationId, () =>
                    runtime.runBackendGenerationTaskBatch({
                        mode: "image",
                        prompt: expandedPrompt,
                        config: { ...requestConfig, count: "1" },
                        referenceImages,
                        signal: requestLifecycle.signal,
                        metadata: { source: "create-page", conversationId: activeConversation.id, messageId: assistantMessage.id, ...referenceMetadata },
                        onTaskUpdate: bindTask,
                        count: taskCount,
                        ...retryContext,
                    }),
                );
                if (requestLifecycle.signal.aborted) throw new DOMException("Aborted", "AbortError");
                const claimedTaskIds = new Set(boundTaskIdsByBatchIndex.values());
                const unclaimedTaskIds = Array.from(boundTaskIds).filter((id) => !claimedTaskIds.has(id));
                let unclaimedCursor = 0;
                const generatedTasks = settled.flatMap((entry, batchIndex) => {
                    if (entry.status !== "fulfilled") return [];
                    return [
                        {
                            result: entry.value,
                            taskId: boundTaskIdsByBatchIndex.get(batchIndex) || unclaimedTaskIds[unclaimedCursor++],
                            batchIndex,
                        },
                    ];
                });
                const taskFailures = settled.filter((entry): entry is PromiseRejectedResult => entry.status === "rejected");
                const storedImages = await Promise.allSettled(
                    generatedTasks.map(async ({ result, taskId, batchIndex }) => {
                        if (!taskId) throw new Error(t("create.page.missingTaskId"));
                        const task = completedCreationGenerationTask(runtime, {
                            taskId,
                            task: boundTasks.get(taskId),
                            mode: "image",
                            prompt: expandedPrompt,
                            result,
                            conversationId: activeConversation.id,
                            messageId: assistantMessage.id,
                            batchIndex,
                            batchCount: taskCount,
                        });
                        const materialized = await runtime.consumeGenerationTaskMessage(
                            task,
                            assistantMessage.id,
                            async ({ resultUrls, resultStorageKeys, effectKey }) => {
                                await updateOriginAssistant(
                                    (item) =>
                                        runtime.applyGenerationConsumerEffect(item, effectKey, (current) => ({
                                            ...current,
                                            content: t("create.status.imageGenerated"),
                                            ...(resultUrls.length ? { resultUrls: Array.from(new Set([...(current.resultUrls || []), ...resultUrls])) } : {}),
                                            ...(resultStorageKeys.length ? { resultStorageKeys: Array.from(new Set([...(current.resultStorageKeys || []), ...resultStorageKeys])) } : {}),
                                        })).value,
                                    { flush: true },
                                );
                            },
                            { signal: requestLifecycle.signal },
                        );
                        const urls = runtime.generationTaskMaterializedUrls(materialized);
                        const storageKeys = runtime.generationTaskMaterializedStorageKeys(materialized);
                        if (!urls.length && !storageKeys.length) throw new Error(t("create.page.imageResultUnavailable"));
                        return { urls, storageKeys };
                    }),
                );
                const results = storedImages.flatMap((entry) => (entry.status === "fulfilled" ? [entry.value] : []));
                const resultUrls = results.flatMap(({ urls }) => urls);
                const resultStorageKeys = results.flatMap(({ storageKeys }) => storageKeys);
                const resourceFailures = storedImages.filter((entry): entry is PromiseRejectedResult => entry.status === "rejected");
                const failedCount = taskFailures.length + resourceFailures.length;
                const reasons = [...taskFailures, ...resourceFailures].map((entry) => entry.reason);
                const interrupted = reasons.find((reason) => !runtime.isGenerationTaskTerminalError(reason));
                if (interrupted || !results.length) {
                    // 一张图连接中断时，已返回的图片也不能让整批任务提前结束。
                    const reason = interrupted ?? reasons[0];
                    throw reason instanceof Error ? reason : new Error(t("create.page.noImageResult"));
                }
                const done = resultStorageKeys.length || resultUrls.length;
                if (failedCount && isSubmitActive()) toast.warning(t("create.page.imagesPartiallyGenerated", { done, failed: failedCount }));
                void updateOriginAssistant((item) => ({
                    ...item,
                    content: failedCount ? t("create.status.imagesPartiallyGenerated", { done, failed: failedCount }) : t("create.status.imageGenerated"),
                    ...(resultUrls.length ? { resultUrls: Array.from(new Set([...(item.resultUrls || []), ...resultUrls])) } : {}),
                    ...(resultStorageKeys.length ? { resultStorageKeys: Array.from(new Set([...(item.resultStorageKeys || []), ...resultStorageKeys])) } : {}),
                }));
            } else if (mode === "audio") {
                const result = await runtime.runGenerationOperationOnce(retryContext?.clientOperationId, () =>
                    runtime.runBackendGenerationTask({
                        mode: "audio",
                        prompt: expandedPrompt,
                        config: requestConfig,
                        referenceAudios,
                        signal: requestLifecycle.signal,
                        metadata: { source: "create-page", conversationId: activeConversation.id, messageId: assistantMessage.id, ...referenceMetadata },
                        onTaskUpdate: bindTask,
                        ...retryContext,
                    }),
                );
                if (!result.audio?.storageKey && !result.audio?.dataUrl) throw new Error(t("create.page.noAudioResult"));
                const taskId = Array.from(boundTaskIds)[0];
                if (!taskId) throw new Error(t("create.page.missingTaskId"));
                const task = completedCreationGenerationTask(runtime, { taskId, task: boundTasks.get(taskId), mode: "audio", prompt: expandedPrompt, result, conversationId: activeConversation.id, messageId: assistantMessage.id });
                const materialized = await runtime.consumeGenerationTaskMessage(
                    task,
                    assistantMessage.id,
                    async ({ resultUrls, resultStorageKeys, effectKey }) => {
                        await updateOriginAssistant(
                            (item) =>
                                runtime.applyGenerationConsumerEffect(item, effectKey, (current) => ({
                                    ...current,
                                    status: "done" as const,
                                    content: t("create.status.audioGenerated"),
                                    resultUrls,
                                    ...(resultStorageKeys.length ? { resultStorageKeys } : {}),
                                })).value,
                            { flush: true },
                        );
                    },
                    { signal: requestLifecycle.signal },
                );
                if (!runtime.generationTaskMaterializedUrls(materialized)[0]) throw new Error(t("create.page.audioResultUnavailable"));
            } else {
                const result = await runtime.runGenerationOperationOnce(retryContext?.clientOperationId, () =>
                    runtime.runBackendGenerationTask({
                        mode: "video",
                        prompt: expandedPrompt,
                        config: requestConfig,
                        referenceImages,
                        referenceVideos,
                        referenceAudios,
                        signal: requestLifecycle.signal,
                        metadata: { source: "create-page", conversationId: activeConversation.id, messageId: assistantMessage.id, ...videoMetadata, ...referenceMetadata },
                        onTaskUpdate: bindTask,
                        ...retryContext,
                    }),
                );
                if (!result.video?.storageKey && !result.video?.dataUrl) throw new Error(t("create.page.noVideoResult"));
                const taskId = Array.from(boundTaskIds)[0];
                if (!taskId) throw new Error(t("create.page.missingTaskId"));
                const task = completedCreationGenerationTask(runtime, { taskId, task: boundTasks.get(taskId), mode: "video", prompt: expandedPrompt, result, conversationId: activeConversation.id, messageId: assistantMessage.id });
                const materialized = await runtime.consumeGenerationTaskMessage(
                    task,
                    assistantMessage.id,
                    async ({ resultUrls, resultStorageKeys, effectKey }) => {
                        await updateOriginAssistant(
                            (item) =>
                                runtime.applyGenerationConsumerEffect(item, effectKey, (current) => ({
                                    ...current,
                                    status: "done" as const,
                                    content: t("create.status.videoGenerated"),
                                    resultUrls,
                                    ...(resultStorageKeys.length ? { resultStorageKeys } : {}),
                                })).value,
                            { flush: true },
                        );
                    },
                    { signal: requestLifecycle.signal },
                );
                if (!runtime.generationTaskMaterializedUrls(materialized)[0]) throw new Error(t("create.page.videoResultUnavailable"));
            }
            flushOriginAssistant((item) => ({ ...item, status: "done" }));
        } catch (error) {
            if (runtime.isGenerationTaskCancelled(error, requestLifecycle.signal)) {
                flushOriginAssistant((item) => ({ ...item, status: "cancelled", content: t("create.status.stopped") }));
                return;
            }
            if (boundTaskIds.size && !runtime.isGenerationTaskTerminalError(error)) {
                // 任务已在后端建立，只是页面没等到终态或没读到结果（轮询中断、网络抖动、结果下载失败）：
                // 这不是生成失败。交给恢复监听继续跟进原任务；默认引导重新生成会让用户再付一次费。
                handedOverToRecovery = true;
                console.warn("创作任务等待中断，转交恢复监听继续跟进原任务", error);
                flushOriginAssistant((item) => ({ ...item, status: "pending", syncInterrupted: true, error: undefined, errorKind: undefined, createdAt: assistantMessage.createdAt }));
                return;
            }
            const message = generationErrorMessage(error);
            const failedTask = runtime.isGenerationTaskTerminalError(error) ? error.task : undefined;
            flushOriginAssistant((item) => ({
                ...item,
                status: "error",
                error: message,
                errorKind: boundTaskIds.size ? "task" : undefined,
                mediaRecoverable: failedTask?.canRecoverMedia || undefined,
                generationStatus: failedTask?.status ?? item.generationStatus,
                generationErrorCode: item.generationErrorCode || generationErrorCode(error),
                generationOperation: item.generationOperation || videoMetadata?.videoEditOperation || mode,
                createdAt: assistantMessage.createdAt,
                content: t("create.status.failed"),
            }));
        } finally {
            activeAbortControllersRef.current.delete(controller);
            for (const taskId of boundTaskIds) activeGenerationTaskIdsRef.current.delete(taskId);
            if (handedOverToRecovery && isSubmitActive()) setRecoveryEpoch((value) => value + 1);
            requestLifecycle.release();
            releaseRetryLock();
            releaseSubmitGate();
            if (submittingControllerRef.current === controller) {
                submittingControllerRef.current = null;
                if (mountedRef.current) setBusy(false);
            }
        }
    };

    useEffect(() => {
        if (!retrySequence) return;
        const pending = pendingRetryRef.current;
        if (!pending) return;
        pendingRetryRef.current = null;
        void submit(pending.context, pending.lockKey);
    }, [retrySequence]);

    const startNewConversation = () => {
        if (busy || openingCanvas || !conversationStorageReady) return activeId;
        const next = newConversation();
        setAgentMode(false);
        followLatestMessageRef.current = true;
        setConversations((current) => [next, ...current]);
        setActiveId(next.id);
        setPrompt("");
        setAttachments([]);
        setDraftReferences([]);
        setSelectedIDs([]);
        setFrameSelection({ mode: "auto" });
        setHistoryOpen(false);
        return next.id;
    };

    const sendDraft = (thinking?: ThinkingRequest) => {
        if (prompt.trim() && !busy && !referenceReplacementBusy && mode !== "audio") trackSiteTrafficAction(mode === "text" ? "creation_submit_text" : mode === "image" ? "creation_submit_image" : "creation_submit_video");
        void submit(undefined, undefined, thinking);
    };

    const prepareHomeSubmission = useEffectEvent(() => {
        const draft = takeHomeCreation(homeCreationId, activeConversationScope);
        if (!draft || !useUserStore.getState().user) return;

        const conversationId = startNewConversation();
        setMode(draft.mode);
        setPrompt(draft.prompt);
        setAttachments(draft.attachments);
        setDraftReferences(draft.references);
        setSelectedIDs(draft.pinnedSkillIDs ?? pinnedCreationSkills(draft.references));
        setFrameSelection({ mode: draft.settings.videoReferenceMode || "auto" });
        setRatio(draft.settings.ratio);
        setSeconds(draft.settings.seconds);
        setQuality(draft.settings.quality);
        setImageResolution(draft.settings.imageResolution);
        setImageParameters(draft.settings.imageParameters);
        setVideoQuality(draft.settings.videoQuality);
        setCount(draft.settings.count);
        setTextStreaming(draft.textStreaming);
        setHomeSubmission({ conversationId, scope: activeConversationScope, model: draft.model, thinking: draft.textThinking });
        navigate({ pathname: location.pathname, search: `?conversation=${conversationId}` }, { replace: true });
    });
    useEffect(() => {
        if (!homeCreationId || !composerPreferencesInitialized || !conversationStorageReady || conversationScope !== activeConversationScope || busy || openingCanvas) return;
        prepareHomeSubmission();
    }, [homeCreationId, composerPreferencesInitialized, conversationStorageReady, conversationScope, activeConversationScope, busy, openingCanvas]);

    const submitHomeDraft = useEffectEvent(() => {
        if (!homeSubmission || homeSubmission.conversationId !== activeConversation?.id || homeSubmission.scope !== getActiveUserScope()) return;
        sendDraft(homeSubmission.thinking);
        setHomeSubmission(null);
    });
    useEffect(() => {
        if (homeSubmission) submitHomeDraft();
    }, [homeSubmission, activeConversation?.id]);

    const continueOnCanvas = async (selectedAssetIds?: string[]) => {
        if (!activeConversation || openingCanvasRef.current) return;
        openingCanvasRef.current = true;
        setOpeningCanvas(true);
        const scope = getActiveUserScope();
        const source = activeConversation;
        try {
            const assets = useAssetStore.getState().assets;
            const generatedAssetIds =
                selectedAssetIds ||
                source.messages.flatMap((item) => {
                    const resultStorageKeys = item.resultStorageKeys || [];
                    const resultUrls = item.resultUrls || [];
                    if (!resultStorageKeys.length && !resultUrls.length) return [];
                    const ids = creationResultAssetIds(assets, { messageId: item.id, taskIds: item.taskIds || [], resultUrls, resultStorageKeys });
                    if (ids.length !== Math.max(resultStorageKeys.length, resultUrls.length)) throw new Error(t("create.page.handoffAssetsPending"));
                    return ids;
                });
            const referenceKeys = new Set(source.messages.flatMap((item) => (item.attachments || []).map((attachment) => attachment.storageKey).filter(Boolean)));
            const referenceAssetIds = assets.filter((asset) => (asset.kind === "image" || asset.kind === "video") && asset.data.storageKey && referenceKeys.has(asset.data.storageKey)).map((asset) => asset.id);
            const assetIds = [...generatedAssetIds, ...referenceAssetIds];
            if (assetIds.length) await saveRemoteUserDataNow([]);
            const result = await continueCreationConversationOnCanvas(source);
            if (!mountedRef.current || scope !== getActiveUserScope()) return;
            const next = updateCreationConversationSnapshot(conversationsRef.current, source.id, (item) => ({ ...item, canvasId: result.id }));
            conversationsRef.current = next;
            setConversations(next);
            await saveConversationHistory(next);
            if (!mountedRef.current || scope !== getActiveUserScope()) return;
            if (result.syncError) toast.warning(t("create.page.handoffSyncPending"));
            const params = new URLSearchParams({ conversation: result.sessionId });
            if (assetIds.length) {
                params.set("mode", "handoff");
                [...new Set(assetIds)].forEach((id) => params.append("asset", id));
            }
            navigate(workspacePath(`/canvas/${result.id}?${params.toString()}`));
        } catch (cause) {
            if (mountedRef.current && scope === getActiveUserScope()) toast.error(cause instanceof Error ? cause.message : t("create.page.handoffFailed"));
        } finally {
            openingCanvasRef.current = false;
            if (mountedRef.current) setOpeningCanvas(false);
        }
    };

    const selectConversation = (conversation: CreationConversation) => {
        if (busy || openingCanvas || !conversationStorageReady) return;
        setAgentMode(false);
        followLatestMessageRef.current = true;
        setActiveId(conversation.id);
        setPrompt("");
        setAttachments([]);
        setDraftReferences([]);
        setSelectedIDs([]);
        setFrameSelection({ mode: "auto" });
        setHistoryOpen(false);
    };

    const selectConversationRoute = useCreationConversationRoute({
        scope: activeConversationScope,
        ready: userSessionHydrated && hydrated && conversationStorageReady && conversationScope === activeConversationScope,
        activeId,
        canSelect: !busy && !openingCanvas,
        ids: conversations.map((conversation) => conversation.id),
        onSelect: (id) => {
            const conversation = conversationsRef.current.find((item) => item.id === id);
            if (conversation) selectConversation(conversation);
        },
        onNew: startNewConversation,
    });
    const startNewConversationFromHistory = () => selectConversationRoute(startNewConversation());
    const selectConversationFromHistory = (conversation: CreationConversation) => {
        if (busy || openingCanvas || !conversationStorageReady) return;
        selectConversation(conversation);
        selectConversationRoute(conversation.id);
    };

    const confirmDeleteConversation = (conversation: CreationConversation) => {
        const session = historySessionRef.current;
        const scope = getActiveUserScope();
        const title = conversation.title.trim() || t("create.conversation.untitled");
        const label = title.length > 32 ? `${title.slice(0, 32)}...` : title;
        modal.confirm({
            className: "workspace-modal workspace-modal-compact",
            title: t("create.page.deleteTitle"),
            content: t("create.page.deleteContent", { title: label }),
            okText: t("create.history.delete"),
            okButtonProps: { danger: true },
            cancelText: t("create.page.deleteKeep"),
            onOk: async () => {
                try {
                    if (!session || session !== historySessionRef.current || scope !== getActiveUserScope()) throw new Error("账号已切换");
                    const remaining = removeCreationConversationSnapshot(conversationsRef.current, conversation.id);
                    const sortedRemaining = [...remaining].sort((left, right) => conversationTimestamp(right.updatedAt) - conversationTimestamp(left.updatedAt));
                    const fallback = sortedRemaining.find((item) => item.messages.length > 0) || sortedRemaining[0] || newConversation();
                    const next = remaining.length ? remaining : [fallback];
                    await session.remove(conversation.id, next);
                    if (session !== historySessionRef.current || scope !== getActiveUserScope()) return;
                    void session.sync();
                    conversationsRef.current = next;
                    setConversations(next);
                    if (activeIdRef.current === conversation.id) {
                        followLatestMessageRef.current = true;
                        activeIdRef.current = fallback.id;
                        setActiveId(fallback.id);
                        selectConversationRoute(fallback.id);
                        setPrompt("");
                        setAttachments([]);
                        setDraftReferences([]);
                        setSelectedIDs([]);
                        setFrameSelection({ mode: "auto" });
                    }
                    toast.success(t("create.page.deleted"));
                } catch (error) {
                    toast.error(error instanceof Error ? error.message : t("create.page.deleteFailed"));
                    throw error;
                }
            },
        });
    };

    const renameConversationTitle = (conversation: CreationConversation, title: string) => {
        const nextTitle = title.trim().slice(0, 120);
        if (!nextTitle || nextTitle === conversation.title.trim()) return;
        const next = updateCreationConversationSnapshot(conversationsRef.current, conversation.id, (item) => ({ ...item, title: nextTitle }));
        conversationsRef.current = next;
        setConversations(next);
        void saveConversationHistory(next).catch((error) => toast.error(error instanceof Error ? error.message : t("create.page.renameFailed")));
    };

    const restoreMessageDraft = (item: CreationMessage) => {
        const nextMode = item.mode || "text";
        const nextSettings = item.settings;
        setAgentMode(false);
        selectMode(nextMode);
        setPrompt(item.content);
        setAttachments(item.attachments ? [...item.attachments] : []);
        setDraftReferences(item.references ? [...item.references] : []);
        setSelectedIDs(canUseSkills ? pinnedCreationSkills(item.references) : []);
        setFrameSelection({ mode: nextSettings?.videoReferenceMode || "auto" });
        if (canUseSkills && item.references?.some((reference) => reference.kind === "skill")) skills.load();
        const available = item.model && selectableModelsByCapability(config, nextMode).includes(item.model) && (!workspaceTeamId || resolveModelChannel(config, item.model).scope === "system");
        if (item.model && available) updateConfig(nextMode === "text" ? "textModel" : nextMode === "image" ? "imageModel" : nextMode === "audio" ? "audioModel" : "videoModel", item.model);
        else if (item.model) toast.warning(t("create.composer.modelUnavailable"));
        if (!nextSettings) return;
        setRatio(nextSettings.ratio);
        setSeconds(nextSettings.seconds);
        setQuality(nextSettings.quality);
        setVideoQuality(nextSettings.videoQuality);
        setCount(nextSettings.count);
        if (nextMode === "image") {
            const restored = { imageResolution: nextSettings.imageResolution || "auto", imageParameters: available ? nextSettings.imageParameters || "{}" : "{}" };
            setImageResolution(restored.imageResolution);
            setImageParameters(restored.imageParameters);
            rememberImageSettings({ ratio: nextSettings.ratio, quality: nextSettings.quality, count: nextSettings.count, model: available ? item.model : undefined, ...restored });
        }
        if (nextMode === "video") rememberVideoSettings({ ratio: nextSettings.ratio, seconds: nextSettings.seconds, videoQuality: nextSettings.videoQuality });
    };

    const retryFailedMessage = async (item: CreationMessage, index: number) => {
        const previous = item.role === "assistant" ? activeConversation?.messages[index - 1] : item;
        if (!previous?.content || busy) return;
        const retryOf = item.taskIds?.[0];
        const restoreForRetry = () => {
            followLatestMessageRef.current = true;
            restoreMessageDraft(previous);
            const removedIds = new Set([item.id, previous.id]);
            if (activeConversation)
                void historySessionRef.current?.removeMessages(activeConversation.id, [...removedIds]).catch((error: unknown) => setHistorySync({ phase: "error", message: error instanceof Error ? error.message : "本地删除记录保存失败" }));
            updateActive((conversation) => {
                const messages = conversation.messages.filter((message) => !removedIds.has(message.id));
                const firstPrompt = messages.find((message) => message.role === "user")?.content.trim();
                return { ...conversation, title: firstPrompt ? firstPrompt.slice(0, 24) : t("create.conversation.untitled"), updatedAt: new Date().toISOString(), messages };
            });
        };
        if (!retryOf) {
            restoreForRetry();
            return;
        }
        if (retryPreparingRef.current.has(retryOf)) return;
        retryPreparingRef.current.add(retryOf);
        try {
            const runtime = await loadCreationRuntime();
            const attemptGroupId = item.attemptGroupId || item.retryOf || retryOf;
            const context: CreationRetryContext = {
                ...(await runtime.createGenerationRetryContext(retryOf, attemptGroupId)),
                ...(item.taskIds && item.taskIds.length > 1 ? { retryContextsByBatchIndex: await runtime.createGenerationBatchRetryContexts(item.taskIds, attemptGroupId) } : {}),
            };
            restoreForRetry();
            pendingRetryRef.current = { context, lockKey: retryOf };
            setRetrySequence((current) => current + 1);
        } catch (error) {
            retryPreparingRef.current.delete(retryOf);
            toast.error(generationErrorMessage(error));
        }
    };

    // 作品可能已经生成（页面只是没拿到结果，或仍在重连），或上游超时后费用不确定时，重新生成会提交新任务并再次扣费，先确认。
    const regenerateMessage = (item: CreationMessage, index: number) => {
        const resultMayExist = creationMessageNeedsResultSync(item) || Boolean(item.syncInterrupted && (item.status === "pending" || item.status === "streaming"));
        const costUncertain = item.status === "error" && isGenerationCostUncertainError(item.error);
        if (!resultMayExist && !costUncertain) {
            void retryFailedMessage(item, index);
            return;
        }
        modal.confirm({
            className: "workspace-modal workspace-modal-compact",
            title: t(resultMayExist ? "create.page.regenerateTitle" : "create.page.regenerateUncertainTitle"),
            content: t(resultMayExist ? "create.page.regenerateContent" : "create.page.regenerateUncertainContent"),
            okText: t("create.page.regenerateConfirm"),
            cancelText: t("create.page.regenerateCancel"),
            onOk: () => retryFailedMessage(item, index),
        });
    };

    const createVariant = (item: CreationMessage, index: number) => {
        const previous = item.role === "assistant" ? activeConversation?.messages[index - 1] : item;
        if (!previous?.content || busy) return;
        restoreMessageDraft(previous);
    };

    const threadActions: CreationThreadMessageActions = {
        regenerateMessage,
        refreshMessageResult,
        recoverMessageMedia,
        createVariant,
        useImageReference: (image) => void addComposerReferences({ kind: "result", image }),
        continueOnCanvas: (ids) => void continueOnCanvas(ids),
        editUserMessage: (item) => {
            if (busy || referenceReplacementBusy || referenceDropLock.current) return toast.info(t("create.inputChange.busy"));
            restoreMessageDraft(item);
            window.requestAnimationFrame(() => composerFocusRef.current?.focus());
        },
    };
    const threadMessageActionsRef = useRef(threadActions);
    threadMessageActionsRef.current = threadActions;

    if ((!hydrated || !activeConversation) && conversationStorageError) {
        return (
            <div className="grid h-full place-items-center">
                <div className="text-center">
                    <p role="alert" className="mb-3 text-sm text-foreground/65">
                        创作记录读取失败：{conversationStorageError}
                    </p>
                    <Button
                        onClick={() => {
                            setConversationStorageError("");
                            setConversationLoadAttempt((attempt) => attempt + 1);
                        }}
                    >
                        重试
                    </Button>
                </div>
            </div>
        );
    }
    if (!hydrated || !activeConversation)
        return (
            <div className="grid h-full place-items-center">
                <Spin />
            </div>
        );

    const handleThreadScroll = () => {
        const container = threadScrollRef.current;
        if (!container) return;
        followLatestMessageRef.current = container.scrollHeight - container.scrollTop - container.clientHeight <= 160;
        if (isEmpty) {
            // Keep the original editor in flow: changing its height here feeds
            // scroll anchoring back into this handler and causes flicker.
            const bottom = launchpadRef.current?.getBoundingClientRect().bottom;
            if (bottom === undefined) return;
            const remaining = bottom - container.getBoundingClientRect().top;
            if (remaining < -16) setLaunchpadCondensed(true);
            else if (remaining > 24 || container.scrollTop <= 24) setLaunchpadCondensed(false);
        }
    };

    const generationActive = activeConversation.messages.some((message) => message.role === "assistant" && message.status === "pending");
    const canReferencePreviousImage =
        mode === "image" &&
        (pickerMode === "media" || maxReferences > 0) &&
        !attachments.some((attachment) => creationAttachmentKind(attachment) === "image") &&
        activeConversation.messages.some((message) => message.mode === "image" && message.status === "done" && (message.resultStorageKeys?.length || message.resultUrls?.length));
    const imageReferenceBusy = busy || referenceReplacementBusy || referenceDropBusy;
    const pendingConflicts = pendingInputChange && inputConflicts(pendingInputChange, mode, prompt, attachments);
    const requestInputChange = (change: CreationInputChange, choice?: "append" | "replace") => {
        if (imageReferenceBusy || referenceDropLock.current) {
            toast.info(t("create.inputChange.busy"));
            return;
        }
        if (change.openLibrary && !requireCreationLogin()) return;
        const { needsChoice } = inputConflicts(change, mode, prompt, attachments);
        if (!choice && needsChoice) {
            setPendingInputChange(change);
            return;
        }
        setPendingInputChange(null);
        let nextPrompt = prompt;
        if (change.prompt !== undefined && change.prompt !== prompt) nextPrompt = choice === "append" && prompt.trim() ? prompt + "\n\n" + change.prompt : change.prompt;
        setAgentMode(false);
        if (change.mode !== mode) selectMode(change.mode);
        setPrompt(nextPrompt);
        if (change.openLibrary) setLibraryOpen(true);
        if (change.prompt === undefined) return;
        threadScrollRef.current?.scrollTo({ top: 0, behavior: reducedMotion ? "auto" : "smooth" });
        window.requestAnimationFrame(() => composerFocusRef.current?.focus({ preventScroll: true }));
    };
    const startPrompt = (mode: CreationMode, prompt: string) => requestInputChange({ mode, prompt });
    const requestModeChange = (mode: CreationMode) => requestInputChange({ mode });

    const composerProps = {
        mode,
        prompt,
        setPrompt,
        busy,
        generationActive,
        referenceReplacementBusy,
        referenceDropBusy,
        onReferenceDrop: addComposerReferences,
        attachments,
        referenceIssue,
        skills: skills.selection(mentionReferences),
        onAddMentionAsset: (_item: AssetLibraryPickerItem, attachment: CreationAttachment) => {
            if (!requireCreationLogin()) return false;
            reorderAttachments([...attachments, attachment]);
            return true;
        },
        frames,
        onPickFrame: (slot: FrameSlot) => {
            if (!requireCreationLogin()) return;
            frames.setPicker(slot);
            setLibraryOpen(true);
        },
        referenceImageSize,
        maxReferences,
        references: mentionReferences,
        onRemoveAttachment: removeAttachment,
        onClearAttachments: clearAttachments,
        onClearComposer: clearComposer,
        onReorderAttachments: reorderAttachments,
        onReplaceAttachment: replaceReferenceFromTrack,
        onReplaceReferenceFiles: replaceReferenceFromFiles,
        onOpenLibrary: openReferenceLibrary,
        onModeChange: requestModeChange,
        model: selectedModel,
        modelRequirements,
        imageProfile,
        videoProfile,
        videoReferenceLimits,
        config: generationConfig,
        onModelChange: (value: string) => updateConfig(mode === "text" ? "textModel" : mode === "image" ? "imageModel" : mode === "audio" ? "audioModel" : "videoModel", value),
        onAudioConfigChange: (key: CanvasAudioSettingKey, value: string) => updateConfig(key === "instrumental" ? "audioInstrumental" : key, value),
        ratio,
        setRatio: setComposerRatio,
        seconds,
        setSeconds: setComposerSeconds,
        quality,
        setQuality: setComposerQuality,
        imageResolution,
        setImageResolution: setComposerImageResolution,
        imageParameters,
        setImageParameters: (value: string) => {
            setImageParameters(value);
            rememberImageSettings({ model: selectedModel, imageParameters: value });
        },
        setTransparentBackground: (value: string) => useConfigStore.getState().updateConfig("transparentBackground", value),
        videoQuality,
        setVideoQuality: setComposerVideoQuality,
        count,
        setCount: setComposerCount,
        textStreaming,
        setTextStreaming,
        textThinkingLevels,
        textThinkingLevel,
        textThinkingRequest,
        setTextThinkingLevel,
        promptOptimizerProvider,
        composerFocusRef,
        onPromptFocus: skills.load,
        onSubmit: sendDraft,
    };
    const homeModePicker = <CreationModeDropdown mode={mode} onModeChange={requestModeChange} />;

    return (
        <>
            {skills.modal}
            <div className="creation-home creation-inspiration-layout relative flex h-full min-h-0 flex-col overflow-hidden">
                {conversationStorageError ? (
                    <p role="status" className="mx-auto mb-3 max-w-3xl px-4 text-xs text-foreground/55">
                        本地历史读取失败，当前会话仍保留。 {conversationStorageError}{" "}
                        <button
                            type="button"
                            className="underline underline-offset-2"
                            onClick={() => {
                                setConversationStorageError("");
                                setConversationLoadAttempt((attempt) => attempt + 1);
                            }}
                        >
                            重试
                        </button>
                    </p>
                ) : null}
                {isEmpty ? (
                    <>
                        <AnimatePresence>
                            {launchpadCondensed && !agentMode ? (
                                <motion.div
                                    className="creation-floating-prompt"
                                    key="floating-prompt"
                                    style={{ x: "-50%" }}
                                    initial={{ opacity: 0, y: -12, scale: 0.97 }}
                                    animate={{ opacity: 1, y: 0, scale: 1 }}
                                    exit={{ opacity: 0, y: -8, scale: 0.98 }}
                                    transition={reducedMotion ? { duration: 0 } : { type: "spring", stiffness: 360, damping: 32, mass: 0.8 }}
                                >
                                    <PenLine aria-hidden="true" />
                                    <input aria-label={t("create.page.quickEditLabel")} placeholder={t("create.page.quickEditPlaceholder")} value={prompt} disabled={busy || referenceReplacementBusy} onChange={(event) => setPrompt(event.target.value)} />
                                    <Tooltip title={t("create.page.expandComposer")}>
                                        <button
                                            type="button"
                                            aria-label={t("create.page.expandComposer")}
                                            onClick={() => {
                                                threadScrollRef.current?.scrollTo({ top: 0, behavior: reducedMotion ? "auto" : "smooth" });
                                                composerFocusRef.current?.focus({ preventScroll: true });
                                            }}
                                        >
                                            <Maximize2 />
                                        </button>
                                    </Tooltip>
                                </motion.div>
                            ) : null}
                        </AnimatePresence>
                        <main ref={threadScrollRef} onScroll={handleThreadScroll} className="creation-home-scroll creation-scrollbar">
                            <section ref={launchpadRef} className="creation-launchpad" aria-label={t("create.page.launchpadLabel")}>
                                <header className="creation-start-heading creation-inspiration-heading">
                                    <div>
                                        <h1>{themeHomeHeading || t("create.page.heading", { brand: brandName })}</h1>
                                        <p>{t("create.page.subheading")}</p>
                                    </div>
                                    <div className="creation-inspiration-history">
                                        <button type="button" className="creation-history-entry" aria-label={t("create.page.viewHistory")} aria-expanded={historyOpen} onClick={() => setHistoryOpen(true)}>
                                            <History aria-hidden="true" />
                                            <span>{t("create.history.title")}</span>
                                        </button>
                                        {historySync.phase === "error" || historySync.phase === "conflict" || Boolean(historySync.unresolvedCount) || historySync.message ? (
                                            <div className="creation-history-sync" role="status" aria-live="polite">
                                                <span title={historySync.message}>{t(`create.historySync.${historySync.phase}`)}</span>
                                                {historySync.message ? <span> · {historySync.message}</span> : null}
                                                {historySync.phase === "error" ? (
                                                    <button type="button" onClick={() => void historySessionRef.current?.sync()}>
                                                        {t("create.historySync.retry")}
                                                    </button>
                                                ) : null}
                                            </div>
                                        ) : null}
                                        <CreationHistoryConflicts key={activeConversationScope} session={historySessionRef.current} status={historySync} busy={busy} />
                                    </div>
                                </header>
                                <div className={cn("creation-composer-stage is-home-mode", agentMode && "is-agent-mode")}>
                                    {agentMode ? (
                                        <CreationModeCard mode={mode} agentActive onAgentSelect={() => setAgentMode(true)} onModeChange={requestModeChange}>
                                            <CreationAgentEntry />
                                        </CreationModeCard>
                                    ) : (
                                        <div className="creation-empty-composer">
                                            <CreationComposer {...composerProps} modePicker={homeModePicker} variant="empty" />
                                        </div>
                                    )}
                                </div>
                                {!workspaceTeamId && <CreationEmptySuggest onStartPrompt={startPrompt} onOpenLibrary={() => requestInputChange({ mode: "image", openLibrary: true })} />}
                            </section>
                            <CreationRecentCanvases onRequireLogin={() => openAuth()} />
                            <Suspense
                                fallback={
                                    <div className="creation-hall-loading" role="status">
                                        {t("create.page.hallLoading")}
                                    </div>
                                }
                            >
                                {!workspaceTeamId && <InspirationHall onUse={(item) => startPrompt(item.mode, fillablePrompt(item))} />}
                            </Suspense>
                            {inspirationSourcesVisible ? (
                                <div className="creation-source-notice">
                                    <details>
                                        <summary>{t("create.page.sourcesSummary")}</summary>
                                        {declaredInspirationSources().map((source) => (
                                            <p key={source.name ?? source.label}>
                                                {source.notice}
                                                {source.repository ? (
                                                    <>
                                                        {" "}
                                                        <a href={source.repository} target="_blank" rel="noreferrer">
                                                            {source.name} · {source.license}
                                                        </a>
                                                    </>
                                                ) : null}
                                            </p>
                                        ))}
                                    </details>
                                </div>
                            ) : null}
                        </main>
                    </>
                ) : (
                    <div className="creation-thread-workbench">
                        <CreationWorkspaceToolbar
                            onNewConversation={startNewConversationFromHistory}
                            onOpenHistory={() => setHistoryOpen(true)}
                            shots={videoShots}
                            onJumpToShot={jumpToShot}
                            onContinueCanvas={() => void continueOnCanvas()}
                            openingCanvas={openingCanvas}
                        />
                        <main ref={threadScrollRef} onScroll={handleThreadScroll} className="creation-thread-scroll creation-scrollbar">
                            <section className="creation-thread-stage">
                                <div className="creation-results">
                                    {visibleMessageStart > 0 ? (
                                        <div className="mb-3 flex justify-center">
                                            <Button size="small" type="text" onClick={() => setVisibleMessageCount((current) => Math.min(totalMessages, current + DEFAULT_VISIBLE_THREAD_MESSAGES))}>
                                                查看更早的 {Math.min(DEFAULT_VISIBLE_THREAD_MESSAGES, visibleMessageStart)} 条消息（共 {totalMessages} 条）
                                            </Button>
                                        </div>
                                    ) : null}
                                    {activeConversation.messages.slice(visibleMessageStart).map((item, offset) => (
                                        <CreationThreadMessageRow
                                            key={item.id}
                                            item={item}
                                            index={visibleMessageStart + offset}
                                            shotNumber={creationVideoShotOrdinal(videoShots, item)}
                                            assetIndex={creationAssetIndex}
                                            refreshingResult={resultRefreshIds.has(item.id)}
                                            imageReferenceBusy={imageReferenceBusy}
                                            openingCanvas={openingCanvas}
                                            actionsRef={threadMessageActionsRef}
                                        />
                                    ))}
                                </div>
                            </section>
                        </main>
                        <section className="creation-thread-composer">
                            <CreationComposer {...composerProps} variant="thread" placeholderOverride={canReferencePreviousImage ? "描述新画面，修改之前的图请先点「用作参考图」" : undefined} />
                        </section>
                    </div>
                )}
            </div>
            {pendingInputChange && pendingConflicts && (
                <CreationInputChoice
                    change={pendingInputChange}
                    warnReferences={pendingConflicts.changesReferences}
                    canAppend={pendingConflicts.changesPrompt}
                    onCancel={() => setPendingInputChange(null)}
                    onApply={(choice) => requestInputChange(pendingInputChange, choice)}
                />
            )}
            <CreationHistoryDrawer
                open={historyOpen}
                conversations={historyConversations}
                activeId={activeConversation.id}
                onNew={startNewConversationFromHistory}
                onClose={() => setHistoryOpen(false)}
                onSelect={selectConversationFromHistory}
                onDelete={confirmDeleteConversation}
                onRename={renameConversationTitle}
            />
            {libraryOpen ? (
                <Suspense fallback={null}>
                    <AssetLibraryPickerModal
                        remoteLibrary
                        remoteKind={teamTextLibrary ? "text" : frames.picker ? "image" : undefined}
                        multiple={!frames.picker}
                        confirmLabel={teamTextLibrary ? (count) => t("create.library.insertTextCount", { count }) : undefined}
                        acceptRemoteItems
                        remoteItemDisabledReason={(asset) => creationLibraryDisabledReason(pickerMode, asset.kind, videoReferenceLimits, Boolean(workspaceTeamId))}
                        open={libraryOpen}
                        items={libraryItems}
                        categoryLabels={{ ...creationAssetCategoryLabels, ...externalAssetSources.categoryLabels }}
                        folders={externalAssetSources.folders}
                        initialSelectedIds={teamTextLibrary || frames.picker ? undefined : attachments.flatMap((item) => (item.id.startsWith("asset:") ? [item.id.slice(6)] : item.id.startsWith("external:") ? [item.id] : []))}
                        upload={
                            workspaceTeamId || !libraryUploadKinds.length
                                ? undefined
                                : {
                                      quickPick: true,
                                      accept: libraryUploadKinds.map((kind) => `${kind}/*`).join(","),
                                      description: libraryUploadKinds.length === 1 && libraryUploadKinds[0] === "image" ? t("create.page.uploadHintImage") : libraryUploadKinds.map((kind) => t(`create.kind.${kind}`)).join(" / "),
                                      onUpload: uploadLibraryAssets,
                                      external: {
                                          accept: "image/*",
                                          description: t("create.page.uploadHintEagle"),
                                          onUpload: (files, folderId) => {
                                              if (!requireCreationLogin()) return Promise.resolve([]);
                                              return externalAssetSources.uploadExternalFiles(files, folderId);
                                          },
                                      },
                                  }
                        }
                        onClose={() => {
                            frames.setPicker(undefined);
                            setLibraryOpen(false);
                        }}
                        onConfirm={handleLibrarySelect}
                    />
                </Suspense>
            ) : null}
        </>
    );
}

type CreationThreadMessageActions = {
    regenerateMessage: (item: CreationMessage, index: number) => void;
    refreshMessageResult: (item: CreationMessage) => Promise<void> | void;
    recoverMessageMedia: (item: CreationMessage) => Promise<void> | void;
    createVariant: (item: CreationMessage, index: number) => void;
    useImageReference: (image: CreationImageDrag) => void;
    continueOnCanvas: (ids?: string[]) => void;
    editUserMessage: (item: CreationMessage) => void;
};

const CreationThreadMessageRow = memo(function CreationThreadMessageRow({
    item,
    index,
    shotNumber,
    assetIndex,
    refreshingResult,
    imageReferenceBusy,
    openingCanvas,
    actionsRef,
}: {
    item: CreationMessage;
    index: number;
    shotNumber: number;
    assetIndex: CreationAssetIndex;
    refreshingResult: boolean;
    imageReferenceBusy: boolean;
    openingCanvas: boolean;
    actionsRef: RefObject<CreationThreadMessageActions>;
}) {
    const onRetryFailure = useCallback(() => actionsRef.current.regenerateMessage(item, index), [actionsRef, index, item]);
    const onRefreshResult = useCallback(() => void actionsRef.current.refreshMessageResult(item), [actionsRef, item]);
    const onRecoverMedia = useCallback(() => void actionsRef.current.recoverMessageMedia(item), [actionsRef, item]);
    const onCreateVariant = useCallback(() => actionsRef.current.createVariant(item, index), [actionsRef, index, item]);
    const onUseImageReference = useCallback((image: CreationImageDrag) => actionsRef.current.useImageReference(image), [actionsRef]);
    const onContinueCanvas = useCallback((ids?: string[]) => actionsRef.current.continueOnCanvas(ids), [actionsRef]);
    const onEditUserMessage = useCallback(() => actionsRef.current.editUserMessage(item), [actionsRef, item]);

    return (
        <div id={`creation-shot-${item.id}`} className="creation-thread-message">
            <CreationMessageView
                item={item}
                shotNumber={shotNumber}
                assetIndex={assetIndex}
                onRetryFailure={onRetryFailure}
                onRefreshResult={onRefreshResult}
                onRecoverMedia={onRecoverMedia}
                refreshingResult={refreshingResult}
                onCreateVariant={onCreateVariant}
                onUseImageReference={onUseImageReference}
                imageReferenceBusy={imageReferenceBusy}
                onContinueCanvas={onContinueCanvas}
                openingCanvas={openingCanvas}
                onEditUserMessage={onEditUserMessage}
            />
        </div>
    );
});
