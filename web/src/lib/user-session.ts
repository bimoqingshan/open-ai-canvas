import { invalidateAuthSessionCache, type AuthSessionPayload } from "@/services/api/auth";
export { refreshFeatureAvailability } from "@/lib/feature-availability";
import { projectImageParameters, imageParametersForSpec } from "./image-parameters";
import { getModelCatalog, type CapabilitySpec, type ModelCatalogResponse, type OptionConstraint, type PublicChannelCatalog, type PublicLogicalModel } from "@/services/api/logical-models";
import { appQueryClient } from "@/lib/query-client";
import { assertCurrentUserSession, captureUserSession, isUserSessionInvalidated, scopedLocalStorage, setActiveUserScope, withUserScopedPersistenceSuppressed, type UserSessionSnapshot } from "@/lib/user-scope";
import { evictCanvasStoreScopeCaches, flushCanvasStorePersistence, useCanvasStore, withCanvasStorePersistenceSuppressed } from "@/stores/canvas/use-canvas-store";
import { useCanvasHistoryStore } from "@/stores/canvas/use-canvas-history-store";
import { useCanvasUiStore } from "@/stores/canvas/use-canvas-ui-store";
import { usePrevisWorkbenchStore } from "@/stores/canvas/use-previs-workbench-store";
import { useCanvasTransferStore } from "@/stores/canvas/use-canvas-transfer-store";
import { clearEcommerceSessionCachesSync, flushAndClearEcommerceSessionCaches } from "@/services/ecommerce-session";
import { evictAssetStoreScopeCaches, flushAssetStorePersistence, useAssetStore, withAssetStorePersistenceSuppressed } from "@/stores/use-asset-store";
import { clearPendingPersistedModelSelection, CONFIG_STORE_KEY, defaultConfig, normalizeConfigSnapshot, useConfigStore, type ModelCapability, type ModelChannel } from "@/stores/use-config-store";
import { useCreationPreferencesStore } from "@/stores/use-creation-preferences-store";
import { useInspirationStore } from "@/stores/use-inspiration-store";
import { defaultModelCapabilityConfig, STANDARD_IMAGE_SIZE_VALUES, type ModelCapabilityConfig } from "@/lib/model-capabilities";
import { isTextWire } from "@/lib/model-protocols";
import { imageSizeConfigWithPresets } from "@/lib/image-size-presets";
import { useUserStore } from "@/stores/use-user-store";
import { usePluginStore } from "@/stores/use-plugin-store";
import { useGlobalAgentStore } from "@/stores/use-global-agent-store";
import { initializeRemoteUserDataSession, installRemoteUserDataAutoSync, registerRemoteUserDataBackgroundInit, resetRemoteUserDataSync, resetRemoteUserDataSyncState, withRemoteUserDataSyncExclusive } from "@/services/user-data-sync";
import { clearCreationConversationSnapshot } from "@/services/creation-conversation-snapshot";
import { clearResourceAccessCache } from "@/services/api/resources";
import { clearResourceBlobCache } from "@/services/resource-blob-cache";
import { clearAllUploadPreviews } from "@/services/canvas-upload-preview";
import { clearCanvasColorGradeCache } from "@/lib/canvas/canvas-color-grade";
import { clearCanvasImageLoaderCaches } from "@/services/canvas-image-loader";
import { clearAudioSampleRateProbeCache } from "@/services/audio-sample-rate-probe";
import { clearVideoAudioProbeCache } from "@/lib/video-poster";
import { clearCanvasVideoHydrationCache } from "@/services/canvas-video-preview";
import { clearCanvasResourcePreviewCache } from "@/components/canvas/use-resolved-canvas-resource-references";
import { clearProjectAssetSyncRuntimeCaches } from "@/services/project-asset-sync";
import { closeAllCanvasRealtimeClients } from "@/services/canvas-realtime";
import { canvasAudioPlayback } from "@/services/canvas-audio-playback";
import { clearWaveformMemoryCache } from "@/lib/canvas/canvas-audio-waveform";
import { clearSyncRecoveryCopies } from "@/lib/canvas/sync-recovery";
import { withGenerationConsumersPaused } from "@/services/generation-consumer-lifecycle";
import { recordDiagnosticEvent } from "@/services/diagnostics/client-diagnostics";
import { useModelCatalogStore } from "@/stores/use-model-catalog-store";

export const CANVAS_NODES_CLIPBOARD_STORAGE_KEY = "open-ai-canvas:nodes-clipboard";

