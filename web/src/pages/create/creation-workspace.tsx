import { ImageSizePicker } from "@/components/image-size-picker";
import { workspaceTeamId } from "@/lib/workspace-routes";
import { ImageParameterFields } from "@/components/image-parameter-fields";
import { imageResolutionUsesQuality, imageSizePresets } from "@/lib/image-size-presets";
import { createPortal } from "react-dom";
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type PointerEvent, type ReactNode, type RefObject } from "react";
import { App, Button, Dropdown, Popover } from "antd";
import { ArrowLeftRight, AtSign, BookOpen, ImagePlus } from "lucide-react";
import type { FrameSlot, useCreationFrames } from "./creation-video-frames";
import type { useCreationSkills } from "./use-creation-skills";
import { useTranslation } from "react-i18next";
import { useWorkspaceTopBarMount } from "@/components/layout/workspace-top-bar-extension";
import { Tooltip } from "@/components/ui/base/tooltip";
import { Reorder, motion, useReducedMotion } from "motion/react";
import type { Transition } from "motion/react";
import type { ThinkingLevel, ThinkingRequest } from "@/lib/text-thinking";
import { ThinkingLevelSlider } from "@/components/thinking-level-slider";
import { ArrowUp, ChevronDown, ChevronLeft, ChevronRight, Clapperboard, Film, History, Image as ImageIcon, LoaderCircle, Maximize2, MessageSquareText, Minimize2, Plus, SlidersHorizontal, Trash2, Waves, X, Orbit, PenLine, Music2 } from "lucide-react";

