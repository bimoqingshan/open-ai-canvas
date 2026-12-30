import { useMemo } from "react";
import { captureUserSession, GUEST_SCOPE, isUserSessionInvalidated } from "@/lib/user-scope";
import { useUserStore } from "@/stores/use-user-store";

// 草稿跟随当前标签页的会话。退出再登录同一账号也会更换 signal。
export function useCreationDraftSession() {
    const userId = useUserStore((s) => (s.hydrated ? s.user?.id || GUEST_SCOPE : undefined));
    return useMemo(() => {
        if (!userId) return;
        const session = captureUserSession(true);
        if (session.userId === userId && !isUserSessionInvalidated()) return session;
    }, [userId]);
}