function clearCanvasNodesClipboard() {
    if (typeof window === "undefined") return;
    try {
        const storage = window.sessionStorage;
        if (!storage) return;
        const prefix = `${CANVAS_NODES_CLIPBOARD_STORAGE_KEY}:user:`;
        const keysToRemove: string[] = [];
        for (let index = 0; index < storage.length; index += 1) {
            const key = storage.key(index);
            if (key === CANVAS_NODES_CLIPBOARD_STORAGE_KEY || key?.startsWith(prefix)) keysToRemove.push(key);
        }
        for (const key of keysToRemove) storage.removeItem(key);
    } catch {
        // sessionStorage 不可用时忽略
    }
}

export async function switchUserStorageScope(userId?: string | null, expectedSession = captureUserSession(true), isCurrent = () => true) {
    return withGenerationConsumersPaused(async () => {
        return withRemoteUserDataSyncExclusive(async () => {
            const flushResults = await Promise.allSettled([flushCanvasStorePersistence(), flushAssetStorePersistence(), flushAndClearEcommerceSessionCaches()]);
            for (const result of flushResults) {
                if (result.status === "rejected") {
                    console.warn("切换账号或登出前刷新本地持久化失败，将继续清理旧会话状态", result.reason);
                }
            }
            assertCurrentUserSession(expectedSession, true);
            if (!isCurrent()) return false;
            resetRemoteUserDataSyncState();
            clearCreationConversationSnapshot();
            closeAllCanvasRealtimeClients();
            canvasAudioPlayback.resetAll();
            clearWaveformMemoryCache();
            clearSyncRecoveryCopies();
            clearCanvasNodesClipboard();
            evictCanvasStoreScopeCaches();
            evictAssetStoreScopeCaches();
            clearResourceAccessCache();
            clearResourceBlobCache();
            clearAllUploadPreviews();
            clearCanvasColorGradeCache();
            clearCanvasImageLoaderCaches();
            clearAudioSampleRateProbeCache();
            clearVideoAudioProbeCache();
            clearCanvasVideoHydrationCache();
            clearCanvasResourcePreviewCache();
            clearProjectAssetSyncRuntimeCaches();
            setActiveUserScope(userId, expectedSession);
            return true;
        });
    });
}

let sessionGeneration = 0;
let activeApplyTail: Promise<void> | undefined;
let catalogRequest: { generation: number; promise: Promise<void> } | undefined;
let catalogInitialConfig: typeof defaultConfig | undefined;

function resetModelCatalog() {
    catalogRequest = undefined;
    catalogInitialConfig = undefined;
    useModelCatalogStore.setState({ status: "idle" });
}

export function suspendUserSession() {
    sessionGeneration += 1;
    invalidateAuthSessionCache();
    resetModelCatalog();
    useUserStore.getState().setHydrated(false);
    appQueryClient.clear();
    resetRemoteUserDataSync();
    clearCreationConversationSnapshot();
    closeAllCanvasRealtimeClients();
    canvasAudioPlayback.resetAll();
    clearWaveformMemoryCache();
    clearSyncRecoveryCopies();
    clearCanvasNodesClipboard();
    evictCanvasStoreScopeCaches();
    evictAssetStoreScopeCaches();
    clearResourceAccessCache();
    clearResourceBlobCache();
    clearAllUploadPreviews();
    clearCanvasColorGradeCache();
    clearCanvasImageLoaderCaches();
    clearAudioSampleRateProbeCache();
    clearCanvasVideoHydrationCache();
    clearCanvasResourcePreviewCache();
    clearProjectAssetSyncRuntimeCaches();
    clearEcommerceSessionCachesSync();
    withCanvasStorePersistenceSuppressed(() =>
        withAssetStorePersistenceSuppressed(() =>
            withUserScopedPersistenceSuppressed(() => {
                resetUserScopedMemory();
            }),
        ),
    );
}