import { WorkingGlow } from "@/components/ai/working-indicator";
import { formatVideoResolutionLabel as videoResolutionLabel } from "@/lib/video-generation-options";
import { CanvasResourceMentionTextarea, type CanvasResourceMentionTextareaActions } from "@/components/canvas/canvas-resource-mention-textarea";
import { VoiceRecordingButton } from "@/components/conversation/voice-recording-button";
import { HoverBorderGradient } from "@/components/ui/aceternity/hover-border-gradient";
import { SpotlightSurface } from "@/components/ui/aceternity/spotlight-surface";
import { ModelPicker } from "@/components/model-picker";
import { CreditSymbol, requestCreditCost } from "@/constant/credits";
import { AudioSettingsPanel } from "@/components/audio-settings-panel";
import { canvasThemes } from "@/lib/canvas-theme";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import type { CanvasAudioSettingKey } from "@/components/canvas/canvas-audio-settings-popover";
import { ASSET_CATEGORY_LABELS } from "@/lib/asset-category";
import { formatShotOrdinal } from "@/lib/shot-label";
import { buildImageResolutionOptions, formatImageResolutionSize, supportsImageResolutionPresets } from "@/lib/image-resolution-tiers";
import { videoDurationOptions, type ImageCapabilityConfig, type VideoCapabilityConfig } from "@/lib/model-capabilities";
import { preserveVideoSettings as normalizeVideoValue } from "@/lib/media-settings";
import { mediaSettingIssues } from "@/lib/media-settings";
import { MediaSettingsNotice } from "@/components/media-settings-notice";
import { mergedImageCapabilityConfig, type ModelRequirements } from "@/lib/model-selection";
import { imageQualityLabel } from "@/lib/image-quality";
import { modelQuoteDescription, modelQuoteRequest } from "@/lib/model-pricing";
import { quoteModel, type LogicalModelQuote } from "@/services/api/logical-models";
import { modelOptionName, resolveModelChannel, type AiConfig } from "@/stores/use-config-store";
import { useUserStore } from "@/stores/use-user-store";
import { useGenerationBatchLimit, batchQuoteTotal } from "@/lib/generation-batch-limit";
import type { PromptOptimizerProvider } from "@/lib/plugins/plugin-types";
import { buildCreationMentionReferences, type CreationReference, type CreationReferenceLimits } from "./creation-references";
import { useCreationMentionLibrary } from "./use-creation-mention-library";
import type { AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { creationLibrarySelectionToAttachments, creationPickerMode } from "./creation-library";
import { hasCreationReferenceDrop, readCreationReferenceDrop, type CreationReferenceDrop } from "./creation-reference-drop";
import { creationAttachmentKind, type CreationAttachment, type CreationMode } from "./creation-assets";
import { countOptions, modeLabels, qualityOptions, resolutionOptions, type CreationShotRailEntry } from "./creation-types";
import { creationMessageNeedsResultSync } from "./creation-conversations";
import "@/styles/features/creation-composer.css";
import "./creation-product.css";
import "./creation-scrollbars.css";
import { CreationAttachmentThumbnail, CreationMediaPreviewModal } from "./creation-attachment-preview";

const CanvasPromptOptimizerDrawer = lazy(() => import("@/components/canvas/canvas-prompt-optimizer-drawer").then((module) => ({ default: module.CanvasPromptOptimizerDrawer })));

export const creationAssetCategoryLabels: Record<string, string> = { all: "全部素材", ...ASSET_CATEGORY_LABELS };

export function CreationWorkspaceToolbar({
    shots,
    onJumpToShot,
    onNewConversation,
    onOpenHistory,
    onContinueCanvas,
    openingCanvas,
}: {
    shots: CreationShotRailEntry[];
    onJumpToShot: (shot: CreationShotRailEntry) => void;
    onNewConversation: () => void;
    onOpenHistory: () => void;
    onContinueCanvas: () => void;
    openingCanvas: boolean;
}) {
    const [railOpen, setRailOpen] = useState(false);
    const railRef = useRef<HTMLDivElement>(null);
    useEffect(() => {
        if (!railOpen) return;
        const onPointerDown = (event: MouseEvent) => {
            if (railRef.current && !railRef.current.contains(event.target as Node)) setRailOpen(false);
        };
        window.addEventListener("mousedown", onPointerDown);
        return () => window.removeEventListener("mousedown", onPointerDown);
    }, [railOpen]);
    const mount = useWorkspaceTopBarMount();
    const toolbar = (
        <header className="creation-thread-toolbar">
            <div className="creation-toolbar-shots" ref={railRef}>
                <button type="button" className="creation-rail-trigger" aria-expanded={railOpen} aria-haspopup="listbox" onClick={() => setRailOpen((open) => !open)}>
                    <Clapperboard />
                    镜头时间线{shots.length > 0 ? <em className="creation-rail-count">{shots.length}</em> : null}
                </button>
                {railOpen ? (
                    <div className="creation-rail-pop" role="listbox" aria-label="镜头时间线">
                        <div className="creation-rail-pop-head">
                            <span className="creation-rail-pop-title">
                                镜头时间线<small>{shots.length ? `共 ${shots.length} 镜` : "空轨道"}</small>
                            </span>
                            <button type="button" className="creation-rail-pop-close" aria-label="关闭镜头列表" onClick={() => setRailOpen(false)}>
                                <X />
                            </button>
                        </div>
                        {shots.length ? (
                            <ol className="creation-rail-list">
                                {shots.map((shot) => {
                                    const resultStatus = shot.result?.status;
                                    const resultNeedsSync = Boolean(shot.result && creationMessageNeedsResultSync(shot.result));
                                    const statusLabel = resultStatus === "done" ? "完成" : resultNeedsSync ? "待同步" : resultStatus === "error" ? "生成失败" : resultStatus === "pending" ? "生成中" : resultStatus === "cancelled" ? "已停止" : "待生成";
                                    return (
                                        <li key={shot.key}>
                                            <button
                                                type="button"
                                                role="option"
                                                aria-selected="false"
                                                className="creation-rail-row"
                                                onClick={() => {
                                                    setRailOpen(false);
                                                    onJumpToShot(shot);
                                                }}
                                            >
                                                <span className="creation-rail-row-shot">{formatShotOrdinal(shot.ordinal - 1)}</span>
                                                <span className="creation-rail-row-prompt">{shot.user.content || "视频镜头"}</span>
                                                <span className={`creation-rail-row-state is-${resultNeedsSync ? "sync" : resultStatus || "idle"}`}>{statusLabel}</span>
                                            </button>
                                        </li>
                                    );
                                })}
                            </ol>
                        ) : (
                            <p className="creation-rail-empty">在下方发送一条视频消息，就会自动成为第 1 镜。</p>
                        )}
                    </div>
                ) : null}
            </div>
            <div className="creation-toolbar-actions">
                <Button size="small" loading={openingCanvas} onClick={onContinueCanvas}>
                    画布中继续
                </Button>
                <Tooltip title="新建创作">
                    <button type="button" aria-label="新建创作" className="creation-toolbar-action" onClick={onNewConversation}>
                        <Plus />
                    </button>
                </Tooltip>
                <Tooltip title="历史对话">
                    <button type="button" aria-label="查看历史对话" className="creation-toolbar-action" onClick={onOpenHistory}>
                        <History />
                    </button>
                </Tooltip>
            </div>
        </header>
    );
    if (mount) return createPortal(toolbar, mount);
    if (mount === null) return null;
    return toolbar;
}

type ComposerProps = {
    variant: "empty" | "thread";
    mode: CreationMode;
    prompt: string;
    setPrompt: (value: string) => void;
    busy: boolean;
    generationActive: boolean;
    referenceReplacementBusy: boolean;
    referenceDropBusy: boolean;
    onReferenceDrop: (drop: CreationReferenceDrop, slot?: FrameSlot) => void;
    frames?: ReturnType<typeof useCreationFrames>;
    onPickFrame?: (slot: FrameSlot) => void;
    skills?: ReturnType<ReturnType<typeof useCreationSkills>["selection"]>;
    onAddMentionAsset?: (item: AssetLibraryPickerItem, attachment: CreationAttachment) => boolean;
    attachments: CreationAttachment[];
    referenceIssue?: string;
    referenceImageSize?: { width: number; height: number };
    maxReferences: number;
    references: CreationReference[];
    onRemoveAttachment: (id: string) => void;
    onClearAttachments: () => void;
    onClearComposer: () => void;
    onReorderAttachments: (attachments: CreationAttachment[]) => void;
    onReplaceAttachment: (targetAttachmentId: string, replacement: CreationAttachment) => void;
    onReplaceReferenceFiles: (targetAttachmentId: string, files: File[]) => void;
    onOpenLibrary: () => void;
    onModeChange: (mode: CreationMode) => void;
    modePicker?: ReactNode;
    model: string;
    modelRequirements: ModelRequirements;
    videoProfile: VideoCapabilityConfig;
    videoReferenceLimits?: CreationReferenceLimits;
    imageProfile: ImageCapabilityConfig;
    config: AiConfig;
    onModelChange: (value: string) => void;
    ratio: string;
    setRatio: (value: string) => void;
    seconds: string;
    setSeconds: (value: string) => void;
    quality: string;
    setQuality: (value: string) => void;
    imageResolution: string;
    setImageResolution: (value: string) => void;
    imageParameters?: string;
    setImageParameters: (value: string) => void;
    setTransparentBackground: (value: string) => void;
    videoQuality: string;
    setVideoQuality: (value: string) => void;
    count: string;
    setCount: (value: string) => void;
    onAudioConfigChange: (key: CanvasAudioSettingKey, value: string) => void;
    textStreaming: boolean;
    setTextStreaming: (value: boolean) => void;
    /** 当前模型可选的思考档位；为空时不显示思考控件。 */
    textThinkingLevels: ThinkingLevel[];
    /** 当前生效档位；空字符串表示跟随模型默认且模型没有声明默认值。 */
    textThinkingLevel: ThinkingLevel | "";
    textThinkingRequest: ThinkingRequest;
    setTextThinkingLevel: (value: ThinkingRequest) => void;
    promptOptimizerProvider: PromptOptimizerProvider | null;
    composerFocusRef: RefObject<HTMLTextAreaElement | null>;
    onPromptFocus: () => void;
    placeholderOverride?: string;
    onSubmit: () => void;
};

type CreationReferenceFilter = "all" | "image" | "video" | "audio" | "file";

const CREATION_PROMPT_MIN_HEIGHT = 48;
const CREATION_PROMPT_MAX_HEIGHT = 300;

function clampCreationPromptHeight(height: number) {
    return Math.min(CREATION_PROMPT_MAX_HEIGHT, Math.max(CREATION_PROMPT_MIN_HEIGHT, Math.ceil(height)));
}

export function CreationComposer(props: ComposerProps) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const audioTheme = canvasThemes[useActiveTheme()];
    const [referenceDragOver, setReferenceDragOver] = useState(false);
    const [previewUrl, setPreviewUrl] = useState("");
    const [previewStorageKey, setPreviewStorageKey] = useState<string | undefined>(undefined);
    const [previewType, setPreviewType] = useState<"image" | "video">("image");
    const [promptOptimizerOpen, setPromptOptimizerOpen] = useState(false);
    const [promptHeight, setPromptHeight] = useState(CREATION_PROMPT_MIN_HEIGHT);
    const [referenceFilter, setReferenceFilter] = useState<CreationReferenceFilter>("all");
    const [canDragReferences, setCanDragReferences] = useState(false);
    const [dropTargetReferenceId, setDropTargetReferenceId] = useState<string | null>(null);
    const attachmentTrackRef = useRef<HTMLUListElement>(null);
    const mentionActions = useRef<CanvasResourceMentionTextareaActions | null>(null);
    const controlsRef = useRef<HTMLDivElement>(null);
    const [moreControls, setMoreControls] = useState(false);
    const reducedMotion = useReducedMotion();
    const cardDragRef = useRef<{ startX: number; startY: number; moved: boolean } | null>(null);
    const suppressAttachmentClickRef = useRef(false);
    const [trackState, setTrackState] = useState({ canScrollLeft: false, canScrollRight: false, isExpanded: true, isDragging: false });
    const previousAttachmentCountRef = useRef(0);
    const interactionBusy = props.busy || props.referenceReplacementBusy || props.referenceDropBusy;
    // 创作页张数等于拆单数，上限按账号同时任务数，硬上限仍为 15。
    const imageBatchLimit = Math.min(15, useGenerationBatchLimit());
    const settingsError = mediaSettingIssues(props.config, props.mode, props.model)
        .map((item) => item.message)
        .join("；");
    const canSubmit = Boolean(props.prompt.trim()) && !interactionBusy && !settingsError && !props.referenceIssue;
    const handleSubmit = () => props.onSubmit();
    const creditsEnabled = useUserStore((state) => state.features.creditsEnabled);
    const userId = useUserStore((state) => state.user?.id);
    const priceChannel = resolveModelChannel(props.config, props.model);
    // 实际提交单数与 index.tsx 的 taskCount 同样 clamp。
    const imageTaskCount = Math.max(1, Math.min(imageBatchLimit, Math.floor(Number(props.count)) || 1));
    // 服务端按单任务报价，图片按每单 1 张询价，显示时再乘实际单数；同时忽略 props.config.count 的变更避免切换张数触发多余重询价。
    const quoteRequirements = useMemo(() => (props.mode === "image" ? { ...props.modelRequirements, options: { ...props.modelRequirements.options, count: 1 } } : props.modelRequirements), [props.mode, props.modelRequirements]);
    const quoteRequestCandidate = props.referenceIssue ? undefined : modelQuoteRequest(props.config, props.model, props.mode, quoteRequirements);
    const quoteRequestKey = quoteRequestCandidate ? JSON.stringify(quoteRequestCandidate) : "";
    // eslint-disable-next-line react-hooks/exhaustive-deps
    const quoteRequest = useMemo(() => quoteRequestCandidate, [quoteRequestKey]);
    const [routeQuote, setRouteQuote] = useState<LogicalModelQuote | null>(null);
    const canOptimizePrompt = Boolean(props.promptOptimizerProvider) && (props.mode === "image" || props.mode === "video");
    const optimizerReferences = props.references.filter((reference) => reference.active && reference.kind !== "skill");
    const credits = requestCreditCost({
        channelMode: priceChannel.scope === "system" ? "remote" : "local",
        modelCosts: priceChannel.modelCosts,
        model: modelOptionName(props.model),
        count: props.mode === "image" ? imageTaskCount : 1,
        seconds: props.mode === "video" ? props.seconds : 1,
        capability: props.mode,
        config: props.config,
        requirements: props.modelRequirements,
    });
    useEffect(() => {
        if (!userId || !creditsEnabled || !quoteRequest) {
            setRouteQuote(null);
            return;
        }
        const controller = new AbortController();
        setRouteQuote(null);
        quoteModel(quoteRequest, controller.signal)
            .then(({ quote }) => setRouteQuote(quote))
            .catch(() => {
                if (!controller.signal.aborted) setRouteQuote(null);
            });
        return () => controller.abort();
    }, [creditsEnabled, quoteRequest, userId]);
    const generationCredits = routeQuote ? batchQuoteTotal(routeQuote.amountMicrocredits, props.mode === "image" ? imageTaskCount : 1) : credits;
    const showCost = !props.referenceIssue && creditsEnabled && generationCredits !== null && generationCredits !== undefined;
    const formattedCredits = generationCredits?.toLocaleString("zh-CN", { maximumFractionDigits: 6 });
    const actionLabel = props.referenceReplacementBusy
        ? t("create.composer.replacingReference")
        : interactionBusy || (props.generationActive && !canSubmit)
          ? t("create.composer.generating")
          : showCost
            ? t("create.composer.sendWithCost", { prefix: !userId || routeQuote?.estimated ? t("create.composer.estimatedCost") : t("create.composer.chargedCost"), credits: formattedCredits })
            : t("create.composer.send");
    // Send-button working state must span the WHOLE generation (not just the
    // submit-lock window): spinner + glow stay while a message is pending and
    // the composer is empty; typing a next prompt returns the arrow so the
    // user knows a new send is possible.
    const showWorkingSpinner = interactionBusy || (props.generationActive && !canSubmit);
    const showWorkingGlow = props.generationActive && !canSubmit;
    const placeholder = props.mode === "text" ? t("create.composer.placeholderText") : props.mode === "image" ? t("create.composer.placeholderImage") : props.mode === "audio" ? t("create.composer.placeholderAudio") : t("create.composer.placeholderVideo");
    const emptyPlaceholder = t("create.composer.emptyPlaceholder");
    const pickerMode = creationPickerMode(props.mode, Boolean(props.frames?.active), Boolean(workspaceTeamId));
    const mentionLibrary = useCreationMentionLibrary(workspaceTeamId ? undefined : userId, pickerMode);
    const referencesSupported = !workspaceTeamId || props.mode !== "image" || props.imageProfile.references.maxImages > 0;
    const teamTextLibrary = Boolean(workspaceTeamId) && props.mode === "text";
    const libraryAction = teamTextLibrary ? t("create.library.insertText") : t("create.composer.addReferences");
    const canAddMoreReferences = pickerMode === "media" || teamTextLibrary || (referencesSupported && props.attachments.length < props.maxReferences);
    const addReferenceLabel = interactionBusy
        ? props.referenceReplacementBusy
            ? t("create.composer.replacingReference")
            : t("create.composer.cannotAddReferences")
        : canAddMoreReferences
          ? libraryAction
          : t("create.composer.maxReferences", { count: props.maxReferences });
    const handlePromptContentSizeChange = useCallback((naturalHeight: number) => {
        const nextHeight = clampCreationPromptHeight(naturalHeight);
        setPromptHeight((currentHeight) => (currentHeight === nextHeight ? currentHeight : nextHeight));
    }, []);
    const referenceCounts = useMemo(
        () =>
            props.attachments.reduce(
                (counts, attachment) => {
                    const kind = creationAttachmentKind(attachment);
                    counts[kind] += 1;
                    return counts;
                },
                { image: 0, video: 0, audio: 0, file: 0 },
            ),
        [props.attachments],
    );
    const visibleAttachments = useMemo(() => (referenceFilter === "all" ? props.attachments : props.attachments.filter((attachment) => creationAttachmentKind(attachment) === referenceFilter)), [props.attachments, referenceFilter]);
    const imageSettingsSupported = props.imageProfile.size.parameter !== "none" || props.imageProfile.quality.supported || imageBatchLimit > 1;
    const showClear = Boolean(props.prompt.trim() || props.attachments.length || props.references.some((reference) => reference.active));
    const updateControlsScroll = useCallback(() => {
        const controls = controlsRef.current;
        if (controls) setMoreControls(controls.scrollWidth - controls.scrollLeft - controls.clientWidth > 1);
    }, []);
    useEffect(() => {
        const controls = controlsRef.current;
        if (!controls) return;
        updateControlsScroll();
        if (typeof ResizeObserver === "undefined") return;
        const observer = new ResizeObserver(updateControlsScroll);
        observer.observe(controls);
        for (const control of controls.children) observer.observe(control);
        return () => observer.disconnect();
    }, [updateControlsScroll, props.mode, props.model, props.frames?.selection.mode, props.attachments.length, props.skills !== undefined, canOptimizePrompt, showClear]);
    const updateTrackScrollState = useCallback(() => {
        const track = attachmentTrackRef.current;
        if (!track) return;
        setTrackState((current) => ({
            ...current,
            canScrollLeft: track.scrollLeft > 1,
            canScrollRight: track.scrollLeft + track.clientWidth < track.scrollWidth - 1,
        }));
    }, []);
    const setReferencePanelExpanded = useCallback((isExpanded: boolean) => {
        setTrackState((current) => ({ ...current, isExpanded }));
        if (!isExpanded) setReferenceFilter("all");
    }, []);
    useEffect(() => {
        const hadAttachments = previousAttachmentCountRef.current > 0;
        if (!props.attachments.length) setReferencePanelExpanded(false);
        else if (!hadAttachments) setReferencePanelExpanded(true);
        previousAttachmentCountRef.current = props.attachments.length;
        updateTrackScrollState();
    }, [props.attachments.length, setReferencePanelExpanded, updateTrackScrollState]);
    useEffect(() => {
        const query = window.matchMedia("(hover: hover) and (pointer: fine)");
        const update = () => setCanDragReferences(query.matches);
        update();
        query.addEventListener("change", update);
        return () => query.removeEventListener("change", update);
    }, []);
    useEffect(() => {
        const frame = window.requestAnimationFrame(updateTrackScrollState);
        return () => window.cancelAnimationFrame(frame);
    }, [referenceFilter, trackState.isExpanded, updateTrackScrollState, visibleAttachments.length]);
    const beginCardDrag = (event: PointerEvent<HTMLElement>) => {
        if (event.button !== 0 || interactionBusy || !trackState.isExpanded) return;
        if ((event.target as HTMLElement).closest(".creation-reference-card-remove")) return;
        cardDragRef.current = { startX: event.clientX, startY: event.clientY, moved: false };
    };
    const endCardDrag = (event: PointerEvent<HTMLElement>) => {
        const drag = cardDragRef.current;
        if (!drag) return;
        cardDragRef.current = null;
        if (drag.moved) {
            suppressAttachmentClickRef.current = true;
            window.setTimeout(() => {
                suppressAttachmentClickRef.current = false;
            }, 0);
        }
        if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
        setTrackState((current) => ({ ...current, isDragging: false }));
    };
    const moveCardDrag = (event: PointerEvent<HTMLElement>) => {
        const drag = cardDragRef.current;
        if (!drag || drag.moved) return;
        if (Math.hypot(event.clientX - drag.startX, event.clientY - drag.startY) <= 4) return;
        drag.moved = true;
        setTrackState((current) => ({ ...current, isDragging: true, isExpanded: true }));
    };
    const previewAttachment = (type: "image" | "video", url: string, storageKey?: string) => {
        if (suppressAttachmentClickRef.current || cardDragRef.current?.moved) return;
        setPreviewType(type);
        setPreviewStorageKey(storageKey);
        setPreviewUrl(url);
    };
    const reorderVisibleAttachments = useCallback(
        (next: CreationAttachment[]) => {
            if (referenceFilter === "all") {
                props.onReorderAttachments(next);
                return;
            }
            const visibleIds = new Set(visibleAttachments.map((attachment) => attachment.id));
            const reordered = [...next];
            props.onReorderAttachments(props.attachments.map((attachment) => (visibleIds.has(attachment.id) ? reordered.shift() || attachment : attachment)));
        },
        [props.attachments, props.onReorderAttachments, referenceFilter, visibleAttachments],
    );
    useEffect(() => {
        if (!canOptimizePrompt) setPromptOptimizerOpen(false);
    }, [canOptimizePrompt]);

    const scrollAttachmentTrack = (direction: -1 | 1) => {
        const track = attachmentTrackRef.current;
        if (!track) return;
        track.scrollBy({ left: direction * Math.max(track.clientWidth * 0.72, 120), behavior: "smooth" });
        window.setTimeout(updateTrackScrollState, 180);
    };
    const imageReferenceAtPoint = (x: number, y: number) => {
        for (const element of document.elementsFromPoint(x, y)) {
            const chip = element.closest<HTMLElement>("[data-mention-reference-id]");
            const referenceId = chip?.dataset.mentionReferenceId;
            const reference = referenceId ? props.references.find((item) => item.id === referenceId) : undefined;
            if (reference?.kind === "image" && reference.attachmentId) return reference;
        }
        return undefined;
    };
    // 首页空态嵌在 CreationModeCard 里：外框、投影和悬停描边由卡片统一提供。指针高光也关掉，
    // 否则高光停在页签下沿，会把选中页签和内容面切成两块。
    const embedded = props.variant === "empty";
    const { frames, skills } = props;
    const showFrames = frames?.active && props.attachments.length <= 2 && props.attachments.every((item) => creationAttachmentKind(item) === "image");
    const selectMention = (reference: CreationReference) => {
        if (!reference.assetId || !props.onAddMentionAsset) return reference;
        const asset = mentionLibrary.items.find((item) => item.id === reference.assetId);
        if (!asset || asset.status === "archived") {
            void message.warning(t("create.library.selectionMissing"));
            return;
        }
        if (asset.kind === "text") return { ...reference, mentionToken: asset.data.content };
        const existing = props.references.find((ref) => ref.attachmentId === reference.id || (ref.attachmentId && reference.storageKey && ref.storageKey === reference.storageKey));
        if (existing) return existing;
        const item = { id: asset.id, title: asset.title, asset, category: asset.category || "other", kindLabel: asset.kind };
        try {
            const [attachment] = creationLibrarySelectionToAttachments([asset.id], [item], pickerMode, props.videoReferenceLimits, Boolean(workspaceTeamId));
            if (frames?.active && props.attachments.length >= 2) {
                void message.warning(t("create.composer.framesOnly"));
                return;
            }
            if (!props.onAddMentionAsset(item, attachment)) return;
            return buildCreationMentionReferences([], [...props.attachments, attachment]).find((ref) => ref.attachmentId === attachment.id);
        } catch (error) {
            void message.warning(error instanceof Error ? error.message : t("create.composer.referenceUnreadable"));
        }
    };
    const referenceModes = [
        { key: "auto", label: t("create.composer.autoMode") },
        { key: "all", label: t("create.composer.allMode") },
        { key: "frames", label: t("create.composer.framesMode") },
    ] as const;
    const surface = (
        <SpotlightSurface
            className={`creation-chat-composer is-${props.variant}${referenceDragOver ? " is-reference-drag-over" : ""}`}
            contentClassName="contents"
            spotlightColor={embedded ? "transparent" : "color-mix(in srgb, var(--user-ink) 12%, transparent)"}
            spotlightRadius={280}
            onDragOver={(event) => {
                if (!hasCreationReferenceDrop(event.dataTransfer)) return;
                if (event.defaultPrevented) {
                    setReferenceDragOver(false);
                    return;
                }
                event.preventDefault();
                event.dataTransfer.dropEffect = interactionBusy ? "none" : "copy";
                setReferenceDragOver(!interactionBusy);
            }}
            onDragLeave={(event) => {
                if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) setReferenceDragOver(false);
            }}
            onDrop={(event) => {
                setReferenceDragOver(false);
                // 引用标签已处理的文件替换不能再追加一遍。
                if (event.defaultPrevented || !hasCreationReferenceDrop(event.dataTransfer)) return;
                event.preventDefault();
                event.stopPropagation();
                if (interactionBusy) return;
                const drop = readCreationReferenceDrop(event.dataTransfer);
                if (drop) props.onReferenceDrop(drop);
            }}
        >
            {referenceDragOver || props.referenceDropBusy ? (
                <div className="creation-reference-drop-hint" role="status">
                    {props.referenceDropBusy ? t("create.composer.dropBusy") : t("create.composer.dropHint")}
                </div>
            ) : null}
            <div className="creation-chat-writing-surface">
                <div className="creation-chat-editor">
                    {skills?.selected.length ? (
                        <div className="flex flex-wrap gap-1.5 pb-1">
                            {skills.selected.map(({ id, name }) => (
                                <button
                                    key={id}
                                    type="button"
                                    className="inline-flex min-w-0 max-w-full items-center gap-1 rounded-md bg-foreground/5 px-2 py-1 text-xs text-foreground/80 hover:bg-foreground/10"
                                    aria-label={t("create.composer.removeSkill", { name })}
                                    disabled={interactionBusy}
                                    onClick={() => skills.toggle(id)}
                                >
                                    <BookOpen className="size-3 shrink-0" />
                                    <span className="truncate">{name}</span>
                                    <X className="size-3 shrink-0" />
                                </button>
                            ))}
                        </div>
                    ) : null}
                    <div className="creation-chat-editor-input" style={props.variant === "empty" ? { height: promptHeight } : undefined}>
                        <CanvasResourceMentionTextarea
                            key={userId}
                            ref={props.composerFocusRef}
                            actionsRef={mentionActions}
                            value={props.prompt}
                            references={props.references}
                            mentionMenuWidth={400}
                            sendOnEnter
                            onFocus={props.onPromptFocus}
                            onChange={props.setPrompt}
                            onSubmit={handleSubmit}
                            onContentSizeChange={props.variant === "empty" ? handlePromptContentSizeChange : undefined}
                            containerClassName={`creation-chat-mention-container${props.variant === "empty" ? " h-full" : ""}`}
                            className="creation-chat-mention-editor creation-scrollbar"
                            includeAssetLibrary={!workspaceTeamId}
                            mentionLibrary={workspaceTeamId ? undefined : mentionLibrary}
                            onSelectReference={!workspaceTeamId ? selectMention : undefined}
                            style={{ color: "var(--creation-text)" }}
                            placeholder={props.placeholderOverride || (props.variant === "empty" ? emptyPlaceholder : placeholder)}
                            aria-label={t("create.composer.promptAria")}
                            spellCheck
                            disabled={interactionBusy}
                            activeDropReferenceId={dropTargetReferenceId}
                            onReferenceFilesDrop={(reference, files) => {
                                const target = props.references.find((item) => item.id === reference.id);
                                if (target?.attachmentId) props.onReplaceReferenceFiles(target.attachmentId, files);
                            }}
                        />
                    </div>
                    {showFrames && frames ? (
                        <div className="creation-frame-pair" role="group" aria-label={t("create.composer.framesMode")}>
                            {(["first", "last"] as const).map((slot) => {
                                const item = frames[slot];
                                const frame = t(slot === "first" ? "create.composer.firstFrame" : "create.composer.lastFrame");
                                const action = t(item ? "create.composer.replaceFrame" : "create.composer.pickFrame", { frame });
                                return (
                                    <div
                                        key={slot}
                                        className="creation-frame-slot"
                                        onDragOver={(event) => {
                                            if (!hasCreationReferenceDrop(event.dataTransfer)) return;
                                            event.preventDefault();
                                            event.dataTransfer.dropEffect = interactionBusy ? "none" : "copy";
                                        }}
                                        onDrop={(event) => {
                                            if (!hasCreationReferenceDrop(event.dataTransfer)) return;
                                            event.preventDefault();
                                            if (interactionBusy) return;
                                            const drop = readCreationReferenceDrop(event.dataTransfer);
                                            if (drop?.kind === "files" && (drop.files.length !== 1 || !drop.files[0].type.startsWith("image/"))) {
                                                void message.warning(t("create.composer.dropSingleFrame"));
                                                return;
                                            }
                                            if (drop) props.onReferenceDrop(drop, slot);
                                        }}
                                    >
                                        {item ? <CreationAttachmentThumbnail item={item} onPreview={previewAttachment} onRemove={props.onRemoveAttachment} /> : null}
                                        <button type="button" aria-label={action} title={action} disabled={interactionBusy} onClick={() => props.onPickFrame?.(slot)}>
                                            {item ? <ImagePlus /> : <Plus />}
                                            <span>{frame}</span>
                                        </button>
                                    </div>
                                );
                            })}
                            <button
                                type="button"
                                title={t("create.composer.swapFrames")}
                                aria-label={t("create.composer.swapFrames")}
                                disabled={interactionBusy || !frames.first || !frames.last}
                                onClick={() => {
                                    if (!frames.first || !frames.last) return;
                                    frames.setSelection({ mode: "frames", first: frames.last.id, last: frames.first.id });
                                    props.onReorderAttachments([frames.last, frames.first]);
                                }}
                            >
                                <ArrowLeftRight />
                            </button>
                        </div>
                    ) : props.attachments.length ? (
                        <div className={`creation-reference-panel${trackState.isExpanded ? " is-expanded" : ""}`} aria-busy={interactionBusy}>
                            {trackState.isExpanded ? (
                                <div className="creation-reference-panel-header">
                                    <div className="creation-reference-filter-tabs" role="group" aria-label={t("create.composer.filterReferences")}>
                                        {(
                                            [
                                                { id: "all", label: t("create.composer.all"), count: props.attachments.length },
                                                { id: "image", label: t("create.composer.image"), count: referenceCounts.image },
                                                { id: "video", label: t("create.composer.video"), count: referenceCounts.video },
                                                { id: "audio", label: t("create.composer.audio"), count: referenceCounts.audio },
                                                { id: "file", label: t("create.composer.file"), count: referenceCounts.file },
                                            ] as const
                                        ).map((filter) => (
                                            <button key={filter.id} type="button" aria-pressed={referenceFilter === filter.id} className={referenceFilter === filter.id ? "is-active" : undefined} onClick={() => setReferenceFilter(filter.id)}>
                                                {filter.label}
                                                {filter.count ? ` (${filter.count})` : ""}
                                            </button>
                                        ))}
                                    </div>
                                    <div className="creation-reference-panel-actions">
                                        {props.attachments.length ? (
                                            <button type="button" onClick={props.onClearAttachments} disabled={interactionBusy}>
                                                {t("create.composer.clearAll")}
                                            </button>
                                        ) : null}
                                        <Tooltip title={t("create.composer.collapseReferences")}>
                                            <button type="button" className="creation-reference-panel-collapse" onClick={() => setReferencePanelExpanded(false)} aria-label={t("create.composer.collapseReferences")}>
                                                <Minimize2 aria-hidden="true" />
                                            </button>
                                        </Tooltip>
                                    </div>
                                </div>
                            ) : null}
                            <div className="creation-reference-track-wrapper">
                                <div className="creation-reference-stack-shell">
                                    {trackState.canScrollLeft ? (
                                        <button
                                            type="button"
                                            className="creation-reference-track-button is-left"
                                            onClick={() => scrollAttachmentTrack(-1)}
                                            aria-label={t("create.composer.previousReferences")}
                                            title={t("create.composer.previousReferences")}
                                        >
                                            <ChevronLeft aria-hidden="true" />
                                        </button>
                                    ) : null}
                                    <Reorder.Group<CreationAttachment[]>
                                        as="ul"
                                        ref={attachmentTrackRef}
                                        className={`creation-reference-track${trackState.isExpanded ? " is-expanded" : ""}${trackState.isDragging ? " is-dragging" : ""}${visibleAttachments.length ? "" : " is-empty"}`}
                                        axis="x"
                                        values={visibleAttachments}
                                        onReorder={reorderVisibleAttachments}
                                        layoutScroll
                                        role="list"
                                        aria-label={t("create.composer.referencesTrack")}
                                        onScroll={updateTrackScrollState}
                                    >
                                        {visibleAttachments.map((item) => (
                                            <Reorder.Item<CreationAttachment>
                                                key={item.id}
                                                value={item}
                                                layout="position"
                                                drag={trackState.isExpanded && canDragReferences && !interactionBusy}
                                                className="creation-reference-stack-card"
                                                onPointerDown={beginCardDrag}
                                                onPointerMove={moveCardDrag}
                                                onPointerUp={endCardDrag}
                                                onPointerCancel={endCardDrag}
                                                onDragStart={() => {
                                                    setDropTargetReferenceId(null);
                                                    setTrackState((current) => ({ ...current, isDragging: true, isExpanded: true }));
                                                }}
                                                onDrag={(_, info) => {
                                                    if (creationAttachmentKind(item) !== "image") return;
                                                    const target = imageReferenceAtPoint(info.point.x, info.point.y);
                                                    setDropTargetReferenceId(target?.attachmentId !== item.id ? target?.id || null : null);
                                                }}
                                                onDragEnd={(_, info) => {
                                                    const target = creationAttachmentKind(item) === "image" ? imageReferenceAtPoint(info.point.x, info.point.y) : undefined;
                                                    setDropTargetReferenceId(null);
                                                    setTrackState((current) => ({ ...current, isDragging: false, isExpanded: true }));
                                                    if (target?.attachmentId && target.attachmentId !== item.id) props.onReplaceAttachment(target.attachmentId, item);
                                                }}
                                            >
                                                <CreationAttachmentThumbnail item={item} onPreview={previewAttachment} onRemove={props.onRemoveAttachment} />
                                            </Reorder.Item>
                                        ))}
                                        {!visibleAttachments.length && props.attachments.length ? <li className="creation-reference-filter-empty">{t("create.composer.noFilteredReferences")}</li> : null}
                                        {referencesSupported ? (
                                            <li className="creation-reference-add-slot">
                                                <Tooltip title={addReferenceLabel}>
                                                    <button type="button" className="creation-reference-add-button" onClick={props.onOpenLibrary} disabled={interactionBusy || !canAddMoreReferences} aria-label={addReferenceLabel}>
                                                        <Plus aria-hidden="true" />
                                                        <span>{libraryAction}</span>
                                                    </button>
                                                </Tooltip>
                                            </li>
                                        ) : null}
                                    </Reorder.Group>
                                    {trackState.canScrollRight ? (
                                        <button type="button" className="creation-reference-track-button is-right" onClick={() => scrollAttachmentTrack(1)} aria-label={t("create.composer.nextReferences")} title={t("create.composer.nextReferences")}>
                                            <ChevronRight aria-hidden="true" />
                                        </button>
                                    ) : null}
                                    {!trackState.isExpanded && props.attachments.length ? (
                                        <Tooltip title="查看全部">
                                            <button
                                                type="button"
                                                className="creation-reference-panel-expand"
                                                onClick={() => setReferencePanelExpanded(true)}
                                                aria-label={t("create.composer.viewAllReferences", { count: props.attachments.length })}
                                                aria-expanded="false"
                                            >
                                                <Maximize2 aria-hidden="true" />
                                            </button>
                                        </Tooltip>
                                    ) : null}
                                </div>
                            </div>
                        </div>
                    ) : null}
                </div>
            </div>
            <footer className="creation-chat-dock">
                <div className="creation-chat-controls" ref={controlsRef} onScroll={updateControlsScroll}>
                    {props.variant === "empty" && props.modePicker ? props.modePicker : null}
                    {props.variant === "thread" ? <CreationModeDropdown mode={props.mode} onModeChange={props.onModeChange} /> : null}
                    {props.mode === "video" && frames ? (
                        <Dropdown
                            trigger={["click"]}
                            placement="topLeft"
                            menu={{
                                selectable: true,
                                selectedKeys: [frames.selection.mode],
                                items: referenceModes.map(({ key, label }) => ({ key, label, onClick: () => frames.setSelection({ mode: key }) })),
                            }}
                        >
                            <button type="button" className="creation-chat-control" aria-label={t("create.composer.videoMode")} aria-haspopup="menu" disabled={interactionBusy}>
                                <Film />
                                <span>{referenceModes.find(({ key }) => key === frames.selection.mode)?.label}</span>
                                <ChevronDown />
                            </button>
                        </Dropdown>
                    ) : null}
                    {referencesSupported && !props.attachments.length && !showFrames ? (
                        <Tooltip title={addReferenceLabel}>
                            <button type="button" className="creation-chat-control" onClick={props.onOpenLibrary} disabled={interactionBusy || !canAddMoreReferences} aria-label={addReferenceLabel}>
                                <Plus aria-hidden="true" />
                                <span>{libraryAction}</span>
                            </button>
                        </Tooltip>
                    ) : null}
                    {!workspaceTeamId || props.references.length > 0 ? (
                        <Tooltip title={t("create.composer.mention")}>
                            <button type="button" className="creation-chat-control" aria-label={t("create.composer.mention")} disabled={interactionBusy} onClick={() => mentionActions.current?.openReferencePicker()}>
                                <AtSign aria-hidden />
                            </button>
                        </Tooltip>
                    ) : null}
                    {skills ? (
                        <Tooltip title={t("create.composer.skills")}>
                            <button type="button" className="creation-chat-control" aria-label={t("create.composer.skills")} aria-haspopup="dialog" disabled={interactionBusy} onClick={skills.open}>
                                <BookOpen />
                            </button>
                        </Tooltip>
                    ) : null}
                    <VoiceRecordingButton className="creation-voice-trigger" disabled={interactionBusy} onTranscribed={(text) => props.setPrompt(props.prompt.trim() ? `${props.prompt} ${text}` : text)} />
                    {canOptimizePrompt ? (
                        <Tooltip title={t("create.composer.optimizeTitle")}>
                            <button type="button" className="creation-chat-control" onClick={() => setPromptOptimizerOpen(true)} aria-label={t("create.composer.optimizeTitle")} aria-expanded={promptOptimizerOpen} aria-haspopup="dialog">
                                <PenLine />
                                <span>{t("create.composer.optimize")}</span>
                            </button>
                        </Tooltip>
                    ) : null}
                    <ModelPicker
                        config={props.config}
                        value={props.model}
                        onChange={props.onModelChange}
                        capability={props.mode}
                        requirements={props.modelRequirements}
                        modelFilter={workspaceTeamId ? (model) => resolveModelChannel(props.config, model).scope === "system" : undefined}
                        className="creation-model-picker"
                        placeholder={t("create.composer.selectModel", { mode: t(`create.mode.${props.mode}`) })}
                        showSelectedPrice={false}
                        showOptionPrices
                        variant="creation"
                    />
                    {props.mode === "audio" ? (
                        <Popover
                            trigger="click"
                            placement="topLeft"
                            arrow={false}
                            classNames={{ root: "creation-control-popover", container: "creation-control-popover-surface", content: "creation-control-popover-content" }}
                            content={
                                <AudioSettingsPanel
                                    config={props.config}
                                    referenceAudioLabels={props.attachments.filter((attachment) => creationAttachmentKind(attachment) === "audio").map((attachment) => attachment.name)}
                                    onConfigChange={props.onAudioConfigChange}
                                    theme={audioTheme}
                                    className="w-[var(--panel-width-compact)] space-y-4"
                                />
                            }
                        >
                            <button type="button" className="creation-chat-control" aria-label={t("create.composer.audioSettings")}>
                                <Music2 />
                                <span>{t("create.composer.audioSettings")}</span>
                                <ChevronDown />
                            </button>
                        </Popover>
                    ) : null}
                    {props.mode === "video" || (props.mode === "image" && imageSettingsSupported) ? <GenerationSettingsMenu {...props} /> : null}
                    {props.mode === "text" ? (
                        <>
                            <Tooltip title={interactionBusy ? t("create.composer.streamingBusy") : props.textStreaming ? t("create.composer.streamingOn") : t("create.composer.streamingOff")}>
                                <button type="button" className="creation-chat-control" aria-label={t("create.composer.streaming")} aria-pressed={props.textStreaming} disabled={interactionBusy} onClick={() => props.setTextStreaming(!props.textStreaming)}>
                                    <Waves />
                                    <span>{t("create.composer.streaming")}</span>
                                    {props.textStreaming ? <span className="size-1.5 rounded-full bg-blue-400 shrink-0 shadow-sm" /> : null}
                                </button>
                            </Tooltip>
                            <ThinkingControl levels={props.textThinkingLevels} value={props.textThinkingRequest} resolvedLevel={props.textThinkingLevel} onChange={props.setTextThinkingLevel} disabled={interactionBusy} />
                        </>
                    ) : null}
                    {showClear ? (
                        <Tooltip title={t("create.composer.clearTitle")}>
                            <button type="button" className="creation-chat-control is-clear" onClick={props.onClearComposer} disabled={interactionBusy} aria-label={t("create.composer.clearTitle")}>
                                <Trash2 />
                                <span>{t("create.composer.clear")}</span>
                            </button>
                        </Tooltip>
                    ) : null}
                </div>
                {moreControls ? (
                    <button
                        type="button"
                        className="creation-chat-control creation-controls-next"
                        aria-label={t("create.composer.moreControls")}
                        title={t("create.composer.moreControls")}
                        onClick={() => controlsRef.current?.scrollBy({ left: 180, behavior: reducedMotion ? "instant" : "smooth" })}
                    >
                        <ChevronRight aria-hidden />
                    </button>
                ) : null}
                <Button
                    type="text"
                    className={`creation-submit ${showCost ? "has-cost" : ""}`}
                    disabled={interactionBusy || !canSubmit}
                    style={
                        {
                            position: "relative",
                            color: "var(--user-ink)",
                        } as CSSProperties
                    }
                    onClick={handleSubmit}
                    aria-label={actionLabel}
                    title={props.referenceIssue || (!canSubmit && !interactionBusy ? t("create.composer.submitHint") : actionLabel)}
                >
                    {showWorkingGlow ? <WorkingGlow active color="var(--creation-text)" radius="var(--button-radius)" /> : null}
                    {showCost ? (
                        <span className="creation-submit-cost" title={routeQuote ? modelQuoteDescription(routeQuote) : undefined}>
                            <CreditSymbol />
                            <span>{routeQuote?.estimated ? `${t("create.composer.estimatedCost")}:${formattedCredits}` : formattedCredits}</span>
                        </span>
                    ) : null}
                    <span className="creation-submit-action" aria-hidden>
                        {showWorkingSpinner ? <LoaderCircle className="size-4 animate-spin" /> : <ArrowUp className="size-4" />}
                        {showWorkingSpinner ? <span>{t("create.composer.generating")}</span> : null}
                    </span>
                </Button>
            </footer>
            {props.referenceIssue ? (
                <div role="status" className="creation-media-notice is-warning">
                    <span className="creation-media-notice-icon">
                        <ImageIcon aria-hidden />
                    </span>
                    <span className="creation-media-notice-copy">{props.referenceIssue}</span>
                </div>
            ) : null}
            {props.mode === "image" || props.mode === "video" ? (
                <MediaSettingsNotice
                    config={{ ...props.config, model: props.model }}
                    capability={props.mode}
                    onChange={(field, value) => {
                        if (field === "size") props.setRatio(value);
                        else if (field === "quality") props.setQuality(value);
                        else if (field === "imageResolution") props.setImageResolution(value);
                        else if (field === "imageParameters") props.setImageParameters(value);
                        else if (field === "count") props.setCount(value);
                        else if (field === "videoSeconds") props.setSeconds(value);
                        else if (field === "vquality") props.setVideoQuality(value);
                    }}
                />
            ) : null}
            <CreationMediaPreviewModal
                url={previewUrl}
                type={previewType}
                storageKey={previewStorageKey}
                onClose={() => {
                    setPreviewUrl("");
                    setPreviewStorageKey(undefined);
                }}
            />
        </SpotlightSurface>
    );
    const composer = embedded ? (
        surface
    ) : (
        <HoverBorderGradient as="div" duration={2.2} containerClassName="creation-composer-shell" className="creation-composer-shell-inner">
            {surface}
        </HoverBorderGradient>
    );

    if (!promptOptimizerOpen) return composer;

    return (
        <Suspense fallback={composer}>
            <CanvasPromptOptimizerDrawer
                open={promptOptimizerOpen}
                prompt={props.prompt}
                generationMode={props.mode === "video" ? "video" : "image"}
                targetModel={modelOptionName(props.model) || props.model}
                targetProtocol={priceChannel.modelCosts?.find((item) => item.model === modelOptionName(props.model))?.protocol || priceChannel.interfaceType}
                config={props.config}
                optimizerModel={props.config.textModel}
                references={optimizerReferences}
                provider={props.promptOptimizerProvider}
                onClose={() => setPromptOptimizerOpen(false)}
                onApply={props.setPrompt}
            >
                {composer}
            </CanvasPromptOptimizerDrawer>
        </Suspense>
    );
}

