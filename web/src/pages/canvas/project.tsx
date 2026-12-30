import "@/styles/features/canvas-editor.css";
import { workspacePath, workspaceTeamId } from "@/lib/workspace-routes";
import { useCanvasTransferAccess } from "@/hooks/use-canvas-transfer-access";
import { CanvasWorkspacePanel } from "@/components/canvas/canvas-workspace-panel";
import { CanvasGestureRenderWindow } from "./canvas-gesture-render-window";
import { CanvasNodeResizeMotionProvider } from "@/components/canvas/canvas-node-resize-motion";
import "@/lib/plugins/builtin/ai-art-critique";
import "@/lib/plugins/builtin/media-conversion";
import { useCanvasImageLayerGroups } from "./use-canvas-image-layer-groups";
import { useCanvasImageLayerMaterials } from "./use-canvas-image-layer-materials";
import { isCanvasNodeGenerating } from "@/lib/canvas/canvas-node-task-state";
import { createCanvasStateWriter } from "@/lib/canvas/canvas-editor-state";
import { canCancelGenerationTask } from "@/lib/generation-task-display";
import { generationErrorMessage } from "@/lib/generation-error";
import { lazy, Suspense, useCallback, useDeferredValue, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { MouseEvent as ReactMouseEvent, ReactNode, SetStateAction } from "react";
import { canvasNodeUsesCustomContent } from "@/components/canvas/canvas-node-content";
import type { CanvasSpatialIndex } from "@/lib/canvas/canvas-spatial-index";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { loadAssetsForUse, saveRemoteUserDataNow } from "@/services/user-data-sync";
import { canvasAssetHandoffIds } from "@/lib/canvas/canvas-asset-handoff";
import { useEffectiveConfig } from "@/stores/use-config-store";
import { createCanvasGenerationLiveProjectAdapter, registerCanvasGenerationLiveProject } from "@/services/canvas-generation-consumer";
import { getActiveUserScope } from "@/lib/user-scope";
import { getResource, getResourceAccess, resolveResourceAccessURL, resourceFileUrl, resourceIdFromStorageKey, syncResourceToArkPrivateAsset } from "@/services/api/resources";
import { uploadImage } from "@/services/image-storage";
import { imageMetadata } from "@/lib/canvas/canvas-generation-task-sync";
import copyToClipboard from "copy-to-clipboard";
import { serializeSrtEntries } from "@/lib/timeline/srt-parser";
import { nanoid } from "nanoid";
import {
    canvasAppearanceBaseTheme,
    canvasAppearanceForTheme,
    DEFAULT_CANVAS_BACKGROUND_MODE,
    normalizeCanvasAppearance,
    resolveCanvasAppearance,
    switchCanvasAppearanceTheme,
    writeCanvasAppearanceDefault,
    type CanvasAppearance,
} from "@/lib/canvas/canvas-appearance";
import { canvasThemes, type CanvasBackgroundMode } from "@/lib/canvas-theme";
import { canvasGridSnapSize, observeCanvasGestureActive } from "@/lib/canvas/canvas-live-viewport";
import { createCanvasInteractionChannel } from "@/lib/canvas/canvas-interaction-channel";
import { queryCanvasConnectionHits } from "@/lib/canvas/canvas-connection-selection";
import { filterCanvasDisplayConnections, persistCanvasHideNodeConnections, readCanvasHideNodeConnections } from "@/lib/canvas/canvas-connection-visibility";
import { summarizeCanvasContext } from "@/lib/canvas/canvas-context-summary";
import { refreshCanvasCharacterReferenceNodes } from "@/lib/canvas/canvas-character-reference";
import { flushAssetStorePersistence, useAssetStore, type Asset, type ImageAsset } from "@/stores/use-asset-store";
import { flushCanvasStorePersistence, useCanvasStore } from "@/stores/canvas/use-canvas-store";
import { ensureCanvasNodeAsset } from "@/services/project-asset-sync";
import { useCanvasThemeStore, useCanvasThemeScope } from "@/stores/canvas/use-canvas-theme-store";
import { useThemeStore } from "@/stores/use-theme-store";
import { useDocumentTitleStore } from "@/stores/use-document-title-store";
import { useUserStore } from "@/stores/use-user-store";
import { App, Button } from "antd";
import { ArrowLeftRight } from "lucide-react";
import { AppModal } from "@/components/ui/product/app-modal";
import { getNodeSpec } from "@/constant/canvas";
import { CanvasConfigComposer } from "@/components/canvas/canvas-config-composer";
const LazyCanvasConfigNodePanel = lazy(() => import("@/components/canvas/canvas-config-node-panel").then((module) => ({ default: module.CanvasConfigNodePanel })));
import { CanvasActiveTaskPanel } from "@/components/canvas/canvas-active-task-panel";
import { canvasStoryboardToDramaSource } from "@/lib/canvas/drama-canvas-projection";
import { CanvasCharacterReferenceNodeContent } from "@/components/canvas/canvas-character-reference-node";
import { WorkspaceState } from "@/components/layout/workspace-state";
import { resolveProjectCanvasStyle } from "@/lib/canvas/canvas-style-presets";
import { createStyleProfileSnapshot, resolveStyleProfile, serializeStyleProfile } from "@/lib/canvas/style-profile";
import { CanvasNodeToolbar, CanvasNodeInfoModal } from "@/components/canvas/canvas-node-toolbar";
import { listVideoProcessingModels } from "@/lib/canvas/canvas-video-processing";
import { CanvasFileDropOverlay } from "@/components/canvas/canvas-file-drop-overlay";
import { CanvasViewport } from "@/components/canvas/canvas-viewport";
import { useCanvasInteractionPreferences } from "@/components/canvas/use-canvas-interaction-preferences";
import { CanvasCollaborationLayer } from "@/components/canvas/canvas-collaboration-layer";
import { Minimap } from "@/components/canvas/canvas-mini-map";
import { CanvasNodePromptPanel, type CanvasNodeGenerationMode } from "@/components/canvas/canvas-node-prompt-panel";
import { CanvasReferencePickerBar, type CanvasReferencePickState } from "@/components/canvas/canvas-reference-picker";
import { CanvasVideoDraftActions } from "@/components/canvas/canvas-video-draft-actions";
import { handleListGenerate } from "./list-mode-generator";
import { CanvasEmptyViewportNotice, CanvasRegionNotice } from "@/components/canvas/canvas-empty-viewport-notice";
import { useCanvasViewToolShortcuts } from "@/components/canvas/canvas-view-tool-shortcuts";
import { CanvasToolbar } from "@/components/canvas/canvas-toolbar";
import { useCanvasCreateCommands } from "@/components/canvas/use-canvas-create-commands";
import { assetPickerSelectionToInsertPayloads, type InsertAssetPayload } from "@/lib/canvas/asset-insert-payloads";
import { getProject, listCharacters, type ProjectAsset } from "@/services/api/projects";
import { CanvasZoomControls } from "@/components/canvas/canvas-zoom-controls";
import { persistCanvasAgentCameraFollow, readCanvasAgentCameraFollow } from "@/lib/canvas/canvas-agent-camera-follow";
import { bindingForConnectedNode, replaceStoryboardRowAssets, storyboardRowReferenceNodeIds } from "@/lib/canvas/canvas-storyboard-materializer";
import { normalizeStoryboardAssetBindings } from "@/lib/canvas/canvas-storyboard-assets";
import { normalizeAssetCategory } from "@/lib/asset-category";
import { promoteLegacyBatchTableSize } from "@/lib/canvas/canvas-batch-table";
import { filterBatchCellConnections, parseBatchCellHandle, reconcileBatchCellConnections, syncBatchColumnReferences, type BatchScroll } from "@/lib/canvas/canvas-batch-references";
import { useCanvasBatchReferences } from "./use-canvas-batch-references";
import { useCanvasImageRotation } from "./use-canvas-image-rotation";
import { useCanvasAudioStem } from "./use-canvas-audio-stem";
import { CanvasAudioStemTask } from "@/components/canvas/canvas-audio-stem-task";
import { storyboardMinNodeHeight } from "@/lib/canvas/canvas-storyboard-layout";
const LazyCanvasPrevisNodePanel = lazy(() => import("@/components/canvas/previs/canvas-previs-node-panel").then((module) => ({ default: module.CanvasPrevisNodePanel })));
import { useFocusMode } from "@/hooks/use-focus-mode";
import { canvasReferenceCycleNodeIds, canvasResourceMentionConfigId, canvasResourceMentionReceiverId, connectCanvasResourceMention, getDisallowedCanvasReferenceTypes, isCanvasReferenceTypeAllowed } from "@/lib/canvas/canvas-resource-mention";
import { writeCanvasNodePrompt } from "@/lib/canvas/canvas-node-prompt";
import {
    applyCanvasConnectionPromptSync,
    buildCanvasAgentMentionReferences,
    canvasResourceMentionToken,
    buildCanvasNodeMentionReferenceMap,
    buildCanvasResourceReferences,
    getContextResourceNodes,
    normalizeCanvasNodeMentionTokens,
    reorderCanvasResourceConnections,
    replaceCanvasReferenceMentions,
    type CanvasResourceReference,
} from "@/lib/canvas/canvas-resource-references";
import { buildImageToPrevisAgentPrompt, buildImageToPrevisDisplayText } from "@/lib/canvas/image-to-previs-agent";
import type { CloudAgentMessagePresentation } from "@/services/cloud-agent-conversations";
import { CanvasConnectionCreateMenu, CanvasNodePanelOverlay } from "@/components/canvas/canvas-workspace-overlays";
import { CanvasOverlayLayerContainer, CanvasOverlayLayerProvider } from "@/components/canvas/canvas-overlay-layer";
import { CanvasLeaferGraphicsLayer } from "@/components/canvas/canvas-leafer-graphics-layer";
import {
    CanvasDramaEmptyState,
    CanvasFreeformEmptyState,
    CanvasLinkedProjectEmptyState,
    CanvasShortDramaEmptyState,
    CanvasShortDramaGuide,
    CanvasStoryInputNodeContent,
    CanvasStylePlaceholderNodeContent,
} from "@/components/canvas/canvas-short-drama-entry";
import { resolveCanvasEmptyStateKind } from "@/lib/canvas/canvas-starter";
import { failedImageBatchChildren, markImageBatchRetrying, reconcileImageBatchRoot, restoreUnsubmittedImageBatchChild } from "@/lib/canvas/canvas-image-batch-retry";
import { cinematicStoryboardColumns, createCanvasNode, getInputSummary, isHiddenBatchChild } from "@/lib/canvas/canvas-project-domain";
import { buildVideoRemakeDraft } from "@/lib/canvas/canvas-video-remake";
import { findAvailableGenerationGroupPosition } from "@/lib/canvas/canvas-generation-layout";
import { COLLAGE_MAX_IMAGES } from "@/lib/canvas/canvas-collage";
import { IMAGE_NODE_MAX_SIZE, VIDEO_NODE_MAX_SIZE } from "@/lib/canvas/canvas-node-size";
import { canvasCutKey } from "@/lib/canvas/canvas-cut";
import { CanvasCutNode } from "@/components/canvas/canvas-cut-node";
import { CanvasFullscreenLayer } from "@/components/canvas/canvas-fullscreen-layer";
import { bindStoryboardKeyframes, storyboardKeyframeTime, storyboardRowsFromBatchTable } from "@/lib/canvas/canvas-batch-storyboard";
import { stampCanvasNodeChanges, updateCanvasNode, updateCanvasNodes } from "@/lib/canvas/canvas-node-timestamps";
import { canvasAssetHandoffAttempt, finalizeCanvasAssetHandoff, uninsertedCanvasAssetHandoffPayloads } from "@/lib/canvas/canvas-asset-handoff";
import { expandBatchSourceNodeIds } from "@/lib/canvas/canvas-batch-connection";
import { isFrameNode } from "@/lib/canvas/canvas-frame";
import { deriveStoryboardPipelineProgress } from "@/lib/canvas/canvas-storyboard-progress";
import { CanvasOperationChangeToast, CanvasUploadStatusToast } from "./canvas-project-feedback";
import { getGenerationCount, videoDraftFinalResolutions } from "@/lib/canvas/canvas-project-generation";
import { canvasReferenceImageDimensions } from "@/lib/canvas/canvas-reference-image-size";
import { cancelGenerationTask, type GenerationTask } from "@/services/api/task-center";
import { CanvasProjectHeading, CanvasTopBar, type CanvasProjectView } from "./canvas-project-top-bar";
import { useCanvasTransferStore } from "@/stores/canvas/use-canvas-transfer-store";
import { createCanvasTransferHistory } from "@/lib/canvas/canvas-transfer-history";
import type { CanvasAssetVersion } from "@/lib/canvas/canvas-asset-catalog";
import { canDownloadCanvasNodeMedia } from "@/lib/canvas/canvas-media-download";
import { CanvasSyncStatus } from "./canvas-sync-status";
import { CanvasFocusModeBar } from "@/components/canvas/canvas-focus-mode-bar";
import { CanvasProjectContextMenu } from "./canvas-project-context-menu";
import { CanvasProjectMediaDialogs } from "./canvas-project-media-dialogs";
import { CanvasProjectSelectionToolbar } from "./canvas-project-selection-toolbar";
import { CanvasProjectStatusDialogs } from "./canvas-project-status-dialogs";
import { canvasTaskDetailKey } from "./canvas-task-details";
import { CanvasProjectWorldLayers } from "./canvas-project-world-layers";
import { CanvasNodeActionContext, type CanvasNodeActionContextValue } from "@/components/canvas/canvas-node-action-context";
import { bringCanvasNodeToFront, type CanvasNodeStackOrder } from "@/lib/canvas/canvas-node-stack-order";
import { CanvasNodeGraphContext, type CanvasNodeGraphContextValue } from "@/components/canvas/canvas-node-graph-context";
import { CanvasRefreshShell } from "./canvas-refresh-shell";
import { canvasNodeCanResyncTask } from "@/lib/canvas/canvas-task-state";
import type { CanvasImageEmotionPayload } from "@/components/canvas/canvas-node-emotion-panel";
const LazyCanvasEmotionWorkspace = lazy(() => import("@/components/canvas/canvas-emotion-workspace").then((module) => ({ default: module.CanvasEmotionWorkspace })));
import { removeCanvasDrawing } from "@/lib/canvas/canvas-drawing-storage";
import { useCanvasConnectionController } from "./use-canvas-connection-controller";
import { useCanvasOperationHistory } from "./use-canvas-operation-history";
import { useCanvasAssistantVisibility } from "./use-canvas-assistant-visibility";
import { useGlobalAgentStore, type AgentInsertedNode } from "@/stores/use-global-agent-store";
import { useCanvasActiveTasks } from "./use-canvas-active-tasks";
import { useCanvasStyleWorkflow } from "./use-canvas-style-workflow";
import { useCanvasPrevis } from "./use-canvas-previs";
import { useCanvasGeneration } from "./use-canvas-generation";
import { useCanvasVideoDraftRecovery } from "./use-canvas-video-draft-recovery";
import { useCanvasGenerationBatches } from "./use-canvas-generation-batches";
import { useCanvasBatchTable } from "./use-canvas-batch-table";
import { useCanvasGenerationExecutor, type CanvasNodeGenerationOptions } from "./use-canvas-generation-executor";
import { useCanvasGenerationRetry } from "./use-canvas-generation-retry";
import { useCanvasHistory } from "./use-canvas-history";
import { useCanvasKeyboard } from "./use-canvas-keyboard";
import { useCanvasMediaTools } from "./use-canvas-media-tools";
import { useCanvasNodeEditor } from "./use-canvas-node-editor";
import { useCanvasEmptyViewportNotice } from "./use-canvas-empty-viewport-notice";
import { useCanvasNodeOperations } from "./use-canvas-node-operations";
import { useCanvasProjectLifecycle } from "./use-canvas-project-lifecycle";
import { applyCanvasImport } from "./canvas-import-save";
import { waitForCanvasSync } from "@/lib/canvas/sync-recovery";
import { useCanvasRenderModel } from "./use-canvas-render-model";
import { useCanvasSelectionController } from "./use-canvas-selection-controller";
import { useCanvasShortDrama } from "./use-canvas-short-drama";
import { useCanvasDrama, type UseCanvasDramaInput } from "./use-canvas-drama";
import { useCanvasStoryboard } from "./use-canvas-storyboard";
import { useCanvasUpload } from "./use-canvas-upload";
import { useCanvasProjectAssetPicker } from "./use-canvas-project-asset-picker";
import { useCanvasViewportController } from "./use-canvas-viewport-controller";
import "./canvas-agent-focus.css";
import {
    CanvasNodeType,
    type CanvasAssistantSession,
    type CanvasConnection,
    type CanvasFolderStyle,
    type CanvasFolderTheme,
    type CanvasNodeData,
    type CanvasNodeMetadata,
    type StoryboardColumn,
    type StoryboardShotCount,
    type StoryboardShotDuration,
    type CanvasWorkspaceMode,
    type CanvasToolMode,
    type ContextMenuState,
    type Position,
    type ViewportTransform,
} from "@/types/canvas";
import { ART_CRITIQUE_NODE_TYPE } from "@/lib/art-critique/contracts";
import { copyCanvasImageOrAddress } from "./canvas-clipboard";

const EMPTY_ASSETS: Asset[] = [];
const EMPTY_AGENT_MENTION_REFERENCES: CanvasResourceReference[] = [];
const EMPTY_CONNECTIONS: CanvasConnection[] = [];

const CanvasPrevisWorkbench = lazy(() => import("@/components/canvas/previs/canvas-previs-workbench").then((module) => ({ default: module.CanvasPrevisWorkbench })));
const CanvasDrawingEditorModal = lazy(() => import("@/components/canvas/canvas-drawing-editor-modal").then((module) => ({ default: module.CanvasDrawingEditorModal })));
const CanvasTextEditorModal = lazy(() => import("@/components/canvas/canvas-text-editor-modal").then((module) => ({ default: module.CanvasTextEditorModal })));
const CanvasDramaAdoptModal = lazy(() => import("@/components/canvas/canvas-drama-adopt-modal").then((module) => ({ default: module.CanvasDramaAdoptModal })));
const CanvasProjectAssetModal = lazy(() => import("@/components/canvas/canvas-project-asset-modal").then((module) => ({ default: module.CanvasProjectAssetModal })));
const CanvasCharacterLibraryModal = lazy(() => import("@/components/canvas/canvas-character-library-modal").then((module) => ({ default: module.CanvasCharacterLibraryModal })));
const CanvasPoseLibraryModal = lazy(() => import("@/components/canvas/canvas-pose-library-modal").then((module) => ({ default: module.CanvasPoseLibraryModal })));
const CanvasCharacterReferenceModal = lazy(() => import("@/components/canvas/canvas-character-reference-modal").then((module) => ({ default: module.CanvasCharacterReferenceModal })));
const CanvasMediaVersionModal = lazy(() => import("@/components/canvas/canvas-media-version-modal").then((module) => ({ default: module.CanvasMediaVersionModal })));
const CanvasVideoFrameDialog = lazy(() => import("@/components/canvas/canvas-video-frame-dialog").then((module) => ({ default: module.CanvasVideoFrameDialog })));
const CanvasVideoSegmentDialog = lazy(() => import("@/components/canvas/canvas-video-segment-dialog").then((module) => ({ default: module.CanvasVideoSegmentDialog })));
const CanvasVideoEnhanceDialog = lazy(() => import("@/components/canvas/canvas-video-enhance-dialog").then((module) => ({ default: module.CanvasVideoEnhanceDialog })));
const CanvasVideoDepthDialog = lazy(() => import("@/components/canvas/canvas-video-depth-dialog").then((module) => ({ default: module.CanvasVideoDepthDialog })));
const CanvasNodeSearchModal = lazy(() => import("@/components/canvas/canvas-node-search-modal").then((module) => ({ default: module.CanvasNodeSearchModal })));
const CanvasStylePickerModal = lazy(() => import("@/components/canvas/canvas-style-picker-modal").then((module) => ({ default: module.CanvasStylePickerModal })));
const CanvasUploadModal = lazy(() => import("@/components/canvas/canvas-upload-modal").then((module) => ({ default: module.CanvasUploadModal })));
const CanvasPanoramaConfigModal = lazy(() => import("@/components/canvas/canvas-panorama-config-modal").then((module) => ({ default: module.CanvasPanoramaConfigModal })));
const AssetPickerModal = lazy(() => import("@/components/canvas/asset-picker-modal").then((module) => ({ default: module.AssetPickerModal })));
const CanvasShareModal = lazy(() => import("@/components/canvas/canvas-share-modal").then((module) => ({ default: module.CanvasShareModal })));
const CanvasCommunityPublishModal = lazy(() => import("@/components/canvas/canvas-community-publish-modal").then((module) => ({ default: module.CanvasCommunityPublishModal })));
const CanvasScriptEditor = lazy(() => import("@/components/canvas/canvas-script-editor").then((module) => ({ default: module.CanvasScriptEditor })));
const StoryboardAssetPickerModal = lazy(() => import("@/components/canvas/storyboard-asset-picker-modal").then((module) => ({ default: module.StoryboardAssetPickerModal })));
const BatchGenerationSettingsDialog = lazy(() => import("@/components/canvas/batch-generation-settings-dialog").then((module) => ({ default: module.BatchGenerationSettingsDialog })));
const CanvasAudioStemDialog = lazy(() => import("@/components/canvas/canvas-audio-stem-dialog").then((module) => ({ default: module.CanvasAudioStemDialog })));
const CanvasImageCollageDialog = lazy(() => import("./canvas-image-collage-dialog").then((module) => ({ default: module.CanvasImageCollageDialog })));
const AiArtCritiqueModal = lazy(() => import("@/components/canvas/art-critique/ai-art-critique-modal").then((module) => ({ default: module.AiArtCritiqueModal })));
const CanvasDramaSidebar = lazy(() => import("@/components/canvas/canvas-drama-sidebar").then((module) => ({ default: module.CanvasDramaSidebar })));
const CanvasNodeAnglePanel = lazy(() => import("@/components/canvas/canvas-node-angle-dialog").then((module) => ({ default: module.CanvasNodeAnglePanel })));
const CanvasNodeLightingPanel = lazy(() => import("@/components/canvas/canvas-node-lighting-dialog").then((module) => ({ default: module.CanvasNodeLightingPanel })));
const CanvasScriptNodeContent = lazy(() => import("@/components/canvas/canvas-script-node").then((module) => ({ default: module.CanvasScriptNodeContent })));
const CanvasCutEditor = lazy(() => import("./canvas-cut-editor"));
const CanvasBatchTableNodeContent = lazy(() => import("@/components/canvas/canvas-batch-table-node").then((module) => ({ default: module.CanvasBatchTableNodeContent })));
const CanvasAssetView = lazy(() => import("@/components/canvas/canvas-asset-view").then((module) => ({ default: module.CanvasAssetView })));

const LibTVImportDialog = lazy(() => import("./components/libtv-import-dialog").then((module) => ({ default: module.LibTVImportDialog })));

const TapNowImportDialog = lazy(() => import("./components/tapnow-import-dialog").then((module) => ({ default: module.TapNowImportDialog })));

const JimengImportDialog = lazy(() => import("./components/jimeng-import-dialog").then((module) => ({ default: module.JimengImportDialog })));

const CanvasImageCompareModal = lazy(() => import("@/components/canvas/canvas-image-compare-modal").then((module) => ({ default: module.CanvasImageCompareModal })));

const NODE_STATUS_SUCCESS = "success" as const;
const EMPTY_RESOURCE_REFERENCES: CanvasResourceReference[] = [];

function visibleGenerationBatch(node: CanvasNodeData) {
    const batches = node.metadata?.generationBatches || [];
    for (let index = batches.length - 1; index >= 0; index -= 1) {
        if (batches[index].status === "queued" || batches[index].status === "running") return batches[index];
    }
    return batches.at(-1);
}

export default function CanvasPage() {
    const { id } = useParams<{ id: string }>();
    useCanvasThemeScope();
    const [mounted, setMounted] = useState(false);

    useEffect(() => {
        setMounted(true);
    }, []);

    if (!mounted) return <CanvasRefreshShell />;

    return <CanvasViewportPage key={id} />;
}

function CanvasViewportPage() {
    const transferAccess = useCanvasTransferAccess();
    // 命令式确认必须走 App.useApp().modal；静态 Modal.confirm 拿不到主题和 App 上下文。
    const { message, modal } = App.useApp();
    const queryClient = useQueryClient();
    const navigate = useNavigate();
    const params = useParams<{ id: string }>();
    const [searchParams, setSearchParams] = useSearchParams();
    const projectId = params.id || "";
    const canvasStorageScope = getActiveUserScope();
    const containerRef = useRef<HTMLDivElement>(null);
    const didInitialCenterRef = useRef(false);
    const assetHandoffRef = useRef("");

    const effectiveConfig = useEffectiveConfig();
    const handoffMode = searchParams.get("mode") === "handoff";
    const handoffAssets = useAssetStore((state) => (handoffMode ? state.assets : EMPTY_ASSETS));
    const assetsHydrated = useAssetStore((state) => state.hydrated);
    const cleanupAssetImages = useAssetStore((state) => state.cleanupImages);
    const colorTheme = useCanvasThemeStore((state) => state.theme);
    const setTheme = useCanvasThemeStore((state) => state.setTheme);
    const workspaceTheme = useThemeStore((state) => state.theme);
    const setWorkspaceTheme = useThemeStore((state) => state.setTheme);
    const theme = canvasThemes[colorTheme];
    const defaultDrawingEngine = useUserStore((state) => state.drawingEngine.defaultEngine);
    const shortDramaEnabled = useUserStore((state) => state.features.shortDramaEnabled) && !workspaceTeamId;
    const previsOnboardingScope = useUserStore((state) => state.user?.id?.trim() || "");
    const nodesRef = useRef<CanvasNodeData[]>([]);
    const [nodes, setNodesState] = useState<CanvasNodeData[]>([]);
    const setNodes = useMemo(() => createCanvasStateWriter(nodesRef, setNodesState, stampCanvasNodeChanges), []);
    const setNodesRaw = useMemo(() => createCanvasStateWriter(nodesRef, setNodesState), []);
    const [nodeStackOrder, setNodeStackOrder] = useState<CanvasNodeStackOrder>([]);
    const bringNodeToFront = useCallback((nodeId: string) => {
        setNodeStackOrder((current) => bringCanvasNodeToFront(current, nodeId));
    }, []);
    const [connections, setConnectionsState] = useState<CanvasConnection[]>([]);
    const connectionsRef = useRef<CanvasConnection[]>([]);
    const setConnections = useMemo(() => createCanvasStateWriter(connectionsRef, setConnectionsState), []);
    const [chatSessions, setChatSessions] = useState<CanvasAssistantSession[]>([]);
    const [activeChatId, setActiveChatId] = useState<string | null>(null);
    const [viewport, setViewport] = useState<ViewportTransform>({ x: 0, y: 0, k: 1 });
    const [size, setSize] = useState({ width: 1200, height: 720 });
    const [selectedNodeIds, setSelectedNodeIds] = useState<Set<string>>(new Set());
    const [selectedConnectionIds, setSelectedConnectionIds] = useState<Set<string>>(new Set());
    const selectedConnectionId = selectedConnectionIds.size === 1 ? selectedConnectionIds.values().next().value! : null;
    const setSelectedConnectionId = useCallback((action: SetStateAction<string | null>) => {
        setSelectedConnectionIds((current) => {
            const single = current.size === 1 ? current.values().next().value! : null;
            const next = typeof action === "function" ? action(single) : action;
            if (next === single && (current.size <= 1 || typeof action === "function")) return current;
            return new Set(next ? [next] : []);
        });
    }, []);
    const [interactionChannel] = useState(createCanvasInteractionChannel);
    const setHoveredNodeId = interactionChannel.setHoveredNodeId;
    const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null);
    // 每次发送带递增 id：重复发送同一节点时文本相同，仍需触发一次追加。
    const [agentPrefillRequest, setAgentPrefillRequest] = useState<(CloudAgentMessagePresentation & { id: number; text: string; autoSubmit?: boolean; requiresVision?: boolean }) | null>(null);
    const [isMiniMapOpen, setIsMiniMapOpen] = useState(false);
    const [canvasAppearance, setCanvasAppearance] = useState<CanvasAppearance>(() => canvasAppearanceForTheme(colorTheme));
    const [backgroundMode, setBackgroundMode] = useState<CanvasBackgroundMode>(DEFAULT_CANVAS_BACKGROUND_MODE);
    const [showImageInfo, setShowImageInfo] = useState(false);
    const [canvasTool, setCanvasTool] = useState<CanvasToolMode>("box-select");
    const [hideNodeConnections, setHideNodeConnections] = useState(readCanvasHideNodeConnections);
    const hideNodeConnectionsRef = useRef(hideNodeConnections);
    hideNodeConnectionsRef.current = hideNodeConnections;
    useEffect(() => {
        if (!hideNodeConnections) setHoveredNodeId(null);
    }, [hideNodeConnections, setHoveredNodeId]);
    const interaction = useCanvasInteractionPreferences(canvasStorageScope);
    const { snapToGrid, dotSpacing, zoomProfile } = interaction;
    const [agentFollowCamera] = useState(readCanvasAgentCameraFollow);
    const [projectLoaded, setProjectLoaded] = useState(false);
    const hasBatchTablesOrHandles = useMemo(() => nodes.some((node) => Boolean(node.metadata?.batchTable)) || connections.some((connection) => Boolean(parseBatchCellHandle(connection.toHandleId))), [nodes, connections]);
    const batchTableVersionIdsRef = useRef(new WeakMap<object, number>());
    const batchTableVersionSeqRef = useRef(0);
    const batchSyncKey = useMemo(() => {
        if (!hasBatchTablesOrHandles) return "";
        // 仅追踪批量表对象引用、非位置属性及连线变化，拖拽任意无关节点不触发重算。
        const nodeSig = nodes
            .map((node) => {
                const bt = node.metadata?.batchTable;
                if (bt) {
                    let version = batchTableVersionIdsRef.current.get(bt);
                    if (version === undefined) {
                        version = ++batchTableVersionSeqRef.current;
                        batchTableVersionIdsRef.current.set(bt, version);
                    }
                    return `${node.id}:bt:${version}`;
                }
                return `${node.id}:${node.type}:${node.title}:${node.metadata?.content?.length ?? 0}:${node.metadata?.storageKey ?? ""}`;
            })
            .join("|");
        const connSig = connections.map((c) => `${c.id}:${c.fromNodeId}:${c.toNodeId}:${c.toHandleId || ""}`).join("|");
        return `${nodeSig}#${connSig}`;
    }, [hasBatchTablesOrHandles, nodes, connections]);
    useEffect(() => {
        if (!projectLoaded || !batchSyncKey) return;
        const currentNodes = nodesRef.current;
        const currentConnections = connectionsRef.current;
        const nextNodes = syncBatchColumnReferences(currentNodes, currentConnections);
        const nextConnections = reconcileBatchCellConnections(nextNodes, currentConnections);
        if (nextNodes !== currentNodes) setNodes(nextNodes);
        if (nextConnections !== currentConnections) setConnections(nextConnections);
    }, [projectLoaded, batchSyncKey, setNodes, setConnections]);
    const workspaceMode: CanvasWorkspaceMode = "professional";
    const [clearConfirmOpen, setClearConfirmOpen] = useState(false);
    const [shareModalOpen, setShareModalOpen] = useState(false);
    const [publishModalOpen, setPublishModalOpen] = useState(false);
    const [tapNowImportOpen, setTapNowImportOpen] = useState(false);
    const [jimengImportOpen, setJimengImportOpen] = useState(false);
    const [nodeSearchOpen, setNodeSearchOpen] = useState(false);
    const [arkPrivateAssetUploadNodeId, setArkPrivateAssetUploadNodeId] = useState<string | null>(null);
    const [nodeImageSettingsOpen, setNodeImageSettingsOpen] = useState(false);
    const [dialogNodeId, setDialogNodeId] = useState<string | null>(null);
    const [referencePickSession, setReferencePickSession] = useState<{ projectId: string; nodeId: string } | null>(null);
    const [videoDraftFinalNodeId, setVideoDraftFinalNodeId] = useState<string | null>(null);
    const [textEditorNodeId, setTextEditorNodeId] = useState<string | null>(null);
    const [characterReferenceNodeId, setCharacterReferenceNodeId] = useState<string | null>(null);
    const [characterLibraryOpen, setCharacterLibraryOpen] = useState(false);
    const [characterLibraryPosition, setCharacterLibraryPosition] = useState<Position | undefined>();
    const [cutNodeId, setCutNodeId] = useState<string | null>(null);
    const [drawingNodeId, setDrawingNodeId] = useState<string | null>(null);
    const [stylePickerOpen, setStylePickerOpen] = useState(false);
    // 姿势库：null 表示未打开，position 为右键菜单落点，缺省插到视口中心。
    const [poseLibraryRequest, setPoseLibraryRequest] = useState<{ position?: Position } | null>(null);
    const [infoNodeId, setInfoNodeId] = useState<string | null>(null);
    const [comparedImageIds, setComparedImageIds] = useState<string[] | null>(null);
    const [collageSources, setCollageSources] = useState<CanvasNodeData[] | null>(null);
    const [mediaVersionNodeId, setMediaVersionNodeId] = useState<string | null>(null);
    const [superResolveNodeId, setSuperResolveNodeId] = useState<string | null>(null);
    const [previewNodeId, setPreviewNodeId] = useState<string | null>(null);
    const [scriptEditorNodeId, setScriptEditorNodeId] = useState<string | null>(null);
    const [artCritiqueNodeId, setArtCritiqueNodeId] = useState<string | null>(null);
    const artCritiqueRunningRef = useRef(false);
    const [artCritiqueStartRequest, setArtCritiqueStartRequest] = useState<{ nodeId: string; id: string; restart: boolean } | null>(null);
    const [previsNodeId, setPrevisNodeId] = useState<string | null>(null);
    const [dramaPrevisEntry, setDramaPrevisEntry] = useState<{ nodeId: string; mode: "layout" | "animate" } | null>(null);
    const [libTVImportOpen, setLibTVImportOpen] = useState(false);
    const [titleEditing, setTitleEditing] = useState(false);
    const [titleDraft, setTitleDraft] = useState("");
    const [shortcutRequestNonce, setShortcutRequestNonce] = useState(0);
    const [cinematicAgentEntry, setCinematicAgentEntry] = useState(false);
    const { assistantOpen, closeAgent, openAgent: openAssistant } = useCanvasAssistantVisibility();

    const savedProject = useCanvasStore((state) => state.projects.some((project) => project.id === projectId));
    const { tasks: activeTasks } = useCanvasActiveTasks(projectId, projectLoaded && savedProject);
    const { focusMode, enterFocusMode, exitFocusMode, toggleFocusMode } = useFocusMode();
    const [focusDockRevealed, setFocusDockRevealed] = useState(false);
    // 画布 / 资产视图写在 URL 上，刷新和分享链接都能回到同一视图；专注模式只服务画布编辑。
    const canvasView: CanvasProjectView = searchParams.get("view") === "assets" && !focusMode ? "assets" : "canvas";

    useEffect(() => {
        persistCanvasHideNodeConnections(hideNodeConnections);
    }, [hideNodeConnections]);

    useEffect(() => {
        persistCanvasAgentCameraFollow(agentFollowCamera);
    }, [agentFollowCamera]);

    useEffect(() => {
        setCutNodeId(null);
        didInitialCenterRef.current = false;
        setNodeStackOrder([]);
    }, [projectId]);

    useEffect(() => {
        const nodeIds = new Set(nodes.map((node) => node.id));
        setNodeStackOrder((current) => {
            const next = current.filter((nodeId) => nodeIds.has(nodeId));
            return next.length === current.length ? current : next;
        });
    }, [nodes]);

    const chatSessionsRef = useRef(chatSessions);
    const activeChatIdRef = useRef(activeChatId);
    const selectedNodeIdsRef = useRef(selectedNodeIds);
    const viewportRef = useRef(viewport);
    const [workspaceOpen, setWorkspaceOpen] = useState(false);
    const [workspaceTab, setWorkspaceTab] = useState<"nodes" | "assets" | "tasks" | "history">("nodes");
    const [storyboardAssetTarget, setStoryboardAssetTarget] = useState<{ nodeId: string; rowId: string } | null>(null);
    const generateNodeRef = useRef<((nodeId: string, mode: CanvasNodeGenerationMode, prompt: string, options?: CanvasNodeGenerationOptions) => Promise<void>) | null>(null);

    useEffect(() => {
        if (!projectId) return;
        return registerCanvasGenerationLiveProject({
            scope: canvasStorageScope,
            projectId,
            adapter: createCanvasGenerationLiveProjectAdapter({ nodesRef, connectionsRef, chatSessionsRef, activeChatIdRef, setNodes, setConnections, setChatSessions, setActiveChatId }),
        });
    }, [canvasStorageScope, projectId]);

    const resolvedCanvasAppearance = useMemo(() => resolveCanvasAppearance(canvasAppearance, colorTheme), [canvasAppearance, colorTheme]);
    const applyCanvasAppearance = useCallback(
        (next: CanvasAppearance): CanvasAppearance => {
            const fallback = canvasAppearanceBaseTheme(next, colorTheme);
            const normalized = normalizeCanvasAppearance(next, fallback);
            const nextTheme = canvasAppearanceBaseTheme(normalized, fallback);
            setCanvasAppearance(normalized);
            setTheme(nextTheme);
            if (nextTheme !== colorTheme) setWorkspaceTheme(nextTheme);
            return normalized;
        },
        [colorTheme, setTheme, setWorkspaceTheme],
    );

    useEffect(() => {
        if (!projectLoaded || workspaceTheme === colorTheme) return;
        setCanvasAppearance(switchCanvasAppearanceTheme(canvasAppearance, workspaceTheme));
        setTheme(workspaceTheme);
    }, [canvasAppearance, colorTheme, projectLoaded, setTheme, workspaceTheme]);
    const saveCanvasAppearanceDefault = useCallback(
        (next: CanvasAppearance) => {
            writeCanvasAppearanceDefault({ appearance: next, backgroundMode });
            message.success("已保存为当前账号在本机的新建画布默认外观");
        },
        [backgroundMode, message],
    );

    const applyTransferHistory = useMemo(
        () =>
            createCanvasTransferHistory(
                () => (getActiveUserScope() === canvasStorageScope ? useCanvasStore.getState().openProject(projectId) : null),
                (patch) => useCanvasStore.getState().updateProject(projectId, patch),
            ),
        [canvasStorageScope, projectId],
    );
    const { getHistoryCleanupContext, historyPausedRef, historyState, pauseHistory, redoCanvas, resetHistory, resumeHistory, syncRemoteHistory, undoCanvas, commitHistoryNow } = useCanvasHistory({
        nodesRef,
        connectionsRef,
        onApplyNodeHistory: applyTransferHistory,
        onRetainNodeHistory: applyTransferHistory.retain,
        projectLoaded,
        nodes,
        connections,
        chatSessions,
        activeChatId,
        canvasAppearance,
        backgroundMode,
        showImageInfo,
        setNodes: setNodesRaw,
        setConnections,
        setChatSessions,
        setActiveChatId,
        applyCanvasAppearance,
        setBackgroundMode,
        setShowImageInfo,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
    });

    const cleanupCanvasFiles = useCallback(
        (extra?: unknown) => {
            cleanupAssetImages({ extra, ...getHistoryCleanupContext() });
        },
        [cleanupAssetImages, getHistoryCleanupContext],
    );

    const { loadError, retryLoad, addedSkills, agentFocus, clearCanvasFiles, createAndOpenProject, navigateCanvas, currentProject, deleteCurrentProject, renameCurrentProject, saveCanvasProject, persistLocalEdits, syncPendingEdits, updateProject } =
        useCanvasProjectLifecycle({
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
        });

    const openAgent = useCallback(() => {
        if (workspaceTeamId) {
            void message.info("当前空间尚未开放 Agent");
            return;
        }
        openAssistant();
    }, [message, openAssistant]);

    const sendSelectionToAgent = useCallback(
        (nodeId?: string) => {
            const ids = nodeId ? [nodeId] : Array.from(selectedNodeIdsRef.current);
            const idSet = new Set(ids);
            const targetNodes = nodesRef.current.filter((node) => idSet.has(node.id));
            const referencesByNodeId = new Map(buildCanvasAgentMentionReferences(targetNodes).map((reference) => [reference.nodeId, reference]));
            const references = ids.map((id) => referencesByNodeId.get(id)).filter((reference): reference is CanvasResourceReference => Boolean(reference));
            if (!references.length) return;
            if (nodeId && !selectedNodeIdsRef.current.has(nodeId)) {
                const selection = new Set([nodeId]);
                selectedNodeIdsRef.current = selection;
                setSelectedNodeIds(selection);
            }
            const text = `${references.map(canvasResourceMentionToken).join(" ")} `;
            setAgentPrefillRequest((current) => ({ id: (current?.id ?? 0) + 1, text }));
            openAgent();
            setContextMenu(null);
        },
        [openAgent],
    );

    const sendImageToPrevisAgent = useCallback(
        (node: CanvasNodeData) => {
            if (node.type !== CanvasNodeType.Image) return;
            const reference = buildCanvasAgentMentionReferences([node]).find((item) => item.nodeId === node.id && item.kind === "image");
            if (!reference) {
                message.warning("这张图片暂时没有可供 Agent 引用的画布资源");
                return;
            }
            if (!selectedNodeIdsRef.current.has(node.id)) {
                const selection = new Set([node.id]);
                selectedNodeIdsRef.current = selection;
                setSelectedNodeIds(selection);
            }
            setAgentPrefillRequest((current) => ({
                id: (current?.id ?? 0) + 1,
                text: buildImageToPrevisAgentPrompt(reference),
                displayText: buildImageToPrevisDisplayText(),
                canvasReferenceNodeId: reference.nodeId,
                autoSubmit: true,
                requiresVision: true,
            }));
            openAgent();
            setContextMenu(null);
        },
        [message, openAgent],
    );
    const applyImportedCanvas = useCallback(
        async (importedNodes: CanvasNodeData[], importedConnections: CanvasConnection[]) => {
            return applyCanvasImport(importedNodes, importedConnections, {
                canvasId: projectId,
                read: () => ({ nodes: nodesRef.current, connections: connectionsRef.current }),
                write: ({ nodes, connections }) => {
                    nodesRef.current = nodes;
                    connectionsRef.current = connections;
                    setNodes(nodes);
                    setConnections(connections);
                },
                persistLocal: async () => {
                    await persistLocalEdits();
                    await waitForCanvasSync(flushAssetStorePersistence());
                },
                syncRemote: () => saveRemoteUserDataNow(projectId),
            });
        },
        [persistLocalEdits, projectId, setConnections, setNodes],
    );
    const linkedProjectId = shortDramaEnabled ? currentProject?.projectId || "" : "";
    const linkedProjectQuery = useQuery({ queryKey: ["project", linkedProjectId], queryFn: () => getProject(linkedProjectId), enabled: Boolean(linkedProjectId) });
    const refetchLinkedProject = linkedProjectQuery.refetch;
    const archiveNodesToLinkedFolder = useCallback(
        (folder: CanvasNodeData, droppedNodes: CanvasNodeData[]) => {
            const folderId = folder.metadata?.folder?.assetFolderId;
            const domainProjectId = folder.metadata?.folder?.projectId || linkedProjectId;
            if (!folderId || !domainProjectId || !droppedNodes.length) return;
            void Promise.all(droppedNodes.map((node) => ensureCanvasNodeAsset({ canvasId: projectId, domainProjectId, folderId, node, source: "canvas-manual" })))
                .then((results) => {
                    const archivedByNodeId = new Map(droppedNodes.map((node, index) => [node.id, { assetId: results[index].assetId, content: node.metadata?.content, previousAssetId: node.metadata?.assetId }]));
                    setNodes((current) =>
                        current.map((node) => {
                            const archived = archivedByNodeId.get(node.id);
                            if (!archived || node.metadata?.content !== archived.content || node.metadata?.assetId !== archived.previousAssetId) return node;
                            return { ...node, metadata: { ...node.metadata, assetId: archived.assetId } };
                        }),
                    );
                    void refetchLinkedProject();
                    message.success(`已归档到“${folder.title}”`);
                })
                .catch((error) => message.error(error instanceof Error ? error.message : "素材归档失败"));
        },
        [linkedProjectId, message, projectId, refetchLinkedProject, setNodes],
    );
    useEffect(() => {
        if (!projectLoaded || !linkedProjectQuery.data) return;
        setNodes((current) => refreshCanvasCharacterReferenceNodes(current, linkedProjectQuery.data.assets));
    }, [linkedProjectQuery.data, projectLoaded, setNodes]);
    const canvasCharacterIds = useMemo(() => {
        const ids = new Set<string>();
        for (const node of nodes) {
            const assetId = node.metadata?.workflowKind === "character" ? node.metadata.characterAssetId?.trim() : "";
            if (assetId) ids.add(assetId);
        }
        return [...ids].sort();
    }, [nodes]);
    const characterCardsQuery = useQuery({ queryKey: ["characters", "canvas-refresh", canvasCharacterIds], queryFn: () => listCharacters({ ids: canvasCharacterIds }), enabled: projectLoaded && !workspaceTeamId && canvasCharacterIds.length > 0 });
    useEffect(() => {
        if (!projectLoaded || !characterCardsQuery.data) return;
        const assets = characterCardsQuery.data.characters.map((item) => ({ ...item.asset, character: item.character })) as ProjectAsset[];
        setNodes((current) => refreshCanvasCharacterReferenceNodes(current, assets));
    }, [characterCardsQuery.data, projectLoaded, setNodes]);
    const renderNodeByIdRef = useRef<Map<string, CanvasNodeData>>(new Map());
    const canvasContext = useMemo(() => summarizeCanvasContext(nodes, selectedNodeIds, linkedProjectQuery.data?.units), [linkedProjectQuery.data?.units, nodes, selectedNodeIds]);
    // 通过 ref 读取最新节点与连线，保持 Context 引用稳定，避免每次节点移动/编辑击穿所有节点的 React.memo。
    const nodeGraphContext = useMemo<CanvasNodeGraphContextValue>(() => ({ getUpstreamNodes: (nodeId: string) => getContextResourceNodes(nodeId, nodesRef.current, connectionsRef.current, renderNodeByIdRef.current) }), [connectionsRef, nodesRef]);

    const { applyGenerationTaskResult, bindGenerationTask, closeTaskDetails, finishGenerationRequest, openNodeTaskDetails, resyncGenerationTaskNode, runningNodeId, setRunningNodeId, startGenerationRequest, taskDetail } = useCanvasGeneration({
        projectId,
        domainProjectId: linkedProjectId,
        projectLoaded,
        nodes,
        nodesRef,
        setNodes,
    });

    const cancelCanvasTask = useCallback(
        (task: GenerationTask) => {
            if (!canCancelGenerationTask(task)) {
                message.info("第三方请求已提交，任务将继续创作，不能取消");
                return;
            }
            const detailKey = canvasTaskDetailKey(task.id);
            modal.confirm({
                title: "取消生成任务？",
                content: "任务会立即停止本地执行；如果已经提交到上游，系统会继续核对取消结果和积分状态。",
                okText: "取消任务",
                okButtonProps: { danger: true },
                cancelText: "继续等待",
                onOk: async () => {
                    const latestTask = queryClient.getQueryData<GenerationTask>(detailKey) ?? task;
                    if (!canCancelGenerationTask(latestTask)) {
                        message.info("第三方请求已提交，任务将继续创作，不能取消");
                        return;
                    }
                    try {
                        const next = await cancelGenerationTask(task.id);
                        const node = nodesRef.current.find((item) => item.metadata?.taskId === task.id);
                        if (node) bindGenerationTask(node.id, next);
                        queryClient.setQueryData<GenerationTask>(detailKey, (current) => current && next);
                        void queryClient.invalidateQueries({ queryKey: detailKey });
                        await queryClient.invalidateQueries({ queryKey: ["canvas-active-tasks", projectId] });
                        message.success("任务已取消");
                    } catch (error) {
                        message.error(error instanceof Error ? error.message : "取消任务失败");
                    }
                },
            });
        },
        [bindGenerationTask, message, modal, nodesRef, projectId, queryClient],
    );

    useEffect(() => {
        const sessionId = searchParams.get("conversation");
        if (!projectLoaded || !sessionId) return;
        if (!chatSessions.some((session) => session.id === sessionId)) {
            message.warning("未找到要接续的会话，请从首页重新进入。");
        } else {
            activeChatIdRef.current = sessionId;
            setActiveChatId(sessionId);
            openAgent();
        }
        const next = new URLSearchParams(searchParams);
        next.delete("conversation");
        setSearchParams(next, { replace: true });
    }, [projectLoaded, chatSessions, searchParams, setSearchParams, openAgent, message]);

    useEffect(() => {
        if (!projectLoaded || searchParams.get("agent") !== "1") return;
        openAgent();
        const next = new URLSearchParams(searchParams);
        next.delete("agent");
        setSearchParams(next, { replace: true });
    }, [projectLoaded, searchParams, setSearchParams, openAgent]);

    // 沉浸专注进入时收起智能体与小地图、重置 Dock 唤出态；仅响应「进入」瞬间，避免关闭专注内主动唤出的面板。
    const prevFocusModeRef = useRef(focusMode);
    useEffect(() => {
        const enteredFocus = focusMode && !prevFocusModeRef.current;
        prevFocusModeRef.current = focusMode;
        if (!enteredFocus) return;
        closeAgent();
        setIsMiniMapOpen(false);
        setFocusDockRevealed(false);
    }, [closeAgent, focusMode]);

    useEffect(() => {
        if (!dialogNodeId) setNodeImageSettingsOpen(false);
    }, [dialogNodeId]);

    useLayoutEffect(() => {
        chatSessionsRef.current = chatSessions;
        activeChatIdRef.current = activeChatId;
        selectedNodeIdsRef.current = selectedNodeIds;
    }, [activeChatId, chatSessions, selectedNodeIds]);

    useLayoutEffect(() => {
        viewportRef.current = viewport;
    }, [viewport]);

    useEffect(() => {
        if (!projectLoaded) return;
        const el = containerRef.current;
        if (!el) return;

        const updateSize = () => {
            const rect = el.getBoundingClientRect();
            setSize((current) => (current.width === rect.width && current.height === rect.height ? current : { width: rect.width, height: rect.height }));
            if (!didInitialCenterRef.current) {
                didInitialCenterRef.current = true;
                const current = viewportRef.current;
                if (current.x === 0 && current.y === 0 && current.k === 1) {
                    const centered = { x: rect.width / 2, y: rect.height / 2, k: 1 };
                    viewportRef.current = centered;
                    setViewport(centered);
                }
            }
        };

        updateSize();
        const resizeObserver = new ResizeObserver(updateSize);
        resizeObserver.observe(el);
        return () => resizeObserver.disconnect();
    }, [projectLoaded]);

    const {
        fitCanvasContent,
        fitRegions,
        dismissFitRegions,
        showRegion,
        fitCanvasSelection,
        focusArrangedNodes,
        focusCanvasImageNode,
        focusCanvasNode,
        getCanvasCenter,
        getPasteAnchor,
        returnToCanvasNode,
        edgePanViewport,
        handleCanvasDoubleClick,
        openCreateMenu,
        pulsePastedNodes,
        handleViewportChange,
        handleViewportPreviewChange,
        navigateFromMinimap,
        cancelMinimapPreview,
        screenToCanvas,
        setZoomScale,
        zoomCanvasIn,
        zoomCanvasOut,
        zoomToActualSize,
    } = useCanvasViewportController({
        agentFocus,
        agentFollowCamera,
        projectLoaded,
        containerRef,
        size,
        viewportRef,
        nodesRef,
        selectedNodeIdsRef,
        setViewport,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
        setDialogNodeId,
    });

    // 关联短剧的精修画布：投送、过期提示与采用弹窗。定位节点要用到后面才定义的视图切换，经 ref 转发。
    const dramaFocusRef = useRef<(nodeIds: string[]) => void>(() => {});
    const focusDramaNodes = useCallback((nodeIds: string[]) => dramaFocusRef.current(nodeIds), []);
    const dramaPrevisRef = useRef<UseCanvasDramaInput["openPrevis"]>(async () => {
        throw new Error("预演台尚未就绪，请稍后重试");
    });
    const openDramaPrevis = useCallback<UseCanvasDramaInput["openPrevis"]>((request, editor) => dramaPrevisRef.current(request, editor), []);
    const drama = useCanvasDrama({
        canvasId: projectId,
        dramaId: linkedProjectId,
        projectLoaded,
        nodes,
        nodesRef,
        connectionsRef,
        setNodes,
        setConnections,
        focusNodes: focusDramaNodes,
        openPrevis: openDramaPrevis,
        searchParams,
        setSearchParams,
    });

    useEffect(() => {
        // 短剧的画风写在制作设置里，由短剧流水线使用；精修画布不再生成项目画风节点。
        if (drama.active) return;
        const project = linkedProjectQuery.data?.project;
        const preset = resolveProjectCanvasStyle(project?.stylePresetId, project?.styleProfileJson);
        if (!projectLoaded || !preset) return;
        const profile = resolveStyleProfile(project?.stylePresetId, project?.styleProfileJson, preset.profile || createStyleProfileSnapshot(preset));
        if (!profile) return;
        const current = nodesRef.current.find((node) => node.type === CanvasNodeType.Text && node.metadata?.workflowKind === "styleboard");
        const nextMetadata = {
            content: profile.prompt,
            prompt: profile.prompt,
            status: NODE_STATUS_SUCCESS,
            workflowKind: "styleboard" as const,
            workflowTitle: "项目画风",
            workflowDescription: profile.description,
            stylePresetId: profile.presetId,
            styleProfileJson: serializeStyleProfile(profile),
            fontSize: 14,
            locked: true,
        };
        if (current) {
            if (current.metadata?.stylePresetId === profile.presetId && current.metadata?.content === profile.prompt && current.metadata?.styleProfileJson === nextMetadata.styleProfileJson && current.metadata?.locked) return;
            setNodes((nodes) => nodes.map((node) => (node.id === current.id ? { ...node, title: `项目画风 · ${profile.title}`, metadata: { ...node.metadata, ...nextMetadata } } : node)));
            return;
        }
        const node = createCanvasNode(CanvasNodeType.Text, getCanvasCenter(), nextMetadata);
        node.title = `项目画风 · ${profile.title}`;
        node.width = 420;
        node.height = 240;
        setNodes((nodes) => [...nodes, node]);
    }, [drama.active, getCanvasCenter, linkedProjectQuery.data?.project, projectLoaded, setNodes]);

    const {
        assetPickerOpen,
        closeUploadModal,
        closeAssetPicker,
        createAssetPayloadNode,
        createImageAssetNode,
        fileDropActive,
        handleAssetsInsert,
        handleDrop,
        handleFileDragEnter,
        handleFileDragLeave,
        handleFileDragOver,
        handleImageInputChange,
        handleProjectAssetsInsert,
        handleProjectChapterInsert,
        handleUploadFiles,
        handleUploadRequest,
        imageInputRef,
        openAssetsAtPosition,
        pasteSystemClipboard: pasteClipboardContent,
        replaceNodeMedia,
        createFileNode,
        startUploadStatus,
        uploadModalOpen,
        uploadStatus,
    } = useCanvasUpload({
        canvasId: projectId,
        domainProjectId: linkedProjectId,
        nodesRef,
        selectedNodeIdsRef,
        getCanvasCenter,
        screenToCanvas,
        setNodes,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
        setDialogNodeId,
    });
    const replaceCanvasNodeMedia = useCallback((node: CanvasNodeData) => handleUploadRequest(node.id), [handleUploadRequest]);
    const remakeVideo = useCallback(
        (source: CanvasNodeData) => {
            try {
                const draft = buildVideoRemakeDraft(source.id, nodesRef.current, connectionsRef.current, effectiveConfig);
                setNodes(draft.nodes);
                setConnections(draft.connections);
                focusCanvasNode(draft.target.id);
            } catch (error) {
                message.error(generationErrorMessage(error));
            }
        },
        [connectionsRef, effectiveConfig, focusCanvasNode, message, nodesRef, setConnections, setNodes],
    );
    const { actions: batchReferences, pickerModal: batchReferencePickerModal } = useCanvasBatchReferences({ nodesRef, connectionsRef, setNodes, setConnections, createFileNode });
    const { rotateImageNode, rotatingNodeId } = useCanvasImageRotation({ projectId, nodesRef, setNodes, setConnections, setSelectedNodeIds, readOnly: false });
    const audioStem = useCanvasAudioStem({ projectId, domainProjectId: linkedProjectId, nodesRef, setNodes, setConnections });
    const { projectAssetOpen, projectAssetInitialCategory, projectAssetInitialFolderId, projectAssetInsertPosition, handleProjectAssetSelection, openProjectAssets, closeProjectAssets } = useCanvasProjectAssetPicker({
        linkedProjectId,
        refetchLinkedProject,
        handleProjectAssetsInsert,
    });
    const openCharacterLibrary = useCallback((position?: Position) => {
        setCharacterLibraryPosition(position);
        setCharacterLibraryOpen(true);
        setContextMenu(null);
    }, []);
    const openPoseLibrary = useCallback((position?: Position) => {
        setPoseLibraryRequest({ position });
        setContextMenu(null);
    }, []);
    const selectedCharacterImage = nodes.find((node) => selectedNodeIds.has(node.id) && node.type === CanvasNodeType.Image && resourceIdFromStorageKey(node.metadata?.storageKey));
    const selectedCharacterAudio = nodes.find((node) => selectedNodeIds.has(node.id) && node.type === CanvasNodeType.Audio && resourceIdFromStorageKey(node.metadata?.storageKey));

    useEffect(() => {
        if (!projectLoaded || searchParams.get("mode") !== "handoff") return;
        void loadAssetsForUse(canvasAssetHandoffIds(searchParams)).catch((error) => message.error(error instanceof Error ? error.message : "转入素材读取失败"));
    }, [projectLoaded, searchParams, message]);

    useEffect(() => {
        if (!projectLoaded || !assetsHydrated || searchParams.get("mode") !== "handoff") return;
        const attempt = canvasAssetHandoffAttempt(handoffAssets, searchParams);
        const { assetIds, payloads } = attempt;
        if (!assetIds.length) return;
        const assetReadiness = assetIds
            .map((assetId) => {
                const asset = handoffAssets.find((candidate) => candidate.id === assetId);
                return `${assetId}:${asset?.kind || "missing"}`;
            })
            .join("|");
        const handoffKey = `${projectId}:${assetReadiness}`;
        if (assetHandoffRef.current === handoffKey) return;
        assetHandoffRef.current = handoffKey;

        if (attempt.kind === "retry") return;
        const pendingPayloads = uninsertedCanvasAssetHandoffPayloads(nodesRef.current, payloads);
        const persistHandoff = async (createdNodes: CanvasNodeData[]) => {
            const finalized = await finalizeCanvasAssetHandoff({
                searchParams,
                currentNodes: nodesRef.current,
                createdNodes,
                persist: async (nextNodes) => {
                    nodesRef.current = nextNodes;
                    updateProject(projectId, { nodes: nextNodes });
                    await flushCanvasStorePersistence();
                },
            });
            setSearchParams(finalized.searchParams, { replace: true });
        };
        const insertion = pendingPayloads.length ? handleProjectAssetsInsert(pendingPayloads) : Promise.resolve([] as CanvasNodeData[]);
        void insertion.then(persistHandoff).catch(() => {
            assetHandoffRef.current = "";
        });
    }, [assetsHydrated, handoffAssets, handoffMode, handleProjectAssetsInsert, message, nodesRef, projectId, projectLoaded, searchParams, setSearchParams, updateProject]);

    const {
        angleNodeId,
        lightingNodeId,
        emotionNodeId,
        annotationNodeId,
        annotationEditNodeId,
        createImageReversePromptNodes,
        openPortraitTextureEditor,
        cropImageNode,
        cropNodeId,
        closeFrameDialog,
        closeSegmentDialog,
        extractAudioFromVideo,
        extractVideoFrames,
        extractingVideoFramesNodeId,
        frameDialogNodeId,
        generateNineGridNode,
        generateAngleNode,
        generateLightingNode,
        openPanoramaConfig,
        createPanoramaViewerWithConfig,
        addPanoramaCaptureNode,
        panoramaConfigNodeId,
        setPanoramaConfigNodeId,
        generateEmotionNode,
        handleSegmentConfirm,
        regionEditImageNode,
        regionEditNodeId,
        imageEditNodeId,
        imageEditPreset,
        layerDecompositionNodeId,
        textEditNodeId,
        saveAnnotatedImageNode,
        segmentDialogMode,
        segmentDialogNodeId,
        segmentRunningMode,
        setFrameDialogNodeId,
        setSegmentDialogNodeId,
        setAngleNodeId,
        setLightingNodeId,
        setEmotionNodeId,
        setAnnotationNodeId,
        setAnnotationEditNodeId,
        setCropNodeId,
        setRegionEditNodeId,
        setImageEditNodeId,
        setImageEditPreset,
        openBackgroundRemoval,
        openLayerDecomposition,
        decomposeImageLayers,
        activeLayerGroupIds,
        setLayerDecompositionNodeId,
        setTextEditNodeId,
        openTextEditNode,
        openAnnotationEditNode,
        detectImageText,
        editTextImageNode,
        editAnnotatedImageNode,
        editImageNode,
        setUpscaleNodeId,
        splitImageNode,
        saveImageCollage,
        openVideoFrameExtractor,
        openVideoSegmentExtractor,
        upscaleImageNode,
        upscaleNodeId,
        videoProcessingDialog,
        setVideoProcessingDialog,
        openVideoProcessing,
        processVideoNode,
    } = useCanvasMediaTools({
        projectId,
        domainProjectId: linkedProjectId,
        nodesRef,
        connectionsRef,
        selectedNodeIdsRef,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setDialogNodeId,
        setContextMenu,
        setHoveredNodeId,
        setRunningNodeId,
        startUploadStatus,
        startGenerationRequest,
        finishGenerationRequest,
        bindGenerationTask,
        applyGenerationTaskResult,
    });

    useCanvasImageLayerGroups({ projectId, enabled: projectLoaded, nodes, nodesRef, setNodes, runningNodeId, activeLayerGroupIds });
    const extractLayerMaterials = useCanvasImageLayerMaterials({ projectId, domainProjectId: currentProject?.projectId, enabled: projectLoaded, nodes, nodesRef, setNodes, setConnections });

    const handleNodesDeleted = useCallback(
        (removedIds: Set<string>, nextNodes: CanvasNodeData[], removedNodes: CanvasNodeData[]) => {
            const clearDeletedId = (current: string | null) => (current && removedIds.has(current) ? null : current);
            setHoveredNodeId(clearDeletedId);
            setArkPrivateAssetUploadNodeId(clearDeletedId);
            setDialogNodeId(clearDeletedId);
            setVideoDraftFinalNodeId(clearDeletedId);
            setTextEditorNodeId(clearDeletedId);
            setCharacterReferenceNodeId(clearDeletedId);
            setDrawingNodeId(clearDeletedId);
            setInfoNodeId(clearDeletedId);
            setMediaVersionNodeId(clearDeletedId);
            setPanoramaConfigNodeId(clearDeletedId);
            setFrameDialogNodeId(clearDeletedId);
            setSegmentDialogNodeId(clearDeletedId);
            setVideoProcessingDialog((current) => (current && removedIds.has(current.nodeId) ? null : current));
            setCropNodeId(clearDeletedId);
            setRegionEditNodeId(clearDeletedId);
            setImageEditNodeId(clearDeletedId);
            setLayerDecompositionNodeId(clearDeletedId);
            setTextEditNodeId(clearDeletedId);
            setAnnotationNodeId(clearDeletedId);
            setAnnotationEditNodeId(clearDeletedId);
            setUpscaleNodeId(clearDeletedId);
            setAngleNodeId(clearDeletedId);
            setLightingNodeId(clearDeletedId);
            setEmotionNodeId(clearDeletedId);
            setSuperResolveNodeId(clearDeletedId);
            setPreviewNodeId(clearDeletedId);
            setRunningNodeId(clearDeletedId);
            setScriptEditorNodeId(clearDeletedId);
            setArtCritiqueNodeId(clearDeletedId);
            setPrevisNodeId(clearDeletedId);
            setStoryboardAssetTarget((current) => (current && removedIds.has(current.nodeId) ? null : current));
            interactionChannel.deleteScrollNodes(removedIds);
            setContextMenu((current) => (current?.type === "node" && removedIds.has(current.nodeId) ? null : current));
            const removedDrawingIds = removedNodes.flatMap((node) => (node.type === CanvasNodeType.Drawing && node.metadata?.drawingId ? [node.metadata.drawingId] : []));
            if (removedDrawingIds.length) {
                void Promise.all(removedDrawingIds.map((drawingId) => removeCanvasDrawing(projectId, drawingId))).catch(() => message.warning("绘图节点已删除，但本地绘图缓存清理失败"));
            }
            cleanupCanvasFiles({ projectId, nodes: nextNodes, chatSessions: chatSessionsRef.current });
        },
        [
            cleanupCanvasFiles,
            message,
            projectId,
            setAngleNodeId,
            setAnnotationEditNodeId,
            setAnnotationNodeId,
            setArtCritiqueNodeId,
            setCropNodeId,
            setEmotionNodeId,
            setFrameDialogNodeId,
            setImageEditNodeId,
            setLayerDecompositionNodeId,
            setLightingNodeId,
            setPanoramaConfigNodeId,
            setRegionEditNodeId,
            setSegmentDialogNodeId,
            setTextEditNodeId,
            setVideoProcessingDialog,
            setUpscaleNodeId,
            setRunningNodeId,
        ],
    );

    const {
        alignSelectedNodes,
        autoArrangeCanvasNodes,
        onFinishAutoArrange,
        arrangeSelectedNodes,
        spreadSelectedNodes,
        copyNodesToClipboard,
        copySelectedNodes,
        createFolder,
        createFrameAroundSelection,
        createNode,
        createReferenceGroup,
        createStoryboardGroup,
        deleteConnection,
        deleteNodes,
        duplicateNode,
        hasCopiedNodes,
        pasteCopiedNodes,
        restoreCopiedNodesFromText,
        releaseCopiedNodesPastePriority,
        shouldPreferCopiedNodes,
        toggleNodeLocked,
        setPrimaryVersion,
        adoptNodeMediaVersion,
        deleteNodeMediaVersion,
        extractNodeMediaVersion,
    } = useCanvasNodeOperations({
        projectId,
        canAutoArrange,
        focusArrangedNodes,
        commitHistoryNow,
        defaultDrawingEngine,
        nodesRef,
        connectionsRef,
        selectedNodeIdsRef,
        getCanvasCenter,
        getPasteAnchor,
        pulsePastedNodes,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
        setDialogNodeId,
        onNodesDeleted: handleNodesDeleted,
    });

    const pasteSystemClipboard = useCallback(
        async (position?: Position, event?: ClipboardEvent | null) => {
            const result = await pasteClipboardContent(position, event);
            if (typeof result !== "string") return result;
            // 已识别节点标记时，即使原稿丢失也要结束本次粘贴，不能再插入其他旧节点。
            if (!restoreCopiedNodesFromText(result) || !pasteCopiedNodes(position)) message.warning("当前账户或窗口中没有对应的画布节点");
            return true;
        },
        [message, pasteClipboardContent, pasteCopiedNodes, restoreCopiedNodesFromText],
    );

    const handleReplaceNodeReference = useCallback(
        (targetNodeId: string, oldReference: { id: string; nodeId?: string; label?: string; title?: string }, sourceNodeId: string) => {
            const sourceNode = nodesRef.current.find((n) => n.id === sourceNodeId);
            if (!sourceNode || sourceNode.id === oldReference.nodeId) return;

            const previousNodes = nodesRef.current;
            const previousConnections = connectionsRef.current;

            const configNodeId = previousConnections.find((c) => c.fromNodeId === targetNodeId && previousNodes.find((n) => n.id === c.toNodeId)?.type === CanvasNodeType.Config)?.toNodeId;
            const receiverId = configNodeId || targetNodeId;

            let rewired = false;
            const nextConnections = previousConnections.map((c) => {
                if (!rewired && c.fromNodeId === oldReference.nodeId && (c.toNodeId === targetNodeId || c.toNodeId === configNodeId)) {
                    rewired = true;
                    return { ...c, fromNodeId: sourceNodeId };
                }
                return c;
            });

            if (!rewired) {
                nextConnections.push({
                    id: nanoid(),
                    fromNodeId: sourceNodeId,
                    toNodeId: receiverId,
                });
            }

            const nextReferencesMap = buildCanvasNodeMentionReferenceMap(previousNodes, nextConnections, previousNodes);
            const targetNextReferences = nextReferencesMap.get(targetNodeId) || [];
            const newRef = targetNextReferences.find((r) => r.nodeId === sourceNodeId);

            const targetNode = previousNodes.find((n) => n.id === targetNodeId);
            let nextNodes = previousNodes;
            if (targetNode && newRef) {
                const currentPrompt = targetNode.metadata?.composerContent ?? targetNode.metadata?.prompt ?? "";
                const replacementToken = `@${newRef.label}`;
                const updatedPrompt = replaceCanvasReferenceMentions(currentPrompt, oldReference, replacementToken, sourceNode.title ? sourceNode.title : newRef.label);

                nextNodes = previousNodes.map((n) => (n.id === targetNodeId ? writeCanvasNodePrompt(n, updatedPrompt) : n));
            }

            nodesRef.current = nextNodes;
            connectionsRef.current = nextConnections;
            setNodes(nextNodes);
            setConnections(nextConnections);
            message.success(`已将参考图「${oldReference.label || "参考图"}」替换为「${sourceNode.title || "新图片"}」，提示词已同步更新`);
        },
        [connectionsRef, message, nodesRef, setConnections, setNodes],
    );

    const handleReplaceNodeReferenceFiles = useCallback(
        async (targetNodeId: string, oldReference: { id: string; nodeId?: string; label?: string; title?: string }, files: File[]) => {
            const file = files.find((f) => f.type.startsWith("image/"));
            if (!file || !oldReference.nodeId) return;
            const target = nodesRef.current.find((node) => node.id === targetNodeId);
            if (target?.metadata?.videoRemake) {
                const area = findAvailableGenerationGroupPosition(nodesRef.current, { x: target.position.x - IMAGE_NODE_MAX_SIZE.width - 96, y: target.position.y }, IMAGE_NODE_MAX_SIZE);
                const newImageId = await createFileNode(file, { x: area.x + IMAGE_NODE_MAX_SIZE.width / 2, y: area.y + IMAGE_NODE_MAX_SIZE.height / 2 }, undefined, { preserveSelection: true });
                if (!newImageId) return;
                if (!connectionsRef.current.some((edge) => edge.toNodeId === targetNodeId && edge.fromNodeId === oldReference.nodeId)) {
                    message.warning("新图片已加入画布。原引用已变化，请重新连接");
                    return;
                }
                handleReplaceNodeReference(targetNodeId, oldReference, newImageId);
                return;
            }
            if (await replaceNodeMedia(oldReference.nodeId, file)) message.success("参考图片已替换");
        },
        [connectionsRef, createFileNode, handleReplaceNodeReference, message, nodesRef, replaceNodeMedia],
    );

    const renderHiddenNodeIdsRef = useRef<Set<string>>(new Set());
    const renderNodeSpatialIndexRef = useRef<CanvasSpatialIndex<string>>({ query: () => [] });

    const {
        cancelPendingConnectionCreate,
        closeConnectionCreateMenu,
        isConnectionGestureActive,
        connectionTargetNodeId,
        connectionApproach,
        connectionReplaceHover,
        connectionReplaceOverlayRef,
        connectingParams,
        createConnectedNode,
        getConnectionCreateDisabledReason,
        handleConnectStart,
        handleConnectDrop,
        handleBatchConnectionTargetClick,
        batchConnectionPreview,
        beginBatchConnectionMode,
        startBatchConnection,
        getMouseWorld,
        subscribeMouseWorld,
        pendingConnectionCreate,
    } = useCanvasConnectionController({
        projectId,
        containerRef,
        config: effectiveConfig,
        defaultDrawingEngine,
        nodesRef,
        nodeByIdRef: renderNodeByIdRef,
        renderHiddenNodeIdsRef,
        nodeSpatialIndexRef: renderNodeSpatialIndexRef,
        connectionsRef,
        viewportRef,
        edgePanViewport,
        interactionChannel,
        onBatchCellConnect: batchReferences.connectCell,
        screenToCanvas,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
        setDialogNodeId,
        setDrawingNodeId,
        onReplaceReference: handleReplaceNodeReference,
    });

    // 选中背板等同于选中其内部素材：单独点中背板也能直接拖出连线。
    const batchSourceNodeIds = useMemo(() => expandBatchSourceNodeIds(selectedNodeIds, nodes), [nodes, selectedNodeIds]);
    const batchSourceNodeIdsRef = useRef(batchSourceNodeIds);
    batchSourceNodeIdsRef.current = batchSourceNodeIds;

    const handleCanvasSelectionStart = useCallback(() => {
        setContextMenu(null);
    }, []);

    const handleNodeInteractionStart = useCallback((selectionModifier: boolean) => {
        setContextMenu(null);
        setHoveredNodeId(null);
        if (selectionModifier) setDialogNodeId(null);
    }, []);

    const handleSelectedNodeClick = useCallback(
        (node: CanvasNodeData) => {
            setVideoDraftFinalNodeId((current) => (current === node.id ? current : null));
            // Selection is transient, but the LibTV-style paint order survives
            // deselection so a clicked lower node stays above its neighbours.
            if (node.type !== CanvasNodeType.Frame) bringNodeToFront(node.id);
            if (node.type === CanvasNodeType.Drawing) {
                setDialogNodeId(null);
                setDrawingNodeId(node.id);
            } else if (node.type === CanvasNodeType.Script) {
                setDialogNodeId(null);
            } else if (node.type === CanvasNodeType.Text && node.metadata?.workflowKind === "character" && (node.metadata.characterAssetId || node.metadata.officialAssetId)) {
                setDialogNodeId(null);
                setCharacterReferenceNodeId(node.id);
            } else if (node.type === CanvasNodeType.Text) {
                setDialogNodeId(node.id);
            } else if (node.type === CanvasNodeType.Frame) {
                setDialogNodeId((current) => (current === node.id ? current : null));
            } else if (node.type === ART_CRITIQUE_NODE_TYPE) {
                setDialogNodeId(null);
                setArtCritiqueNodeId(node.id);
            } else if (node.type === CanvasNodeType.Panorama) {
                // 全景节点是纯查看器，没有可编辑提示词，不弹提示词面板。
                setDialogNodeId(null);
            } else if (node.type === CanvasNodeType.Video && node.metadata?.videoDraftSourceTaskId) {
                setDialogNodeId(node.id);
            } else {
                // 选择参考媒体时保留当前工作流配置面板，避免点击图片后配置“返回/消失”。
                // 没有工作流配置面板时，媒体节点仍按原逻辑打开自己的面板。
                setDialogNodeId((current) => {
                    const currentNode = current ? nodesRef.current.find((item) => item.id === current) : undefined;
                    return currentNode?.type === CanvasNodeType.Config ? current : node.id;
                });
            }
        },
        [bringNodeToFront, nodesRef],
    );

    const handleNodeBringToFront = useCallback(
        (nodeId: string) => {
            const node = nodesRef.current.find((item) => item.id === nodeId);
            if (node && node.type !== CanvasNodeType.Frame) bringNodeToFront(nodeId);
        },
        [bringNodeToFront, nodesRef],
    );

    const handleNodeDragEnd = useCallback(
        (nodeId: string) => {
            const node = nodesRef.current.find((item) => item.id === nodeId);
            if (
                !node ||
                node.type === CanvasNodeType.Frame ||
                node.type === CanvasNodeType.Script ||
                node.type === CanvasNodeType.Drawing ||
                node.type === CanvasNodeType.Panorama ||
                node.type === ART_CRITIQUE_NODE_TYPE ||
                (node.metadata?.workflowKind === "character" && (node.metadata.characterAssetId || node.metadata.officialAssetId))
            ) {
                setDialogNodeId(null);
                return;
            }
            // A drag selects a new node even though it is not a click. Keep the
            // generation editor bound to the node most recently moved so a stale
            // panel from the previous node cannot reappear after mouse-up.
            setDialogNodeId(node.id);
        },
        [nodesRef],
    );

    const handleCanvasDeselect = useCallback(() => {
        setContextMenu(null);
        setHoveredNodeId(null);
        setDialogNodeId(null);
        setVideoDraftFinalNodeId(null);
    }, []);

    const handleDragGestureEnd = useCallback(() => {
        commitHistoryNow();
        syncPendingEdits();
    }, [commitHistoryNow, syncPendingEdits]);

    const handleNodeResizeEnd = useCallback(() => {
        resumeHistory();
        syncPendingEdits();
    }, [resumeHistory, syncPendingEdits]);

    const { cancelActiveGesture, isSelectionGestureActive, cancelSelectionBox, deselectCanvas, dragPreview, frameDropTargetId, handleCanvasMouseDown, handleNodeMouseDown, isNodeDragging, nodeDraggingRef, selectionBoundsElementRef, selectionBox } =
        useCanvasSelectionController({
            containerRef,
            edgePanViewport,
            edgeSelection: {
                selectedIds: selectedConnectionIds,
                query: (bounds) => queryCanvasConnectionHits(bounds, { index: connectionIndex, nodeById, interactionChannel, filterConnections: filterSceneConnections }),
                commit: setSelectedConnectionIds,
            },
            nodesRef,
            viewportRef,
            selectedNodeIdsRef,
            historyPausedRef,
            screenToCanvas,
            setNodes,
            setSelectedNodeIds,
            setSelectedConnectionId,
            cancelPendingConnectionCreate,
            onCanvasSelectionStart: handleCanvasSelectionStart,
            onNodeInteractionStart: handleNodeInteractionStart,
            onNodeBringToFront: handleNodeBringToFront,
            onNodeClick: handleSelectedNodeClick,
            onNodeDragEnd: handleNodeDragEnd,
            onDragGestureEnd: handleDragGestureEnd,
            onBatchConnectionTarget: handleBatchConnectionTargetClick,
            onLinkedFolderDrop: archiveNodesToLinkedFolder,
            onDeselect: handleCanvasDeselect,
            snapToGrid,
            gridSize: canvasGridSnapSize(backgroundMode, dotSpacing),
        });

    const {
        collapsingBatchIds,
        downloadNodeImage,
        downloadNodesMedia,
        handleConfigNodeChange,
        handleFolderStyleChange,
        handleFolderThemeChange,
        handleFontSizeChange,
        handleNodeContentChange,
        handleNodePromptChange,
        handleNodeResize,
        handleNodeTitleChange,
        openingBatchIds,
        saveNodeAsset,
        setBatchPrimary,
        toggleBatchExpanded,
        toggleFrameCollapsed,
        toggleNodeFreeResize,
    } = useCanvasNodeEditor({
        config: effectiveConfig,
        canvasId: projectId,
        canvasTitle: currentProject?.title || "未命名画布",
        domainProjectId: linkedProjectId,
        nodesRef,
        setNodes,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setDialogNodeId,
        setHoveredNodeId,
    });

    const handleRemoveNodeReference = useCallback(
        (targetNodeId: string, reference: CanvasResourceReference) => {
            const referenceNodeId = reference.nodeId;
            if (!referenceNodeId) return;
            // 生成节点可能通过配置节点接收参考，只移除参考来源边，保留目标到配置节点的主链。
            const previousNodes = nodesRef.current;
            const previousConnections = connectionsRef.current;
            if (previousNodes.find((node) => node.id === targetNodeId)?.metadata?.locked) return;
            const configNodeId = canvasResourceMentionConfigId(previousNodes, previousConnections, targetNodeId);
            const editableConfigId = previousNodes.find((node) => node.id === configNodeId)?.metadata?.locked ? undefined : configNodeId;
            const removedConnectionIds = new Set(
                previousConnections.filter((connection) => connection.fromNodeId === referenceNodeId && (connection.toNodeId === targetNodeId || connection.toNodeId === editableConfigId)).map((connection) => connection.id),
            );
            if (!removedConnectionIds.size) return;
            const nextConnections = previousConnections.filter((connection) => !removedConnectionIds.has(connection.id));
            const nextNodes = applyCanvasConnectionPromptSync(previousNodes, previousConnections, previousNodes, nextConnections);
            if (nextNodes !== previousNodes) {
                nodesRef.current = nextNodes;
                setNodes(nextNodes);
            }
            connectionsRef.current = nextConnections;
            setConnections(nextConnections);
            setSelectedConnectionIds((current) => new Set([...current].filter((id) => !removedConnectionIds.has(id))));
        },
        [connectionsRef, nodesRef, setConnections, setNodes, setSelectedConnectionId],
    );

    const handleReorderNodeReferences = useCallback(
        (targetNodeId: string, orderedNodeIds: string[]) => {
            const previousNodes = nodesRef.current;
            const previousConnections = connectionsRef.current;
            const nextConnections = reorderCanvasResourceConnections(targetNodeId, orderedNodeIds, previousNodes, previousConnections);
            if (nextConnections === previousConnections) return;
            const nextNodes = applyCanvasConnectionPromptSync(previousNodes, previousConnections, previousNodes, nextConnections);
            if (nextNodes !== previousNodes) {
                nodesRef.current = nextNodes;
                setNodes(nextNodes);
            }
            connectionsRef.current = nextConnections;
            setConnections(nextConnections);
        },
        [connectionsRef, nodesRef, setConnections, setNodes],
    );

    const handleProjectFolderInsert = useCallback(
        (folderId: string) => {
            const folder = linkedProjectQuery.data?.assetFolders.find((item) => item.id === folderId);
            if (!folder || !linkedProjectId) throw new Error("素材文件夹已不存在，请刷新后重试");
            const style: CanvasFolderStyle = folder.style === "stacked" || folder.style === "midnight" || folder.style === "paper" || folder.style === "cinema" || folder.style === "compact" ? folder.style : "glass";
            const theme: CanvasFolderTheme = folder.theme === "obsidian" || folder.theme === "ember" || folder.theme === "pearl" ? folder.theme : "aurora";
            createFolder(projectAssetInsertPosition, { id: folder.id, projectId: linkedProjectId, title: folder.name, style, theme, createdAt: folder.createdAt });
        },
        [createFolder, linkedProjectId, linkedProjectQuery.data?.assetFolders, projectAssetInsertPosition],
    );

    const handleFrameToggle = useCallback(
        (nodeId: string) => {
            const node = nodesRef.current.find((item) => item.id === nodeId);
            const linkedFolderId = node?.metadata?.folder?.assetFolderId;
            if (linkedFolderId) {
                openProjectAssets("all", node ? { x: node.position.x + node.width + 40, y: node.position.y } : undefined, linkedFolderId);
                return;
            }
            toggleFrameCollapsed(nodeId);
        },
        [nodesRef, openProjectAssets, toggleFrameCollapsed],
    );

    const hasLinkedFolderAssets = useMemo(() => Boolean(linkedProjectQuery.data?.assets?.some((asset) => Boolean(asset.folderId))), [linkedProjectQuery.data?.assets]);
    const folderAssets = useAssetStore((state) => (hasLinkedFolderAssets ? state.assets : EMPTY_ASSETS));
    const linkedFolderPreviewNodesById = useMemo(() => {
        if (!hasLinkedFolderAssets) return new Map<string, CanvasNodeData[]>();
        const result = new Map<string, CanvasNodeData[]>();
        const localById = new Map(folderAssets.map((asset) => [asset.id, asset]));
        for (const asset of linkedProjectQuery.data?.assets || []) {
            if (!asset.folderId) continue;
            const local = localById.get(asset.id);
            const characterCover = asset.character?.representations.find((item) => item.role === "turnaround_sheet") || asset.character?.representations.find((item) => item.role === "primary") || asset.character?.representations[0];
            const type = asset.category === "character" || asset.mediaType === "image" ? CanvasNodeType.Image : asset.mediaType === "video" ? CanvasNodeType.Video : asset.mediaType === "audio" ? CanvasNodeType.Audio : CanvasNodeType.Text;
            const remoteResourceId = resourceIdFromStorageKey(asset.storageKey);
            const storageKey = characterCover ? `resource:${characterCover.resourceId}` : local?.kind === "image" || local?.kind === "video" || local?.kind === "audio" ? local.data.storageKey : remoteResourceId ? asset.storageKey : undefined;
            const content = characterCover
                ? resourceFileUrl(characterCover.resourceId)
                : local?.kind === "image"
                  ? local.data.dataUrl || local.coverUrl
                  : local?.kind === "video" || local?.kind === "audio"
                    ? local.data.url
                    : local?.kind === "text"
                      ? local.data.content
                      : remoteResourceId
                        ? resourceFileUrl(remoteResourceId)
                        : asset.previewText || "";
            const preview: CanvasNodeData = { id: asset.id, type, title: asset.title, position: { x: 0, y: 0 }, width: 240, height: 160, metadata: { assetId: asset.id, content, storageKey } };
            const current = result.get(asset.folderId) || [];
            current.push(preview);
            result.set(asset.folderId, current);
        }
        return result;
    }, [folderAssets, hasLinkedFolderAssets, linkedProjectQuery.data?.assets]);

    useEffect(() => {
        const folders = linkedProjectQuery.data?.assetFolders;
        if (!folders?.length) return;
        const byId = new Map(folders.map((folder) => [folder.id, folder]));
        setNodes((current) => {
            let changed = false;
            const next = current.map((node) => {
                const folderId = node.metadata?.folder?.assetFolderId;
                const folder = folderId ? byId.get(folderId) : undefined;
                if (!folder) return node;
                const style: CanvasFolderStyle = folder.style === "stacked" || folder.style === "midnight" || folder.style === "paper" || folder.style === "cinema" || folder.style === "compact" ? folder.style : "glass";
                const theme: CanvasFolderTheme = folder.theme === "obsidian" || folder.theme === "ember" || folder.theme === "pearl" ? folder.theme : "aurora";
                if (node.title === folder.name && node.metadata?.folder?.style === style && node.metadata?.folder?.theme === theme) return node;
                changed = true;
                return { ...node, title: folder.name, metadata: { ...node.metadata, folder: { ...node.metadata!.folder!, style, theme, themeCover: undefined } } };
            });
            return changed ? next : current;
        });
    }, [linkedProjectQuery.data?.assetFolders, setNodes]);

    const {
        activePrevisScene,
        activeNodeId,
        activeScriptNode,
        activeStylePresetId,
        angleNode,
        lightingNode,
        emotionNode,
        annotationNode,
        batchChildCountById,
        batchMotionById,
        configInputsById,
        connectionLayerBounds,
        contextMenuNode,
        cropNode,
        displayConnections,
        connectionIndex,
        queryGesturePreview,
        frameChildrenById,
        layoutNodes,
        infoNode,
        regionEditNode,
        imageEditNode,
        allCanvasResourceReferences,
        mentionReferencesByNodeId,
        nodeById,
        nodeRank,
        priorityIds,
        nodeRenderLODById,
        nodeSpatialIndex,
        previewNode,
        relatedHighlight,
        renderHiddenNodeIds,
        resourceReferenceByNodeId,
        selectedNodeBounds,
        selectedVideoNodes,
        semanticNodes,
        skillMentionReferences,
        storyboardPipelineByNodeId,
        superResolveNode,
        toolbarNode,
        upscaleNode,
        candidateNodes,
        immediateRenderNodeIds,
        renderViewBounds,
    } = useCanvasRenderModel({
        nodes,
        connections,
        viewport,
        viewportSize: size,
        selectedNodeIds,
        dragPreview,
        collapsingBatchIds,
        addedSkills,
        previsScenes: currentProject?.previsScenes,
        infoNodeId,
        cropNodeId,
        regionEditNodeId,
        imageEditNodeId,
        annotationNodeId,
        splitNodeId: null,
        upscaleNodeId,
        superResolveNodeId,
        angleNodeId,
        lightingNodeId,
        emotionNodeId,
        previewNodeId,
        contextMenu,
        previsNodeId,
        scriptEditorNodeId,
        dialogNodeId,
    });
    const agentMentionReferences = useMemo(() => (assistantOpen ? buildCanvasAgentMentionReferences(semanticNodes) : EMPTY_AGENT_MENTION_REFERENCES), [assistantOpen, semanticNodes]);
    renderNodeByIdRef.current = nodeById;
    renderHiddenNodeIdsRef.current = renderHiddenNodeIds;
    renderNodeSpatialIndexRef.current = nodeSpatialIndex;
    // 单独选中背板时没有多选包围框，用背板自身的范围承载批量连线手柄。
    const singleSelectedFrame = selectedNodeIds.size === 1 ? nodeById.get([...selectedNodeIds][0]) : undefined;
    const batchConnectionBounds = useMemo(() => {
        if (selectedNodeBounds) return selectedNodeBounds;
        if (!isFrameNode(singleSelectedFrame) || !batchSourceNodeIds.length) return null;
        return { left: singleSelectedFrame.position.x, top: singleSelectedFrame.position.y, width: singleSelectedFrame.width, height: singleSelectedFrame.height, count: 1 };
    }, [batchSourceNodeIds.length, selectedNodeBounds, singleSelectedFrame]);

    const filterSceneConnections = useCallback(
        (entries: typeof displayConnections, hoveredNodeId: string | null, batchScrollById: Record<string, BatchScroll>) =>
            filterBatchCellConnections(
                filterCanvasDisplayConnections(entries, {
                    enabled: hideNodeConnections,
                    hoveredNodeId: hideNodeConnections ? hoveredNodeId : null,
                    selectedNodeIds,
                    activeNodeId,
                    selectedConnectionId,
                }),
                batchScrollById,
                selectedConnectionId,
            ),
        [activeNodeId, hideNodeConnections, selectedConnectionId, selectedNodeIds],
    );
    useEffect(() => {
        if (!mentionReferencesByNodeId.size) return;
        setNodes((current) => {
            let next: typeof current | null = null;
            for (let i = 0; i < current.length; i += 1) {
                const node = current[i];
                const references = mentionReferencesByNodeId.get(node.id);
                if (!references?.length) continue;
                const savedPrompt = node.metadata?.composerContent ?? node.metadata?.prompt;
                if (!savedPrompt?.includes("@[node:")) continue;
                const normalizedPrompt = normalizeCanvasNodeMentionTokens(savedPrompt, references);
                if (normalizedPrompt === savedPrompt) continue;
                if (!next) next = current.slice();
                next[i] = {
                    ...node,
                    metadata: node.metadata?.composerContent !== undefined ? { ...node.metadata, composerContent: normalizedPrompt } : { ...node.metadata, prompt: normalizedPrompt },
                };
            }
            return next ?? current;
        });
    }, [mentionReferencesByNodeId, setNodes]);
    const cutNode = cutNodeId && projectLoaded && canvasView === "canvas" ? nodeById.get(cutNodeId) : undefined;
    const dialogNode = dialogNodeId ? nodeById.get(dialogNodeId) || null : null;
    useCanvasVideoDraftRecovery(projectId, dialogNode, effectiveConfig, nodesRef, setNodes);
    const dialogDraftStage = dialogNode?.type === CanvasNodeType.Video ? dialogNode.metadata?.videoDraftStage : undefined;
    const hasVideoDraftActions = (dialogDraftStage === "draft_ready" || dialogDraftStage === "final_generating") && Boolean(dialogNode?.metadata?.videoDraftSourceTaskId);
    const showVideoDraftFinal = hasVideoDraftActions && dialogNodeId === videoDraftFinalNodeId;
    const referencePickTarget = !showVideoDraftFinal && canvasView === "canvas" && referencePickSession && referencePickSession.projectId === projectId && dialogNode?.id === referencePickSession.nodeId && !dialogNode.metadata?.locked ? dialogNode : null;
    const referencePickTargetId = referencePickTarget?.id;
    const closeReferencePick = useCallback(() => setReferencePickSession(null), []);
    useEffect(() => {
        if (referencePickSession && !referencePickTargetId) closeReferencePick();
    }, [closeReferencePick, referencePickSession, referencePickTargetId]);

    const referencePickStates = useMemo(() => {
        if (!referencePickTarget) return undefined;
        const targetId = referencePickTarget.id;
        const configId = canvasResourceMentionConfigId(nodes, connections, targetId);
        const receiverId = canvasResourceMentionReceiverId(nodes, connections, targetId);
        const receiverLocked = Boolean(nodeById.get(receiverId)?.metadata?.locked);
        const removable = new Set(connections.filter(({ toNodeId }) => toNodeId === targetId || (toNodeId === configId && !nodeById.get(toNodeId)?.metadata?.locked)).map(({ fromNodeId }) => fromNodeId));
        const connected = new Set((mentionReferencesByNodeId.get(targetId) ?? []).filter((item) => item.active).map(({ nodeId }) => nodeId));
        const cycleNodeIds = canvasReferenceCycleNodeIds(connections, receiverId);
        const disallowedTypes = getDisallowedCanvasReferenceTypes(referencePickTarget.type);
        const states = new Map<string, CanvasReferencePickState>([[targetId, "target"]]);
        for (const reference of resourceReferenceByNodeId.values()) {
            const { nodeId, kind } = reference;
            if (nodeId === targetId) continue;
            if (connected.has(nodeId)) {
                states.set(nodeId, removable.has(nodeId) ? "selected" : "linked");
                continue;
            }
            const canSelect = !receiverLocked && !cycleNodeIds.has(nodeId) && kind !== "tool" && kind !== "skill" && isCanvasReferenceTypeAllowed(disallowedTypes, kind);
            states.set(nodeId, canSelect ? "available" : "blocked");
        }
        return states;
    }, [connections, mentionReferencesByNodeId, nodeById, nodes, referencePickTarget, resourceReferenceByNodeId]);

    const commitCanvasReference = useCallback(
        (targetId: string, sourceId: string, nextNodes = nodesRef.current) => {
            const linked = connectCanvasResourceMention(nextNodes, connectionsRef.current, targetId, sourceId, nanoid());
            nodesRef.current = linked.nodes;
            connectionsRef.current = linked.connections;
            setNodes(linked.nodes);
            setConnections(linked.connections);
            return linked.reference;
        },
        [connectionsRef, nodesRef, setConnections, setNodes],
    );

    const pickCanvasReference = useCallback(
        (sourceId: string) => {
            if (!referencePickTargetId) return;
            const state = referencePickStates?.get(sourceId);
            const reference = resourceReferenceByNodeId.get(sourceId);
            if (!reference) return;
            if (state === "selected") handleRemoveNodeReference(referencePickTargetId, reference);
            if (state === "available") {
                try {
                    commitCanvasReference(referencePickTargetId, sourceId);
                } catch (cause) {
                    message.warning(cause instanceof Error ? cause.message : "素材引用失败");
                }
            }
        },
        [commitCanvasReference, handleRemoveNodeReference, message, referencePickStates, referencePickTargetId, resourceReferenceByNodeId],
    );
    // dragPreview is published on the same pointer-down frame as isNodeDragging.
    // Treat either signal as moving so floating editors disappear before the
    // first preview transform is painted and never affect drag layout.
    const isCanvasNodeMoving = isNodeDragging || Boolean(dragPreview?.nodeIds.size);
    const deferDragOverlays = useDeferredValue(isCanvasNodeMoving);
    const dramaAdoptNode = drama.adoptNodeId ? nodeById.get(drama.adoptNodeId) || null : null;
    const comparedImages = comparedImageIds?.map((id) => nodeById.get(id)).filter((node): node is CanvasNodeData => Boolean(node)) || [];
    const selectionImages = useMemo(
        () => [...selectedNodeIds].map((id) => nodeById.get(id)).filter((node): node is CanvasNodeData => Boolean(node && node.type === CanvasNodeType.Image && Boolean(node.metadata?.content || node.metadata?.storageKey))),
        [nodeById, selectedNodeIds],
    );
    const canCreateImageCollage = selectionImages.length === selectedNodeIds.size && selectionImages.length >= 2 && selectionImages.length <= COLLAGE_MAX_IMAGES;
    const mediaVersionNode = mediaVersionNodeId ? nodeById.get(mediaVersionNodeId) || null : null;
    const frameNode = frameDialogNodeId ? nodeById.get(frameDialogNodeId) || null : null;
    const segmentNode = segmentDialogNodeId ? nodeById.get(segmentDialogNodeId) || null : null;
    const videoProcessingNode = videoProcessingDialog ? nodeById.get(videoProcessingDialog.nodeId) || null : null;
    const videoProcessingModels = useMemo(() => ({ enhance: listVideoProcessingModels(effectiveConfig, "enhance"), depth: listVideoProcessingModels(effectiveConfig, "depth") }), [effectiveConfig]);
    const textEditorNode = textEditorNodeId ? nodeById.get(textEditorNodeId) || null : null;
    const characterReferenceNode = characterReferenceNodeId ? nodeById.get(characterReferenceNodeId) || null : null;
    const drawingNode = drawingNodeId ? nodeById.get(drawingNodeId) || null : null;
    const artCritiqueNode = artCritiqueNodeId ? nodeById.get(artCritiqueNodeId) || null : null;
    const artCritiqueInputs = artCritiqueNode
        ? connections
              .filter((connection) => connection.toNodeId === artCritiqueNode.id)
              .sort((left, right) => left.id.localeCompare(right.id))
              .map((connection) => nodeById.get(connection.fromNodeId))
              .filter((node): node is CanvasNodeData => Boolean(node))
        : [];
    const pendingConnectionSourceNode = pendingConnectionCreate?.connection.handleType === "source" ? nodeById.get(pendingConnectionCreate.connection.nodeId) : null;
    const canCreateDrawingFromConnection = !pendingConnectionCreate?.batchSourceNodeIds?.length && pendingConnectionSourceNode?.type === CanvasNodeType.Image && Boolean(pendingConnectionSourceNode.metadata?.content);

    const openTextNodeEditor = useCallback((node: CanvasNodeData) => {
        if (node.type !== CanvasNodeType.Text) return;
        setSelectedNodeIds(new Set([node.id]));
        setSelectedConnectionId(null);
        setContextMenu(null);
        setDialogNodeId(null);
        if (node.metadata?.workflowKind === "character" && (node.metadata.characterAssetId || node.metadata.officialAssetId)) {
            setCharacterReferenceNodeId(node.id);
            return;
        }
        setTextEditorNodeId(node.id);
    }, []);

    const openDrawingNode = useCallback((node: CanvasNodeData) => {
        if (node.type !== CanvasNodeType.Drawing) return;
        setSelectedNodeIds(new Set([node.id]));
        setSelectedConnectionId(null);
        setContextMenu(null);
        setDialogNodeId(null);
        setDrawingNodeId(node.id);
    }, []);

    const openArtCritique = useCallback((node: CanvasNodeData) => {
        if (node.type !== ART_CRITIQUE_NODE_TYPE) return;
        setSelectedNodeIds(new Set([node.id]));
        setSelectedConnectionId(null);
        setContextMenu(null);
        setDialogNodeId(null);
        setArtCritiqueNodeId(node.id);
    }, []);
    const duplicateNodeFromContent = useCallback((node: CanvasNodeData) => duplicateNode(node.id), [duplicateNode]);
    const deleteNodeFromContent = useCallback((node: CanvasNodeData) => deleteNodes(new Set([node.id])), [deleteNodes]);
    const updateNodeFromContent = useCallback((nodeId: string, update: (node: CanvasNodeData) => CanvasNodeData) => {
        setNodesState((current) => {
            const next = updateCanvasNode(current, nodeId, update);
            nodesRef.current = next;
            return next;
        });
    }, []);
    const getNodeFromContent = useCallback((nodeId: string) => nodesRef.current.find((node) => node.id === nodeId), []);
    const pendingMediaUpdatesRef = useRef(new Map<string, (node: CanvasNodeData) => CanvasNodeData>());
    const mediaUpdateTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const mediaGestureActiveRef = useRef(false);
    const scheduleMediaUpdates = useCallback(() => {
        if (mediaGestureActiveRef.current || mediaUpdateTimerRef.current || !pendingMediaUpdatesRef.current.size) return;
        mediaUpdateTimerRef.current = setTimeout(() => {
            mediaUpdateTimerRef.current = null;
            const updates = pendingMediaUpdatesRef.current;
            pendingMediaUpdatesRef.current = new Map();
            setNodesState((current) => {
                const next = updateCanvasNodes(current, updates);
                nodesRef.current = next;
                return next;
            });
        }, 120);
    }, []);
    useLayoutEffect(() => {
        const container = containerRef.current;
        if (!container) return;
        const pause = () => {
            if (mediaUpdateTimerRef.current) clearTimeout(mediaUpdateTimerRef.current);
            mediaUpdateTimerRef.current = null;
        };
        // The media is already visible. Geometry and metadata can wait for the gesture to commit.
        const unsubscribe = observeCanvasGestureActive(
            container.ownerDocument,
            (active) => {
                mediaGestureActiveRef.current = active;
                if (active) pause();
                else scheduleMediaUpdates();
            },
            container,
        );
        return () => {
            unsubscribe();
            pause();
        };
    }, [projectLoaded, scheduleMediaUpdates]);
    const updateMediaNodeFromContent = useCallback(
        (nodeId: string, update: (node: CanvasNodeData) => CanvasNodeData) => {
            const previous = pendingMediaUpdatesRef.current.get(nodeId);
            pendingMediaUpdatesRef.current.set(nodeId, previous ? (node) => update(previous(node)) : update);
            scheduleMediaUpdates();
        },
        [scheduleMediaUpdates],
    );
    const updateNodeMetadataFromContent = useCallback(
        (nodeId: string, patch: CanvasNodeMetadata) => {
            updateNodeFromContent(nodeId, (node) => ({ ...node, metadata: { ...node.metadata, ...patch } }));
        },
        [updateNodeFromContent],
    );
    const canvasNodeActions = useMemo<CanvasNodeActionContextValue>(
        () => ({
            upload: replaceCanvasNodeMedia,
            download: downloadNodeImage,
            duplicate: duplicateNodeFromContent,
            deleteNode: deleteNodeFromContent,
            updateMetadata: updateNodeMetadataFromContent,
            updateNode: updateNodeFromContent,
            getNode: getNodeFromContent,
            updateMediaNode: updateMediaNodeFromContent,
            openArtCritique,
            addPanoramaCaptureNode,
            extractLayerMaterials,
            toggleBatchExpanded,
            openMediaVersions: (node: CanvasNodeData) => setMediaVersionNodeId(node.id),
            dramaStaleNodeIds: drama.staleNodeIds,
            refreshFromDrama: drama.active ? drama.refreshNode : undefined,
        }),
        [
            addPanoramaCaptureNode,
            deleteNodeFromContent,
            downloadNodeImage,
            drama.active,
            drama.refreshNode,
            drama.staleNodeIds,
            duplicateNodeFromContent,
            extractLayerMaterials,
            getNodeFromContent,
            openArtCritique,
            replaceCanvasNodeMedia,
            updateMediaNodeFromContent,
            updateNodeFromContent,
            updateNodeMetadataFromContent,
            toggleBatchExpanded,
        ],
    );
    const { dismissLastAgentChange, lastAgentChange, undoAgentOps, viewLastAgentChange } = useCanvasOperationHistory({
        projectId,
        domainProjectId: currentProject?.projectId,
        projectTitle: currentProject?.title || "未命名画布",
        nodes,
        connections,
        selectedNodeIds,
        viewport,
        nodesRef,
        connectionsRef,
        selectedNodeIdsRef,
        viewportRef,
        generateNodeRef,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setViewport,
        setContextMenu,
        focusSelection: fitCanvasSelection,
    });

    const { selectCanvasStyle, styleApplying } = useCanvasStyleWorkflow({
        canvasId: projectId,
        domainProjectId: currentProject?.projectId,
        nodesRef,
        selectedNodeIdsRef,
        getCanvasCenter,
        setNodes,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setDialogNodeId,
        setStylePickerOpen,
    });

    const { addPrevisToCanvas, applyPrevisOutput, createPrevisShot, openPrevisWorkbench, prepareDramaPrevis, savePrevisScene } = useCanvasPrevis({
        projectId,
        domainProjectId: currentProject?.projectId,
        previsNodeId,
        previsScenes: currentProject?.previsScenes || [],
        nodesRef,
        connectionsRef,
        getCanvasCenter,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setPrevisNodeId,
        updateProject,
    });

    dramaPrevisRef.current = async (request, editor) => {
        const nodeId = await prepareDramaPrevis(request);
        setDramaPrevisEntry({ nodeId, mode: editor === "timeline" ? "animate" : "layout" });
        setPrevisNodeId(nodeId);
    };

    const {
        activateStep: activateShortDramaStep,
        createPipeline: createShortDramaPipeline,
        guideCollapsed: shortDramaGuideCollapsed,
        openStoryInput,
        progress: shortDramaProgress,
        setGuideCollapsed: setShortDramaGuideCollapsed,
        skipGuide: skipShortDramaGuide,
    } = useCanvasShortDrama({
        nodes,
        connections,
        nodesRef,
        connectionsRef,
        selectedNodeIdsRef,
        getCanvasCenter,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setStylePickerOpen,
        fitCanvasSelection,
        focusCanvasNode,
        openTextEditor: openTextNodeEditor,
    });

    const shortDramaGuide = shortDramaEnabled && !currentProject?.projectId && shortDramaProgress.active ? { progress: shortDramaProgress, collapsed: shortDramaGuideCollapsed, onToggle: () => setShortDramaGuideCollapsed((value) => !value) } : undefined;

    const clearCanvas = useCallback(() => {
        const drawingIds = nodesRef.current.flatMap((node) => (node.type === CanvasNodeType.Drawing && node.metadata?.drawingId ? [node.metadata.drawingId] : []));
        if (drawingIds.length) {
            void Promise.all(drawingIds.map((drawingId) => removeCanvasDrawing(projectId, drawingId))).catch(() => message.warning("画布已清空，但部分本地绘图缓存清理失败"));
        }
        setNodes([]);
        setConnections([]);
        setTextEditorNodeId(null);
        setDrawingNodeId(null);
        setInfoNodeId(null);
        setCropNodeId(null);
        setRegionEditNodeId(null);
        setAnnotationNodeId(null);
        setAngleNodeId(null);
        setLightingNodeId(null);
        setEmotionNodeId(null);
        setPreviewNodeId(null);
        setRunningNodeId(null);
        setArtCritiqueNodeId(null);
        deselectCanvas();
        setClearConfirmOpen(false);
        clearCanvasFiles();
    }, [clearCanvasFiles, deselectCanvas, message, nodesRef, projectId, setEmotionNodeId]);

    const fullscreenOpen = Boolean((previsNodeId && activePrevisScene) || cutNode);
    const canvasActive = projectLoaded && canvasView === "canvas" && !fullscreenOpen;
    function canAutoArrange() {
        return canvasActive && !clearConfirmOpen && !cutNodeId && !previsNodeId && !annotationNodeId && !annotationEditNodeId && !cropNodeId && !regionEditNodeId && !referencePickSession && !isSelectionGestureActive() && !isConnectionGestureActive();
    }
    const navigableNodes = useMemo(() => (renderHiddenNodeIds.size ? layoutNodes.filter((node) => !renderHiddenNodeIds.has(node.id)) : layoutNodes), [layoutNodes, renderHiddenNodeIds]);
    // 取景结束后，刚进入视口的图片会异步回写尺寸。保留分区入口，点击时再按当前布局取景。
    useEffect(dismissFitRegions, [projectId, nodes.length, size.width, size.height, canvasActive, isCanvasNodeMoving, dismissFitRegions]);
    const emptyViewportNotice = useCanvasEmptyViewportNotice({ enabled: canvasActive && !referencePickTargetId && !fitRegions, nodes: navigableNodes, viewport, size, onReturnToNode: returnToCanvasNode });
    useCanvasViewToolShortcuts({ containerRef, canvasTool, onToolChange: setCanvasTool, enabled: canvasActive && !referencePickTargetId });
    useCanvasKeyboard({
        enabled: canvasActive,
        containerRef,
        openCreateMenu,
        autoArrangeCanvasNodes,
        onFinishAutoArrange,
        cancelActiveGesture,
        isNodeInteractionActive: () => isSelectionGestureActive() || isConnectionGestureActive(),
        nodesRef,
        selectedNodeIdsRef,
        selectedConnectionIds,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setContextMenu,
        setShortcutRequestNonce,
        setInfoNodeId,
        setCropNodeId,
        setRegionEditNodeId,
        setAnnotationNodeId,
        saveCanvasProject,
        zoomToActualSize,
        fitCanvasContent,
        fitCanvasSelection,
        undoCanvas,
        redoCanvas,
        cancelSelectionBox,
        copySelectedNodes,
        pasteCopiedNodes,
        restoreCopiedNodesFromText,
        shouldPreferCopiedNodes,
        pasteSystemClipboard,
        deleteNodes,
        deleteConnections: deleteConnection,
        deselectCanvas,
        onExitReferencePick: referencePickTargetId ? closeReferencePick : undefined,
        zoomCanvasIn,
        zoomCanvasOut,
        focusMode,
        exitFocusMode,
        toggleFocusMode,
        onOpenSearch: () => setNodeSearchOpen(true),
        beginBatchConnection: () => {
            const selected = selectedNodeIdsRef.current;
            const hasFrame = [...selected].some((id) => isFrameNode(nodesRef.current.find((node) => node.id === id)));
            if (selected.size > 1 || hasFrame) beginBatchConnectionMode(batchSourceNodeIdsRef.current);
        },
    });

    useEffect(() => {
        useDocumentTitleStore.getState().setActiveCanvasTitle(projectId, currentProject?.title?.trim() || "");
    }, [currentProject?.title, projectId]);
    useEffect(() => () => useDocumentTitleStore.getState().setActiveCanvasTitle("", ""), []);

    const startTitleEditing = useCallback(() => {
        setTitleDraft(currentProject?.title || "未命名画布");
        setTitleEditing(true);
    }, [currentProject?.title]);

    const finishTitleEditing = useCallback(() => {
        const nextTitle = titleDraft.trim();
        if (nextTitle) renameCurrentProject(nextTitle);
        setTitleEditing(false);
    }, [renameCurrentProject, titleDraft]);

    const pasteAtPosition = useCallback(
        (position: Position) => {
            if (shouldPreferCopiedNodes() && pasteCopiedNodes(position)) return;
            void (async () => {
                try {
                    // 标记写入成功时仍优先系统图片，兼容截图和从外部应用复制的媒体。
                    const handled = await pasteSystemClipboard(position);
                    if (!handled) pasteCopiedNodes(position);
                } catch {
                    if (!pasteCopiedNodes(position)) message.warning("无法读取剪贴板内容");
                }
            })();
        },
        [message, pasteCopiedNodes, pasteSystemClipboard, shouldPreferCopiedNodes],
    );

    const copyingNodeContentRef = useRef(false);
    const copyNodeContentToClipboard = useCallback(
        async (node: CanvasNodeData | null) => {
            if (copyingNodeContentRef.current) return;
            copyingNodeContentRef.current = true;
            releaseCopiedNodesPastePriority();
            if (!node) {
                copyingNodeContentRef.current = false;
                message.warning("没有可复制的内容");
                return;
            }

            try {
                const content = node.metadata?.content?.trim();
                const resourceId = [CanvasNodeType.Image, CanvasNodeType.Video, CanvasNodeType.Audio].includes(node.type as CanvasNodeType) ? resourceIdFromStorageKey(node.metadata?.storageKey) : "";
                // Resource-backed media must use the central access contract. This keeps
                // copy operations on the configured CDN/OSS URL instead of copying the
                // platform file endpoint or a stale URL persisted in canvas metadata.
                const copySource = resourceId ? resolveResourceAccessURL((await getResourceAccess(`resource:${resourceId}`, "copy")).url) : content || "";
                if (!copySource) throw new Error("没有可复制的内容");
                if (node.type === CanvasNodeType.Image) {
                    const copied = await copyCanvasImageOrAddress(copySource, node.metadata?.storageKey);
                    if (copied === "image") message.success("图片已复制到剪贴板");
                    else message.info("无法直接复制图片，已复制图片地址");
                    return;
                }

                if (!(await copyToClipboard(copySource))) throw new Error("复制失败，请检查浏览器剪贴板权限");
                message.success(node.type === CanvasNodeType.Text ? "文本已复制" : "内容链接已复制");
            } catch (error) {
                message.error(error instanceof Error ? error.message : "复制失败，请检查浏览器剪贴板权限");
            } finally {
                copyingNodeContentRef.current = false;
            }
        },
        [message, releaseCopiedNodesPastePriority],
    );

    const copyNodeMediaUrlToClipboard = useCallback(
        async (node: CanvasNodeData | null) => {
            releaseCopiedNodesPastePriority();
            try {
                const storageKey = node?.metadata?.storageKey;
                const content = node?.metadata?.content?.trim();
                const resourceId = resourceIdFromStorageKey(storageKey);
                const mediaPath = content && !content.startsWith("data:") && !content.startsWith("blob:") ? content : "";
                const mediaURL = resourceId ? resolveResourceAccessURL((await getResourceAccess(`resource:${resourceId}`, "copy")).url) : mediaPath ? new URL(mediaPath, window.location.href).toString() : "";
                if (!mediaURL) throw new Error("当前媒体只有本地内容，没有可复制的地址");
                if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(mediaURL);
                else if (!(await copyToClipboard(mediaURL))) throw new Error("当前浏览器不支持写入剪贴板");
                message.success(node?.type === CanvasNodeType.Video ? "视频地址已复制" : "图片地址已复制");
            } catch (error) {
                message.error(error instanceof Error ? error.message : "媒体地址复制失败");
            }
        },
        [message, releaseCopiedNodesPastePriority],
    );

    const uploadNodeImageToArkPrivateAsset = useCallback(
        async (node: CanvasNodeData) => {
            if (node.type !== CanvasNodeType.Image || !node.metadata?.content) {
                message.warning("请选择一张可用图片后再上传");
                return;
            }
            if (arkPrivateAssetUploadNodeId === node.id) return;
            const feedbackKey = `ark-private-asset-${node.id}`;
            setArkPrivateAssetUploadNodeId(node.id);
            message.loading({ key: feedbackKey, content: "正在保存并上传到方舟素材库...", duration: 0 });
            try {
                let resourceID = resourceIdFromStorageKey(node.metadata.storageKey);
                let persistedNode = node;
                if (!resourceID) {
                    const uploaded = await uploadImage(node.metadata.content);
                    resourceID = resourceIdFromStorageKey(uploaded.storageKey);
                    if (!resourceID) throw new Error("图片未能保存到系统素材库，请检查对象存储配置后重试");
                    handleConfigNodeChange(node.id, imageMetadata(uploaded));
                    persistedNode = { ...node, metadata: { ...node.metadata, ...imageMetadata(uploaded) } };
                }
                const asset = await ensureCanvasNodeAsset({ canvasId: projectId, domainProjectId: currentProject?.projectId, node: persistedNode, source: "canvas-manual" });
                handleConfigNodeChange(node.id, { assetId: asset.assetId });
                await syncResourceToArkPrivateAsset(resourceID);
                message.success({ key: feedbackKey, content: "已同步到方舟素材库，Seedance 将自动复用该素材", duration: 4 });
            } catch (error) {
                message.error({ key: feedbackKey, content: error instanceof Error ? error.message : "上传到方舟素材库失败", duration: 5 });
            } finally {
                setArkPrivateAssetUploadNodeId((current) => (current === node.id ? null : current));
            }
        },
        [arkPrivateAssetUploadNodeId, currentProject?.projectId, handleConfigNodeChange, message, projectId],
    );

    const confirmUploadNodeImageToArkPrivateAsset = useCallback(
        (node: CanvasNodeData) => {
            modal.confirm({
                title: "上传到方舟素材库",
                content: "仅可上传你拥有肖像、版权或其他合法使用权的图片。方舟审核通过后，Seedance 会使用受控素材标识生成视频。",
                okText: "确认拥有使用权并上传",
                cancelText: "取消",
                onOk: () => uploadNodeImageToArkPrivateAsset(node),
            });
        },
        [modal, uploadNodeImageToArkPrivateAsset],
    );

    const handleCanvasContextMenu = useCallback(
        (event: ReactMouseEvent) => {
            const target = event.target instanceof Element ? event.target : null;
            if (target?.closest("[data-node-id],[data-connection-id]")) return;

            event.preventDefault();
            event.stopPropagation();
            if (target?.closest("[data-canvas-no-zoom],.ant-modal,.ant-popover,.ant-dropdown")) {
                setContextMenu(null);
                return;
            }

            closeConnectionCreateMenu();
            setContextMenu({ type: "canvas", x: event.clientX, y: event.clientY, position: screenToCanvas(event.clientX, event.clientY) });
        },
        [closeConnectionCreateMenu, screenToCanvas],
    );

    const handleNodeContextMenu = useCallback(
        (event: ReactMouseEvent, id: string) => {
            event.preventDefault();
            event.stopPropagation();
            setSelectedNodeIds((current) => {
                if (current.has(id) && current.size > 1) return current;
                return new Set([id]);
            });
            setSelectedConnectionId(null);
            closeConnectionCreateMenu();
            setDialogNodeId(null);
            setContextMenu({ type: "node", x: event.clientX, y: event.clientY, nodeId: id });
        },
        [closeConnectionCreateMenu],
    );

    const handleGenerateNode = useCanvasGenerationExecutor({
        projectId,
        domainProjectId: currentProject?.projectId,
        addedSkills,
        nodesRef,
        connectionsRef,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        setSelectedConnectionId,
        setDialogNodeId,
        setRunningNodeId,
        startGenerationRequest,
        finishGenerationRequest,
        bindGenerationTask,
        applyGenerationTaskResult,
    });
    useEffect(() => {
        generateNodeRef.current = handleGenerateNode;
    }, [handleGenerateNode]);

    const { enqueueGenerationBatch, retryFailedBatchItems, stopRemainingBatchItems } = useCanvasGenerationBatches({
        projectId,
        projectLoaded,
        nodes,
        nodesRef,
        connectionsRef,
        setNodes,
        handleGenerateNode,
    });

    const {
        addReferenceColumn: addBatchReferenceColumn,
        addRow: addBatchRow,
        batchGenDialogConfig,
        batchGenDialogConcurrency,
        batchGenDialogOpen,
        batchGenDialogRowCount,
        closeBatchGenDialog,
        confirmBatchGenDialog,
        generateRows: generateBatchRows,
        patchTable: patchBatchTable,
        removeReferenceColumn: removeBatchReferenceColumn,
        removeRow: removeBatchRow,
        reorderReferenceColumns: reorderBatchReferenceColumns,
        updateRow: updateBatchRow,
    } = useCanvasBatchTable({
        nodesRef,
        connectionsRef,
        setNodes,
        setConnections,
        setSelectedNodeIds,
        enqueueGenerationBatch,
    });

    useEffect(() => {
        if (!projectLoaded) return;
        setNodes((current) => {
            let changed = false;
            const next = current.map((node) => {
                const promoted = promoteLegacyBatchTableSize(node);
                if (promoted !== node) changed = true;
                return promoted;
            });
            return changed ? next : current;
        });
    }, [projectLoaded, setNodes]);

    const { addScriptRow, createAndGenerateScriptVideos, createScriptActionBoards, createScriptImageNodes, createScriptVideoNodes, generateScriptImages, generateScriptRows, generateScriptVideos, removeScriptRow, replaceScriptRows, updateScriptRow } =
        useCanvasStoryboard({
            projectId,
            addedSkills,
            nodesRef,
            connectionsRef,
            setNodes,
            setConnections,
            setSelectedNodeIds,
            enqueueGenerationBatch,
        });

    const createStoryboardFromBatchTable = useCallback(
        async (tableNodeId: string) => {
            const tableNode = nodesRef.current.find((node) => node.id === tableNodeId && node.type === CanvasNodeType.BatchTable);
            const table = tableNode?.metadata?.batchTable;
            if (!tableNode || !table || table.contentKind !== "storyboard") return;
            const rows = storyboardRowsFromBatchTable(table);
            if (!rows.length) return message.warning("当前表格没有可用的分镜行");
            const sourceIds = Array.from(
                new Set([...(table.storyboardSourceNodeIds || []), ...connectionsRef.current.filter((connection) => connection.toNodeId === tableNodeId && connection.relation !== "batch-output").map((connection) => connection.fromNodeId)]),
            ).filter((id) => nodesRef.current.some((node) => node.id === id));
            const sourceVideo = sourceIds.map((id) => nodesRef.current.find((node) => node.id === id)).find((node): node is CanvasNodeData => node?.type === CanvasNodeType.Video);
            const keyframeTimesMs = rows.map(storyboardKeyframeTime).filter((value): value is number => value !== undefined);
            const useKeyframes = Boolean(sourceVideo && keyframeTimesMs.length);
            const scriptSpec = getNodeSpec(CanvasNodeType.Script);
            const scriptNode = createCanvasNode(
                CanvasNodeType.Script,
                {
                    x: tableNode.position.x + tableNode.width + 160 + scriptSpec.width / 2,
                    y: tableNode.position.y + Math.max(tableNode.height, scriptSpec.height) / 2,
                },
                {
                    storyboard: { rows, visibleColumns: cinematicStoryboardColumns(), referenceNodeIds: sourceIds },
                    storyboardVideoInputMode: useKeyframes ? "keyframe" : "direct",
                    workflowKind: "storyboard",
                    workflowTitle: table.storyboardTitle || "视频脚本",
                    composerContent: table.storyboardTitle || "来自多维表格的视频分镜脚本",
                    status: "idle",
                },
            );
            scriptNode.title = table.storyboardTitle || "视频脚本";
            const nextConnections = [...connectionsRef.current, ...sourceIds.map((sourceId) => ({ id: nanoid(), fromNodeId: sourceId, toNodeId: scriptNode.id, toHandleId: "storyboard:context", relation: "storyboard-asset-reference" as const }))];
            const nextNodes = [...nodesRef.current, scriptNode];
            nodesRef.current = nextNodes;
            connectionsRef.current = nextConnections;
            setNodes(nextNodes);
            setConnections(nextConnections);
            setSelectedNodeIds(new Set([scriptNode.id]));
            setDialogNodeId(null);
            if (sourceVideo && keyframeTimesMs.length) {
                const frameNodes = await extractVideoFrames(sourceVideo, { timesMs: keyframeTimesMs });
                if (frameNodes.length) {
                    const withFrames = nodesRef.current.map((node) =>
                        node.id === scriptNode.id
                            ? {
                                  ...node,
                                  metadata: {
                                      ...node.metadata,
                                      storyboard: {
                                          ...node.metadata?.storyboard,
                                          rows: bindStoryboardKeyframes(node.metadata?.storyboard?.rows || rows, frameNodes, sourceVideo.id),
                                          visibleColumns: cinematicStoryboardColumns(),
                                          referenceNodeIds: sourceIds,
                                      },
                                  },
                              }
                            : node,
                    );
                    nodesRef.current = withFrames;
                    setNodes(withFrames);
                    message.success(`已创建视频脚本并自动抽取 ${frameNodes.length} 个关键帧，点击“生成视频”继续`);
                } else {
                    message.warning("视频脚本已创建，但关键帧抽取失败；请检查视频是否已保存或允许跨域读取");
                }
            } else {
                message.success(`已创建视频脚本：${rows.length} 个镜头`);
            }
        },
        [connectionsRef, extractVideoFrames, message, nodesRef, setConnections, setDialogNodeId, setNodes, setSelectedNodeIds],
    );

    const handleRetryNode = useCanvasGenerationRetry({
        projectId,
        domainProjectId: currentProject?.projectId,
        addedSkills,
        nodesRef,
        connectionsRef,
        setNodes,
        setRunningNodeId,
        startGenerationRequest,
        finishGenerationRequest,
        bindGenerationTask,
        applyGenerationTaskResult,
    });
    // “重新获取结果”：只接回节点已绑定的原任务（轮询中断或结果回写失败），不重新提交生成。
    const reloadCanvasNodeResource = useCallback(
        async (node: CanvasNodeData) => {
            if (!canvasNodeCanResyncTask(node.metadata, node.type)) return;
            await resyncGenerationTaskNode(node);
        },
        [resyncGenerationTaskNode],
    );
    const reconcileImageBatchRootNode = useCallback(
        (rootId: string) => {
            setNodes((current) => {
                const root = current.find((item) => item.id === rootId);
                if (!root) return current;
                const reconciled = reconcileImageBatchRoot(root, current);
                return current.map((item) => (item.id === root.id ? reconciled : item));
            });
        },
        [setNodes],
    );
    const retryImageBatchChildren = useCallback(
        (rootId: string, children: CanvasNodeData[]) => {
            const childIds = children.map((child) => child.id);
            setNodes((current) => markImageBatchRetrying(rootId, childIds, current));
            void Promise.allSettled(
                children.map(async (child) => {
                    await handleRetryNode(child);
                    setNodes((current) => current.map((item) => (item.id === child.id ? restoreUnsubmittedImageBatchChild(item, child) : item)));
                }),
            ).finally(() => reconcileImageBatchRootNode(rootId));
        },
        [handleRetryNode, reconcileImageBatchRootNode, setNodes],
    );

    const generateImageFromTextNode = useCallback(
        (node: CanvasNodeData) => {
            if (workspaceTeamId) {
                message.info("团队空间当前仅支持文本生成，图片和视频模型暂不可用");
                return;
            }
            const prompt = (node.metadata?.content || node.metadata?.prompt || "").trim();
            if (!prompt) {
                message.warning("文本节点为空，无法生图");
                return;
            }
            const sourceNode = nodesRef.current.find((item) => item.id === node.id);
            if (!sourceNode) return;
            const nodeSize = getNodeSpec(CanvasNodeType.Image);
            const imageNode = createCanvasNode(
                CanvasNodeType.Image,
                {
                    x: sourceNode.position.x + sourceNode.width + 96 + nodeSize.width / 2,
                    y: sourceNode.position.y + sourceNode.height / 2,
                },
                {
                    prompt: "@文本1",
                    composerContent: "@文本1",
                    model: effectiveConfig.imageModel || effectiveConfig.model,
                    size: effectiveConfig.size,
                    quality: effectiveConfig.quality,
                    transparentBackground: effectiveConfig.transparentBackground,
                    count: getGenerationCount(effectiveConfig.canvasImageCount || effectiveConfig.count),
                },
            );
            imageNode.title = "图片生成";
            const connection = { id: nanoid(), fromNodeId: sourceNode.id, toNodeId: imageNode.id };
            const nextNodes = nodesRef.current.map((item) => (item.id === sourceNode.id ? { ...item, metadata: { ...item.metadata, content: prompt, richText: undefined, prompt, status: NODE_STATUS_SUCCESS } } : item)).concat(imageNode);
            const nextConnections = [...connectionsRef.current, connection];
            nodesRef.current = nextNodes;
            connectionsRef.current = nextConnections;
            setNodes(nextNodes);
            setConnections(nextConnections);
            setSelectedNodeIds(new Set([imageNode.id]));
            setSelectedConnectionId(null);
            setDialogNodeId(imageNode.id);
        },
        [effectiveConfig, message],
    );

    const panelMentionReferencesCache = useMemo(() => new Map<string, CanvasResourceReference[]>(), [allCanvasResourceReferences, mentionReferencesByNodeId]);
    const getPanelMentionReferences = useCallback(
        (panelNodeId: string) => {
            const cached = panelMentionReferencesCache.get(panelNodeId);
            if (cached) return cached;
            const active = mentionReferencesByNodeId.get(panelNodeId) || EMPTY_RESOURCE_REFERENCES;
            const activeIds = new Set(active.map((item) => item.nodeId));
            const extras = allCanvasResourceReferences.filter((reference) => reference.nodeId !== panelNodeId && !activeIds.has(reference.nodeId));
            const combined = extras.length ? [...active, ...extras] : active;
            panelMentionReferencesCache.set(panelNodeId, combined);
            return combined;
        },
        [allCanvasResourceReferences, mentionReferencesByNodeId, panelMentionReferencesCache],
    );

    const renderCanvasNodePanel = useCallback(
        (panelNode: CanvasNodeData) => {
            if (panelNode.type === CanvasNodeType.Script || panelNode.type === CanvasNodeType.Drawing) return null;
            const supportsCanvasReference = [CanvasNodeType.Text, CanvasNodeType.Image, CanvasNodeType.Video, CanvasNodeType.Audio].some((type) => type === panelNode.type);
            const emptyRemakeImage = panelNode.metadata?.videoRemake
                ? connectionsRef.current
                      .filter((edge) => edge.toNodeId === panelNode.id)
                      .map((edge) => nodeById.get(edge.fromNodeId))
                      .find((node) => node?.type === CanvasNodeType.Image && !node.metadata?.content && !node.metadata?.storageKey && !node.metadata?.locked && node.metadata?.fileUpload !== "uploading")
                : undefined;
            return panelNode.type === CanvasNodeType.Config ? (
                <CanvasConfigComposer
                    nodeId={panelNode.id}
                    canvasId={projectId}
                    value={panelNode.metadata?.composerContent ?? panelNode.metadata?.prompt ?? ""}
                    inputs={configInputsById.get(panelNode.id) || []}
                    skillReferences={skillMentionReferences}
                    generationMode={panelNode.metadata?.generationMode}
                    metadata={panelNode.metadata}
                    workspaceMode={workspaceMode}
                    onChange={(composerContent) => handleConfigNodeChange(panelNode.id, { composerContent })}
                    onMetadataChange={(patch) => handleConfigNodeChange(panelNode.id, patch)}
                    onClose={() => setDialogNodeId(null)}
                />
            ) : (
                <CanvasNodePromptPanel
                    projectId={projectId}
                    node={panelNode}
                    isRunning={isCanvasNodeGenerating(panelNode, runningNodeId)}
                    pickingCanvasReference={referencePickTargetId === panelNode.id}
                    onToggleCanvasReference={
                        supportsCanvasReference
                            ? () => {
                                  if (referencePickTargetId === panelNode.id) {
                                      closeReferencePick();
                                      return;
                                  }
                                  cancelPendingConnectionCreate();
                                  setContextMenu(null);
                                  setHoveredNodeId(null);
                                  setReferencePickSession({ projectId, nodeId: panelNode.id });
                              }
                            : undefined
                    }
                    mentionReferences={getPanelMentionReferences(panelNode.id)}
                    onAddReference={async (nodeId, reference, isCurrent = () => true) => {
                        if (reference.active || reference.kind === "skill") return reference;
                        if (!isCurrent()) return undefined;
                        const scope = getActiveUserScope();
                        try {
                            let sourceId = reference.nodeId;
                            let preparedNode: CanvasNodeData | undefined;
                            if (reference.assetId) {
                                const target = nodesRef.current.find((node) => node.id === nodeId);
                                if (!target || target.metadata?.locked) return undefined;
                                sourceId = nodesRef.current.find((node) => node.id !== nodeId && node.metadata?.assetId === reference.assetId)?.id || "";
                                if (!sourceId) {
                                    const asset = useAssetStore.getState().assets.find((item) => item.id === reference.assetId);
                                    if (!asset) throw new Error("素材已不存在，请重新选择");
                                    const [payload] = await assetPickerSelectionToInsertPayloads([asset.id], [{ id: asset.id, title: asset.title, category: asset.category || "other", kindLabel: reference.kind, asset }]);
                                    if (scope !== getActiveUserScope() || !isCurrent() || !nodesRef.current.some((node) => node.id === nodeId && !node.metadata?.locked)) return undefined;
                                    preparedNode = await createAssetPayloadNode(payload, { x: target.position.x - 360, y: target.position.y + target.height / 2 });
                                    if (!isCurrent()) return undefined;
                                    sourceId = preparedNode.id;
                                }
                            }
                            if (scope !== getActiveUserScope() || !isCurrent() || !sourceId || sourceId === nodeId) return undefined;
                            // 导入与连接一次提交，连接校验失败时不遗留孤立素材节点。
                            const currentNodes = nodesRef.current;
                            const existingSource = reference.assetId ? currentNodes.find((node) => node.id !== nodeId && node.metadata?.assetId === reference.assetId) : undefined;
                            const nextNodes = preparedNode && !existingSource ? [...currentNodes, preparedNode] : currentNodes;
                            if (!isCurrent()) return undefined;
                            return commitCanvasReference(nodeId, existingSource?.id || sourceId, nextNodes);
                        } catch (cause) {
                            if (scope === getActiveUserScope()) message.warning(cause instanceof Error ? cause.message : "素材引用失败");
                            return undefined;
                        }
                    }}
                    onPromptChange={handleNodePromptChange}
                    onConfigChange={handleConfigNodeChange}
                    onGenerate={handleGenerateNode}
                    onRemoveReference={handleRemoveNodeReference}
                    onReorderReferences={handleReorderNodeReferences}
                    onReplaceReference={handleReplaceNodeReference}
                    onReplaceReferenceFiles={handleReplaceNodeReferenceFiles}
                    onUploadRemakeImage={emptyRemakeImage ? () => handleUploadRequest(emptyRemakeImage.id, undefined, { preserveSelection: true }) : undefined}
                    onClose={() => setDialogNodeId(null)}
                    onNodeMouseDown={handleNodeMouseDown}
                    workspaceMode={workspaceMode}
                    referenceImageSize={canvasReferenceImageDimensions(panelNode.id, nodesRef.current, connectionsRef.current)}
                    onImageSettingsOpenChange={(open) => {
                        setNodeImageSettingsOpen(open);
                    }}
                    onListGenerate={(nodeId, listPrompt) => {
                        void handleListGenerate({
                            sourceNodeId: nodeId,
                            prompt: listPrompt,
                            nodes: nodesRef.current,
                            connections: connectionsRef.current,
                            config: effectiveConfig,
                            projectId,
                            setNodes,
                            setConnections,
                            setRunningNodeId,
                            setDialogNodeId,
                            message,
                        });
                    }}
                />
            );
        },
        [
            cancelPendingConnectionCreate,
            closeReferencePick,
            commitCanvasReference,
            configInputsById,
            createAssetPayloadNode,
            effectiveConfig,
            handleConfigNodeChange,
            handleGenerateNode,
            handleNodePromptChange,
            handleRemoveNodeReference,
            handleReorderNodeReferences,
            handleReplaceNodeReference,
            handleReplaceNodeReferenceFiles,
            handleUploadRequest,
            getPanelMentionReferences,
            message,
            nodeById,
            projectId,
            referencePickTargetId,
            runningNodeId,
            setConnections,
            setDialogNodeId,
            setNodes,
            setRunningNodeId,
            skillMentionReferences,
            workspaceMode,
        ],
    );

    const hasBatchTable = useMemo(() => nodes.some((node) => node.type === CanvasNodeType.BatchTable), [nodes]);
    const batchTableConnections = hasBatchTable ? connections : EMPTY_CONNECTIONS;
    const mentionReferencesByNodeIdRef = useRef(mentionReferencesByNodeId);
    mentionReferencesByNodeIdRef.current = mentionReferencesByNodeId;
    const customContentTokenCacheRef = useRef(new Map<string, readonly unknown[]>());
    const customContentTokenById = useMemo(() => {
        const previsSceneById = currentProject?.previsScenes?.length ? new Map(currentProject.previsScenes.map((scene) => [scene.id, scene])) : null;
        let semanticNodeById: Map<string, CanvasNodeData> | null = null;
        const nextCache = new Map<string, readonly unknown[]>();
        const map = new Map<string, readonly unknown[]>();
        const sameTuple = (a: readonly unknown[] | undefined, b: readonly unknown[]) => Boolean(a && a.length === b.length && a.every((item, index) => item === b[index]));
        for (const node of semanticNodes) {
            if (!canvasNodeUsesCustomContent(node)) continue;
            let rawTuple: readonly unknown[] | undefined;
            if (node.type === CanvasNodeType.Config && !node.metadata?.previsSceneId && node.metadata?.workflowKind !== "character" && node.metadata?.workflowKind !== "styleboard" && node.metadata?.workflowKind !== "story_input") {
                rawTuple = [configInputsById.get(node.id), isCanvasNodeGenerating(node, runningNodeId), workspaceMode];
            } else if (node.type === CanvasNodeType.Script) {
                rawTuple = [storyboardPipelineByNodeId.get(node.id), workspaceMode];
            } else if (node.type === CanvasNodeType.BatchTable) {
                semanticNodeById ??= new Map(semanticNodes.map((item) => [item.id, item]));
                const batchTuple: unknown[] = [batchTableConnections, theme, visibleGenerationBatch(node)];
                const referencedIds = new Set<string>();
                for (const connection of batchTableConnections) {
                    if (connection.toNodeId === node.id && connection.relation !== "batch-output") {
                        referencedIds.add(connection.fromNodeId);
                    }
                }
                for (const row of node.metadata?.batchTable?.rows || []) {
                    for (const inputId of row.inputNodeIds) {
                        if (inputId) referencedIds.add(inputId);
                    }
                    if (row.textNodeIds) {
                        for (const textId of row.textNodeIds) {
                            if (textId) referencedIds.add(textId);
                        }
                    }
                    if (row.outputNodeId) referencedIds.add(row.outputNodeId);
                }
                for (const referencedId of referencedIds) {
                    batchTuple.push(referencedId, semanticNodeById.get(referencedId));
                }
                rawTuple = batchTuple;
            } else if (node.metadata?.previsSceneId) {
                rawTuple = [previsSceneById?.get(node.metadata.previsSceneId) || null, workspaceMode];
            }
            if (!rawTuple) continue;
            const cached = customContentTokenCacheRef.current.get(node.id);
            const stable = sameTuple(cached, rawTuple) ? cached! : rawTuple;
            nextCache.set(node.id, stable);
            map.set(node.id, stable);
        }
        customContentTokenCacheRef.current = nextCache;
        return map;
    }, [batchTableConnections, configInputsById, currentProject?.previsScenes, runningNodeId, semanticNodes, storyboardPipelineByNodeId, theme, workspaceMode]);
    const renderCanvasNodeContentImplRef = useRef<(contentNode: CanvasNodeData) => ReactNode>(() => null);
    renderCanvasNodeContentImplRef.current = (contentNode: CanvasNodeData) => {
        if (contentNode.metadata?.workflowKind === "character" && (contentNode.metadata.characterAssetId || contentNode.metadata.officialAssetId)) {
            return <CanvasCharacterReferenceNodeContent node={contentNode} />;
        }
        if (contentNode.metadata?.workflowKind === "styleboard" && !contentNode.metadata.content) {
            return <CanvasStylePlaceholderNodeContent onChoose={() => setStylePickerOpen(true)} />;
        }
        if (contentNode.metadata?.workflowKind === "story_input") {
            return <CanvasStoryInputNodeContent node={contentNode} onEdit={() => openStoryInput(contentNode.id)} />;
        }
        if (contentNode.type === CanvasNodeType.Cut) {
            return <CanvasCutNode storageKey={canvasCutKey(canvasStorageScope, projectId, contentNode.id)} onOpen={() => setCutNodeId(contentNode.id)} />;
        }
        if (contentNode.type === CanvasNodeType.BatchTable) {
            return (
                <Suspense fallback={<div className="flex h-full w-full items-center justify-center text-xs text-muted-foreground">正在加载批量表…</div>}>
                    <CanvasBatchTableNodeContent
                        node={contentNode}
                        nodes={nodesRef.current}
                        connections={batchTableConnections}
                        batch={visibleGenerationBatch(contentNode)}
                        theme={theme}
                        onPatchTable={(patch) => patchBatchTable(contentNode.id, patch)}
                        onAddRow={(afterRowId) => addBatchRow(contentNode.id, afterRowId)}
                        onRemoveRow={(rowId) => removeBatchRow(contentNode.id, rowId)}
                        onUpdateRow={(rowId, patch) => updateBatchRow(contentNode.id, rowId, patch)}
                        onFillRows={() => void batchReferences.fillColumns(contentNode.id)}
                        onGenerate={(rowIds) => void generateBatchRows(contentNode.id, rowIds)}
                        onCreateStoryboard={() => createStoryboardFromBatchTable(contentNode.id)}
                        onRetryItem={(batchId, itemId) => retryFailedBatchItems(contentNode.id, batchId, itemId)}
                        onAddReferenceColumn={() => addBatchReferenceColumn(contentNode.id)}
                        onRemoveReferenceColumn={() => removeBatchReferenceColumn(contentNode.id)}
                        onFocusOutput={(nodeId) => focusCanvasImageNode(nodeId)}
                        onReorderReferenceColumns={(fromColumnId, toColumnId) => reorderBatchReferenceColumns(contentNode.id, fromColumnId, toColumnId)}
                        readOnly={Boolean(contentNode.metadata?.locked)}
                        onPickReference={(rowId, columnIndex) => batchReferences.pick(contentNode.id, rowId, columnIndex)}
                        onRemoveReference={(rowId, columnIndex) => batchReferences.remove(contentNode.id, rowId, columnIndex)}
                        onScrollChange={(scroll) => interactionChannel.setBatchScroll(contentNode.id, scroll)}
                        onMoveReferenceCell={(sourceRowId, sourceColumnIndex, targetRowId, targetColumnIndex) => void batchReferences.move(contentNode.id, sourceRowId, sourceColumnIndex, targetRowId, targetColumnIndex)}
                        onUploadReference={(rowId, columnIndex, file) => {
                            batchReferences.upload(contentNode.id, rowId, columnIndex, file);
                        }}
                        onConnectStart={(event, handleId) => handleConnectStart(event, contentNode.id, "target", handleId)}
                        onConnectDrop={(event, handleId) => handleConnectDrop(event, contentNode.id, handleId)}
                    />
                </Suspense>
            );
        }
        if (contentNode.type === CanvasNodeType.Script) {
            const pipeline = storyboardPipelineByNodeId.get(contentNode.id) || deriveStoryboardPipelineProgress(contentNode, nodesRef.current, connectionsRef.current);
            return (
                <Suspense fallback={<div className="flex h-full w-full items-center justify-center text-xs text-muted-foreground">正在加载分镜剧本…</div>}>
                    <CanvasScriptNodeContent
                        node={contentNode}
                        nodes={nodesRef.current}
                        batch={visibleGenerationBatch(contentNode)}
                        pipeline={pipeline}
                        mentionReferences={mentionReferencesByNodeIdRef.current.get(contentNode.id) || EMPTY_RESOURCE_REFERENCES}
                        onOpen={() => setScriptEditorNodeId(contentNode.id)}
                        onCreateImageNodes={() => createScriptImageNodes(contentNode.id)}
                        onCreateVideoNodes={() => createScriptVideoNodes(contentNode.id)}
                        onGenerateImages={(rowIds) => void generateScriptImages(contentNode.id, rowIds)}
                        onGenerateVideos={(rowIds) => (contentNode.metadata?.storyboardVideoInputMode === "keyframe" ? void generateScriptVideos(contentNode.id, rowIds) : void createAndGenerateScriptVideos(contentNode.id, rowIds))}
                        onVideoInputModeChange={(storyboardVideoInputMode) => handleConfigNodeChange(contentNode.id, { storyboardVideoInputMode })}
                        onCreateActionBoards={() => void createScriptActionBoards(contentNode.id)}
                        onRetryBatch={(batchId) => retryFailedBatchItems(contentNode.id, batchId)}
                        onRetryBatchItem={(batchId, itemId) => retryFailedBatchItems(contentNode.id, batchId, itemId)}
                        onStopBatch={(batchId) => stopRemainingBatchItems(contentNode.id, batchId)}
                        onAddRow={() => addScriptRow(contentNode.id)}
                        onRemoveRow={(rowId) => removeScriptRow(contentNode.id, rowId)}
                        onUpdateRow={(rowId, patch) => updateScriptRow(contentNode.id, rowId, patch)}
                        onEditAssets={(rowId) => setStoryboardAssetTarget({ nodeId: contentNode.id, rowId })}
                        onPromptChange={(composerContent) => handleConfigNodeChange(contentNode.id, { composerContent })}
                        onGenerateScript={(prompt) => void generateScriptRows(contentNode.id, prompt)}
                        onModelChange={(model) => handleConfigNodeChange(contentNode.id, { model })}
                        onShotDurationChange={(duration: StoryboardShotDuration) => handleConfigNodeChange(contentNode.id, { storyboardShotDuration: duration })}
                        onShotCountChange={(count: StoryboardShotCount) => handleConfigNodeChange(contentNode.id, { storyboardShotCount: count })}
                        workspaceMode={workspaceMode}
                        onComposerHeightChange={(height) => {
                            if (contentNode.metadata?.storyboardComposerHeight === height) return;
                            handleConfigNodeChange(contentNode.id, { storyboardComposerHeight: height });
                            const minHeight = storyboardMinNodeHeight(height);
                            if (contentNode.height < minHeight) handleNodeResize(contentNode.id, contentNode.width, minHeight);
                        }}
                        onConnectStart={(event, rowId, handleType) => handleConnectStart(event, contentNode.id, handleType, rowId === "context" ? "storyboard:context" : `row:${rowId}`)}
                        onScrollTopChange={(scrollTop) => {
                            const hasRowConnection = connectionsRef.current.some(
                                (connection) => (connection.fromNodeId === contentNode.id && connection.fromHandleId?.startsWith("row:")) || (connection.toNodeId === contentNode.id && connection.toHandleId?.startsWith("row:")),
                            );
                            if (!hasRowConnection) return;
                            interactionChannel.setScriptScrollTop(contentNode.id, scrollTop);
                        }}
                    />
                </Suspense>
            );
        }
        if (contentNode.metadata?.previsSceneId) {
            return (
                <Suspense fallback={<div className="flex h-full w-full items-center justify-center text-xs text-muted-foreground">正在加载预演视图…</div>}>
                    <LazyCanvasPrevisNodePanel
                        node={contentNode}
                        scene={currentProject?.previsScenes?.find((scene) => scene.id === contentNode.metadata?.previsSceneId) || null}
                        readNodeContent={(nodeId) => {
                            const previewNode = nodeId ? nodesRef.current.find((item) => item.id === nodeId) : undefined;
                            return previewNode ? { content: previewNode.metadata?.content, storageKey: previewNode.metadata?.storageKey } : undefined;
                        }}
                        professional={workspaceMode === "professional"}
                        onOpen={() => openPrevisWorkbench(contentNode.id)}
                    />
                </Suspense>
            );
        }
        return (
            <Suspense fallback={<div className="p-3 text-xs text-muted-foreground">正在加载配置…</div>}>
                <LazyCanvasConfigNodePanel
                    node={contentNode}
                    isRunning={isCanvasNodeGenerating(contentNode, runningNodeId)}
                    inputSummary={getInputSummary(configInputsById.get(contentNode.id) || [])}
                    onConfigChange={handleConfigNodeChange}
                    onComposerToggle={() => setDialogNodeId((current) => (current === contentNode.id ? null : contentNode.id))}
                    onGenerate={(nodeId) => {
                        const target = nodesRef.current.find((item) => item.id === nodeId);
                        void handleGenerateNode(nodeId, target?.metadata?.generationMode || "image", target?.metadata?.composerContent ?? target?.metadata?.prompt ?? "");
                    }}
                    workspaceMode={workspaceMode}
                />
            </Suspense>
        );
    };
    const renderCanvasNodeContent = useCallback((contentNode: CanvasNodeData) => renderCanvasNodeContentImplRef.current(contentNode), []);

    // 世界层是 memo 组件；连线回调保持稳定，悬停等页面状态变化时不必重排整层节点和连线。
    const handleConnectionSelect = useCallback((connectionId: string) => {
        setSelectedConnectionId(connectionId);
        setSelectedNodeIds(new Set());
        setContextMenu(null);
    }, []);
    const handleConnectionContextMenu = useCallback(
        (event: ReactMouseEvent<SVGPathElement>, connectionId: string) => {
            setSelectedConnectionId(connectionId);
            setSelectedNodeIds(new Set());
            closeConnectionCreateMenu();
            setContextMenu({ type: "connection", x: event.clientX, y: event.clientY, connectionId });
        },
        [closeConnectionCreateMenu],
    );
    const handleCanvasNodeHoverStart = useCallback(
        (nodeId: string) => {
            if (nodeDraggingRef.current || referencePickTargetId) return;
            // 默认连线常驻显示时无需触发根组件 hover 重渲染；仅隐藏连线模式下按悬停显示关联线。
            if (hideNodeConnectionsRef.current) setHoveredNodeId(nodeId);
        },
        [referencePickTargetId],
    );
    const handleCanvasNodeHoverEnd = useCallback((nodeId: string) => {
        if (hideNodeConnectionsRef.current) setHoveredNodeId((current) => (current === nodeId ? null : current));
    }, []);
    const retryCanvasNode = useCallback(
        (node: CanvasNodeData) => {
            if (node.metadata?.imageLayerWorkflow && !node.metadata.experimentalLayerPlan && !node.metadata.layerDecomposition) {
                const source = nodesRef.current.find((item) => item.id === node.metadata!.imageLayerWorkflow!.sourceNodeId);
                if (source?.metadata?.content) setLayerDecompositionNodeId(source.id);
                else message.error("拆层源图片已不存在，请重新选择图片");
                return;
            }
            if (node.type === CanvasNodeType.Script) {
                const prompt = (node.metadata?.composerContent || node.metadata?.prompt || "").trim();
                if (!prompt) {
                    message.warning("分镜脚本缺少剧情内容，无法重试");
                    return;
                }
                void generateScriptRows(node.id, prompt);
                return;
            }
            if (node.metadata?.experimentalLayerPlan || node.metadata?.layerExtraction) {
                void handleRetryNode(node);
                return;
            }
            if (node.type === CanvasNodeType.Image && node.metadata?.isBatchRoot) {
                const failedChildren = failedImageBatchChildren(node, nodesRef.current);
                if (!failedChildren.length) {
                    message.info("当前批次没有需要重试的失败图片");
                    return;
                }
                message.info(`正在重试 ${failedChildren.length} 个失败图片`);
                retryImageBatchChildren(node.id, failedChildren);
                return;
            }
            if (node.type === CanvasNodeType.Image && node.metadata?.batchRootId) {
                retryImageBatchChildren(node.metadata.batchRootId, [node]);
                return;
            }
            void handleRetryNode(node);
        },
        [generateScriptRows, handleRetryNode, message, nodesRef, retryImageBatchChildren, setLayerDecompositionNodeId],
    );
    const openCanvasNodeTaskDetails = useCallback(
        (node: CanvasNodeData) => {
            void openNodeTaskDetails(node);
        },
        [openNodeTaskDetails],
    );
    const viewCanvasNodeImage = useCallback((node: CanvasNodeData) => setPreviewNodeId(node.id), []);
    const editCanvasPrevis = useCallback((node: CanvasNodeData) => openPrevisWorkbench(node.id), [openPrevisWorkbench]);
    const storyboardAssetNode = nodes.find((node) => node.id === storyboardAssetTarget?.nodeId);
    const storyboardAssetRow = storyboardAssetNode?.metadata?.storyboard?.rows.find((row) => row.id === storyboardAssetTarget?.rowId);
    const storyboardAssetBindings =
        storyboardAssetNode && storyboardAssetRow
            ? normalizeStoryboardAssetBindings([
                  ...(storyboardAssetRow.assetBindings || []),
                  ...storyboardRowReferenceNodeIds(storyboardAssetNode, storyboardAssetRow, nodes, connections, false)
                      .filter((id) => !storyboardAssetNode.metadata?.storyboard?.referenceNodeIds.includes(id))
                      .flatMap((id) => {
                          const node = nodes.find((item) => item.id === id);
                          const binding = node && bindingForConnectedNode(node);
                          return binding ? [binding] : [];
                      }),
              ])
            : [];
    const freeformCreateCommands = useCanvasCreateCommands({
        workspaceMode,
        isProjectLinked: Boolean(shortDramaEnabled && currentProject?.projectId),
        handlers: {
            onAddText: () => createNode(CanvasNodeType.Text),
            onAddImage: () => createNode(CanvasNodeType.Image),
            onAddVideo: () => createNode(CanvasNodeType.Video),
            onAddAudio: () => createNode(CanvasNodeType.Audio),
            onAddScript: () => createNode(CanvasNodeType.Script),
            onAddFrame: () => createNode(CanvasNodeType.Frame),
            onAddFolder: createFolder,
            onAddDrawing: () => createNode(CanvasNodeType.Drawing),
            onAddWorkflow: () => createNode(CanvasNodeType.Config),
            onAddExtensionNode: (type) => createNode(type),
            onChooseStyle: () => setStylePickerOpen(true),
            onOpenPrevis: () => createPrevisShot("empty"),
            onUpload: () => handleUploadRequest(),
            onOpenMyAssets: () => openAssetsAtPosition(),
            onOpenProjectCharacters: workspaceTeamId ? undefined : () => openCharacterLibrary(),
            onOpenPoseLibrary: () => openPoseLibrary(),
        },
    });
    const emptyStateKind = resolveCanvasEmptyStateKind({
        nodeCount: nodes.length,
        shortDramaEnabled,
        isProjectLinked: Boolean(currentProject?.projectId),
        starterMode: currentProject?.starterMode,
    });
    // 短剧精修画布：左侧换成短剧侧栏，不再显示通用工作区轨道（主页/节点/素材库/任务/历史），底部工具条收紧。
    // 关联的不是短剧（404）时 loadFailed 为真，回到普通画布。
    const dramaCanvas = Boolean(drama.dramaId) && !drama.loadFailed;
    const dramaFirstEpisode = drama.summary?.episodes.find((episode) => episode.stats.segments > 0);
    const emptyCanvasState =
        emptyStateKind === "freeform" ? (
            <CanvasFreeformEmptyState commands={freeformCreateCommands} />
        ) : emptyStateKind === "linked" && drama.summary ? (
            <CanvasDramaEmptyState
                dramaName={drama.summary.project.name}
                studioPath={`/projects/${encodeURIComponent(drama.summary.project.id)}`}
                episodeLabel={dramaFirstEpisode ? `第 ${dramaFirstEpisode.number} 集` : undefined}
                onProjectEpisode={dramaFirstEpisode ? () => void drama.projectEpisode(dramaFirstEpisode.id) : undefined}
                onAddText={() => createNode(CanvasNodeType.Text)}
            />
        ) : emptyStateKind === "linked" && drama.dramaId && !drama.loadFailed ? null : emptyStateKind === "linked" ? (
            <CanvasLinkedProjectEmptyState
                projectName={linkedProjectQuery.data?.project.name || currentProject?.title || "项目画布"}
                hasChapter={Boolean(linkedProjectQuery.data?.units.length)}
                onAddFirstChapter={() => {
                    const first = linkedProjectQuery.data?.units.slice().sort((left, right) => left.position - right.position)[0];
                    if (first) void handleProjectChapterInsert({ id: first.id, projectId: linkedProjectId, title: first.title, position: first.position });
                }}
                onOpenAssets={() => openProjectAssets()}
                onAddText={() => createNode(CanvasNodeType.Text)}
            />
        ) : emptyStateKind === "guided" ? (
            <CanvasShortDramaEmptyState
                onCreatePipeline={createShortDramaPipeline}
                onStartFreeform={() => updateProject(projectId, { starterMode: "freeform" })}
                onAddText={() => createNode(CanvasNodeType.Text)}
                onAddScript={() => createNode(CanvasNodeType.Script)}
            />
        ) : null;
    // Agent 面板体量很大且已 memo：传入稳定引用，避免画布每次提交视口/拖拽都带着它整棵重渲染。
    const agentSelectedNodeIds = useMemo(() => Array.from(selectedNodeIds), [selectedNodeIds]);
    const agentFocusNodeRef = useRef<(nodeId: string) => void>(() => {});
    agentFocusNodeRef.current = (nodeId: string) => {
        const currentNodes = nodesRef.current;
        const target = currentNodes.find((node) => node.id === nodeId);
        if (!target) {
            message.info("该节点已删除或尚未同步到画布");
            return;
        }
        const parent = target.parentId ? currentNodes.find((node) => node.id === target.parentId) : null;
        if (parent?.metadata?.frame?.collapsed) toggleFrameCollapsed(parent.id);
        const batchRootId = target.metadata?.batchRootId;
        const batchRoot = batchRootId ? currentNodes.find((node) => node.id === batchRootId) : null;
        if (batchRoot && isHiddenBatchChild(target, currentNodes) && !batchRoot.metadata?.imageBatchExpanded) toggleBatchExpanded(batchRoot.id);
        focusCanvasNode(nodeId);
    };
    const handleAgentFocusNode = useCallback((nodeId: string) => agentFocusNodeRef.current(nodeId), []);
    const changeCanvasView = useCallback(
        (view: CanvasProjectView) => {
            setSearchParams(
                (current) => {
                    const next = new URLSearchParams(current);
                    if (view === "assets") next.set("view", "assets");
                    else next.delete("view");
                    return next;
                },
                { replace: true },
            );
            if (view !== "assets") return;
            // 资产视图覆盖画布，节点浮层和菜单不能悬在它上面。
            setContextMenu(null);
            setDialogNodeId(null);
            setHoveredNodeId(null);
        },
        [setDialogNodeId, setSearchParams],
    );
    const locateAssetNode = useCallback(
        (nodeId: string) => {
            changeCanvasView("canvas");
            const selection = new Set([nodeId]);
            selectedNodeIdsRef.current = selection;
            setSelectedNodeIds(selection);
            setSelectedConnectionId(null);
            agentFocusNodeRef.current(nodeId);
        },
        [changeCanvasView],
    );
    const editAssetNode = useCallback(
        (nodeId: string) => {
            locateAssetNode(nodeId);
            setDialogNodeId(nodeId);
        },
        [locateAssetNode],
    );
    // 短剧投送或定位后：切回画布视图，选中这些节点并把视口移过去。
    dramaFocusRef.current = (nodeIds: string[]) => {
        const byId = new Map(nodesRef.current.map((node) => [node.id, node]));
        const ids = nodeIds.filter((id) => byId.has(id));
        if (!ids.length) return;
        for (const parentId of new Set(ids.map((id) => byId.get(id)?.parentId))) {
            if (parentId && byId.get(parentId)?.metadata?.frame?.collapsed) toggleFrameCollapsed(parentId);
        }
        if (canvasView === "assets") changeCanvasView("canvas");
        const selection = new Set(ids);
        selectedNodeIdsRef.current = selection;
        setSelectedNodeIds(selection);
        setSelectedConnectionId(null);
        setContextMenu(null);
        fitCanvasSelection();
    };
    const createDramaFromStoryboard = useCallback(
        (node: CanvasNodeData) => {
            const source = canvasStoryboardToDramaSource(node);
            if (!source) {
                message.warning("分镜脚本里还没有可转录的镜头");
                return;
            }
            // 未关联项目的画布在作品创建后关联到新短剧，成为它的精修画布；已关联的画布保持原关联。
            navigate("/projects/new", { state: { prefill: { name: node.title || currentProject?.title || "画布分镜", sourceFormat: "storyboard", text: source.text, canvasId: currentProject?.projectId ? undefined : projectId } } });
        },
        [currentProject?.projectId, currentProject?.title, message, navigate, projectId],
    );
    const renameAssetNodes = useCallback(
        (updates: Array<{ nodeId: string; title: string }>) => {
            updates.forEach(({ nodeId, title }) => handleNodeTitleChange(nodeId, title));
        },
        [handleNodeTitleChange],
    );
    const promoteAssetVersion = useCallback(
        (version: CanvasAssetVersion) => {
            const node = nodesRef.current.find((item) => item.id === version.nodeId);
            if (!node) {
                message.info("该节点已删除或尚未同步到画布");
                return;
            }
            if (version.source === "batch") {
                setBatchPrimary(node);
                message.success(`已将${version.label}设为主图`);
                return;
            }
            if (version.mediaVersionId && !adoptNodeMediaVersion(node.id, version.mediaVersionId)) return;
            // 跨节点版本组里，节点内历史版本成为主版本时，承载节点也要成为组内主版本。
            if (node.metadata?.versionOfNodeId && !node.metadata.versionPrimary) setPrimaryVersion(node.id);
        },
        [adoptNodeMediaVersion, message, nodesRef, setBatchPrimary, setPrimaryVersion],
    );
    // Agent 输入框的附件放到画布中心附近（按 3 列网格排开），不改选区、不弹全局进度；上传状态写在节点上。
    const insertAgentFiles = useCallback(
        (files: File[], onError?: (nodeId: string, details: string) => void) => {
            const center = getCanvasCenter();
            const columns = Math.min(files.length, 3);
            return files.map((file, index) => {
                const nodeId = `upload-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
                const position = { x: center.x + ((index % 3) - (columns - 1) / 2) * 380, y: center.y + Math.floor(index / 3) * 300 };
                void createFileNode(file, position, undefined, { quiet: { nodeId, onError: onError ? (details) => onError(nodeId, details) : undefined } });
                return nodeId;
            });
        },
        [createFileNode, getCanvasCenter],
    );
    const insertAgentText = useCallback(
        (text: string, title: string) => {
            const node = { ...createCanvasNode(CanvasNodeType.Text, getCanvasCenter(), { content: text, prompt: text, status: "success" }), title };
            setNodes((current) => [...current, node]);
            return node.id;
        },
        [getCanvasCenter, setNodes],
    );
    const insertAgentMarkdown = useCallback(
        (markdown: string, title: string) => {
            const node = { ...createCanvasNode(CanvasNodeType.Text, getCanvasCenter(), { content: markdown, textFormat: "markdown", status: "success" }), title, width: 420, height: 360 };
            setNodes((current) => [...current, node]);
            return node.id;
        },
        [getCanvasCenter, setNodes],
    );
    const insertAgentAssets = useCallback(
        async (payloads: InsertAssetPayload[]): Promise<AgentInsertedNode[]> =>
            (await handleAssetsInsert(payloads)).map((node) => ({
                nodeId: node.id,
                title: node.title || "素材",
                kind: node.type === CanvasNodeType.Image ? "image" : node.type === CanvasNodeType.Video ? "video" : node.type === CanvasNodeType.Audio ? "audio" : "text",
                previewUrl: node.type === CanvasNodeType.Image ? node.metadata?.content : undefined,
            })),
        [handleAssetsInsert],
    );
    const insertAgentImageAsset = useCallback(
        async (assetId: string) => {
            const asset = useAssetStore.getState().assets.find((item): item is ImageAsset => item.kind === "image" && item.id === assetId);
            if (!asset) return null;
            return createImageAssetNode(asset, undefined, { quiet: true });
        },
        [createImageAssetNode],
    );
    // 只删除没有连线的节点：用户已经把它接到别的节点上，说明它不再只是这条消息的附件。
    const discardAgentNodes = useCallback(
        (nodeIds: string[]) => {
            const linked = new Set(connectionsRef.current.flatMap((connection) => [connection.fromNodeId, connection.toNodeId]));
            const removable = nodeIds.filter((id) => !linked.has(id) && nodesRef.current.some((node) => node.id === id));
            if (removable.length) deleteNodes(new Set(removable));
        },
        [deleteNodes, nodesRef],
    );
    // 草稿也需要绑定 Agent 的发送目标，服务端确认的画布版本从 1 开始。
    const publishAgentCanvas = useGlobalAgentStore((state) => state.setCanvas);
    const hasCloudRevision = (currentProject?.revision ?? 0) > 0;
    const lastPublishedAgentCanvasRef = useRef<{
        canvasId: string;
        hasCloudRevision: boolean;
        domainProjectId?: string;
        canvasNodes: typeof semanticNodes;
        runningNodeId: typeof runningNodeId;
        selectedNodeIds: typeof agentSelectedNodeIds;
        references: typeof agentMentionReferences;
        prefillRequest: typeof agentPrefillRequest;
        onFocusNode: typeof handleAgentFocusNode;
        insertAgentFiles: typeof insertAgentFiles;
        insertAgentText: typeof insertAgentText;
        insertAgentMarkdown: typeof insertAgentMarkdown;
        insertAgentAssets: typeof insertAgentAssets;
        insertAgentImageAsset: typeof insertAgentImageAsset;
        discardAgentNodes: typeof discardAgentNodes;
    } | null>(null);
    useEffect(() => {
        if (!projectLoaded || !projectId) return;
        const next = {
            canvasId: projectId,
            hasCloudRevision,
            domainProjectId: currentProject?.projectId,
            canvasNodes: semanticNodes,
            runningNodeId,
            selectedNodeIds: agentSelectedNodeIds,
            references: agentMentionReferences,
            prefillRequest: agentPrefillRequest,
            onFocusNode: handleAgentFocusNode,
            insertAgentFiles,
            insertAgentText,
            insertAgentMarkdown,
            insertAgentAssets,
            insertAgentImageAsset,
            discardAgentNodes,
        };
        const prev = lastPublishedAgentCanvasRef.current;
        if (
            prev &&
            prev.canvasId === next.canvasId &&
            prev.hasCloudRevision === next.hasCloudRevision &&
            prev.domainProjectId === next.domainProjectId &&
            prev.canvasNodes === next.canvasNodes &&
            prev.runningNodeId === next.runningNodeId &&
            prev.selectedNodeIds.length === next.selectedNodeIds.length &&
            prev.selectedNodeIds.every((id, i) => id === next.selectedNodeIds[i]) &&
            prev.references === next.references &&
            prev.prefillRequest === next.prefillRequest &&
            prev.onFocusNode === next.onFocusNode &&
            prev.insertAgentFiles === next.insertAgentFiles &&
            prev.insertAgentText === next.insertAgentText &&
            prev.insertAgentMarkdown === next.insertAgentMarkdown &&
            prev.insertAgentAssets === next.insertAgentAssets &&
            prev.insertAgentImageAsset === next.insertAgentImageAsset &&
            prev.discardAgentNodes === next.discardAgentNodes
        ) {
            return;
        }
        lastPublishedAgentCanvasRef.current = next;
        publishAgentCanvas({ ...next, nodeCount: semanticNodes.length });
    }, [
        projectLoaded,
        projectId,
        hasCloudRevision,
        currentProject?.projectId,
        semanticNodes,
        runningNodeId,
        agentSelectedNodeIds,
        agentMentionReferences,
        agentPrefillRequest,
        handleAgentFocusNode,
        publishAgentCanvas,
        insertAgentFiles,
        insertAgentText,
        insertAgentMarkdown,
        insertAgentAssets,
        insertAgentImageAsset,
        discardAgentNodes,
    ]);
    // 离开画布（卸载或切换到另一个画布）时撤回上下文：之后的对话轮次不再绑定这个画布。
    useEffect(() => {
        return () => {
            lastPublishedAgentCanvasRef.current = null;
            const current = useGlobalAgentStore.getState().canvas;
            if (current?.canvasId === projectId) useGlobalAgentStore.getState().setCanvas(null);
        };
    }, [projectId]);
    const renderViewport = useCallback<Parameters<typeof CanvasGestureRenderWindow>[0]["children"]>(
        (gestureNodes, visibleDisplayConnections) => (
            <CanvasViewport
                interactive={!fullscreenOpen}
                containerRef={containerRef}
                viewport={viewport}
                appearance={canvasAppearance}
                backgroundMode={backgroundMode}
                dotSpacing={dotSpacing}
                zoomProfile={zoomProfile}
                referencePicking={Boolean(referencePickTargetId)}
                graphicsLayer={
                    <CanvasLeaferGraphicsLayer
                        containerRef={containerRef}
                        viewport={viewport}
                        theme={theme}
                        displayConnections={visibleDisplayConnections}
                        interactionChannel={interactionChannel}
                        connectingParams={connectingParams}
                        batchConnectionPreview={batchConnectionPreview}
                        getMouseWorld={getMouseWorld}
                        subscribeMouseWorld={subscribeMouseWorld}
                        nodeById={nodeById}
                        selectionBox={selectionBox}
                        selectedNodeBounds={selectedNodeBounds}
                    />
                }
                onViewportChange={handleViewportChange}
                onViewportPreviewChange={handleViewportPreviewChange}
                onCanvasMouseDown={handleCanvasMouseDown}
                boxSelectEnabled={!referencePickTargetId && canvasTool === "box-select"}
                onCanvasDoubleClick={handleCanvasDoubleClick}
                onCanvasDeselect={referencePickTargetId ? undefined : deselectCanvas}
                onContextMenu={handleCanvasContextMenu}
                onDrop={handleDrop}
                onFileDragEnter={handleFileDragEnter}
                onFileDragLeave={handleFileDragLeave}
                onFileDragOver={handleFileDragOver}
            >
                <CanvasNodeActionContext.Provider value={canvasNodeActions}>
                    <CanvasNodeGraphContext.Provider value={nodeGraphContext}>
                        <CanvasProjectWorldLayers
                            containerRef={containerRef}
                            connectionApproach={connectionApproach}
                            connectingNodeId={connectingParams?.nodeId ?? null}
                            isConnecting={Boolean(connectingParams || batchConnectionPreview)}
                            projectId={projectId}
                            viewportScale={viewport.k}
                            connectionLayerBounds={connectionLayerBounds}
                            displayConnections={visibleDisplayConnections}
                            selectedConnectionId={selectedConnectionId}
                            selectedConnectionIds={selectedConnectionIds}
                            relatedConnectionIds={relatedHighlight.connectionIds}
                            interactionChannel={interactionChannel}
                            connectionTargetNodeId={connectionTargetNodeId}
                            nodeById={nodeById}
                            candidateNodes={candidateNodes}
                            gestureNodes={gestureNodes}
                            immediateRenderNodeIds={immediateRenderNodeIds}
                            renderViewBounds={renderViewBounds}
                            nodeRank={nodeRank}
                            priorityIds={priorityIds}
                            nodeRenderLODById={nodeRenderLODById}
                            nodeStackOrder={nodeStackOrder}
                            frameChildrenById={frameChildrenById}
                            linkedFolderPreviewNodesById={linkedFolderPreviewNodesById}
                            dragPreview={dragPreview}
                            selectedNodeIds={selectedNodeIds}
                            frameDropTargetId={frameDropTargetId}
                            relatedNodeIds={relatedHighlight.nodeIds}
                            activeNodeId={activeNodeId}
                            selectionBox={selectionBox}
                            batchChildCountById={batchChildCountById}
                            collapsingBatchIds={collapsingBatchIds}
                            openingBatchIds={openingBatchIds}
                            batchMotionById={batchMotionById}
                            showImageInfo={showImageInfo}
                            resourceReferenceByNodeId={resourceReferenceByNodeId}
                            referencePickStates={referencePickStates}
                            onPickReference={referencePickTargetId ? pickCanvasReference : undefined}
                            mentionReferencesByNodeId={mentionReferencesByNodeId}
                            mediaEffectsDisabledNodeId={emotionNodeId}
                            selectedNodeBounds={batchConnectionBounds}
                            batchSourceNodeIds={batchSourceNodeIds}
                            batchConnectionPreview={batchConnectionPreview}
                            isNodeDragging={isNodeDragging}
                            selectionBoundsElementRef={selectionBoundsElementRef}
                            renderCanvasNodeContent={renderCanvasNodeContent}
                            customContentTokenById={customContentTokenById}
                            onConnectionSelect={handleConnectionSelect}
                            onConnectionCut={deleteConnection}
                            onConnectionContextMenu={handleConnectionContextMenu}
                            onNodeMouseDown={handleNodeMouseDown}
                            onNodeHoverStart={handleCanvasNodeHoverStart}
                            onNodeHoverEnd={handleCanvasNodeHoverEnd}
                            onConnectStart={handleConnectStart}
                            onNodeResize={handleNodeResize}
                            onNodeResizeStart={pauseHistory}
                            onNodeResizeEnd={handleNodeResizeEnd}
                            onToggleFrame={handleFrameToggle}
                            onFolderStyleChange={handleFolderStyleChange}
                            onFolderThemeChange={handleFolderThemeChange}
                            onNodeTitleChange={handleNodeTitleChange}
                            onNodeContextMenu={handleNodeContextMenu}
                            onNodeContentChange={handleNodeContentChange}
                            onToggleBatch={toggleBatchExpanded}
                            onSetBatchPrimary={setBatchPrimary}
                            onRetry={retryCanvasNode}
                            onReloadResource={reloadCanvasNodeResource}
                            onOpenTaskDetails={openCanvasNodeTaskDetails}
                            onViewImage={viewCanvasNodeImage}
                            onReplaceMedia={replaceCanvasNodeMedia}
                            onOpenTextEditor={openTextNodeEditor}
                            onOpenPrevis={editCanvasPrevis}
                            onOpenDrawing={openDrawingNode}
                            onStartBatchConnection={startBatchConnection}
                        />
                    </CanvasNodeGraphContext.Provider>
                </CanvasNodeActionContext.Provider>
            </CanvasViewport>
        ),
        [
            containerRef,
            viewport,
            canvasAppearance,
            backgroundMode,
            dotSpacing,
            zoomProfile,
            fullscreenOpen,
            referencePickTargetId,
            theme,
            interactionChannel,
            connectingParams,
            batchConnectionPreview,
            getMouseWorld,
            subscribeMouseWorld,
            nodeById,
            selectionBox,
            selectedNodeBounds,
            handleViewportChange,
            handleViewportPreviewChange,
            handleCanvasMouseDown,
            handleCanvasDoubleClick,
            deselectCanvas,
            handleCanvasContextMenu,
            handleDrop,
            handleFileDragEnter,
            handleFileDragLeave,
            handleFileDragOver,
            canvasNodeActions,
            nodeGraphContext,
            connectionApproach,
            projectId,
            viewport.k,
            connectionLayerBounds,
            selectedConnectionId,
            selectedConnectionIds,
            relatedHighlight.connectionIds,
            connectionTargetNodeId,
            candidateNodes,
            immediateRenderNodeIds,
            renderViewBounds,
            nodeRank,
            priorityIds,
            nodeRenderLODById,
            nodeStackOrder,
            frameChildrenById,
            linkedFolderPreviewNodesById,
            dragPreview,
            selectedNodeIds,
            frameDropTargetId,
            relatedHighlight.nodeIds,
            activeNodeId,
            batchChildCountById,
            collapsingBatchIds,
            openingBatchIds,
            batchMotionById,
            showImageInfo,
            resourceReferenceByNodeId,
            referencePickStates,
            pickCanvasReference,
            mentionReferencesByNodeId,
            emotionNodeId,
            batchConnectionBounds,
            batchSourceNodeIds,
            isNodeDragging,
            selectionBoundsElementRef,
            renderCanvasNodeContent,
            customContentTokenById,
            handleConnectionSelect,
            deleteConnection,
            handleConnectionContextMenu,
            handleNodeMouseDown,
            handleCanvasNodeHoverStart,
            handleCanvasNodeHoverEnd,
            handleConnectStart,
            handleNodeResize,
            pauseHistory,
            handleNodeResizeEnd,
            handleFrameToggle,
            handleFolderStyleChange,
            handleFolderThemeChange,
            handleNodeTitleChange,
            handleNodeContextMenu,
            handleNodeContentChange,
            toggleBatchExpanded,
            setBatchPrimary,
            retryCanvasNode,
            reloadCanvasNodeResource,
            openCanvasNodeTaskDetails,
            viewCanvasNodeImage,
            replaceCanvasNodeMedia,
            openTextNodeEditor,
            editCanvasPrevis,
            openDrawingNode,
            startBatchConnection,
            canvasTool,
        ],
    );
    const toolbarHandlers = {
        addImage: () => createNode(CanvasNodeType.Image),
        addVideo: () => createNode(CanvasNodeType.Video),
        addAudio: () => createNode(CanvasNodeType.Audio),
        addText: () => createNode(CanvasNodeType.Text),
        chooseStyle: () => setStylePickerOpen(true),
        addScript: () => createNode(CanvasNodeType.Script),
        addFrame: () => createNode(CanvasNodeType.Frame),
        addDrawing: () => createNode(CanvasNodeType.Drawing),
        addExtensionNode: (type: Parameters<typeof createNode>[0]) => createNode(type),
        addWorkflow: () => createNode(CanvasNodeType.Config),
        openPrevis: () => createPrevisShot("empty"),
        upload: () => handleUploadRequest(),
        deleteSelected: () => deleteNodes(new Set(selectedNodeIds)),
        clear: () => setClearConfirmOpen(true),
        openWorkspace: () => setWorkspaceOpen((value) => !value),
        openMyAssets: () => {
            openAssetsAtPosition();
        },
        openProjectCharacters: () => openCharacterLibrary(),
        openPoseLibrary: () => openPoseLibrary(),
        rotateImage: (node: CanvasNodeData, direction: Parameters<typeof rotateImageNode>[1]) => void rotateImageNode(node.id, direction),
        createEditCopy: (node: CanvasNodeData) => duplicateNode(node.id, "linked-copy"),
        info: (node: CanvasNodeData) => (node.metadata?.workflowKind === "character" && (node.metadata.characterAssetId || node.metadata.officialAssetId) ? openTextNodeEditor(node) : setInfoNodeId(node.id)),
        decreaseFont: (node: CanvasNodeData) => handleFontSizeChange(node.id, Math.max(10, (node.metadata?.fontSize || 14) - 2)),
        increaseFont: (node: CanvasNodeData) => handleFontSizeChange(node.id, Math.min(32, (node.metadata?.fontSize || 14) + 2)),
        toggleDialog: (node: CanvasNodeData) => setDialogNodeId((current) => (current === node.id ? null : node.id)),
        uploadNode: (node: CanvasNodeData) => handleUploadRequest(node.id),
        downloadSubtitles: (node: CanvasNodeData) => {
            const entries = node.metadata?.subtitleEntries;
            if (entries?.length) {
                const blob = new Blob([serializeSrtEntries(entries)], { type: "application/x-subrip;charset=utf-8" });
                const fileName = `${node.title || "字幕"}.srt`;
                void import("file-saver").then(({ saveAs }) => saveAs(blob, fileName));
            }
        },
        saveAsset: (node: CanvasNodeData) => void saveNodeAsset(node),
        annotate: (node: CanvasNodeData) => setAnnotationNodeId(node.id),
        regionEdit: (node: CanvasNodeData) => setRegionEditNodeId(node.id),
        emotion: (node: CanvasNodeData) => {
            setDialogNodeId(null);
            setEmotionNodeId((current) => (current === node.id ? null : node.id));
        },
        crop: (node: CanvasNodeData) => setCropNodeId(node.id),
        split: (node: CanvasNodeData, params: Parameters<typeof splitImageNode>[1]) => void splitImageNode(node, params),
        upscale: (node: CanvasNodeData) => setUpscaleNodeId(node.id),
        superResolve: (node: CanvasNodeData) => setSuperResolveNodeId(node.id),
        angle: (node: CanvasNodeData) => {
            setDialogNodeId(null);
            setAngleNodeId((current) => (current === node.id ? null : node.id));
        },
        lighting: (node: CanvasNodeData) => {
            setDialogNodeId(null);
            setLightingNodeId((current) => (current === node.id ? null : node.id));
        },
        viewImage: (node: CanvasNodeData) => setPreviewNodeId(node.id),
        extractAudioFromVideo: (node: CanvasNodeData) => void extractAudioFromVideo(node),
        upgradeVideoDraft: (node: CanvasNodeData) => {
            setDialogNodeId(node.id);
            setVideoDraftFinalNodeId(node.id);
        },
        enhanceVideo: (node: CanvasNodeData) => openVideoProcessing(node, "enhance"),
        depthVideo: (node: CanvasNodeData) => openVideoProcessing(node, "depth"),
        versions: (node: CanvasNodeData) => setMediaVersionNodeId(node.id),
        nineGrid: (node: CanvasNodeData, id: Parameters<typeof generateNineGridNode>[1], label: Parameters<typeof generateNineGridNode>[2], icon: Parameters<typeof generateNineGridNode>[3]) => void generateNineGridNode(node, id, label, icon),
        toggleFreeResize: (node: CanvasNodeData) => toggleNodeFreeResize(node.id),
        toggleLocked: (node: CanvasNodeData) => toggleNodeLocked(node.id),
        deleteNode: (node: CanvasNodeData) => deleteNodes(new Set([node.id])),
    };
    const toolbarHandlersRef = useRef(toolbarHandlers);
    toolbarHandlersRef.current = toolbarHandlers;
    const stableToolbarHandlers = useMemo(
        () => ({
            addImage: () => toolbarHandlersRef.current.addImage(),
            addVideo: () => toolbarHandlersRef.current.addVideo(),
            addAudio: () => toolbarHandlersRef.current.addAudio(),
            addText: () => toolbarHandlersRef.current.addText(),
            chooseStyle: () => toolbarHandlersRef.current.chooseStyle(),
            addScript: () => toolbarHandlersRef.current.addScript(),
            addFrame: () => toolbarHandlersRef.current.addFrame(),
            addDrawing: () => toolbarHandlersRef.current.addDrawing(),
            addExtensionNode: (type: Parameters<typeof createNode>[0]) => toolbarHandlersRef.current.addExtensionNode(type),
            addWorkflow: () => toolbarHandlersRef.current.addWorkflow(),
            openPrevis: () => toolbarHandlersRef.current.openPrevis(),
            upload: () => toolbarHandlersRef.current.upload(),
            deleteSelected: () => toolbarHandlersRef.current.deleteSelected(),
            clear: () => toolbarHandlersRef.current.clear(),
            openWorkspace: () => toolbarHandlersRef.current.openWorkspace(),
            openMyAssets: () => toolbarHandlersRef.current.openMyAssets(),
            openProjectCharacters: () => toolbarHandlersRef.current.openProjectCharacters(),
            openPoseLibrary: () => toolbarHandlersRef.current.openPoseLibrary(),
            rotateImage: (node: CanvasNodeData, direction: Parameters<typeof rotateImageNode>[1]) => toolbarHandlersRef.current.rotateImage(node, direction),
            createEditCopy: (node: CanvasNodeData) => toolbarHandlersRef.current.createEditCopy(node),
            info: (node: CanvasNodeData) => toolbarHandlersRef.current.info(node),
            decreaseFont: (node: CanvasNodeData) => toolbarHandlersRef.current.decreaseFont(node),
            increaseFont: (node: CanvasNodeData) => toolbarHandlersRef.current.increaseFont(node),
            toggleDialog: (node: CanvasNodeData) => toolbarHandlersRef.current.toggleDialog(node),
            uploadNode: (node: CanvasNodeData) => toolbarHandlersRef.current.uploadNode(node),
            downloadSubtitles: (node: CanvasNodeData) => toolbarHandlersRef.current.downloadSubtitles(node),
            saveAsset: (node: CanvasNodeData) => toolbarHandlersRef.current.saveAsset(node),
            annotate: (node: CanvasNodeData) => toolbarHandlersRef.current.annotate(node),
            regionEdit: (node: CanvasNodeData) => toolbarHandlersRef.current.regionEdit(node),
            emotion: (node: CanvasNodeData) => toolbarHandlersRef.current.emotion(node),
            crop: (node: CanvasNodeData) => toolbarHandlersRef.current.crop(node),
            split: (node: CanvasNodeData, params: Parameters<typeof splitImageNode>[1]) => toolbarHandlersRef.current.split(node, params),
            upscale: (node: CanvasNodeData) => toolbarHandlersRef.current.upscale(node),
            superResolve: (node: CanvasNodeData) => toolbarHandlersRef.current.superResolve(node),
            angle: (node: CanvasNodeData) => toolbarHandlersRef.current.angle(node),
            lighting: (node: CanvasNodeData) => toolbarHandlersRef.current.lighting(node),
            viewImage: (node: CanvasNodeData) => toolbarHandlersRef.current.viewImage(node),
            extractAudioFromVideo: (node: CanvasNodeData) => toolbarHandlersRef.current.extractAudioFromVideo(node),
            upgradeVideoDraft: (node: CanvasNodeData) => toolbarHandlersRef.current.upgradeVideoDraft(node),
            enhanceVideo: (node: CanvasNodeData) => toolbarHandlersRef.current.enhanceVideo(node),
            depthVideo: (node: CanvasNodeData) => toolbarHandlersRef.current.depthVideo(node),
            versions: (node: CanvasNodeData) => toolbarHandlersRef.current.versions(node),
            nineGrid: (node: CanvasNodeData, id: Parameters<typeof generateNineGridNode>[1], label: Parameters<typeof generateNineGridNode>[2], icon: Parameters<typeof generateNineGridNode>[3]) =>
                toolbarHandlersRef.current.nineGrid(node, id, label, icon),
            toggleFreeResize: (node: CanvasNodeData) => toolbarHandlersRef.current.toggleFreeResize(node),
            toggleLocked: (node: CanvasNodeData) => toolbarHandlersRef.current.toggleLocked(node),
            deleteNode: (node: CanvasNodeData) => toolbarHandlersRef.current.deleteNode(node),
        }),
        [],
    );

    if (!projectLoaded && loadError)
        return (
            <main className="flex h-full flex-col items-center justify-center gap-4">
                <p role="alert">{loadError}</p>
                <Button onClick={retryLoad}>重新加载</Button>
                <Link to={workspacePath("/canvas")}>返回画布库</Link>
            </main>
        );
    if (!projectLoaded) return <CanvasRefreshShell />;

    const projectHeading = (
        <CanvasProjectHeading
            view={canvasView}
            onViewChange={changeCanvasView}
            title={currentProject?.title || "未命名画布"}
            titleDraft={titleDraft}
            isTitleEditing={titleEditing}
            onTitleDraftChange={setTitleDraft}
            onStartTitleEditing={startTitleEditing}
            onFinishTitleEditing={finishTitleEditing}
            onCancelTitleEditing={() => setTitleEditing(false)}
            canUndo={historyState.canUndo}
            canRedo={historyState.canRedo}
            scope={canvasStorageScope}
            activeId={projectId}
            onCreateProject={createAndOpenProject}
            onNavigate={navigateCanvas}
            onDeleteProject={deleteCurrentProject}
            onSave={() => void saveCanvasProject({ requireRemote: false })}
            onImportImage={() => handleUploadRequest()}
            onUndo={undoCanvas}
            onRedo={redoCanvas}
            onImportLibTV={workspaceTeamId ? undefined : () => setLibTVImportOpen(true)}
            onImportTapNow={workspaceTeamId ? undefined : () => setTapNowImportOpen(true)}
            onImportJimeng={workspaceTeamId ? undefined : () => setJimengImportOpen(true)}
            onImportCanvas={
                transferAccess.allowed
                    ? () => {
                          const x = (size.width / 2 - viewport.x) / viewport.k;
                          const y = (size.height / 2 - viewport.y) / viewport.k;
                          useCanvasTransferStore.getState().openImport({ target: { canvasId: projectId, revision: currentProject?.revision, x, y } });
                      }
                    : undefined
            }
            syncIcon={<CanvasSyncStatus projectId={projectId} onFocusNode={handleAgentFocusNode} />}
            onOpenSearch={() => setNodeSearchOpen(true)}
            projectContext={
                shortDramaEnabled && currentProject?.projectId
                    ? {
                          ...canvasContext,
                          projectId: currentProject.projectId,
                          projectName: drama.summary?.project.name || linkedProjectQuery.data?.project.name || currentProject.title,
                          ...(drama.active ? { kind: "drama" as const } : {}),
                      }
                    : undefined
            }
        />
    );

    return (
        <CanvasNodeResizeMotionProvider key={projectId} nodes={candidateNodes}>
            <a
                inert={fullscreenOpen}
                href="#canvas-main"
                className="sr-only focus:not-sr-only focus:absolute focus:left-4 focus:top-4 focus:z-[var(--z-toast)] focus:rounded-md focus:border focus:bg-background focus:px-4 focus:py-2 focus:text-sm focus:font-medium focus:shadow-lg"
            >
                跳转到画布主内容
            </a>
            <main
                inert={fullscreenOpen}
                id="canvas-main"
                data-project-sidebar={!focusMode && drama.summary ? "" : undefined}
                tabIndex={-1}
                className={`relative flex h-full min-h-0 overflow-clip outline-none ${!focusMode && !dramaCanvas ? `canvas-main-with-workspace canvas-workspace-rail-hidden ${workspaceOpen ? "canvas-workspace-expanded" : ""}` : ""}`}
                style={{ background: resolvedCanvasAppearance.background, color: theme.node.text }}
            >
                {!focusMode && !dramaCanvas ? (
                    <CanvasWorkspacePanel
                        key={projectId}
                        heading={projectHeading}
                        open={workspaceOpen}
                        tab={workspaceTab}
                        onTabChange={setWorkspaceTab}
                        hideCollapsedRail
                        onOpen={() => setWorkspaceOpen(true)}
                        onInsertAssets={handleProjectAssetsInsert}
                        projectId={projectId}
                        nodes={nodes}
                        selectedNodeIds={selectedNodeIds}
                        onClose={() => setWorkspaceOpen(false)}
                        onAssets={() => openAssetsAtPosition()}
                        onProjectAssets={currentProject?.projectId ? () => openProjectAssets() : undefined}
                        onCancelTask={workspaceTeamId ? undefined : cancelCanvasTask}
                        onFocus={(nodeId) => {
                            if (canvasView === "assets") changeCanvasView("canvas");
                            const target = nodeById.get(nodeId);
                            const parent = target?.parentId ? nodeById.get(target.parentId) : null;
                            if (parent?.metadata?.frame?.collapsed) toggleFrameCollapsed(parent.id);
                            const batchRoot = target?.metadata?.batchRootId ? nodeById.get(target.metadata.batchRootId) : null;
                            if (batchRoot && !batchRoot.metadata?.imageBatchExpanded) toggleBatchExpanded(batchRoot.id);
                            const selection = new Set([nodeId]);
                            selectedNodeIdsRef.current = selection;
                            setSelectedNodeIds(selection);
                            setSelectedConnectionId(null);
                            focusCanvasNode(nodeId);
                        }}
                    />
                ) : null}
                {!focusMode && drama.summary ? (
                    <Suspense fallback={null}>
                        <CanvasDramaSidebar
                            summary={drama.summary}
                            cast={drama.cast}
                            presence={drama.presence}
                            busyKey={drama.busyKey}
                            onProjectCast={drama.projectCast}
                            onProjectSegment={drama.projectSegment}
                            onProjectEpisode={drama.projectEpisode}
                            onProjectFinal={drama.projectFinal}
                        />
                    </Suspense>
                ) : null}
                <CanvasOverlayLayerProvider>
                    <div className="canvas-editor-shell relative flex min-w-0 flex-1">
                        <section data-canvas-editor className="relative min-w-0 flex-1 flex flex-col min-h-0 overflow-clip">
                            {!focusMode ? (
                                <CanvasTopBar
                                    projectHeading={dramaCanvas ? projectHeading : undefined}
                                    onShare={workspaceTeamId ? undefined : () => setShareModalOpen(true)}
                                    onPublish={workspaceTeamId ? undefined : () => setPublishModalOpen(true)}
                                    shortcutRequestNonce={shortcutRequestNonce}
                                    onEnterFocusMode={enterFocusMode}
                                    shortDramaGuide={shortDramaGuide}
                                />
                            ) : null}

                            {nodeSearchOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasNodeSearchModal
                                        open={nodeSearchOpen}
                                        nodes={nodes}
                                        onClose={() => setNodeSearchOpen(false)}
                                        onFocus={(nodeId) => {
                                            const target = nodeById.get(nodeId);
                                            const parent = target?.parentId ? nodeById.get(target.parentId) : null;
                                            if (parent?.metadata?.frame?.collapsed) toggleFrameCollapsed(parent.id);
                                            const batchRoot = target?.metadata?.batchRootId ? nodeById.get(target.metadata.batchRootId) : null;
                                            if (batchRoot && !batchRoot.metadata?.imageBatchExpanded) toggleBatchExpanded(batchRoot.id);
                                            const selection = new Set([nodeId]);
                                            selectedNodeIdsRef.current = selection;
                                            setSelectedNodeIds(selection);
                                            setSelectedConnectionId(null);
                                            focusCanvasNode(nodeId);
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {!focusMode && shortDramaGuide ? (
                                <CanvasShortDramaGuide progress={shortDramaGuide.progress} collapsed={shortDramaGuide.collapsed} onToggle={shortDramaGuide.onToggle} onSkip={skipShortDramaGuide} onStepClick={activateShortDramaStep} />
                            ) : null}

                            {batchReferencePickerModal}
                            {!workspaceTeamId && shareModalOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasShareModal projectId={projectId} open={shareModalOpen} onClose={() => setShareModalOpen(false)} beforeCreate={saveCanvasProject} />
                                </Suspense>
                            ) : null}
                            {!workspaceTeamId && publishModalOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasCommunityPublishModal
                                        projectId={projectId}
                                        projectTitle={currentProject?.title || "未命名画布"}
                                        open={publishModalOpen}
                                        onClose={() => setPublishModalOpen(false)}
                                        beforeSubmit={() => saveCanvasProject({ forPublish: true })}
                                    />
                                </Suspense>
                            ) : null}
                            {!workspaceTeamId && libTVImportOpen ? (
                                <Suspense fallback={null}>
                                    <LibTVImportDialog key={projectId} open projectId={projectId} viewport={viewport} viewportSize={size} onClose={() => setLibTVImportOpen(false)} onApply={applyImportedCanvas} />
                                </Suspense>
                            ) : null}
                            {!workspaceTeamId && tapNowImportOpen ? (
                                <Suspense fallback={null}>
                                    <TapNowImportDialog key={projectId} open projectId={projectId} viewport={viewport} viewportSize={size} onClose={() => setTapNowImportOpen(false)} onApply={applyImportedCanvas} />
                                </Suspense>
                            ) : null}
                            {!workspaceTeamId && jimengImportOpen ? (
                                <Suspense fallback={null}>
                                    <JimengImportDialog key={projectId} open projectId={projectId} viewport={viewport} viewportSize={size} onClose={() => setJimengImportOpen(false)} beforeImport={saveCanvasProject} onApply={applyImportedCanvas} />
                                </Suspense>
                            ) : null}

                            {stylePickerOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasStylePickerModal open={stylePickerOpen} value={activeStylePresetId} applying={styleApplying} onClose={() => setStylePickerOpen(false)} onSelect={selectCanvasStyle} />
                                </Suspense>
                            ) : null}

                            <div className="relative flex min-h-0 min-w-0 flex-1">
                                <div className="relative min-w-0 flex-1 overflow-clip">
                                    {referencePickTargetId ? (
                                        <CanvasReferencePickerBar
                                            onReturn={() => {
                                                closeReferencePick();
                                                focusCanvasNode(referencePickTargetId, { preserveScale: true });
                                            }}
                                            onClose={closeReferencePick}
                                        />
                                    ) : null}
                                    <CanvasGestureRenderWindow
                                        containerRef={containerRef}
                                        viewport={viewport}
                                        size={size}
                                        query={queryGesturePreview}
                                        connections={displayConnections}
                                        interactionChannel={interactionChannel}
                                        hideNodeConnections={hideNodeConnections}
                                        filterConnections={filterSceneConnections}
                                    >
                                        {renderViewport}
                                    </CanvasGestureRenderWindow>

                                    <CanvasCollaborationLayer key={`${canvasStorageScope}:${projectId}`} canvasId={projectId} enabled={projectLoaded && savedProject} containerRef={containerRef} nodesRef={nodesRef} viewportRef={viewportRef} />

                                    <CanvasActiveTaskPanel tasks={activeTasks} onCancelTask={workspaceTeamId ? undefined : cancelCanvasTask} topInset={focusMode ? "var(--space-3)" : "var(--canvas-topbar-offset)"} />

                                    {focusMode ? (
                                        <CanvasFocusModeBar
                                            syncIcon={<CanvasSyncStatus projectId={projectId} onFocusNode={handleAgentFocusNode} />}
                                            dockRevealed={focusDockRevealed}
                                            zoomPercent={viewport.k}
                                            onToggleDock={() => setFocusDockRevealed((value) => !value)}
                                            onExit={exitFocusMode}
                                            onZoomIn={zoomCanvasIn}
                                            onZoomOut={zoomCanvasOut}
                                            onFit={fitCanvasContent}
                                        />
                                    ) : null}

                                    <CanvasFileDropOverlay active={fileDropActive} theme={theme} />

                                    {emptyCanvasState}
                                    {fitRegions && !referencePickTargetId ? (
                                        <CanvasRegionNotice fit={fitRegions} onNavigate={showRegion} onDismiss={dismissFitRegions} />
                                    ) : emptyViewportNotice.visible ? (
                                        <CanvasEmptyViewportNotice onReturnToNearestNode={emptyViewportNotice.returnToNearestNode} onDismiss={emptyViewportNotice.dismiss} />
                                    ) : null}

                                    {!focusMode || focusDockRevealed ? (
                                        <CanvasToolbar
                                            selectedCount={selectedNodeIds.size}
                                            workspaceMode={workspaceMode}
                                            canvasTool={canvasTool}
                                            onToolChange={setCanvasTool}
                                            isProjectLinked={Boolean(shortDramaEnabled && currentProject?.projectId)}
                                            canUndo={historyState.canUndo}
                                            canRedo={historyState.canRedo}
                                            appearance={canvasAppearance}
                                            backgroundMode={backgroundMode}
                                            interaction={interaction}
                                            showImageInfo={showImageInfo}
                                            onAddImage={stableToolbarHandlers.addImage}
                                            onAddVideo={stableToolbarHandlers.addVideo}
                                            onAddAudio={stableToolbarHandlers.addAudio}
                                            onAddText={stableToolbarHandlers.addText}
                                            onChooseStyle={stableToolbarHandlers.chooseStyle}
                                            onAddScript={stableToolbarHandlers.addScript}
                                            onAddFrame={stableToolbarHandlers.addFrame}
                                            onAddFolder={createFolder}
                                            onAddDrawing={stableToolbarHandlers.addDrawing}
                                            onAddExtensionNode={stableToolbarHandlers.addExtensionNode}
                                            onAddWorkflow={stableToolbarHandlers.addWorkflow}
                                            onOpenPrevis={stableToolbarHandlers.openPrevis}
                                            onUndo={undoCanvas}
                                            onRedo={redoCanvas}
                                            onUpload={stableToolbarHandlers.upload}
                                            onDelete={stableToolbarHandlers.deleteSelected}
                                            onClear={stableToolbarHandlers.clear}
                                            onDeselect={deselectCanvas}
                                            onAppearanceChange={applyCanvasAppearance}
                                            onSaveAppearanceDefault={saveCanvasAppearanceDefault}
                                            onBackgroundModeChange={setBackgroundMode}
                                            onShowImageInfoChange={setShowImageInfo}
                                            onOpenWorkspace={stableToolbarHandlers.openWorkspace}
                                            onOpenMyAssets={stableToolbarHandlers.openMyAssets}
                                            onOpenProjectCharacters={workspaceTeamId ? undefined : stableToolbarHandlers.openProjectCharacters}
                                            onOpenPoseLibrary={stableToolbarHandlers.openPoseLibrary}
                                            dockPlacement={focusMode ? "bottom" : "left"}
                                            compact={dramaCanvas}
                                        />
                                    ) : null}
                                </div>
                            </div>

                            {angleNode?.metadata?.content ? (
                                <CanvasNodePanelOverlay
                                    node={angleNode}
                                    viewport={viewport}
                                    containerRef={containerRef}
                                    panelWidth={640}
                                    panelHeight={540}
                                    dragOffset={dragPreview?.nodeIds.has(angleNode.id) ? { x: dragPreview.x, y: dragPreview.y } : null}
                                    isDragging={isNodeDragging && Boolean(dragPreview?.nodeIds.has(angleNode.id))}
                                >
                                    <Suspense fallback={null}>
                                        <CanvasNodeAnglePanel
                                            dataUrl={angleNode.metadata.content}
                                            onClose={() => setAngleNodeId(null)}
                                            onConfirm={(params) => {
                                                void generateAngleNode(angleNode, params);
                                            }}
                                        />
                                    </Suspense>
                                </CanvasNodePanelOverlay>
                            ) : null}

                            {lightingNode?.metadata?.content ? (
                                <AppModal flush open centered title={null} closable={false} footer={null} width={720} onCancel={() => setLightingNodeId(null)}>
                                    <Suspense fallback={null}>
                                        <CanvasNodeLightingPanel
                                            dataUrl={lightingNode.metadata.content}
                                            onClose={() => setLightingNodeId(null)}
                                            onConfirm={(options, prompt) => {
                                                generateLightingNode(lightingNode, options, prompt);
                                            }}
                                        />
                                    </Suspense>
                                </AppModal>
                            ) : null}

                            {emotionNode?.metadata?.content && !isCanvasNodeMoving ? (
                                <Suspense fallback={null}>
                                    <LazyCanvasEmotionWorkspace
                                        node={emotionNode}
                                        viewport={viewport}
                                        containerRef={containerRef}
                                        dragOffset={dragPreview?.nodeIds.has(emotionNode.id) ? { x: dragPreview.x, y: dragPreview.y } : null}
                                        isDragging={isNodeDragging && Boolean(dragPreview?.nodeIds.has(emotionNode.id))}
                                        onClose={() => setEmotionNodeId(null)}
                                        onConfirm={(payload: CanvasImageEmotionPayload) => {
                                            void generateEmotionNode(emotionNode, payload);
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {dialogNode &&
                            !dialogNode.metadata?.fileUpload &&
                            dialogNode.type !== CanvasNodeType.Script &&
                            dialogNode.type !== CanvasNodeType.BatchTable &&
                            dialogNode.type !== CanvasNodeType.Cut &&
                            dialogNode.type !== CanvasNodeType.Drawing &&
                            dialogNode.type !== CanvasNodeType.Panorama &&
                            !(dialogNode.metadata?.workflowKind === "character" && (dialogNode.metadata.characterAssetId || dialogNode.metadata.officialAssetId)) &&
                            !dialogNode.metadata?.previsSceneId &&
                            !selectionBox &&
                            !deferDragOverlays &&
                            !isCanvasNodeMoving ? (
                                <CanvasNodePanelOverlay
                                    node={dialogNode}
                                    viewport={viewport}
                                    containerRef={containerRef}
                                    panelWidth={showVideoDraftFinal ? 300 : undefined}
                                    dragOffset={dragPreview?.nodeIds.has(dialogNode.id) ? { x: dragPreview.x, y: dragPreview.y } : null}
                                    isDragging={isNodeDragging && Boolean(dragPreview?.nodeIds.has(dialogNode.id))}
                                >
                                    {hasVideoDraftActions ? (
                                        <CanvasVideoDraftActions
                                            key={dialogNode.metadata?.videoDraftSourceTaskId}
                                            open={showVideoDraftFinal}
                                            draftMode={Boolean(dialogNode.metadata?.videoDraftMode)}
                                            running={isCanvasNodeGenerating(dialogNode, runningNodeId)}
                                            locked={Boolean(dialogNode.metadata?.locked) || dialogDraftStage !== "draft_ready"}
                                            error={dialogNode.metadata?.videoDraftError}
                                            resolutions={videoDraftFinalResolutions(effectiveConfig, dialogNode.metadata?.producedModel || dialogNode.metadata?.model || "")}
                                            onOpenChange={(open) => setVideoDraftFinalNodeId(open ? dialogNode.id : null)}
                                            onGenerate={(resolution) => void handleGenerateNode(dialogNode.id, "video", "", { videoDraftFinalResolution: resolution })}
                                        />
                                    ) : null}
                                    {showVideoDraftFinal ? null : renderCanvasNodePanel(dialogNode)}
                                </CanvasNodePanelOverlay>
                            ) : null}

                            {pendingConnectionCreate ? (
                                <CanvasConnectionCreateMenu
                                    pending={pendingConnectionCreate}
                                    viewport={viewport}
                                    viewportSize={size}
                                    containerRef={containerRef}
                                    canCreateDrawing={canCreateDrawingFromConnection}
                                    getDisabledReason={(type) => getConnectionCreateDisabledReason(type, pendingConnectionCreate)}
                                    onCreate={(type) => void createConnectedNode(type, pendingConnectionCreate)}
                                    onClose={cancelPendingConnectionCreate}
                                />
                            ) : null}

                            {connectionReplaceHover ? (
                                <div
                                    ref={connectionReplaceOverlayRef}
                                    className="pointer-events-none fixed left-0 top-0 z-[var(--z-dialog-popover)] flex select-none items-center gap-2 rounded-full border border-white/15 bg-black/60 px-2 py-1 text-[var(--fs-label)] font-medium text-white/90 shadow-[0_8px_24px_rgba(0,0,0,0.4)] backdrop-blur-md transition-opacity duration-150"
                                    style={{
                                        transform: `translate3d(${connectionReplaceHover.clientX + 14}px, ${connectionReplaceHover.clientY + 14}px, 0) translateY(-50%)`,
                                    }}
                                >
                                    <ArrowLeftRight className="size-3 text-blue-400" />
                                    <span>松开替换</span>
                                    <span className="rounded bg-white/15 px-2 py-0.5 text-[var(--fs-label)] font-semibold text-blue-200">@{connectionReplaceHover.referenceLabel}</span>
                                </div>
                            ) : null}

                            {!referencePickTargetId && selectedNodeBounds && !selectionBox && !isCanvasNodeMoving ? (
                                <CanvasProjectSelectionToolbar
                                    bounds={selectedNodeBounds}
                                    viewport={viewport}
                                    containerRef={containerRef}
                                    count={selectedNodeBounds.count}
                                    selectedVideoCount={selectedVideoNodes.length}
                                    mergingVideos={false}
                                    onAlign={alignSelectedNodes}
                                    onArrange={arrangeSelectedNodes}
                                    onCreateStoryboard={createStoryboardGroup}
                                    onCreateFrame={createFrameAroundSelection}
                                    onCreateReferenceGroup={createReferenceGroup}
                                    onBatchConnect={() => beginBatchConnectionMode(batchSourceNodeIds)}
                                    onCompareImages={selectedNodeIds.size === 2 && selectionImages.length === 2 ? () => setComparedImageIds(selectionImages.map((node) => node.id)) : undefined}
                                    onCreateImageCollage={canCreateImageCollage ? () => setCollageSources(selectionImages) : undefined}
                                    onSendSelectionToAgent={() => sendSelectionToAgent()}
                                />
                            ) : null}

                            {uploadStatus ? <CanvasUploadStatusToast status={uploadStatus} theme={theme} /> : null}
                            {lastAgentChange ? (
                                <CanvasOperationChangeToast
                                    change={lastAgentChange}
                                    theme={theme}
                                    onView={viewLastAgentChange}
                                    onUndo={() => {
                                        undoAgentOps();
                                    }}
                                    onClose={dismissLastAgentChange}
                                />
                            ) : null}

                            {audioStem.nodeId ? (
                                <Suspense fallback={null}>
                                    <CanvasAudioStemDialog open title={nodes.find((node) => node.id === audioStem.nodeId)?.title || "音频"} error={audioStem.error} onClose={audioStem.close} onRun={(selection) => void audioStem.run(selection)} />
                                </Suspense>
                            ) : null}
                            {audioStem.task ? <CanvasAudioStemTask task={audioStem.task} onCancel={audioStem.cancel} onRetry={audioStem.retry} onDismiss={audioStem.dismissTask} onView={focusCanvasNode} /> : null}
                            <CanvasNodeToolbar
                                onSeparateAudio={audioStem.open}
                                onRotateImage={stableToolbarHandlers.rotateImage}
                                onCreateEditCopy={stableToolbarHandlers.createEditCopy}
                                rotatingImage={rotatingNodeId !== null}
                                node={isCanvasNodeMoving || deferDragOverlays || nodeImageSettingsOpen || emotionNodeId || angleNodeId ? null : toolbarNode}
                                workspaceMode={workspaceMode}
                                viewport={viewport}
                                containerRef={containerRef}
                                onInfo={stableToolbarHandlers.info}
                                onEditText={openTextNodeEditor}
                                onDecreaseFont={stableToolbarHandlers.decreaseFont}
                                onIncreaseFont={stableToolbarHandlers.increaseFont}
                                onToggleDialog={stableToolbarHandlers.toggleDialog}
                                onGenerateImage={generateImageFromTextNode}
                                onUpload={stableToolbarHandlers.uploadNode}
                                onDownload={downloadNodeImage}
                                onDownloadSubtitles={stableToolbarHandlers.downloadSubtitles}
                                onSaveAsset={stableToolbarHandlers.saveAsset}
                                onAnnotate={stableToolbarHandlers.annotate}
                                onAnnotationEdit={openAnnotationEditNode}
                                onRegionEdit={stableToolbarHandlers.regionEdit}
                                onRemoveBackground={openBackgroundRemoval}
                                onLayerDecomposition={openLayerDecomposition}
                                onTextEdit={openTextEditNode}
                                onEmotion={stableToolbarHandlers.emotion}
                                onPortraitTexture={openPortraitTextureEditor}
                                onCrop={stableToolbarHandlers.crop}
                                onSplit={stableToolbarHandlers.split}
                                onUpscale={stableToolbarHandlers.upscale}
                                onSuperResolve={stableToolbarHandlers.superResolve}
                                onAngle={stableToolbarHandlers.angle}
                                onLighting={stableToolbarHandlers.lighting}
                                onPanorama={openPanoramaConfig}
                                onPrevis={sendImageToPrevisAgent}
                                onViewImage={stableToolbarHandlers.viewImage}
                                onExtractVideoFrames={openVideoFrameExtractor}
                                onExtractAudioFromVideo={stableToolbarHandlers.extractAudioFromVideo}
                                onUpgradeVideoDraft={stableToolbarHandlers.upgradeVideoDraft}
                                onRemakeVideo={remakeVideo}
                                onTrimVideoSegments={openVideoSegmentExtractor}
                                onEnhanceVideo={videoProcessingModels.enhance.length ? stableToolbarHandlers.enhanceVideo : undefined}
                                onDepthVideo={videoProcessingModels.depth.length ? stableToolbarHandlers.depthVideo : undefined}
                                onVersions={stableToolbarHandlers.versions}
                                onAdoptToDrama={drama.active ? drama.openAdopt : undefined}
                                onRefreshFromDrama={toolbarNode && drama.staleNodeIds.has(toolbarNode.id) ? drama.refreshNode : undefined}
                                extractingVideoFrames={toolbarNode?.id === extractingVideoFramesNodeId}
                                extractingAudio={segmentRunningMode === "audio"}
                                trimmingVideo={segmentRunningMode === "video"}
                                onNineGrid={stableToolbarHandlers.nineGrid}
                                onReversePrompt={createImageReversePromptNodes}
                                onRetry={retryCanvasNode}
                                onToggleFreeResize={stableToolbarHandlers.toggleFreeResize}
                                onToggleLocked={stableToolbarHandlers.toggleLocked}
                                onDelete={stableToolbarHandlers.deleteNode}
                            />

                            {isMiniMapOpen && !focusMode && canvasActive ? (
                                <Minimap
                                    nodes={navigableNodes}
                                    viewport={viewport}
                                    viewportSize={size}
                                    canvasContainerRef={containerRef}
                                    locked={Boolean(annotationNodeId || annotationEditNodeId || cropNodeId || regionEditNodeId)}
                                    onNavigate={navigateFromMinimap}
                                    onCancelPreview={cancelMinimapPreview}
                                    onViewportPreviewChange={edgePanViewport.preview}
                                    onViewportChange={handleViewportChange}
                                />
                            ) : null}

                            {!focusMode ? (
                                <CanvasOverlayLayerContainer
                                    overlayId="asset-tray"
                                    fallbackZIndex="var(--z-panel)"
                                    className="canvas-workspace-zoom-controls absolute bottom-[calc(var(--canvas-inset-y)+var(--space-16))] left-[var(--canvas-inset-x)] flex items-end gap-2 lg:bottom-[var(--canvas-inset-y)]"
                                    onMouseDown={(event) => event.stopPropagation()}
                                    onPointerDown={(event) => event.stopPropagation()}
                                    onWheel={(event) => event.stopPropagation()}
                                >
                                    <CanvasZoomControls
                                        scale={viewport.k}
                                        containerRef={containerRef}
                                        onScaleChange={setZoomScale}
                                        onFitContent={fitCanvasContent}
                                        onFitSelection={selectedNodeIds.size ? fitCanvasSelection : undefined}
                                        onAutoArrange={autoArrangeCanvasNodes}
                                        onFinishAutoArrange={onFinishAutoArrange}
                                        snapToGrid={snapToGrid}
                                        onSnapToGridChange={(enabled) => interaction.update({ snapToGrid: enabled })}
                                        hideNodeConnections={hideNodeConnections}
                                        onHideNodeConnectionsChange={setHideNodeConnections}
                                        isMiniMapOpen={isMiniMapOpen}
                                        onToggleMiniMap={() => setIsMiniMapOpen((value) => !value)}
                                        workspacePanelOpen={workspaceOpen}
                                        workspacePanelTab={workspaceTab}
                                        onOpenWorkspaceNodes={() => {
                                            if (workspaceOpen && workspaceTab === "nodes") {
                                                setWorkspaceOpen(false);
                                                return;
                                            }
                                            setWorkspaceTab("nodes");
                                            setWorkspaceOpen(true);
                                        }}
                                        onOpenWorkspaceAssets={() => {
                                            if (workspaceOpen && workspaceTab === "assets") {
                                                setWorkspaceOpen(false);
                                                return;
                                            }
                                            setWorkspaceTab("assets");
                                            setWorkspaceOpen(true);
                                        }}
                                        onOpenShortcuts={() => setShortcutRequestNonce((value) => value + 1)}
                                    />
                                </CanvasOverlayLayerContainer>
                            ) : null}

                            <CanvasProjectContextMenu
                                containerRef={containerRef}
                                viewportRef={viewportRef}
                                menu={contextMenu}
                                node={contextMenuNode}
                                workspaceMode={workspaceMode}
                                isProjectLinked={Boolean(currentProject?.projectId)}
                                canUndo={historyState.canUndo}
                                canRedo={historyState.canRedo}
                                canPaste={hasCopiedNodes || Boolean(navigator.clipboard)}
                                selectedCount={selectedNodeIds.size}
                                screenToCanvas={screenToCanvas}
                                onClose={() => setContextMenu(null)}
                                onAddNode={(type, position) => createNode(type, position)}
                                onAddFolder={createFolder}
                                onChooseStyle={() => setStylePickerOpen(true)}
                                onOpenPrevis={(position) => createPrevisShot("empty", position)}
                                onUpload={(nodeId, position) => handleUploadRequest(nodeId, position)}
                                onOpenAssets={openAssetsAtPosition}
                                onOpenProjectCharacters={workspaceTeamId ? undefined : (position) => openCharacterLibrary(position)}
                                onOpenPoseLibrary={(position) => openPoseLibrary(position)}
                                onUndo={undoCanvas}
                                onRedo={redoCanvas}
                                onPaste={pasteAtPosition}
                                onCopyNode={(nodeId) => copyNodesToClipboard(new Set([nodeId]))}
                                onCreateGenerationCopy={(nodeId) => duplicateNode(nodeId, "copy")}
                                onDuplicate={duplicateNode}
                                onDeleteNode={(nodeId) => deleteNodes(new Set([nodeId]))}
                                onDeleteConnection={deleteConnection}
                                onSaveAsset={(node) => {
                                    void saveNodeAsset(node);
                                }}
                                onViewMedia={(node) => setPreviewNodeId(node.id)}
                                onOpenVersions={(node) => setMediaVersionNodeId(node.id)}
                                onEditText={openTextNodeEditor}
                                onOpenDrawing={openDrawingNode}
                                onGenerateImage={generateImageFromTextNode}
                                onCopyContent={(node) => {
                                    void copyNodeContentToClipboard(node);
                                }}
                                onCopyMediaUrl={(node) => {
                                    void copyNodeMediaUrlToClipboard(node);
                                }}
                                onUploadToArkPrivateAsset={confirmUploadNodeImageToArkPrivateAsset}
                                onSetAssetCategory={(nodeId, assetCategory) => handleConfigNodeChange(nodeId, { assetCategory })}
                                onSetFrameColor={(nodeId, color) => {
                                    const target = nodesRef.current.find((item) => item.id === nodeId);
                                    if (!target || target.type !== CanvasNodeType.Frame || target.metadata?.folder) return;
                                    setNodes((current) => {
                                        const next = current.map((item) =>
                                            item.id === nodeId
                                                ? {
                                                      ...item,
                                                      metadata: {
                                                          ...item.metadata,
                                                          frame: {
                                                              ...item.metadata?.frame,
                                                              collapsed: Boolean(item.metadata?.frame?.collapsed),
                                                              expandedWidth: item.metadata?.frame?.expandedWidth || item.width,
                                                              expandedHeight: item.metadata?.frame?.expandedHeight || item.height,
                                                              color,
                                                          },
                                                      },
                                                  }
                                                : item,
                                        );
                                        nodesRef.current = next;
                                        return next;
                                    });
                                }}
                                onToggleFrame={(node) => handleFrameToggle(node.id)}
                                onSpreadSelection={spreadSelectedNodes}
                                onCopySelection={copySelectedNodes}
                                onDeleteSelection={() => deleteNodes(selectedNodeIds)}
                                onSendToAgent={() => sendSelectionToAgent(contextMenu?.type === "node" && selectedNodeIds.size <= 1 ? contextMenu.nodeId : undefined)}
                                downloadableSelectionCount={contextMenu && selectedNodeIds.size > 1 ? nodes.filter((node) => selectedNodeIds.has(node.id) && canDownloadCanvasNodeMedia(node)).length : 0}
                                onDownloadSelection={() => void downloadNodesMedia(nodesRef.current.filter((node) => selectedNodeIds.has(node.id)))}
                                onAdoptToDrama={drama.active ? drama.openAdopt : undefined}
                                onCreateDramaFromStoryboard={shortDramaEnabled ? createDramaFromStoryboard : undefined}
                            />

                            {uploadModalOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasUploadModal open={uploadModalOpen} onClose={closeUploadModal} onUpload={handleUploadFiles} />
                                </Suspense>
                            ) : null}

                            <input ref={imageInputRef} type="file" accept="image/*,video/*,audio/mpeg,audio/wav,audio/x-wav,.mp3,.wav" className="hidden" onChange={handleImageInputChange} />

                            <CanvasNodeInfoModal node={infoNode} open={Boolean(infoNode)} onClose={() => setInfoNodeId(null)} onMetadataChange={handleConfigNodeChange} />

                            {drama.summary && dramaAdoptNode ? (
                                <Suspense fallback={null}>
                                    <CanvasDramaAdoptModal node={dramaAdoptNode} nodes={nodes} summary={drama.summary} cast={drama.cast} onClose={drama.closeAdopt} onAdopted={drama.markAdopted} />
                                </Suspense>
                            ) : null}

                            {mediaVersionNode ? (
                                <Suspense fallback={null}>
                                    <CanvasMediaVersionModal
                                        node={mediaVersionNode}
                                        onClose={() => setMediaVersionNodeId(null)}
                                        onAdopt={adoptNodeMediaVersion}
                                        onDelete={deleteNodeMediaVersion}
                                        onExtract={(nodeId, versionId) => {
                                            if (extractNodeMediaVersion(nodeId, versionId)) setMediaVersionNodeId(null);
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {frameNode ? (
                                <Suspense fallback={null}>
                                    <CanvasVideoFrameDialog node={frameNode} open={Boolean(frameNode)} onClose={closeFrameDialog} onConfirm={(params) => void extractVideoFrames(frameNode, params)} />
                                </Suspense>
                            ) : null}

                            {segmentNode && segmentDialogMode ? (
                                <Suspense fallback={null}>
                                    <CanvasVideoSegmentDialog
                                        node={segmentNode}
                                        open={Boolean(segmentNode && segmentDialogMode)}
                                        mode={segmentDialogMode}
                                        config={effectiveConfig}
                                        onClose={closeSegmentDialog}
                                        onConfirm={(params) => void handleSegmentConfirm(segmentNode, params)}
                                    />
                                </Suspense>
                            ) : null}

                            {videoProcessingNode && videoProcessingDialog?.operation === "enhance" ? (
                                <Suspense fallback={null}>
                                    <CanvasVideoEnhanceDialog
                                        node={videoProcessingNode}
                                        open
                                        config={effectiveConfig}
                                        onClose={() => setVideoProcessingDialog(null)}
                                        onConfirm={(params) => void processVideoNode(videoProcessingNode, { operation: "enhance", params })}
                                    />
                                </Suspense>
                            ) : null}
                            {videoProcessingNode && videoProcessingDialog?.operation === "depth" ? (
                                <Suspense fallback={null}>
                                    <CanvasVideoDepthDialog
                                        node={videoProcessingNode}
                                        open
                                        config={effectiveConfig}
                                        onClose={() => setVideoProcessingDialog(null)}
                                        onConfirm={(params) => void processVideoNode(videoProcessingNode, { operation: "depth", params })}
                                    />
                                </Suspense>
                            ) : null}

                            {characterReferenceNode ? (
                                <Suspense fallback={null}>
                                    <CanvasCharacterReferenceModal
                                        node={characterReferenceNode}
                                        canvasNodes={nodes}
                                        open={Boolean(characterReferenceNode)}
                                        onClose={() => setCharacterReferenceNodeId(null)}
                                        onUpdated={(detail) => setNodes((current) => refreshCanvasCharacterReferenceNodes(current, [{ ...detail.asset, character: detail.character }]))}
                                    />
                                </Suspense>
                            ) : null}

                            {textEditorNode ? (
                                <Suspense fallback={null}>
                                    <CanvasTextEditorModal
                                        node={textEditorNode}
                                        open={Boolean(textEditorNode)}
                                        onClose={() => setTextEditorNodeId(null)}
                                        onFormatChange={(nodeId, textFormat) =>
                                            setNodes((current) => current.map((node) => (node.id === nodeId && !node.metadata?.locked ? { ...node, type: CanvasNodeType.Text, metadata: { ...node.metadata, textFormat } } : node)))
                                        }
                                        onChange={(nodeId, title, content, richText) => {
                                            setNodes((current) => {
                                                const next = current.map((node) => (node.id === nodeId ? { ...node, title, metadata: { ...node.metadata, ...(title !== node.title ? { manualTitle: true } : {}), content, richText } } : node));
                                                nodesRef.current = next;
                                                return next;
                                            });
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {comparedImages.length === 2 ? (
                                <Suspense fallback={null}>
                                    <CanvasImageCompareModal nodes={comparedImages as [CanvasNodeData, CanvasNodeData]} onClose={() => setComparedImageIds(null)} />
                                </Suspense>
                            ) : null}

                            {collageSources ? (
                                <Suspense fallback={null}>
                                    <CanvasImageCollageDialog sources={collageSources} onSave={(blob, size) => saveImageCollage(collageSources, blob, size)} onClose={() => setCollageSources(null)} />
                                </Suspense>
                            ) : null}

                            {drawingNode ? (
                                <Suspense
                                    fallback={
                                        <div className="fixed inset-0 z-[var(--z-toast)] grid place-items-center px-5" style={{ background: theme.canvas.background, color: theme.node.text }}>
                                            <WorkspaceState icon="loading" title="正在加载绘图编辑器" description="正在准备绘图画布。" />
                                        </div>
                                    }
                                >
                                    <CanvasDrawingEditorModal
                                        node={drawingNode}
                                        projectId={projectId}
                                        open={Boolean(drawingNode)}
                                        onClose={() => setDrawingNodeId(null)}
                                        onSaved={(nodeId, summary) => {
                                            setNodes((current) =>
                                                current.map((node) =>
                                                    node.id === nodeId
                                                        ? {
                                                              ...node,
                                                              metadata: {
                                                                  ...node.metadata,
                                                                  drawingEngine: summary.engine,
                                                                  drawingRevision: summary.revision,
                                                                  drawingUpdatedAt: summary.updatedAt,
                                                                  drawingShapeCount: summary.shapeCount,
                                                                  drawingPageCount: summary.pageCount,
                                                              },
                                                          }
                                                        : node,
                                                ),
                                            );
                                            message.success("绘图已保存");
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {artCritiqueNode ? (
                                <Suspense fallback={null}>
                                    <AiArtCritiqueModal
                                        startRequestId={artCritiqueStartRequest && artCritiqueStartRequest.nodeId === artCritiqueNode.id ? artCritiqueStartRequest.id : undefined}
                                        restartRequested={artCritiqueStartRequest?.nodeId === artCritiqueNode.id && artCritiqueStartRequest?.restart}
                                        onRunningChange={(running) => {
                                            artCritiqueRunningRef.current = running;
                                        }}
                                        node={artCritiqueNode}
                                        upstreamNodes={artCritiqueInputs}
                                        open
                                        onClose={() => setArtCritiqueNodeId(null)}
                                        onUpdateState={(nodeId, state) => handleConfigNodeChange(nodeId, { artCritique: state })}
                                    />
                                </Suspense>
                            ) : null}

                            {panoramaConfigNodeId ? (
                                <Suspense fallback={null}>
                                    <CanvasPanoramaConfigModal
                                        open
                                        onCancel={() => setPanoramaConfigNodeId(null)}
                                        onConfirm={(composedPrompt, config) => {
                                            const node = nodes.find((n) => n.id === panoramaConfigNodeId);
                                            if (node) {
                                                createPanoramaViewerWithConfig(node, composedPrompt, config);
                                            }
                                        }}
                                        onCopyPrompt={(prompt) => {
                                            void navigator.clipboard?.writeText(prompt).then(() => message.success("已复制全景提示词"));
                                        }}
                                        previewImageUrl={nodes.find((n) => n.id === panoramaConfigNodeId)?.metadata?.content}
                                        nodes={nodes}
                                    />
                                </Suspense>
                            ) : null}

                            {storyboardAssetNode && storyboardAssetRow ? (
                                <Suspense fallback={null}>
                                    <StoryboardAssetPickerModal
                                        key={`${storyboardAssetNode.id}:${storyboardAssetRow.id}`}
                                        nodes={nodes}
                                        bindings={storyboardAssetBindings}
                                        shotNumber={storyboardAssetRow.shotNumber}
                                        detail={linkedProjectQuery.data}
                                        onClose={() => setStoryboardAssetTarget(null)}
                                        onSave={(bindings) => {
                                            const result = replaceStoryboardRowAssets(nodesRef.current, connectionsRef.current, storyboardAssetNode.id, storyboardAssetRow.id, bindings);
                                            nodesRef.current = result.nodes;
                                            connectionsRef.current = result.connections;
                                            setNodes(result.nodes);
                                            setConnections(result.connections);
                                            setStoryboardAssetTarget(null);
                                        }}
                                        onImport={async (payloads) => {
                                            const existing: CanvasNodeData[] = [];
                                            const pending = payloads.filter((payload) => {
                                                const node = payload.assetId ? nodesRef.current.find((item) => item.metadata?.assetId === payload.assetId || item.metadata?.characterAssetId === payload.assetId) : undefined;
                                                if (node) existing.push(node);
                                                return !node;
                                            });
                                            const imported = await Promise.all(
                                                pending.map(async (payload, index) => {
                                                    const resourceId = payload.kind !== "text" && payload.kind !== "character" ? resourceIdFromStorageKey(payload.storageKey) : "";
                                                    const resource = resourceId ? await getResource(resourceId) : undefined;
                                                    const input =
                                                        resource && payload.kind !== "text" && payload.kind !== "character"
                                                            ? {
                                                                  ...payload,
                                                                  width: resource.width ?? ("width" in payload ? payload.width : undefined),
                                                                  height: resource.height ?? ("height" in payload ? payload.height : undefined),
                                                                  durationMs: resource.durationMs ?? ("durationMs" in payload ? payload.durationMs : undefined),
                                                                  bytes: resource.size,
                                                                  mimeType: resource.mimeType,
                                                              }
                                                            : payload;
                                                    const node = await createAssetPayloadNode(input, { x: storyboardAssetNode.position.x - 440, y: storyboardAssetNode.position.y + index * 260 });
                                                    const source = linkedProjectQuery.data?.assets.find((asset) => asset.id === payload.assetId);
                                                    return source ? { ...node, metadata: { ...node.metadata, assetCategory: normalizeAssetCategory(source.category) } } : node;
                                                }),
                                            );
                                            if (!nodesRef.current.some((node) => node.id === storyboardAssetNode.id && node.metadata?.storyboard?.rows.some((row) => row.id === storyboardAssetRow.id))) throw new Error("镜头已不存在，请重新选择");
                                            if (imported.length) {
                                                nodesRef.current = [...nodesRef.current, ...imported];
                                                setNodes(nodesRef.current);
                                            }
                                            return [...existing, ...imported];
                                        }}
                                    />
                                </Suspense>
                            ) : null}

                            {activeScriptNode ? (
                                <Suspense fallback={null}>
                                    <CanvasScriptEditor
                                        node={activeScriptNode}
                                        nodes={nodes}
                                        connections={connections}
                                        batch={visibleGenerationBatch(activeScriptNode)}
                                        open
                                        onClose={() => setScriptEditorNodeId(null)}
                                        onFocusOutput={(nodeId) => {
                                            setScriptEditorNodeId(null);
                                            focusCanvasNode(nodeId);
                                        }}
                                        onRetryBatchItem={(batchId, itemId) => retryFailedBatchItems(activeScriptNode.id, batchId, itemId)}
                                        onStopBatch={(batchId) => stopRemainingBatchItems(activeScriptNode.id, batchId)}
                                        onUpdateRows={(rows) => replaceScriptRows(activeScriptNode.id, rows)}
                                        onEditAssets={(rowId) => setStoryboardAssetTarget({ nodeId: activeScriptNode.id, rowId })}
                                        onVisibleColumnsChange={(visibleColumns: StoryboardColumn[]) => {
                                            if (!visibleColumns.length) return;
                                            setNodes((prev) =>
                                                prev.map((node) =>
                                                    node.id === activeScriptNode.id
                                                        ? { ...node, metadata: { ...node.metadata, storyboard: { rows: node.metadata?.storyboard?.rows || [], visibleColumns, referenceNodeIds: node.metadata?.storyboard?.referenceNodeIds || [] } } }
                                                        : node,
                                                ),
                                            );
                                        }}
                                        onGenerateImages={(rowIds) => void generateScriptImages(activeScriptNode.id, rowIds)}
                                        onGenerateVideos={(rowIds) => {
                                            if (activeScriptNode.metadata?.storyboardVideoInputMode === "keyframe") void generateScriptVideos(activeScriptNode.id, rowIds);
                                            else void createAndGenerateScriptVideos(activeScriptNode.id, rowIds);
                                        }}
                                        onVideoInputModeChange={(storyboardVideoInputMode) => handleConfigNodeChange(activeScriptNode.id, { storyboardVideoInputMode })}
                                    />
                                </Suspense>
                            ) : null}

                            <CanvasProjectMediaDialogs
                                cropNode={cropNode}
                                annotationNode={annotationNode}
                                annotationEditNode={annotationEditNodeId ? nodeById.get(annotationEditNodeId) || null : null}
                                regionEditNode={regionEditNode}
                                imageEditNode={imageEditNode}
                                layerDecompositionNode={layerDecompositionNodeId ? nodeById.get(layerDecompositionNodeId) || null : null}
                                textEditNode={textEditNodeId ? nodeById.get(textEditNodeId) || null : null}
                                imageEditPreset={imageEditPreset}
                                upscaleNode={upscaleNode}
                                onCloseCrop={() => setCropNodeId(null)}
                                onCloseAnnotation={() => setAnnotationNodeId(null)}
                                onCloseAnnotationEdit={() => setAnnotationEditNodeId(null)}
                                onCloseRegionEdit={() => setRegionEditNodeId(null)}
                                onCloseImageEdit={() => {
                                    setImageEditNodeId(null);
                                    setImageEditPreset(null);
                                }}
                                onCloseLayerDecomposition={() => setLayerDecompositionNodeId(null)}
                                onCloseTextEdit={() => setTextEditNodeId(null)}
                                onCloseUpscale={() => setUpscaleNodeId(null)}
                                onCrop={(node, crop) => void cropImageNode(node, crop)}
                                onAnnotate={(node, dataUrl) => void saveAnnotatedImageNode(node, dataUrl)}
                                onAnnotationEdit={(node, payload) => void editAnnotatedImageNode(node, payload)}
                                onRegionEdit={(node, payload) => void regionEditImageNode(node, payload)}
                                onImageOperation={(node, payload) => void editImageNode(node, payload)}
                                onLayerDecomposition={(node, payload) => void decomposeImageLayers(node, payload)}
                                onDetectText={() => {
                                    const node = textEditNodeId ? nodeById.get(textEditNodeId) : null;
                                    return node ? detectImageText(node) : Promise.reject(new Error("图片节点已不存在"));
                                }}
                                onTextEdit={(node, payload) => void editTextImageNode(node, payload)}
                                onUpscale={(node, params) => void upscaleImageNode(node, params)}
                                config={effectiveConfig}
                            />

                            <CanvasProjectStatusDialogs
                                task={taskDetail}
                                onCloseTask={closeTaskDetails}
                                onCancelTask={workspaceTeamId ? undefined : cancelCanvasTask}
                                superResolveNode={superResolveNode}
                                onCloseSuperResolve={() => setSuperResolveNodeId(null)}
                                previewNode={previewNode}
                                onClosePreview={() => setPreviewNodeId(null)}
                                clearConfirmOpen={clearConfirmOpen}
                                onCancelClear={() => setClearConfirmOpen(false)}
                                onConfirmClear={clearCanvas}
                            />

                            {batchGenDialogOpen ? (
                                <Suspense fallback={null}>
                                    <BatchGenerationSettingsDialog
                                        open={batchGenDialogOpen}
                                        config={batchGenDialogConfig}
                                        rowCount={batchGenDialogRowCount}
                                        concurrency={batchGenDialogConcurrency}
                                        onClose={closeBatchGenDialog}
                                        onConfirm={confirmBatchGenDialog}
                                    />
                                </Suspense>
                            ) : null}

                            {assetPickerOpen ? (
                                <Suspense fallback={null}>
                                    <AssetPickerModal
                                        open={assetPickerOpen}
                                        multiple
                                        onInsert={async (payloads) => {
                                            await handleAssetsInsert(payloads);
                                        }}
                                        onClose={closeAssetPicker}
                                    />
                                </Suspense>
                            ) : null}
                            {poseLibraryRequest ? (
                                <Suspense fallback={null}>
                                    <CanvasPoseLibraryModal open onClose={() => setPoseLibraryRequest(null)} onInsert={(payloads) => handleAssetsInsert(payloads, poseLibraryRequest.position)} />
                                </Suspense>
                            ) : null}
                            {!workspaceTeamId && characterLibraryOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasCharacterLibraryModal
                                        open={characterLibraryOpen}
                                        imageResourceId={resourceIdFromStorageKey(selectedCharacterImage?.metadata?.storageKey) || undefined}
                                        audioResourceId={resourceIdFromStorageKey(selectedCharacterAudio?.metadata?.storageKey) || undefined}
                                        imageTitle={selectedCharacterImage?.title}
                                        audioTitle={selectedCharacterAudio?.title}
                                        onClose={() => setCharacterLibraryOpen(false)}
                                        onInsert={async (payloads) => {
                                            await handleProjectAssetsInsert(payloads, characterLibraryPosition);
                                        }}
                                    />
                                </Suspense>
                            ) : null}
                            {projectAssetOpen ? (
                                <Suspense fallback={null}>
                                    <CanvasProjectAssetModal
                                        open={projectAssetOpen}
                                        detail={linkedProjectQuery.data}
                                        initialCategory={projectAssetInitialCategory}
                                        initialFolderId={projectAssetInitialFolderId}
                                        onClose={closeProjectAssets}
                                        onInsert={handleProjectAssetSelection}
                                        onInsertFolder={handleProjectFolderInsert}
                                    />
                                </Suspense>
                            ) : null}

                            {canvasView === "assets" ? (
                                <div className="canvas-asset-view-layer absolute bottom-0 left-0 right-0 top-[var(--canvas-topbar-h)] z-[var(--z-panel-floating)] flex min-h-0">
                                    <Suspense fallback={null}>
                                        <CanvasAssetView
                                            nodes={nodes}
                                            onLocate={locateAssetNode}
                                            onEdit={editAssetNode}
                                            onRename={renameAssetNodes}
                                            onPromoteVersion={promoteAssetVersion}
                                            onDownloadMedia={downloadNodeImage}
                                            onUpload={() => handleUploadRequest()}
                                        />
                                    </Suspense>
                                </div>
                            ) : null}
                        </section>
                    </div>
                </CanvasOverlayLayerProvider>
            </main>
            {previsNodeId && activePrevisScene ? (
                <CanvasFullscreenLayer title="世界引擎" description="准备场景、镜头与空间控制。">
                    <CanvasPrevisWorkbench
                        open
                        canvasId={projectId}
                        scene={activePrevisScene}
                        imageNodes={nodes.filter((node) => node.type === CanvasNodeType.Image && Boolean(node.metadata?.content || node.metadata?.storageKey))}
                        initialMode={dramaPrevisEntry?.nodeId === previsNodeId ? dramaPrevisEntry.mode : undefined}
                        onClose={() => {
                            setPrevisNodeId(null);
                            setDramaPrevisEntry(null);
                        }}
                        onChange={savePrevisScene}
                        onApply={applyPrevisOutput}
                        onAddToCanvas={addPrevisToCanvas}
                        onDeleteImageNode={(nodeId) => deleteNodes(new Set([nodeId]))}
                        onFlush={() => flushCanvasStorePersistence()}
                        onboardingScope={previsOnboardingScope}
                    />
                </CanvasFullscreenLayer>
            ) : cutNode ? (
                <CanvasFullscreenLayer title="在线剪辑" description="正在读取画布素材和本机剪辑稿。">
                    <CanvasCutEditor
                        key={canvasCutKey(canvasStorageScope, projectId, cutNode.id)}
                        canvasId={projectId}
                        nodeId={cutNode.id}
                        title={cutNode.title === "在线剪辑" ? currentProject?.title || "画布" : cutNode.title}
                        nodes={nodes}
                        connections={connections}
                        onClose={() => {
                            setCutNodeId(null);
                            void queryClient.invalidateQueries({ queryKey: ["canvas-cut", canvasCutKey(canvasStorageScope, projectId, cutNode.id)] });
                        }}
                        onAddToCanvas={async (file) => {
                            const preferred = { x: cutNode.position.x + cutNode.width + 96, y: cutNode.position.y + (cutNode.height - VIDEO_NODE_MAX_SIZE.height) / 2 };
                            const area = findAvailableGenerationGroupPosition(nodesRef.current, preferred, VIDEO_NODE_MAX_SIZE);
                            return Boolean(await createFileNode(file, { x: area.x + VIDEO_NODE_MAX_SIZE.width / 2, y: area.y + VIDEO_NODE_MAX_SIZE.height / 2 }));
                        }}
                    />
                </CanvasFullscreenLayer>
            ) : null}
        </CanvasNodeResizeMotionProvider>
    );
}
