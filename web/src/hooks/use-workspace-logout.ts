import { App } from "antd";
import { useState } from "react";

import { useAuthEntry } from "@/hooks/use-auth-entry";
import { logout } from "@/services/api/auth";
import { setExplicitLogoutInProgress } from "@/services/api/request";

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
            await logout();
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
