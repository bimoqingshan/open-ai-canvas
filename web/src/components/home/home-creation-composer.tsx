import { lazy, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { App } from "antd";
import { useTranslation } from "react-i18next";

import type { AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { ensureI18nAreas } from "@/i18n";
import { imageParameterRequest, normalizeImageParameters } from "@/lib/image-parameters";
import { modelCapabilityConfigFor, normalizeImageValue, normalizeVideoValue } from "@/lib/model-capabilities";
import { modelGroupReferenceLimits, resolveCompatibleModel, type ModelRequirements } from "@/lib/model-selection";
import { isThinkingLevel, LEGACY_TEXT_THINKING_CONFIG, resolveThinkingLevel, thinkingLevelsFor, type ThinkingRequest } from "@/lib/text-thinking";
import type { PromptOptimizerProvider } from "@/lib/plugins/plugin-types";
import { promptOptimizerPlugin, PROMPT_OPTIMIZER_PLUGIN_ID } from "@/lib/plugins/builtin/prompt-optimizer";
import { createPluginHostContext } from "@/services/plugin-host";
import type { CreationReferenceDrop } from "@/pages/create/creation-reference-drop";
import { useAssetStore, type Asset } from "@/stores/use-asset-store";
import { getActiveUserScope, GUEST_SCOPE } from "@/lib/user-scope";
import { modelOptionName, useConfigStore, useEffectiveConfig, selectableModelsByCapability } from "@/stores/use-config-store";
import { useCreationPreferencesStore } from "@/stores/use-creation-preferences-store";
import { usePluginStore } from "@/stores/use-plugin-store";
import { useCreationSkills } from "@/pages/create/use-creation-skills";
import { creationVideoIssue, creationVideoRequirements, useCreationFrames, type FrameSelection, type FrameSlot } from "@/pages/create/creation-video-frames";
import { creationAudioAsset, creationImageAsset, creationVideoAsset, creationAttachmentKind, type CreationAttachment, type CreationMode } from "@/pages/create/creation-assets";
import { creationLibraryDisabledReason, creationLibrarySelectionToAttachments, creationPickerMediaKinds, creationPickerMode, type CreationPickerMode } from "@/pages/create/creation-library";
import { buildCreationMentionReferences, creationReferenceIssue, creationSkillIssue, selectedCreationReferences, replaceCreationAttachmentReference, removeCreationReferenceTokens } from "@/pages/create/creation-references";
import { creationVideoConfig } from "@/pages/create/creation-generation-config";
import type { HomeCreationDraft } from "@/pages/create/creation-home-launch";
import { useCreationDraftSession } from "@/pages/create/use-creation-draft-session";
import { CreationComposer, CreationModeDropdown, creationAssetCategoryLabels } from "@/pages/create/creation-workspace";
import type { CanvasAudioSettingKey } from "@/components/canvas/canvas-audio-settings-popover";

const HomeAssetPickerModal = lazy(async () => {
    await ensureI18nAreas(["library"]);
    return import("./home-asset-picker-modal");
});

const TEXT_STREAMING_PREF_KEY = "creation.composer.text-streaming";
const TEXT_THINKING_PREF_KEY = "creation.composer.text-thinking";
const homeAssetCategoryLabels = { ...creationAssetCategoryLabels };

const homeDrafts = new WeakMap<AbortSignal, { prompt: string; items: AssetLibraryPickerItem[]; frames: FrameSelection; skillIDs: string[] }>();

function readPreference(key: string, fallback: boolean) {
    try {
        const stored = window.localStorage.getItem(key);
        return stored === null ? fallback : stored === "1";
    } catch {
        return fallback;
    }
}

function writePreference(key: string, value: boolean) {
    try {
        window.localStorage.setItem(key, value ? "1" : "0");
    } catch {
        // Preferences remain usable for this session when browser storage is unavailable.
    }
}

function readThinkingPreference(): ThinkingRequest {
    try {
        const stored = window.localStorage.getItem(TEXT_THINKING_PREF_KEY);
        if (stored === "1") return "medium";
        if (stored === "0" || stored === null) return "off";
        if (stored === "auto" || stored === "deep" || isThinkingLevel(stored)) return stored;
    } catch {
        return "off";
    }
    return "off";
}

function pickerItemsForAssets(assets: Asset[], mode: CreationPickerMode, kindLabels: { image: string; video: string; audio: string }) {
    return assets
        .filter((asset): asset is Extract<Asset, { kind: "image" | "video" | "audio" }> => asset.kind === "image" || asset.kind === "video" || asset.kind === "audio")
        .map((asset) => ({
            id: asset.id,
            title: asset.title,
            category: asset.category || "other",
            kindLabel: kindLabels[asset.kind],
            asset,
            searchText: (asset.tags || []).join(" "),
            disabledReason: creationLibraryDisabledReason(mode, asset.kind),
        }));
}

function attachmentIdForItem(item: AssetLibraryPickerItem) {
    if (item.external) return `external:${item.external.sourceId}:${item.external.item.id}`;
    return item.asset ? `asset:${item.asset.id}` : "";
}

const EMPTY_ASSETS: Asset[] = [];

export function HomeCreationComposer({ onStart }: { onStart: (draft: HomeCreationDraft) => void }) {
    const session = useCreationDraftSession();
    const owner = useRef(session);
    const [prompt, onPromptChange] = useState(() => (session && homeDrafts.get(session.signal)?.prompt) || "");
    const promptRef = useRef<HTMLTextAreaElement>(null);
    const { message } = App.useApp();
    const { t } = useTranslation();
    const config = useEffectiveConfig();
    const updateConfig = useConfigStore((state) => state.updateConfig);
    const addAsset = useAssetStore((state) => state.addAsset);
    const preferences = useCreationPreferencesStore((state) => state.preferences);
    const rememberMode = useCreationPreferencesStore((state) => state.rememberMode);
    const rememberImageSettings = useCreationPreferencesStore((state) => state.rememberImageSettings);
    const rememberVideoSettings = useCreationPreferencesStore((state) => state.rememberVideoSettings);
    const preferencesHydrated = useCreationPreferencesStore((state) => state.hydrated);
    const promptOptimizerInstallation = usePluginStore((state) => state.installations.find((item) => item.manifest.id === PROMPT_OPTIMIZER_PLUGIN_ID));
    const promptOptimizerEnabled = usePluginStore((state) => state.pluginStates[PROMPT_OPTIMIZER_PLUGIN_ID]?.effectiveEnabled ?? Boolean(state.installations.find((item) => item.manifest.id === PROMPT_OPTIMIZER_PLUGIN_ID)?.enabled));
    const savedDraft = session ? homeDrafts.get(session.signal) : undefined;
    const skills = useCreationSkills(savedDraft?.skillIDs);
    const { enabled: canUseSkills, installed: addedSkills, selectedIDs: skillIDs } = skills;
    const modeWasChanged = useRef(false);
    const [mode, setMode] = useState<CreationMode>(preferences.mode || "text");
    const [ratio, setRatio] = useState("16:9");
    const [seconds, setSeconds] = useState("6");
    const [quality, setQuality] = useState("auto");
    const [imageResolution, setImageResolution] = useState("auto");
    const [imageParameters, setImageParameters] = useState("{}");
    const [videoQuality, setVideoQuality] = useState(config.vquality || "720");
    const [count, setCount] = useState(String(Math.max(1, Math.min(4, Number(config.count) || 1))));
    const [textStreaming, setTextStreaming] = useState(() => readPreference(TEXT_STREAMING_PREF_KEY, true));
    const [textThinkingRequest, setTextThinkingRequest] = useState<ThinkingRequest>(readThinkingPreference);
    const [libraryOpen, setLibraryOpen] = useState(false);
    const [selectedItems, setSelectedItems] = useState<AssetLibraryPickerItem[]>(() => (session && homeDrafts.get(session.signal)?.items) || []);
    const [selectedIds, setSelectedIds] = useState(() => selectedItems.map((item) => item.id));
    const shouldComputeLibraryItems = libraryOpen || selectedIds.length > 0;
    const assets = useAssetStore((state) => (shouldComputeLibraryItems ? state.assets : EMPTY_ASSETS));
    const [referenceDropBusy, setReferenceDropBusy] = useState(false);
    const [referenceReplacementBusy, setReferenceReplacementBusy] = useState(false);
    const selectedItemsRef = useRef<AssetLibraryPickerItem[]>(selectedItems);
    const referenceDropLockRef = useRef(false);
    const referenceReplacementLockRef = useRef(false);
    const mountedRef = useRef(true);

    useEffect(() => {
        selectedItemsRef.current = selectedItems;
    }, [selectedItems]);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    useEffect(() => {
        if (preferencesHydrated && !modeWasChanged.current && preferences.mode) setMode(preferences.mode);
    }, [preferencesHydrated, preferences.mode]);

    const modelKey = mode === "text" ? "textModel" : mode === "video" ? "videoModel" : "imageModel";
    const preferredModel = config[modelKey];
    const attachments = useMemo(
        () =>
            selectedItems.flatMap((item) => {
                try {
                    return creationLibrarySelectionToAttachments([item.id], [{ ...item, disabledReason: undefined }], "text");
                } catch {
                    return [];
                }
            }),
        [selectedItems],
    );
    const frames = useCreationFrames(mode, attachments, savedDraft?.frames);
    const { selection: frameSelection, setSelection: setFrameSelection, setPicker: setFramePicker } = frames;
    useLayoutEffect(() => {
        const previous = owner.current;
        owner.current = session;
        // 游客在登录弹窗里完成登录时保留正在输入的内容。
        if (previous && previous.userId !== GUEST_SCOPE && previous.signal !== session?.signal) {
            onPromptChange("");
            setSelectedItems([]);
            setSelectedIds([]);
            setFrameSelection({ mode: "auto" });
            setFramePicker(undefined);
            setLibraryOpen(false);
            return;
        }
        if (!session || session.signal.aborted) return;
        if (prompt || selectedItems.length || skillIDs.length || frameSelection.mode !== "auto") homeDrafts.set(session.signal, { prompt, items: selectedItems, frames: frameSelection, skillIDs });
        else homeDrafts.delete(session.signal);
    }, [session, prompt, selectedItems, skillIDs, frameSelection, setFrameSelection, setFramePicker]);
    const hasPrompt = Boolean(prompt.trim());
    const modelRequirements = useMemo<ModelRequirements>(() => {
        if (mode === "video")
            return {
                ...creationVideoRequirements(frameSelection.mode, attachments, hasPrompt),
                videoSeconds: seconds,
                options: { size: ratio, videoSeconds: Number(seconds), vquality: videoQuality },
            };
        const imageCount = attachments.filter((item) => creationAttachmentKind(item) === "image").length;
        return {
            capability: mode,
            input: {
                textCount: hasPrompt ? 1 : 0,
                imageCount,
                videoCount: attachments.filter((item) => creationAttachmentKind(item) === "video").length,
                audioCount: attachments.filter((item) => creationAttachmentKind(item) === "audio").length,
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
    }, [attachments, config, count, hasPrompt, imageParameters, imageResolution, mode, preferredModel, quality, ratio, seconds, videoQuality, frameSelection.mode]);
    const selectedModel = resolveCompatibleModel(config, preferredModel, modelRequirements) || preferredModel;
    const textThinkingConfig = mode === "text" ? modelCapabilityConfigFor(config, selectedModel).text?.thinking || LEGACY_TEXT_THINKING_CONFIG : undefined;
    const textThinkingLevels = useMemo(() => thinkingLevelsFor(textThinkingConfig), [textThinkingConfig]);
    const textThinkingLevel = resolveThinkingLevel(textThinkingConfig, textThinkingRequest);
    const imageProfile = useMemo(() => modelCapabilityConfigFor(config, selectedModel).image!, [config, selectedModel]);
    const videoProfile = useMemo(() => modelCapabilityConfigFor(config, selectedModel).video!, [config, selectedModel]);
    const videoReferenceLimits = useMemo(() => (mode === "video" ? modelGroupReferenceLimits(config, preferredModel || selectedModel, "video") || { maxImages: 0, maxVideos: 0, maxAudios: 0 } : undefined), [config, mode, preferredModel, selectedModel]);
    const pickerMode = creationPickerMode(mode, frames.active);
    const uploadKinds = creationPickerMediaKinds(pickerMode);
    const maxReferences = mode === "video" ? (videoReferenceLimits?.maxImages || 0) + (videoReferenceLimits?.maxVideos || 0) + (videoReferenceLimits?.maxAudios || 0) : mode === "image" ? imageProfile.references.maxImages : 6;
    const generationConfig = useMemo(
        () =>
            mode === "video"
                ? creationVideoConfig(config, selectedModel, { ratio, seconds, videoQuality })
                : mode === "image"
                  ? { ...config, model: selectedModel, imageModel: selectedModel, size: ratio, quality, imageResolution, imageParameters, count }
                  : config,
        [config, mode, ratio, seconds, selectedModel, videoQuality, quality, imageResolution, imageParameters, count],
    );
    const referenceImageSize = useMemo(() => {
        const images = attachments.filter((item) => creationAttachmentKind(item) === "image");
        if (images.length !== 1 || !("width" in images[0]) || !("height" in images[0])) return undefined;
        const { width, height } = images[0];
        return typeof width === "number" && typeof height === "number" && width > 0 && height > 0 ? { width, height } : undefined;
    }, [attachments]);
    const references = useMemo(() => buildCreationMentionReferences(canUseSkills ? addedSkills : [], frames.ordered, []), [addedSkills, frames.ordered, canUseSkills]);
    const promptOptimizerProvider = useMemo<PromptOptimizerProvider | null>(() => {
        if (!promptOptimizerEnabled || !promptOptimizerInstallation || !promptOptimizerPlugin.createPromptOptimizer) return null;
        return promptOptimizerPlugin.createPromptOptimizer(createPluginHostContext(promptOptimizerPlugin, promptOptimizerInstallation, config));
    }, [config, promptOptimizerEnabled, promptOptimizerInstallation]);
    const kindLabels = useMemo(() => ({ image: t("create.composer.image"), video: t("create.composer.video"), audio: t("create.composer.audio") }), [t]);
    const libraryItems = useMemo<AssetLibraryPickerItem[]>(() => (shouldComputeLibraryItems ? pickerItemsForAssets(assets, pickerMode, kindLabels) : []), [assets, kindLabels, pickerMode, shouldComputeLibraryItems]);
    const selectableLibraryItems = useMemo(() => {
        if (!selectedIds.length) return [];
        const itemsById = new Map([...libraryItems, ...selectedItems].map((item) => [item.id, item]));
        return selectedIds.flatMap((id) => {
            const item = itemsById.get(id);
            return item ? [item] : [];
        });
    }, [libraryItems, selectedIds, selectedItems]);

    useEffect(() => {
        if (!preferencesHydrated || mode !== "image") return;
        const saved = useCreationPreferencesStore.getState().preferences.image;
        const normalized = normalizeImageValue(imageProfile, {
            size: saved?.ratio || imageProfile.size.default,
            quality: saved?.quality || imageProfile.quality.default,
            imageResolution: saved?.imageResolution || imageProfile.resolution.default,
            imageParameters: saved?.model === selectedModel ? saved.imageParameters : undefined,
            count: saved?.count || undefined,
        });
        setRatio(normalized.size);
        setQuality(normalized.quality);
        setImageResolution(normalized.imageResolution || imageProfile.resolution.default);
        setImageParameters(JSON.stringify(normalizeImageParameters(imageProfile.parameters, saved?.model === selectedModel ? saved.imageParameters : undefined)));
        setCount(normalized.count);
    }, [imageProfile, mode, preferencesHydrated, selectedModel]);

    useEffect(() => {
        if (!preferencesHydrated || mode !== "video") return;
        const saved = useCreationPreferencesStore.getState().preferences.video;
        const normalized = normalizeVideoValue(videoProfile, {
            seconds: saved?.seconds || String(videoProfile.duration.default),
            ratio: saved?.ratio || videoProfile.defaultRatio,
            resolution: saved?.videoQuality || videoProfile.defaultResolution,
        });
        setSeconds(normalized.seconds);
        setRatio(normalized.ratio);
        setVideoQuality(normalized.resolution.replace(/p$/i, ""));
    }, [mode, preferencesHydrated, selectedModel, videoProfile]);

    useEffect(() => {
        writePreference(TEXT_STREAMING_PREF_KEY, textStreaming);
        try {
            window.localStorage.setItem(TEXT_THINKING_PREF_KEY, textThinkingRequest);
        } catch {
            // Keep the selected level for this session when browser storage is unavailable.
        }
    }, [textStreaming, textThinkingRequest]);

    const loadAddedSkills = () => {
        void ensureI18nAreas(["canvasB", "library"]).catch(() => undefined);
        skills.load();
    };

    const selectMode = (next: CreationMode) => {
        setMode(next);
        modeWasChanged.current = true;
        rememberMode(next);
        const nextModels = selectableModelsByCapability(config, next);
        const nextKey = next === "text" ? "textModel" : next === "video" ? "videoModel" : "imageModel";
        if (!nextModels.includes(config[nextKey]) && nextModels[0]) updateConfig(nextKey, nextModels[0]);
    };

    const modePicker = <CreationModeDropdown mode={mode} onModeChange={selectMode} />;

    const uploadLibraryAssets = async (files: File[]) => {
        const accepted = files.filter((file) => uploadKinds.some((kind) => file.type.startsWith(`${kind}/`)));
        if (accepted.length !== files.length) message.warning(t("create.composer.unsupportedFiles"));
        if (!accepted.length) return [];
        const scope = getActiveUserScope();
        const isCurrent = () => mountedRef.current && getActiveUserScope() === scope;
        const runtime = await import("@/pages/create/creation-runtime");
        const ids: string[] = [];
        for (const file of accepted) {
            if (!isCurrent()) break;
            if (file.type.startsWith("video/")) {
                const uploaded = await runtime.uploadMediaFile(file, "create-upload");
                if (!isCurrent()) break;
                ids.push(addAsset(creationVideoAsset({ title: file.name, uploaded, metadata: { source: "create-upload", fileName: file.name } })));
            } else if (file.type.startsWith("audio/")) {
                const uploaded = await runtime.uploadMediaFile(file, "create-upload");
                if (!isCurrent()) break;
                ids.push(addAsset(creationAudioAsset({ title: file.name, uploaded, metadata: { source: "create-upload", fileName: file.name } })));
            } else {
                const uploaded = await runtime.uploadImage(file);
                if (!isCurrent()) break;
                ids.push(addAsset(creationImageAsset({ title: file.name, uploaded, metadata: { source: "create-upload", fileName: file.name } })));
            }
        }
        return ids;
    };

    const applyFrame = (slot: FrameSlot, item: AssetLibraryPickerItem) => {
        const [replacement] = creationLibrarySelectionToAttachments([item.id], [item], "image");
        const target = frames[slot];
        frames.assign(slot, replacement);
        if (target) onPromptChange(replaceCreationAttachmentReference(prompt, frames.ordered, target.id, replacement).prompt);
        const next = [slot === "first" ? replacement : frames.first, slot === "last" ? replacement : frames.last];
        const byId = new Map([...selectedItems, item].map((entry) => [attachmentIdForItem(entry), entry]));
        const items = next.flatMap((attachment) => (attachment ? [byId.get(attachment.id)!] : []));
        setSelectedItems(items);
        setSelectedIds(items.map((entry) => entry.id));
    };

    const handleLibrarySelect = (ids: string[], pickedItems: AssetLibraryPickerItem[] = libraryItems) => {
        const itemsById = new Map([...libraryItems, ...pickedItems, ...selectedItems].map((item) => [item.id, item]));
        if (frames.picker && ids.length) {
            const item = itemsById.get(ids[0]);
            if (!item) throw new Error(t("create.library.selectionMissing"));
            applyFrame(frames.picker, item);
            frames.setPicker(undefined);
            setLibraryOpen(false);
            return;
        }
        setSelectedIds(ids);
        setSelectedItems(
            ids.flatMap((id) => {
                const item = itemsById.get(id);
                return item ? [item] : [];
            }),
        );
        setLibraryOpen(false);
    };

    const removeReferenceAttachment = (attachmentId: string) => {
        const item = selectedItems.find((entry) => attachmentIdForItem(entry) === attachmentId);
        if (!item) return;
        onPromptChange((text) =>
            removeCreationReferenceTokens(
                text,
                references.filter((ref) => ref.attachmentId === attachmentId),
            ),
        );
        setSelectedIds((current) => current.filter((id) => id !== item.id));
        setSelectedItems((current) => current.filter((entry) => entry.id !== item.id));
    };

    const reorderAttachments = (next: CreationAttachment[]) => {
        const itemsByAttachmentId = new Map(selectedItems.map((item) => [attachmentIdForItem(item), item]));
        const ordered = next.flatMap((attachment) => {
            const item = itemsByAttachmentId.get(attachment.id);
            return item ? [item] : [];
        });
        const orderedIds = new Set(ordered.map((item) => item.id));
        const remaining = selectedItems.filter((item) => !orderedIds.has(item.id));
        const combined = [...ordered, ...remaining];
        setSelectedItems(combined);
        setSelectedIds(combined.map((item) => item.id));
    };

    const replaceAttachment = (targetAttachmentId: string, replacement: CreationAttachment) => {
        const target = selectedItems.find((item) => attachmentIdForItem(item) === targetAttachmentId);
        const replacementItem = selectedItems.find((item) => attachmentIdForItem(item) === replacement.id);
        if (!target || !replacementItem || target.id === replacementItem.id) return;
        onPromptChange((text) => replaceCreationAttachmentReference(text, attachments, targetAttachmentId, replacement).prompt);
        const next = selectedItems.filter((item) => item.id !== target.id && item.id !== replacementItem.id);
        const index = selectedItems.findIndex((item) => item.id === target.id);
        next.splice(Math.min(index, next.length), 0, replacementItem);
        setSelectedItems(next);
        setSelectedIds(next.map((item) => item.id));
    };

    const selectedReferences = selectedCreationReferences(prompt, references, skillIDs);
    const attachmentIssue = creationReferenceIssue(attachments, mode, maxReferences, videoReferenceLimits);
    const referenceIssue = attachmentIssue || creationVideoIssue(config, selectedModel, modelRequirements, frames) || creationSkillIssue(prompt, selectedReferences, skillIDs, addedSkills, skills.ready);
    const handleReferenceDrop = async (drop: CreationReferenceDrop, slot?: FrameSlot) => {
        if (drop.kind !== "files" || !drop.files.length || referenceDropLockRef.current) return;
        if (pickerMode !== "media" && attachmentIssue) {
            message.warning(attachmentIssue);
            return;
        }
        if (frames.active && (drop.files.some((file) => !file.type.startsWith("image/")) || (!slot && attachments.length + drop.files.length > 2))) {
            message.warning(t("create.composer.framesOnly"));
            return;
        }
        if (pickerMode !== "media" && !slot && attachments.length + drop.files.length > maxReferences) {
            message.warning(t("create.page.referenceLimitExceeded"));
            return;
        }
        referenceDropLockRef.current = true;
        setReferenceDropBusy(true);
        try {
            const uploadedIds = await uploadLibraryAssets(drop.files);
            if (!mountedRef.current || !uploadedIds.length) return;
            const uploadedById = new Map(
                pickerItemsForAssets(useAssetStore.getState().assets, pickerMode, kindLabels)
                    .filter((item) => uploadedIds.includes(item.id))
                    .map((item) => [item.id, item]),
            );
            const orderedUploaded = uploadedIds.flatMap((id) => {
                const item = uploadedById.get(id);
                return item ? [item] : [];
            });
            if (!orderedUploaded.length) return;
            if (slot) return applyFrame(slot, orderedUploaded[0]);
            const currentItems = selectedItemsRef.current;
            const existingIds = new Set(currentItems.map((item) => item.id));
            const nextItems = [...currentItems, ...orderedUploaded.filter((item) => !existingIds.has(item.id))];
            setSelectedItems(nextItems);
            setSelectedIds(nextItems.map((item) => item.id));
        } catch (error) {
            if (mountedRef.current) {
                message.error(error instanceof Error ? error.message : t("create.composer.referenceUnreadable"));
            }
        } finally {
            referenceDropLockRef.current = false;
            if (mountedRef.current) setReferenceDropBusy(false);
        }
    };

    const replaceReferenceFiles = async (targetAttachmentId: string, files: File[]) => {
        if (referenceReplacementLockRef.current) return;
        const file = files.find((item) => item.type.startsWith("image/"));
        if (!file) return void message.warning(t("create.page.dropImageToReplace"));
        const target = selectedItemsRef.current.find((item) => attachmentIdForItem(item) === targetAttachmentId);
        if (!target || (target.asset?.kind || target.external?.item.kind) !== "image") return void message.warning(t("create.page.replaceImageOnly"));
        referenceReplacementLockRef.current = true;
        setReferenceReplacementBusy(true);
        try {
            const uploadedIds = await uploadLibraryAssets([file]);
            if (!mountedRef.current || !uploadedIds.length) return;
            const uploadedById = new Map(
                pickerItemsForAssets(useAssetStore.getState().assets, pickerMode, kindLabels)
                    .filter((item) => uploadedIds.includes(item.id))
                    .map((item) => [item.id, item]),
            );
            const uploadedItems = uploadedIds.flatMap((id) => {
                const item = uploadedById.get(id);
                return item ? [item] : [];
            });
            if (!uploadedItems.length) return;
            if (frames.active && attachments.length <= 2 && attachments.every((item) => creationAttachmentKind(item) === "image")) return applyFrame(frames.first?.id === targetAttachmentId ? "first" : "last", uploadedItems[0]);
            const currentItems = selectedItemsRef.current;
            const targetIndex = currentItems.findIndex((item) => item.id === target.id);
            if (targetIndex < 0) return;
            const [replacement] = creationLibrarySelectionToAttachments(uploadedIds, uploadedItems, "image");
            onPromptChange((text) => replaceCreationAttachmentReference(text, attachments, targetAttachmentId, replacement).prompt);
            const nextItems = currentItems.filter((item) => item.id !== target.id);
            nextItems.splice(Math.min(targetIndex, nextItems.length), 0, ...uploadedItems);
            setSelectedItems(nextItems);
            setSelectedIds(nextItems.map((item) => item.id));
        } catch (error) {
            if (mountedRef.current) {
                message.error(error instanceof Error ? error.message : t("create.composer.referenceUnreadable"));
            }
        } finally {
            referenceReplacementLockRef.current = false;
            if (mountedRef.current) setReferenceReplacementBusy(false);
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

    const start = () => {
        const text = prompt.trim();
        if (!text) return;
        if (referenceIssue) {
            message.warning(referenceIssue);
            return;
        }
        let launchAttachments: CreationAttachment[];
        try {
            launchAttachments = creationLibrarySelectionToAttachments(
                selectedIds,
                selectableLibraryItems.map((item) => ({ ...item, disabledReason: undefined })),
                mode,
                videoReferenceLimits,
            );
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("create.composer.referenceUnreadable"));
            return;
        }
        onStart({
            prompt: text,
            mode,
            model: selectedModel,
            attachments: frames.active ? frames.ordered : launchAttachments,
            references: selectedReferences,
            pinnedSkillIDs: skillIDs,
            settings: { ratio, seconds, quality, videoQuality, count, imageResolution, imageParameters, videoReferenceMode: frameSelection.mode },
            textStreaming,
            textThinking: textThinkingRequest,
        });
        if (session && session.userId !== GUEST_SCOPE) homeDrafts.delete(session.signal);
    };

    const composerProps = {
        mode,
        prompt,
        setPrompt: onPromptChange,
        busy: false,
        generationActive: false,
        referenceReplacementBusy,
        attachments,
        referenceIssue,
        skills: skills.selection(references),
        onAddMentionAsset: (item: AssetLibraryPickerItem) => {
            handleLibrarySelect([...selectedIds, item.id], [item]);
            return true;
        },
        frames,
        onPickFrame: (slot: FrameSlot) => {
            frames.setPicker(slot);
            setLibraryOpen(true);
        },
        referenceImageSize,
        maxReferences,
        references,
        onRemoveAttachment: removeReferenceAttachment,
        onClearAttachments: () => handleLibrarySelect([]),
        onClearComposer: () => {
            onPromptChange("");
            skills.setSelectedIDs([]);
            handleLibrarySelect([]);
        },
        onReorderAttachments: reorderAttachments,
        onReplaceAttachment: replaceAttachment,
        onReplaceReferenceFiles: replaceReferenceFiles,
        onOpenLibrary: () => setLibraryOpen(true),
        onModeChange: selectMode,
        modePicker,
        model: selectedModel,
        modelRequirements,
        imageProfile,
        videoProfile,
        videoReferenceLimits,
        config: generationConfig,
        onModelChange: (value: string) => updateConfig(modelKey, value),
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
        onAudioConfigChange: (key: CanvasAudioSettingKey, value: string) => useConfigStore.getState().updateConfig(key === "instrumental" ? "audioInstrumental" : key, value),
        textStreaming,
        setTextStreaming,
        textThinkingLevels,
        textThinkingLevel,
        textThinkingRequest,
        setTextThinkingLevel: setTextThinkingRequest,
        promptOptimizerProvider,
        composerFocusRef: promptRef,
        onPromptFocus: loadAddedSkills,
        onSubmit: start,
        referenceDropBusy,
        onReferenceDrop: handleReferenceDrop,
    };

    return (
        <>
            {skills.modal}
            <div className="creation-home">
                <div className="creation-launchpad">
                    <div className="creation-composer-stage is-home-mode">
                        <div className="creation-empty-composer">
                            <CreationComposer {...composerProps} variant="empty" />
                        </div>
                    </div>
                </div>
            </div>
            {libraryOpen ? (
                <Suspense fallback={null}>
                    <HomeAssetPickerModal
                        open={libraryOpen}
                        mode={pickerMode}
                        singleImage={Boolean(frames.picker)}
                        localItems={libraryItems}
                        categoryLabels={homeAssetCategoryLabels}
                        initialSelectedIds={frames.picker ? [] : selectedIds}
                        uploadAccept={uploadKinds.map((kind) => `${kind}/*`).join(",")}
                        uploadDescription={pickerMode === "image" ? t("create.composer.uploadImageHint") : pickerMode === "audio" ? t("create.composer.audio") : t("create.composer.uploadMediaHint")}
                        onUploadLocal={(files) => uploadLibraryAssets(Array.from(files))}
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