const creationModeItems: { mode: CreationMode; icon: ReactNode; label: string }[] = [
    { mode: "video", icon: <Film />, label: "视频" },
    { mode: "image", icon: <ImageIcon />, label: "图片" },
    { mode: "text", icon: <MessageSquareText />, label: "文本" },
];

type CreationModeKey = CreationMode | "agent";

const homeModeOptions: { mode: CreationModeKey; icon: ReactNode; label: string }[] = workspaceTeamId ? creationModeItems : [...creationModeItems, { mode: "agent", icon: <Orbit />, label: "Agent" }];

const folderTabLeadingSpring = { type: "spring", stiffness: 540, damping: 42, mass: 0.6 } as const;
const folderTabTrailingSpring = { type: "spring", stiffness: 280, damping: 32, mass: 0.8 } as const;

export function CreationModeCard({ mode, agentActive, onModeChange, onAgentSelect, children }: { mode: CreationMode; agentActive: boolean; onModeChange: (mode: CreationMode) => void; onAgentSelect: () => void; children: ReactNode }) {
    const reducedMotion = useReducedMotion();
    const activeKey: CreationModeKey = agentActive ? "agent" : mode;
    const activeIndex = homeModeOptions.findIndex((item) => item.mode === activeKey);
    const [slide, setSlide] = useState({ index: activeIndex, direction: 0 });
    if (slide.index !== activeIndex) setSlide({ index: activeIndex, direction: Math.sign(activeIndex - slide.index) });
    const step = 100 / homeModeOptions.length;
    const tabTransition: Transition = reducedMotion
        ? { duration: 0 }
        : {
              left: slide.direction < 0 ? folderTabLeadingSpring : folderTabTrailingSpring,
              right: slide.direction > 0 ? folderTabLeadingSpring : folderTabTrailingSpring,
          };
    return (
        <HoverBorderGradient as="div" duration={2.2} containerClassName="creation-mode-card" className="creation-mode-card-inner">
            <div className="creation-mode-folder" role="group" aria-label="创作模式" data-active-mode={activeKey} style={{ "--creation-mode-count": homeModeOptions.length } as CSSProperties}>
                <motion.span className="creation-mode-folder-tab" aria-hidden initial={false} animate={{ left: `${activeIndex * step}%`, right: `${(homeModeOptions.length - 1 - activeIndex) * step}%` }} transition={tabTransition}>
                    <CreationModeFolderWing side="start" />
                    <CreationModeFolderWing side="end" />
                </motion.span>
                {homeModeOptions.map(({ mode: next, icon, label }) => (
                    <button
                        key={next}
                        type="button"
                        className="creation-mode-folder-button"
                        data-mode={next}
                        aria-pressed={activeKey === next}
                        aria-label={next === "agent" ? label : `${label}生成`}
                        onClick={() => {
                            if (next === activeKey) return;
                            if (next === "agent") onAgentSelect();
                            else onModeChange(next);
                        }}
                    >
                        {icon}
                        <span>{label}</span>
                        {next === "agent" && <i className="creation-mode-spark" aria-hidden />}
                    </button>
                ))}
            </div>
            <div className="creation-mode-panel">{children}</div>
        </HoverBorderGradient>
    );
}

