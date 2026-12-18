import { Popover } from "antd";
import { CircleUserRound } from "lucide-react";
import { lazy, Suspense, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { AuthLoginLink } from "@/components/auth/auth-login-link";
import { WorkspaceAccountCard } from "./workspace-account-card";
import type { AccountSection } from "./workspace-account-management-dialog";
import { UserAvatar } from "./user-avatar";
import { UserGroupAvatarRing } from "./user-group-badge";
import { useMediaQuery } from "@/hooks/use-media-query";
import { WORKSPACE_ACCOUNT_MANAGEMENT_OPEN_EVENT, type WorkspaceAccountManagementOpenDetail } from "@/lib/workspace-account-management";
import { openWorkspaceWallet } from "@/lib/workspace-wallet";
import { useUserStore } from "@/stores/use-user-store";

const WorkspaceAccountManagementDialog = lazy(() => import("./workspace-account-management-dialog").then((module) => ({ default: module.WorkspaceAccountManagementDialog })));

/** 顶部账户入口展示完整账户菜单。 */
export function WorkspaceAccountMenu() {
    const user = useUserStore((state) => state.user);
    const hydrated = useUserStore((state) => state.hydrated);
    const canHover = useMediaQuery("(hover: hover) and (pointer: fine)");
    const [menuOpen, setMenuOpen] = useState(false);
    const [managementOpen, setManagementOpen] = useState(false);
    const [managementSection, setManagementSection] = useState<AccountSection>("profile");
    const { t } = useTranslation();

    useEffect(() => {
        setMenuOpen(false);
        setManagementOpen(false);
        setManagementSection("profile");
    }, [user?.id]);

    useEffect(() => {
        if (!user) return;
        const onOpen = (event: Event) => {
            const detail = (event as CustomEvent<WorkspaceAccountManagementOpenDetail>).detail;
            setMenuOpen(false);
            setManagementSection((detail?.section as AccountSection) || "profile");
            setManagementOpen(true);
        };
        window.addEventListener(WORKSPACE_ACCOUNT_MANAGEMENT_OPEN_EVENT, onOpen);
        return () => window.removeEventListener(WORKSPACE_ACCOUNT_MANAGEMENT_OPEN_EVENT, onOpen);
    }, [user]);

    if (!hydrated) {
        return <span className="size-9 animate-pulse rounded-[var(--r-md)] bg-foreground/[.06]" aria-hidden />;
    }

    return user ? (
        <>
            <Popover
                trigger={canHover ? ["hover", "click"] : ["click"]}
                placement="bottomRight"
                arrow={false}
                rootClassName="workspace-account-popover"
                open={menuOpen}
                onOpenChange={setMenuOpen}
                content={
                    <div className="workspace-topbar-account-menu">
                        <WorkspaceAccountCard
                            onNavigate={() => setMenuOpen(false)}
                            onWallet={() => {
                                setMenuOpen(false);
                                openWorkspaceWallet();
                            }}
                            onAccountManagement={() => {
                                setMenuOpen(false);
                                setManagementSection("profile");
                                setManagementOpen(true);
                            }}
                        />
                    </div>
                }
            >
                <button type="button" className="app-workspace-topbar-icon-button app-workspace-account-trigger" aria-label={t("shell.accountMenu")} aria-expanded={menuOpen} title={user.displayName || user.username}>
                    <UserGroupAvatarRing>
                        <UserAvatar user={user} className="size-6" />
                    </UserGroupAvatarRing>
                </button>
            </Popover>
            {managementOpen ? (
                <Suspense fallback={null}>
                    <WorkspaceAccountManagementDialog key={user.id} open={managementOpen} initialSection={managementSection} onClose={() => setManagementOpen(false)} onWallet={() => openWorkspaceWallet()} />
                </Suspense>
            ) : null}
        </>
    ) : (
        <AuthLoginLink className="inline-flex items-center gap-2 px-2 text-xs text-foreground/55" aria-label={t("shell.login")} title={t("shell.login")}>
            <CircleUserRound className="size-5" />
            <span className="hidden sm:inline">{t("shell.guestShort")}</span>
        </AuthLoginLink>
    );
}