export async function applyUserSession(payload: AuthSessionPayload, expectedSession: UserSessionSnapshot = captureUserSession(true), options: { blockOnWorkspaceData?: boolean } = {}) {
    const blockOnWorkspaceData = options.blockOnWorkspaceData ?? true;
    const generation = ++sessionGeneration;
    resetModelCatalog();
    const previousUserId = useUserStore.getState().user?.id || "";
    const nextUserId = payload.user?.id || "";
    if (previousUserId !== nextUserId || !nextUserId) {
        invalidateAuthSessionCache();
    }
    useUserStore.getState().setHydrated(false);
    let userApplied = false;
    const run = (async () => {
        try {
            // Query key 不携带用户 ID；身份变化时必须取消并清空旧账号请求，避免跨账号复用内存数据。
            if (previousUserId !== nextUserId) appQueryClient.clear();
            if (!(await switchUserStorageScope(payload.user?.id, expectedSession, () => isCurrentGeneration(generation)))) {
                if (!isCurrentGeneration(generation) && !nextUserId && activeApplyTail) await activeApplyTail.catch(() => undefined);
                return;
            }
            // 切换存储 scope 时 user store 仍保留旧身份；此处只能先检查 generation。
            if (!isCurrentGeneration(generation)) {
                if (!nextUserId && activeApplyTail) await activeApplyTail.catch(() => undefined);
                return;
            }
            withCanvasStorePersistenceSuppressed(() =>
                withAssetStorePersistenceSuppressed(() =>
                    withUserScopedPersistenceSuppressed(() => {
                        resetUserScopedMemory();
                    }),
                ),
            );
            useUserStore.getState().setUser(payload.user);
            userApplied = true;
            // 在用户身份生效后再次取消并清空 Query 缓存，防止异步 flush 窗口内仍有已挂载组件写回旧账号查询数据。
            if (previousUserId !== nextUserId) {
                void appQueryClient.cancelQueries();
                appQueryClient.clear();
            }
            useUserStore.getState().setRuntimeLimits(payload.runtimeLimits);
            useUserStore.getState().setDrawingEngine(payload.drawingEngine);
            useUserStore.getState().setFeatures(payload.features);
            useUserStore.getState().setReferralAvailable(payload.referralAvailable);
            useUserStore.getState().setUserGroup(payload.userGroup);
            installRemoteUserDataAutoSync();
            // 先恢复轻量的本地配置并立即并行发起模型目录请求，不等待重型画布/素材 IndexedDB 恢复。
            const persistedConfig = safeScopedStorageGet(CONFIG_STORE_KEY);
            const configHydration = Promise.allSettled([useConfigStore.persist.rehydrate(), useCreationPreferencesStore.persist.rehydrate()]).then(() => {
                if (!isCurrentSession(generation, nextUserId)) return;
                catalogInitialConfig = persistedConfig ? undefined : useConfigStore.getState().config;
                // 失败状态保留给页面重试，不把网络故障当成空模型目录。
                void refreshSystemChannels().catch(() => {});
            });
            const hydrationPromise = hydrateUserSessionData(payload, generation, configHydration);
            if (blockOnWorkspaceData) {
                try {
                    // 画布路由下缓存恢复和同步基线先于工作区开放，防止生成/编辑抢跑，或被初始化误记为已同步。
                    await hydrationPromise;
                } catch (error) {
                    if (isCurrentSession(generation, nextUserId)) console.warn("用户工作区后台初始化失败，基础页面仍可继续", error);
                }
            } else {
                const bgTask = hydrationPromise.catch((error) => {
                    if (isCurrentSession(generation, nextUserId)) console.warn("用户工作区后台初始化失败，基础页面仍可继续", error);
                });
                registerRemoteUserDataBackgroundInit(bgTask);
                await configHydration;
            }
        } finally {
            if (userApplied ? isCurrentSession(generation, nextUserId) : isCurrentGeneration(generation) && !isUserSessionInvalidated()) {
                useUserStore.getState().setHydrated(true);
            }
        }
    })();
    activeApplyTail = run;
    await run;
    if (activeApplyTail === run) activeApplyTail = undefined;
}

function resetUserScopedMemory() {
    useCanvasStore.setState({ projects: [], drafts: {}, hydrated: false });
    useCanvasHistoryStore.setState({ deletedProjects: [] });
    useAssetStore.setState({ assets: [], hydrated: false });
    clearPendingPersistedModelSelection();
    useConfigStore.setState({ config: normalizeConfigSnapshot({ config: defaultConfig }).config });
    usePluginStore.setState({ hydrated: false, installations: [], runtimeStatuses: {}, pluginStates: {} });
    useCreationPreferencesStore.setState({ hydrated: false, preferences: {} });
    useInspirationStore.setState({ hydrated: false, custom: [], overrides: {}, hidden: [], favorites: [] });
    // 全局 Agent、画布 UI 选择、预演台与导入导出状态属于账号会话，切换账号必须清空。
    useGlobalAgentStore.getState().reset();
    useCanvasUiStore.setState({ editingProjectId: null, editingProjectTitle: "", selectedProjectIds: [], deleteProjectIds: [] });
    usePrevisWorkbenchStore.getState().reset();
    useCanvasTransferStore.getState().resolveExport(null);
    useCanvasTransferStore.getState().closeImport();
}