export function CreationModeDropdown({ mode, onModeChange }: { mode: CreationMode; onModeChange: (mode: CreationMode) => void }) {
    const { t } = useTranslation();
    const active =
        mode === "audio"
            ? { key: "audio", label: t("create.composer.modeAudio"), icon: <Music2 aria-hidden="true" /> }
            : mode === "video"
              ? { key: "video", label: t("create.composer.modeVideo"), icon: <Film aria-hidden="true" /> }
              : mode === "text"
                ? { key: "text", label: t("create.composer.modeText"), icon: <MessageSquareText aria-hidden="true" /> }
                : { key: "image", label: t("create.composer.modeImage"), icon: <ImageIcon aria-hidden="true" /> };
    const items = [
        { key: "text", label: t("create.composer.modeText"), icon: <MessageSquareText aria-hidden="true" /> },
        { key: "image", label: t("create.composer.modeImage"), icon: <ImageIcon aria-hidden="true" /> },
        { key: "video", label: t("create.composer.modeVideo"), icon: <Film aria-hidden="true" /> },
    ];

    return (
        <Dropdown
            trigger={["click"]}
            placement="topLeft"
            menu={{ className: "creation-mode-dropdown-menu", selectable: true, selectedKeys: [active.key], items, onClick: ({ key }) => onModeChange(key as CreationMode) }}
            popupRender={(menu) => (
                <div className="creation-mode-dropdown-popup">
                    <div className="creation-mode-dropdown-popup__heading">{t("create.composer.modeType")}</div>
                    {menu}
                </div>
            )}
        >
            <button type="button" className="creation-chat-control creation-mode-dropdown-trigger" aria-label={`${t("create.composer.modeType")}: ${active.label}`} aria-haspopup="menu">
                {active.icon}
                <span>{active.label}</span>
                <ChevronDown aria-hidden="true" />
            </button>
        </Dropdown>
    );
}

