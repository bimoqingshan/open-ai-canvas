import { lazy, Suspense, useEffect, useRef, useState, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";
import { useTranslation } from "react-i18next";

import { BannerAnnouncementsSlider } from "@/components/layout/banner-announcements-slider";
import { GuideOnboardingPopover } from "@/components/layout/guide-onboarding-popover";
import { WorkspaceSidebarNav } from "@/components/layout/workspace-sidebar-nav";
import { readWorkspaceSidebarCollapsed, writeWorkspaceSidebarCollapsed } from "@/components/layout/workspace-sidebar-state";
import { WorkspaceTopBar } from "@/components/layout/workspace-top-bar";
import { WorkspaceTopBarExtensionProvider } from "@/components/layout/workspace-top-bar-extension";
import { WorkspaceStorageLimitNotice } from "@/components/layout/workspace-storage-limit-notice";
import { WorkspaceWalletHost } from "@/components/layout/workspace-wallet-host";
import { GenerationSuccessNotifier } from "@/components/layout/generation-success-notifier";
import { useMediaQuery } from "@/hooks/use-media-query";
import { useWorkspaceDocumentTitle } from "@/hooks/use-workspace-document-title";
import { cn } from "@/lib/utils";
import { isSpatialWorkbenchPath, workspacePagePath } from "@/lib/workspace-routes";

const WorkspaceCommandPalette = lazy(() => import("@/components/layout/workspace-command-palette").then((module) => ({ default: module.WorkspaceCommandPalette })));
const ModelSetupGuide = lazy(() => import("@/components/layout/model-setup-guide").then((module) => ({ default: module.ModelSetupGuide })));

export function AppWorkspaceShell({ children }: { children: ReactNode }) {
    const { t } = useTranslation();
    const { pathname, search } = useLocation();
    const navigate = useNavigate();
    const mobileViewport = useMediaQuery("(width < 1024px)");
    const sidebarRef = useRef<HTMLElement>(null);
    const [mobileTrigger, setMobileTrigger] = useState<HTMLElement | null>(null);
    const [desktopSidebarCollapsed, setDesktopSidebarCollapsed] = useState(readWorkspaceSidebarCollapsed);
    const [paletteOpen, setPaletteOpen] = useState(false);
    useWorkspaceDocumentTitle();

    const pagePath = workspacePagePath(pathname);
    const dramaStudio = pagePath !== "/projects/new" && /^\/projects\/[^/]+(?:\/e\/[^/]+)?$/.test(pagePath);
    const params = new URLSearchParams(search);
    const episodeCut = dramaStudio && pagePath.includes("/e/") && params.get("tab") === "final" && !["cast", "inbox", "settings"].includes(params.get("view") ?? "");
    const hideChrome = pathname.startsWith("/admin") || /^\/canvas\/[^/]+/.test(pagePath) || dramaStudio || /^\/linghua\/community\/(?!mine(?:\/|$))[^/]+$/.test(pathname);
    const showGlobalTopBar = !hideChrome;
    const spatialWorkbench = isSpatialWorkbenchPath(pathname);
    const creationWorkspace = pagePath === "/" || pagePath === "/create";
    const teamWorkspace = pathname.startsWith("/teams/");
    const mobileSidebarOpen = mobileViewport && !hideChrome && mobileTrigger !== null;
    const sidebarCollapsed = mobileViewport ? !mobileSidebarOpen : desktopSidebarCollapsed;

    useEffect(() => {
        setMobileTrigger(null);
    }, [pathname, hideChrome, mobileViewport]);

    useEffect(() => {
        if (!mobileSidebarOpen) return;
        const sidebar = sidebarRef.current;
        // 折叠侧栏里的分组也可直接展开，保留实际入口，避免关闭时抢走新弹窗的焦点。
        mobileTrigger.focus({ preventScroll: true });
        return () => {
            if (sidebar?.contains(document.activeElement) || document.activeElement === document.body) mobileTrigger.focus({ preventScroll: true });
        };
    }, [mobileSidebarOpen, mobileTrigger]);

    const closeMobileSidebar = () => setMobileTrigger(null);

    const expandDesktopSidebar = () => {
        setDesktopSidebarCollapsed(false);
        writeWorkspaceSidebarCollapsed(false);
    };

    const collapseDesktopSidebar = () => {
        setDesktopSidebarCollapsed(true);
        writeWorkspaceSidebarCollapsed(true);
    };

    const handleNavClick = () => {
        if (mobileViewport) closeMobileSidebar();
    };

    // ⌘K / Ctrl+K 全局呼出搜索面板。
    useEffect(() => {
        const handler = (event: KeyboardEvent) => {
            if (teamWorkspace || event.defaultPrevented || event.isComposing || event.keyCode === 229) return;
            if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
                event.preventDefault();
                if (!event.repeat) setPaletteOpen((open) => !open);
            }
        };
        window.addEventListener("keydown", handler);
        return () => window.removeEventListener("keydown", handler);
    }, [teamWorkspace]);

    useEffect(() => {
        const handleWorkspaceNavigation = (rawEvent: Event) => {
            const event = rawEvent as CustomEvent<{ to?: string }>;
            if (!event.detail?.to) return;
            event.preventDefault();
            navigate(event.detail.to);
        };
        window.addEventListener("workspace:navigate", handleWorkspaceNavigation);
        return () => window.removeEventListener("workspace:navigate", handleWorkspaceNavigation);
    }, [navigate]);

    return (
        <>
            <WorkspaceTopBarExtensionProvider>
                <div className={cn("app-workspace-shell flex h-dvh min-h-0 w-full flex-col overflow-hidden", spatialWorkbench && "is-spatial", creationWorkspace && "is-creation-workspace")}>
                    {showGlobalTopBar ? <BannerAnnouncementsSlider /> : null}

                    <div className={cn("app-workspace-main-row flex min-h-0 min-w-0 flex-1 overflow-hidden", !hideChrome && "has-workspace-sidebar")}>
                        {!hideChrome ? (
                            <aside
                                ref={sidebarRef}
                                id="workspace-sidebar"
                                className={cn("app-workspace-sidebar flex h-full shrink-0 flex-col overflow-hidden", mobileSidebarOpen && "is-mobile-expanded", sidebarCollapsed && "is-collapsed")}
                                onKeyDown={(event) => {
                                    if (!mobileSidebarOpen || event.key !== "Escape" || event.defaultPrevented || !event.currentTarget.contains(event.target as Node)) return;
                                    event.preventDefault();
                                    closeMobileSidebar();
                                }}
                            >
                                <WorkspaceSidebarNav
                                    collapsed={sidebarCollapsed}
                                    mobile={mobileViewport}
                                    onNavigate={handleNavClick}
                                    onOpenSearch={() => setPaletteOpen(true)}
                                    onExpand={mobileViewport ? setMobileTrigger : expandDesktopSidebar}
                                    onCollapse={mobileViewport ? closeMobileSidebar : collapseDesktopSidebar}
                                />
                            </aside>
                        ) : null}

                        {showGlobalTopBar && mobileSidebarOpen ? <button type="button" className="app-workspace-sidebar-scrim" tabIndex={-1} aria-label={t("shell.collapseSidebar")} onClick={closeMobileSidebar} /> : null}

                        <div className="app-workspace-stage relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden" inert={showGlobalTopBar && mobileSidebarOpen}>
                            {showGlobalTopBar ? <WorkspaceTopBar /> : null}
                            {!(episodeCut || pathname === "/login" || pathname === "/register" || pathname.startsWith("/admin") || pathname.startsWith("/teams")) ? (
                                <Suspense fallback={null}>
                                    <ModelSetupGuide compact={dramaStudio || (showGlobalTopBar && (mobileViewport || !creationWorkspace))} />
                                </Suspense>
                            ) : null}
                            <div className={cn("relative min-h-0 min-w-0 flex-1 overflow-hidden", showGlobalTopBar && "workspace-route-content")}>{children}</div>
                        </div>
                    </div>

                    {paletteOpen && !teamWorkspace ? (
                        <Suspense fallback={null}>
                            <WorkspaceCommandPalette open onClose={() => setPaletteOpen(false)} />
                        </Suspense>
                    ) : null}
                </div>
            </WorkspaceTopBarExtensionProvider>
            <WorkspaceWalletHost />
            <WorkspaceStorageLimitNotice />
            <GenerationSuccessNotifier />
            <GuideOnboardingPopover hidden={hideChrome || episodeCut || pathname.startsWith("/teams")} />
        </>
    );
}