async function hydrateUserSessionData(payload: AuthSessionPayload, generation: number, configHydration: Promise<void>) {
    const startedAt = performance.now();
    const userId = payload.user?.id || "";
    // resetUserScopedMemory 已在持久化抑制下清空所有用户级 store；此处直接 rehydrate，
    // 避免 IndexedDB 为空时覆盖掉 useCanvasStore 从 localStorage journal 崩溃恢复的画布。
    await Promise.allSettled([configHydration, useCanvasStore.persist.rehydrate(), useCanvasHistoryStore.persist.rehydrate(), useAssetStore.persist.rehydrate(), usePluginStore.persist.rehydrate(), useInspirationStore.persist.rehydrate()]);
    if (!isCurrentSession(generation, userId)) return;

    if (userId) {
        await initializeRemoteUserDataSession(userId);
    } else {
        resetRemoteUserDataSync();
    }

    if (isCurrentSession(generation, userId)) {
        recordDiagnosticEvent({
            category: "navigation",
            level: "info",
            code: "startup.workspace_background_ready",
            message: "工作区后台状态初始化完成",
            durationMs: performance.now() - startedAt,
        });
    }
}

function isCurrentSession(generation: number, userId: string) {
    return !isUserSessionInvalidated() && generation === sessionGeneration && (useUserStore.getState().user?.id || "") === userId;
}

function isCurrentGeneration(generation: number) {
    return generation === sessionGeneration;
}

function safeScopedStorageGet(key: string) {
    try {
        return scopedLocalStorage.getItem(key);
    } catch (error) {
        console.warn("读取用户本地配置失败", { key, error });
        return null;
    }
}

export function refreshSystemChannels(): Promise<void> {
    const generation = sessionGeneration;
    const userId = useUserStore.getState().user?.id || "";
    if (!isCurrentSession(generation, userId)) return Promise.reject(new DOMException("账号已切换，请重新加载", "AbortError"));
    if (catalogRequest?.generation === generation) return catalogRequest.promise;
    useModelCatalogStore.setState({ status: "loading" });
    const promise = (async () => {
        try {
            const catalog = await getModelCatalog();
            if (!isCurrentSession(generation, userId)) throw new DOMException("账号已切换，请重新加载", "AbortError");
            const channels = modelCatalogChannels(catalog);
            if (catalogInitialConfig && useConfigStore.getState().config === catalogInitialConfig) {
                // 重试仍可初始化首次配置，但不能覆盖等待期间用户做过的编辑。
                const initialSystemConfig = { ...defaultConfig, channels, imageModels: undefined, videoModels: undefined, textModels: undefined, audioModels: undefined };
                useConfigStore.getState().replaceConfig(normalizeConfigSnapshot({ config: initialSystemConfig }).config);
            } else {
                useConfigStore.getState().mergeSystemChannels(channels);
            }
            if (Array.isArray(catalog.displayGroupOrder)) {
                useConfigStore.getState().updateConfig("displayGroupOrder", catalog.displayGroupOrder);
            }
            catalogInitialConfig = undefined;
            useModelCatalogStore.setState({ status: "ready" });
        } catch (error) {
            if (isCurrentSession(generation, userId)) useModelCatalogStore.setState({ status: "error" });
            throw error;
        } finally {
            if (catalogRequest?.generation === generation) catalogRequest = undefined;
        }
    })();
    catalogRequest = { generation, promise };
    return promise;
}

// 目录仅接受系统渠道模型，避免畸形响应被当成空目录写入配置。
function modelCatalogChannels(catalog: ModelCatalogResponse): ModelChannel[] {
    if (catalog.source === "system") {
        if (!Array.isArray(catalog.channels)) throw new Error("模型目录响应缺少系统渠道列表");
        return systemChannelModelChannels(catalog.channels);
    }
    throw new Error("模型目录响应来源无效");
}