function CreationModeFolderWing({ side }: { side: "start" | "end" }) {
    return (
        <svg className={`creation-mode-folder-wing is-${side}`} viewBox="0 0 30 48" preserveAspectRatio="none" aria-hidden focusable="false">
            <path d="M30 0H28C14 0 14 48 0 48H30Z" />
        </svg>
    );
}

function GenerationSettingsMenu(props: ComposerProps) {
    const { t } = useTranslation();
    const [open, setOpen] = useState(false);
    // 张数上限与发送时的实际单数保持一致。
    const imageBatchLimit = Math.min(15, useGenerationBatchLimit());
    const activeQualityOptions = props.imageProfile.quality.values.map((value) => qualityOptions.find((item) => item.value === value) || { value, label: imageQualityLabel(value), description: t("create.composer.useModelQuality") });
    const qualityLabel = activeQualityOptions.find((item) => item.value === props.quality)?.label || qualityOptions.find((item) => item.value === props.quality)?.label || props.quality || t("create.composer.thinkingAuto");
    // 尺寸/比例/分辨率选项取同显示名分组内全部模型的并集，路由模型只决定发送参数。
    const mergedProfile = mergedImageCapabilityConfig(props.config, props.model || props.config.imageModel);
    const usesImageResolutionPicker = props.mode === "image" && supportsImageResolutionPresets(mergedProfile.size);
    const imageResolutionOptions = usesImageResolutionPicker ? buildImageResolutionOptions(mergedProfile.size.values) : [];
    const ratios = props.videoProfile.ratios;
    const referenceImageSize = props.mode === "image" && mergedProfile.size.allowCustom ? props.referenceImageSize : undefined;
    const referenceImageSizeValue = referenceImageSize ? String(referenceImageSize.width) + "x" + String(referenceImageSize.height) : "";
    const referenceImageSizeLabel = referenceImageSize ? String(referenceImageSize.width) + " × " + String(referenceImageSize.height) : "";
    const referenceImageSizeSelected = Boolean(referenceImageSizeValue && props.ratio === referenceImageSizeValue);
    const resolutions = props.mode === "video" ? props.videoProfile.resolutions.map((value) => ({ value: value.replace(/p$/i, ""), label: videoResolutionLabel(value) })) : resolutionOptions;
    const selectReferenceImageSize = () => {
        if (!referenceImageSizeValue) return;
        props.setRatio(referenceImageSizeValue);
    };
    const videoResolutionSupported = props.mode === "video" && resolutions.length > 0;
    const imageSummary = [
        ...(mergedProfile.size.parameter !== "none" ? [referenceImageSizeSelected ? referenceImageSizeLabel : usesImageResolutionPicker ? formatImageResolutionSize(props.ratio, imageResolutionOptions) : props.ratio] : []),
        ...(props.imageProfile.quality.supported ? [qualityLabel] : []),
        ...(imageBatchLimit > 1 ? [props.count] : []),
    ].join(" · ");
    const videoRatioSupported = props.mode === "video" && ratios.length > 0;
    const durationValue = Number(normalizeVideoValue(props.videoProfile, { seconds: props.seconds }).seconds);
    const durationOptions = props.videoProfile.duration.selection === "enum" ? videoDurationOptions(props.videoProfile) : [];
    const durationMin = props.videoProfile.duration.selection === "range" ? props.videoProfile.duration.min || 1 : Math.min(...durationOptions);
    const durationMax = props.videoProfile.duration.selection === "range" ? props.videoProfile.duration.max || durationMin : Math.max(...durationOptions);
    const durationStep = Math.max(1, props.videoProfile.duration.step || 1);
    const summary =
        props.mode === "video"
            ? [...(videoRatioSupported ? [props.ratio] : []), ...(videoResolutionSupported ? [videoResolutionLabel(props.videoQuality)] : []), ...(props.videoProfile.durationSupported !== false ? [`${durationValue}s`] : [])].join(" · ")
            : imageSummary;
    const panel =
        props.mode === "image" && props.imageProfile.parameters ? (
            <div className="creation-parameter-menu max-h-[65vh] overflow-y-auto">
                <ImageParameterFields
                    profile={props.imageProfile}
                    countLimit={imageBatchLimit}
                    config={{ size: props.ratio, quality: props.quality, imageResolution: props.imageResolution, imageParameters: props.imageParameters, count: props.count, transparentBackground: props.config.transparentBackground }}
                    onChange={(key, value) => {
                        const setters = {
                            size: props.setRatio,
                            quality: props.setQuality,
                            imageResolution: props.setImageResolution,
                            imageParameters: props.setImageParameters,
                            count: props.setCount,
                            transparentBackground: props.setTransparentBackground,
                        };
                        setters[key](value);
                    }}
                />
            </div>
        ) : (
            <div className="creation-parameter-menu max-h-[65vh] overflow-y-auto">
                {props.mode === "image" ? (
                    <ImageSizePicker
                        profile={mergedProfile}
                        size={props.ratio}
                        quality={props.quality}
                        imageResolution={props.imageResolution}
                        onChange={(size, quality, resolution) => {
                            props.setRatio(size);
                            if (quality) props.setQuality(quality);
                            if (resolution) props.setImageResolution(resolution);
                        }}
                    />
                ) : videoRatioSupported ? (
                    <SettingSection title={t("create.composer.ratioSetting")} value={props.ratio}>
                        <div className="creation-choice-grid is-ratio">
                            {ratios.map((value) => (
                                <button key={value} type="button" aria-pressed={value === props.ratio} className={value === props.ratio ? "is-selected" : ""} onClick={() => props.setRatio(value)}>
                                    <span className="creation-ratio-preview">
                                        <span style={ratioPreviewStyle(value)} />
                                    </span>
                                    <span>{value}</span>
                                </button>
                            ))}
                        </div>
                    </SettingSection>
                ) : null}
                {props.mode === "image" && referenceImageSizeValue ? (
                    <button type="button" className="creation-custom-trigger" onClick={selectReferenceImageSize}>
                        {t("create.composer.useReferenceSize", { size: referenceImageSizeLabel })}
                    </button>
                ) : null}
                {props.mode === "video" ? (
                    <>
                        {videoResolutionSupported ? (
                            <SettingSection title={t("create.composer.videoQuality")} value={videoResolutionLabel(props.videoQuality)}>
                                <div className="creation-choice-grid is-resolution">
                                    {resolutions.map((option) => (
                                        <button key={option.value} type="button" aria-pressed={option.value === props.videoQuality} className={option.value === props.videoQuality ? "is-selected" : ""} onClick={() => props.setVideoQuality(option.value)}>
                                            {option.label}
                                        </button>
                                    ))}
                                </div>
                            </SettingSection>
                        ) : null}
                        {props.videoProfile.durationSupported !== false ? (
                            <SettingSection title={t("create.composer.duration")} value={t("create.composer.secondsValue", { seconds: durationValue })}>
                                {props.videoProfile.duration.selection === "range" ? (
                                    <div className="creation-duration-settings">
                                        <input
                                            className="h-8 w-full"
                                            style={{ accentColor: "var(--creation-text)" }}
                                            type="range"
                                            min={durationMin}
                                            max={durationMax}
                                            step={durationStep}
                                            value={durationValue}
                                            aria-label={t("create.composer.durationAria")}
                                            onChange={(event) => props.setSeconds(event.target.value)}
                                        />
                                        <div className="flex justify-between px-0.5 text-[var(--fs-tiny)] text-[var(--creation-muted)]">
                                            <span>{durationMin}s</span>
                                            <span>{durationMax}s</span>
                                        </div>
                                        <label className="creation-custom-value is-duration">
                                            <span>{t("create.composer.customDuration")}</span>
                                            <span className="creation-duration-custom-field">
                                                <input
                                                    type="number"
                                                    min={durationMin}
                                                    max={durationMax}
                                                    step={durationStep}
                                                    inputMode="numeric"
                                                    value={props.seconds}
                                                    onFocus={(event) => event.currentTarget.select()}
                                                    onBlur={() => props.setSeconds(String(durationValue))}
                                                    onChange={(event) => props.setSeconds(event.target.value)}
                                                    aria-label={t("create.composer.customDurationAria")}
                                                />
                                                <em>{t("create.composer.seconds")}</em>
                                            </span>
                                        </label>
                                    </div>
                                ) : (
                                    <div className="creation-choice-grid is-duration">
                                        {durationOptions.map((value) => (
                                            <button key={value} type="button" aria-pressed={value === durationValue} className={value === durationValue ? "is-selected" : ""} onClick={() => props.setSeconds(String(value))}>
                                                {value}s
                                            </button>
                                        ))}
                                    </div>
                                )}
                            </SettingSection>
                        ) : null}
                    </>
                ) : (
                    <>
                        {props.imageProfile.quality.supported && !imageResolutionUsesQuality(mergedProfile) ? (
                            <SettingSection title={activeQualityOptions.some((item) => item.value === "1k" || item.value === "2k") ? t("create.composer.imageResolution") : t("create.composer.imageQuality")} value={qualityLabel}>
                                <div className="creation-choice-grid is-quality">
                                    {activeQualityOptions.map((option) => (
                                        <button key={option.value} type="button" aria-pressed={option.value === props.quality} className={option.value === props.quality ? "is-selected" : ""} onClick={() => props.setQuality(option.value)}>
                                            <span>{option.label}</span>
                                            <small>{option.description}</small>
                                        </button>
                                    ))}
                                </div>
                            </SettingSection>
                        ) : null}
                        {imageBatchLimit > 1 ? (
                            <SettingSection title={t("create.composer.count")} value={`${props.count} ${t("create.composer.countUnit")}`}>
                                <div className="creation-parameter-content">
                                    <div className="creation-choice-grid is-count">
                                        {countOptions
                                            .filter((option) => Number(option) <= imageBatchLimit)
                                            .map((option) => (
                                                <button key={option} type="button" aria-pressed={option === props.count} className={option === props.count ? "is-selected" : ""} onClick={() => props.setCount(option)}>
                                                    {option}
                                                </button>
                                            ))}
                                    </div>
                                    <label className="creation-custom-value">
                                        <span>{t("create.composer.custom")}</span>
                                        <input
                                            inputMode="numeric"
                                            pattern="[0-9]*"
                                            value={props.count}
                                            onChange={(event) => props.setCount(String(Math.max(1, Math.min(imageBatchLimit, Number(event.target.value) || 1))))}
                                            aria-label={t("create.composer.countRange", { count: imageBatchLimit })}
                                        />
                                        <em>{t("create.composer.countUnit")}</em>
                                    </label>
                                </div>
                            </SettingSection>
                        ) : null}
                    </>
                )}
            </div>
        );
    return (
        <Popover
            open={open}
            onOpenChange={setOpen}
            trigger="click"
            placement="bottom"
            arrow={false}
            classNames={{ root: "creation-control-popover", container: "creation-control-popover-surface", content: "creation-control-popover-content" }}
            content={panel}
        >
            <button type="button" className="creation-chat-control" aria-label={t("create.composer.settingsLabel", { summary })}>
                <SlidersHorizontal />
                <span>{summary}</span>
                <ChevronDown className={open ? "is-open" : ""} />
            </button>
        </Popover>
    );
}

