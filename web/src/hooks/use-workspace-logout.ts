import { App } from "antd";
import { useState } from "react";

import { useAuthEntry } from "@/hooks/use-auth-entry";
import { getActiveUserScope, scopedStorageKey } from "@/lib/user-scope";
import { logout } from "@/services/api/auth";
import { setExplicitLogoutInProgress } from "@/services/api/request";
import { CONFIG_STORE_KEY } from "@/stores/use-config-store";

export function clearPersistedUserConfigSecrets(activeScope: string) {
    if (!activeScope || typeof window === "undefined") return;
    try {
        // 显式退出时移除该账号（含个人与所有团队工作区）本地明文保存的第三方渠道密钥，避免共享设备残留。
        const baseUserId = activeScope.split(":team:")[0];
        const teamPrefix = `${CONFIG_STORE_KEY}:user:${baseUserId}:team:`;
        const keysToRemove = new Set<string>([scopedStorageKey(CONFIG_STORE_KEY, activeScope), scopedStorageKey(CONFIG_STORE_KEY, baseUserId)]);
        for (let i = 0; i < window.localStorage.length; i += 1) {
            const key = window.localStorage.key(i);
            if (key && key.startsWith(teamPrefix)) {
                keysToRemove.add(key);
            }
        }
        for (const key of keysToRemove) {
            window.localStorage.removeItem(key);
        }
    } catch {
        // 存储被禁用时忽略。
    }
}

/**
 * 工作区退出登录：供侧栏底部与顶部账户菜单共用。
 * 写路径强校验：失败必须明确提示，不得静默吞错。
 */
export function useWorkspaceLogout() {
    const { showLoginAfterSignOut } = useAuthEntry();
    const { message } = App.useApp();
    const [loggingOut, setLoggingOut] = useState(false);

    const handleLogout = async () => {
        if (loggingOut) return;
        setLoggingOut(true);
        setExplicitLogoutInProgress(true);
        try {
            const activeScope = getActiveUserScope();
            await logout();
            clearPersistedUserConfigSecrets(activeScope);
            const { applyUserSession } = await import("@/lib/user-session");
            await applyUserSession({ user: null });
            message.success("已退出登录");
            showLoginAfterSignOut();
        } catch (error) {
            message.error(error instanceof Error ? error.message : "退出失败");
        } finally {
            setExplicitLogoutInProgress(false);
            setLoggingOut(false);
        }
    };

    return { handleLogout, loggingOut };
}