// 系统渠道模型转换为前端配置格式
export function systemChannelModelChannels(channels: PublicChannelCatalog[]): ModelChannel[] {
    return channels.map((channel) => {
        const availableModels = channel.models.filter((m) => m.available);
        return {
            id: channel.id,
            name: channel.displayName,
            sortOrder: channel.sortOrder,
            // 系统渠道必须走带渠道 ID 的站内代理；/api 只是业务 API 根路径，
            // 不能作为模型请求的运行时 Base URL 传给 channelRequest。
            baseUrl: `/api/${channel.id}`,
            apiKey: "system",
            apiFormat: "openai",
            scope: "system" as const,
            enabled: true,
            models: availableModels.map((m) => m.modelKey),
            modelAliases: {},
            modelCosts: availableModels.map((model) => {
                // 标量价格仅用于旧配置兼容；创作端按完整 SKU 档位展示和匹配价格。
                const firstTier = model.priceTiers?.[0];
                const unitPrice = firstTier?.unitPriceMicrocredits || 0;
                const inputPrice = firstTier?.inputTokenPriceMicrocredits || 0;
                const outputPrice = firstTier?.outputTokenPriceMicrocredits || 0;
                const cachedPrice = firstTier?.cachedTokenPriceMicrocredits || 0;
                const billingMode = firstTier?.billingMode || "fixed_request";
                const logicalPriceTiers = (model.priceTiers || []).map((tier) => ({
                    selector: tier.selector || {},
                    resolution: tier.resolution || "*",
                    videoSeconds: tier.videoSeconds || 0,
                    billingMode: tier.billingMode as "fixed_request" | "per_second" | "token" | "image_usage",
                    imagePricing: tier.imagePricing,
                    unitPriceMicrocredits: tier.unitPriceMicrocredits || 0,
                    inputTokenPriceMicrocredits: tier.inputTokenPriceMicrocredits || 0,
                    outputTokenPriceMicrocredits: tier.outputTokenPriceMicrocredits || 0,
                    cachedTokenPriceMicrocredits: tier.cachedTokenPriceMicrocredits || 0,
                    cacheWriteTokenPriceMicrocredits: tier.cacheWriteTokenPriceMicrocredits || 0,
                    ...(tier.tokenPriceRules?.length ? { tokenPriceRules: tier.tokenPriceRules } : {}),
                    referenceVideoUnitPriceMicrocredits: tier.referenceVideoUnitPriceMicrocredits || 0,
                    referenceVideoOutputTokenPriceMicrocredits: tier.referenceVideoOutputTokenPriceMicrocredits || 0,
                }));

                return {
                    model: model.modelKey,
                    displayName: model.displayName,
                    channelLabel: model.channelLabel,
                    tags: model.tags || [],
                    description: model.description || "",
                    icon: model.icon || "",
                    capability: model.capability as ModelCapability,
                    protocol: model.protocol as any,
                    textWire: isTextWire(model.textWire) ? model.textWire : undefined,
                    pricePolicy: "channel" as const,
                    billingMode: billingMode as any,
                    unitPriceMicrocredits: unitPrice,
                    inputTokenPriceMicrocredits: inputPrice,
                    outputTokenPriceMicrocredits: outputPrice,
                    cachedTokenPriceMicrocredits: cachedPrice,
                    cacheWriteTokenPriceMicrocredits: firstTier?.cacheWriteTokenPriceMicrocredits || 0,
                    capabilityConfig: (model.capabilityConfig as ModelCapabilityConfig | undefined) || defaultModelCapabilityConfig(),
                    channelModelId: model.id,
                    channelId: channel.id,
                    modelKey: model.modelKey,
                    sortOrder: model.sortOrder ?? 0,
                    logicalPriceTiers,
                    availability: model.availability,
                    available: model.available,
                    referenceVideoBilling: model.capability === "video" && model.referenceVideoBilling === true,
                };
            }),
        };
    });
}

