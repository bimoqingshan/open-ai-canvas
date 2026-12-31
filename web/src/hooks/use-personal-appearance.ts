import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getPersonalAppearance, savePersonalAssistant, type AssistantAvatarPreference } from "@/services/api/appearance";
import { useAppearancePreferencesStore } from "@/stores/use-appearance-preferences-store";

const appearanceKey = (userId: string) => ["personal-appearance", userId] as const;

function restoreAvatar(userId: string, avatar: AssistantAvatarPreference) {
    useAppearancePreferencesStore.getState().update(userId, { avatar: avatar.choice, customAvatar: avatar.customAvatar });
}

export function usePersonalAppearanceQuery(userId: string) {
    return useQuery({
        queryKey: appearanceKey(userId),
        enabled: Boolean(userId),
        refetchOnWindowFocus: true,
        queryFn: async ({ signal }) => {
            const appearance = await getPersonalAppearance(userId, signal);
            signal.throwIfAborted();
            // 升级后首次登录没有云端记录，保留用户在此设备上已有的选择。
            if (appearance.assistantAvatar) restoreAvatar(userId, appearance.assistantAvatar);
            return appearance;
        },
    });
}

export function useSavePersonalAssistant(userId: string) {
    const client = useQueryClient();
    return useMutation({
        scope: { id: `personal-appearance:${userId}` },
        mutationFn: async (avatar: AssistantAvatarPreference) => {
            const queryKey = appearanceKey(userId);
            await client.cancelQueries({ queryKey });
            const saved = await savePersonalAssistant(userId, avatar);
            await client.cancelQueries({ queryKey });
            restoreAvatar(userId, saved.assistantAvatar);
            client.setQueryData(queryKey, saved);
        },
    });
}