function SettingSection({ title, value, children }: { title: string; value?: string; children: ReactNode }) {
    return (
        <section className="creation-parameter-section">
            <header>
                <h3>{title}</h3>
                {value ? <span>{value}</span> : null}
            </header>
            {children}
        </section>
    );
}

// 首页与 Agent 共用离散档位滑条，保留模型默认意图，不把它提前固化为某个档位。
function ThinkingControl({ levels, value, resolvedLevel, onChange, disabled }: { levels: ThinkingLevel[]; value: ThinkingRequest; resolvedLevel: ThinkingLevel | ""; onChange: (value: ThinkingRequest) => void; disabled: boolean }) {
    const { t } = useTranslation();
    const [open, setOpen] = useState(false);
    if (!levels.length) return null;
    const activeLevel = value === "auto" ? t("create.composer.thinkingAuto") : value === "deep" ? t("create.composer.thinkingDeep") : t(`create.composer.thinking${value[0].toUpperCase()}${value.slice(1)}`);
    return (
        <Popover
            open={open}
            onOpenChange={setOpen}
            trigger="click"
            placement="topLeft"
            content={
                <div className="creation-thinking-popover">
                    <span>{t("create.composer.thinkingLevelLabel")}</span>
                    <ThinkingLevelSlider levels={levels} value={value} resolvedLevel={resolvedLevel} onChange={onChange} disabled={disabled} />
                </div>
            }
        >
            <button type="button" className="creation-chat-control creation-thinking-trigger" aria-label={t("create.composer.thinkingLevel", { level: activeLevel })} aria-expanded={open} disabled={disabled}>
                <Orbit aria-hidden="true" />
                <span>{t("create.composer.thinking")}</span>
            </button>
        </Popover>
    );
}

function ratioPreviewStyle(value: string) {
    const [width, height] = value.replace("x", ":").split(":").map(Number);
    if (!Number.isFinite(width) || !Number.isFinite(height) || width <= 0 || height <= 0) return { width: 10, height: 10 };
    // 画幅容器的可用空间是 14×10；同时计算宽高，避免 CSS 的 max-width/max-height 把宽银幕比例压扁。
    const scale = Math.min(14 / width, 10 / height);
    return { width: Math.max(4, Math.round(width * scale)), height: Math.max(4, Math.round(height * scale)) };
}
