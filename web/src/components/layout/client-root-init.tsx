import { useEffect, useRef } from "react";
import { App } from "antd";
import { useTranslation } from "react-i18next";

import { createModelChannel, useConfigStore, type ModelChannel } from "@/stores/use-config-store";
import { navigateToSettings } from "@/lib/settings-navigation";
import { initializeClientDiagnostics, setDiagnosticUserScope } from "@/services/diagnostics/client-diagnostics";
import { fetchPluginRuntimeState, setUserPluginEnabled } from "@/services/api/plugins";
import { usePluginStore } from "@/stores/use-plugin-store";
import { useUserStore } from "@/stores/use-user-store";
import { appQueryClient } from "@/lib/query-client";
import { usePersonalAppearanceQuery } from "@/hooks/use-personal-appearance";

export function parseImportedBaseUrl(raw: string | null): string | null {
    const value = raw?.trim();
    if (!value) return null;
    try {
        const parsed = new URL(value);
        if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return null;
        if (!parsed.hostname || parsed.username || parsed.password) return null;
        return parsed.toString().replace(/\/+$/, "");
    } catch {
        return null;
    }
}

function channelHasCredentialsOrCustomHeaders(channel: ModelChannel): boolean {
    if (channel.scope === "system") return true;
    if (channel.apiKey.trim() || channel.secretKey?.trim() || channel.hasApiKey || channel.hasSecretKey) return true;
    return Boolean(channel.headers?.some((header) => header.name.trim() || header.value.trim()));
}

export function applyImportedBaseUrlToChannels(channels: ModelChannel[], baseUrl: string, defaultChannelName: string): ModelChannel[] {
    const normalized = baseUrl.trim().replace(/\/+$/, "");
    const existingCleanMatch = channels.find((channel) => !channelHasCredentialsOrCustomHeaders(channel) && channel.baseUrl.trim().replace(/\/+$/, "") === normalized);
    if (existingCleanMatch) return channels;
    const cleanChannel = createModelChannel({
        ...(channels.length === 0 ? { id: "default" } : {}),
        name: defaultChannelName,
        baseUrl: normalized,
        apiKey: "",
        secretKey: "",
        headers: [],
        scope: "user",
    });
    return [...channels, cleanChannel];
}

export function ClientRootInit() {
    const { t } = useTranslation();
    const userId = useUserStore((state) => state.user?.id || "");
    usePersonalAppearanceQuery(userId);
    const { message } = App.useApp();
    const handledConfigParams = useRef(false);
    const updateConfig = useConfigStore((state) => state.updateConfig);
    const setRuntimeStatuses = usePluginStore((state) => state.setRuntimeStatuses);
    const setPluginStates = usePluginStore((state) => state.setPluginStates);
    const pluginStoreHydrated = usePluginStore((state) => state.hydrated);

    useEffect(
        () => () => {
            usePluginStore.getState().setRuntimeStatuses({});
            usePluginStore.getState().setPluginStates({});
        },
        [],
    );

    useEffect(() => {
        if (!userId || !pluginStoreHydrated) return;
        let cancelled = false;
        void appQueryClient
            .fetchQuery({ queryKey: ["plugin-runtime", userId], queryFn: fetchPluginRuntimeState, staleTime: 30_000 })
            .then(async (runtime) => {
                if (cancelled || useUserStore.getState().user?.id !== userId) return;
                const statuses = { ...runtime.statuses };
                const states = { ...runtime.states };
                const legacyEnabledIds = usePluginStore
                    .getState()
                    .installations.filter((installation) => installation.enabled && states[installation.manifest.id]?.canToggle && !states[installation.manifest.id]?.userConfigured)
                    .map((installation) => installation.manifest.id);
                if (legacyEnabledIds.length) {
                    try {
                        const migrated = await Promise.all(legacyEnabledIds.map((pluginId) => setUserPluginEnabled(pluginId, true)));
                        for (const state of migrated) states[state.pluginId] = state;
                        for (const pluginId of legacyEnabledIds) statuses[pluginId] = states[pluginId]?.effectiveEnabled ? "enabled" : "disabled";
                    } catch (error) {
                        console.warn("迁移用户插件启用状态失败，已保留服务端状态", error);
                    }
                }
                if (!cancelled && useUserStore.getState().user?.id === userId) {
                    setRuntimeStatuses(statuses);
                    setPluginStates(states);
                }
            })
            .catch(() => {
                if (!cancelled) {
                    setRuntimeStatuses({});
                    setPluginStates({});
                }
            });
        return () => {
            cancelled = true;
        };
    }, [pluginStoreHydrated, setPluginStates, setRuntimeStatuses, userId]);

    useEffect(() => {
        initializeClientDiagnostics();
    }, []);

    useEffect(() => {
        setDiagnosticUserScope(userId);
    }, [userId]);

    useEffect(() => {
        if (handledConfigParams.current) return;
        const searchParams = new URLSearchParams(window.location.search);
        const rawBaseUrl = searchParams.get("baseUrl") || searchParams.get("baseurl");
        const ignoredApiKey = searchParams.has("apiKey") || searchParams.has("apikey");
        if (!rawBaseUrl && !ignoredApiKey) return;
        handledConfigParams.current = true;
        searchParams.delete("baseUrl");
        searchParams.delete("baseurl");
        searchParams.delete("apiKey");
        searchParams.delete("apikey");
        window.history.replaceState(null, "", `${window.location.pathname}${searchParams.size ? `?${searchParams}` : ""}${window.location.hash}`);
        const baseUrl = parseImportedBaseUrl(rawBaseUrl);
        if (baseUrl) {
            updateConfig("channels", applyImportedBaseUrlToChannels(useConfigStore.getState().config.channels, baseUrl, t("account.layout.clientInit.defaultChannel")));
        }
        navigateToSettings({ section: "channels" });
        if (ignoredApiKey) message.warning(t("account.layout.clientInit.apiKeyIgnored"));
        else if (baseUrl) message.success(t("account.layout.clientInit.baseUrlImported"));
        else if (rawBaseUrl) message.warning("无效的 Base URL，仅支持 http:// 或 https:// 地址");
    }, [message, t, updateConfig]);

    return null;
}