export function projectLogicalCapability(spec: CapabilitySpec, defaults: Record<string, unknown>): ModelCapabilityConfig {
    const projected = defaultModelCapabilityConfig();
    if (spec.capability === "image" && projected.image) {
        projected.image.references.maxImages = spec.inputs?.image?.max ?? 0;
        projected.image.references.maskSupported = (spec.inputs?.mask?.max ?? 0) > 0;
        projected.image.size = { parameter: "none", values: [], default: "auto", allowCustom: false };
        projected.image.quality = { supported: false, values: [], default: "auto" };
        projected.image.transparentBackground = { supported: false, default: false };
        const sizeOption = spec.options?.size || spec.options?.aspectRatio;
        const sizeValues = stringValues(sizeOption);
        const sizeAllowsCustom = sizeValues.includes("*") || Boolean(spec.imageSize?.allowCustom);
        const concreteSizeValues = sizeValues.filter((value) => value !== "*");
        const sizePresets = concreteSizeValues.length ? concreteSizeValues : sizeAllowsCustom ? [...STANDARD_IMAGE_SIZE_VALUES] : [];
        if (sizePresets.length || sizeAllowsCustom || spec.imageSize?.presets?.length) {
            const parameter = spec.imageSize?.parameter === "aspect_ratio" || spec.imageSize?.parameter === "size" ? spec.imageSize.parameter : "size";
            const sourceSize = String(spec.imageParameters?.find((field) => field.name === "size")?.default ?? "");
            const defaultRatio = sourceSize.includes(":") ? sourceSize : spec.imageSize?.presets?.find((preset) => preset.size === sourceSize)?.ratio;
            projected.image.size = { parameter, values: sizePresets, default: concreteDefault(defaults.size, sizePresets, "1:1"), allowCustom: sizeAllowsCustom, defaultTier: spec.imageSize?.defaultTier, defaultRatio };
            if (spec.imageSize?.presets?.length) projected.image.size = imageSizeConfigWithPresets(projected.image, spec.imageSize.presets);
        }
        applyStringOption(spec.options?.quality, defaults.quality, (values, initial) => {
            projected.image!.quality = { supported: true, values, default: initial };
        });
        projected.image.maxOutputs = maxNumericOption(spec.options?.count, 1);
        projected.image.transparentBackground = booleanOption(spec.options?.transparentBackground, defaults.transparentBackground);
        if (spec.imageParameters)
            projected.image = projectImageParameters(
                projected.image,
                imageParametersForSpec(spec).map((field) => ({ ...field, default: (defaults[field.name] as import("./image-parameters").ImageParameterValue | undefined) ?? field.default })),
            );
    }
    if (spec.capability === "video" && projected.video) {
        projected.video.references.minImages = spec.inputs?.image?.min ?? 0;
        projected.video.references.maxImages = spec.inputs?.image?.max ?? 0;
        projected.video.references.maxVideos = spec.inputs?.video?.max ?? 0;
        projected.video.references.maxAudios = spec.inputs?.audio?.max ?? 0;
        projected.video.operations = spec.operations || [];
        projected.video.defaultOperation = spec.operations?.[0] || "";
        const duration = spec.options?.videoSeconds || spec.options?.duration;
        if (duration?.values?.length) projected.video.duration = { selection: "enum", values: duration.values.map(Number).filter(Number.isFinite), default: Number(defaults.videoSeconds ?? duration.values[0]) };
        else if (duration?.min !== undefined && duration.max !== undefined) projected.video.duration = { selection: "range", min: duration.min, max: duration.max, step: duration.step || 1, default: Number(defaults.videoSeconds ?? duration.min) };
        projected.video.ratios = stringValues(spec.options?.size || spec.options?.aspectRatio);
        projected.video.defaultRatio = concreteDefault(defaults.size, projected.video.ratios, "");
        projected.video.resolutions = stringValues(spec.options?.vquality || spec.options?.resolution);
        projected.video.defaultResolution = String(defaults.vquality ?? projected.video.resolutions[0] ?? "");
        projected.video.generateAudio = booleanOption(spec.options?.videoGenerateAudio, defaults.videoGenerateAudio);
        projected.video.watermark = booleanOption(spec.options?.videoWatermark, defaults.videoWatermark);
    }
    return projected;
}

function applyStringOption(option: OptionConstraint | undefined, fallback: unknown, apply: (values: string[], initial: string) => void) {
    const values = stringValues(option);
    if (values.length) apply(values, concreteDefault(fallback, values, values[0]));
}

function stringValues(option?: OptionConstraint) {
    return (option?.values || [])
        .map(String)
        .map((value) => value.trim())
        .filter(Boolean);
}

function concreteDefault(value: unknown, values: string[], fallback: string) {
    const candidate = String(value ?? "").trim();
    return candidate && candidate !== "*" && values.includes(candidate) ? candidate : values.find((item) => item !== "*") || fallback;
}

function maxNumericOption(option: OptionConstraint | undefined, fallback: number) {
    if (option?.max !== undefined) return option.max;
    const values = (option?.values || []).map(Number).filter(Number.isFinite);
    return values.length ? Math.max(...values) : fallback;
}

function booleanOption(option: OptionConstraint | undefined, fallback: unknown) {
    const supported = (option?.values || []).some((value) => value === true || value === "true");
    return { supported, default: supported && String(fallback) === "true" };
}
