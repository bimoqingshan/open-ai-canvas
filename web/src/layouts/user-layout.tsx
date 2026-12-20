import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useLocation } from "react-router";
import { ConfigProvider } from "antd";

import { AppWorkspaceShell } from "@/components/layout/app-top-nav";
import { GlobalAgentLauncher } from "@/components/canvas/canvas-agent-launcher";
import { useAgentPanelDockLayout } from "@/components/canvas/use-agent-panel-dock";
import { cn } from "@/lib/utils";
import { isSpatialWorkbenchPath, workspacePagePath } from "@/lib/workspace-routes";
import { getWorkspaceAntThemeConfig } from "@/lib/app-theme";
import { workspaceAgentPage } from "@/lib/agent-page-context";
import { useGlobalAgentStore } from "@/stores/use-global-agent-store";
import { useUserStore } from "@/stores/use-user-store";
import { TeamInvitationCenter } from "@/components/layout/team-invitation-center";
import { TeamSpaceDirectoryHost } from "@/components/layout/team-space-directory";
import { AgentPageActivity } from "@/components/layout/agent-page-activity";
import { getFeatureAvailability } from "@/services/api/auth";
import "@/styles/workspace-product.css";
import "@/styles/workspace-menus.css";
import "@/styles/workspace-shell.css";

const workspaceTheme = getWorkspaceAntThemeConfig();
const WORKSPACE_SELECT_CONFIG = { classNames: { popup: { root: "workspace-quiet-popup" } } };
const WORKSPACE_POPUP_CONFIG = { classNames: { root: "workspace-quiet-popup" } };
// 平台唯一的 Agent 面板按需加载，不拖慢首屏；画布编辑器只发布画布上下文，不再自己渲染面板。
const GlobalAgentPanel = lazy(() => import("@/components/canvas/canvas-cloud-agent-panel").then((module) => ({ default: module.CanvasCloudAgentPanel })));

export default function UserLayout({ children }: { children: ReactNode }) {
    const { pathname, search, state: routeState } = useLocation();
    const adminWorkspace = pathname === "/admin" || pathname.startsWith("/admin/");
    const teamWorkspace = pathname.startsWith("/teams/");
    const spatialWorkbench = isSpatialWorkbenchPath(pathname);
    const canvasEditor = /^\/canvas\/[^/]+(?:\/|$)/.test(workspacePagePath(pathname));
    const productWorkspace = !adminWorkspace && !canvasEditor;
    const userId = useUserStore((state) => state.user?.id);
    const admin = useUserStore((state) => state.user?.role === "admin");
    const features = useUserStore((state) => state.features);
    const referralAvailable = useUserStore((state) => state.referralAvailable);
    const pageActivity = useGlobalAgentStore((state) => state.pageActivity);
    useEffect(() => {
        if (pageActivity?.status !== "running" || pageActivity.kind !== "navigation" || !pageActivity.target) return;
        if (`${pathname}${search}` === pageActivity.target) useGlobalAgentStore.getState().finishPageActivity(pageActivity.id, "success");
    }, [pageActivity, pathname, search]);
    useLayoutEffect(() => {
        const binding = userId && workspaceAgentPage(pathname, { admin, features, referralAvailable });
        if (!binding) return;
        useGlobalAgentStore.getState().setPage(binding);
        return () => {
            const current = useGlobalAgentStore.getState().page?.context;
            if (current?.kind === "workspace" && current.pageId === binding.context.pageId) useGlobalAgentStore.getState().setPage(null);
        };
    }, [pathname, userId, admin, features, referralAvailable]);
    const teamsEnabled = useUserStore((state) => state.features.teamsEnabled);
    useEffect(() => {
        if (!userId || adminWorkspace) return;
        let active = true;
        let lastRefreshedAt = Date.now();
        const refresh = async () => {
            if (document.visibilityState !== "visible") return;
            const now = Date.now();
            if (now - lastRefreshedAt < 30_000) return;
            lastRefreshedAt = now;
            try {
                const { features } = await getFeatureAvailability();
                if (active && useUserStore.getState().user?.id === userId) useUserStore.getState().setFeatures(features);
            } catch (error) {
                if (active) console.warn("工作台功能开放状态刷新失败", error);
            }
        };
        document.addEventListener("visibilitychange", refresh);
        return () => {
            active = false;
            document.removeEventListener("visibilitychange", refresh);
        };
    }, [userId, adminWorkspace]);
    // Agent 停靠在画布右侧时，工作区让出同样的宽度，画布、顶栏和角落控件都不被遮挡。
    const agentDock = useAgentPanelDockLayout(Boolean(userId) && canvasEditor);
    const agentDocked = agentDock.active;
    const creationWorkspace = pathname === "/" || pathname === "/create";
    const wasCanvasEditorRef = useRef(canvasEditor);
    useLayoutEffect(() => {
        if (teamWorkspace) useGlobalAgentStore.getState().reset();
    }, [teamWorkspace]);
    // 从画布编辑器回到创作首页时收起 Agent：画布里停靠在右侧的面板到首页会变成浮窗，挡住首页。
    // 只收起面板，对话和运行照常继续；在绘制前收起，首页不会先闪出浮窗。
    useLayoutEffect(() => {
        const leftCanvasEditor = wasCanvasEditorRef.current && !canvasEditor;
        wasCanvasEditorRef.current = canvasEditor;
        if (leftCanvasEditor && creationWorkspace && !routeState?.agentNavigation) useGlobalAgentStore.getState().closeAgent();
    }, [canvasEditor, creationWorkspace, routeState]);

    useLayoutEffect(() => {
        // Ant Design 浮层挂载在 body，必须用路由级标记隔离用户工作台与画布编辑器、运营后台。
        document.body.classList.toggle("app-user-overlays", !adminWorkspace);
        document.body.classList.toggle("app-spatial-overlays", spatialWorkbench);
        document.body.classList.toggle("app-product-overlays", productWorkspace);
        return () => {
            document.body.classList.remove("app-user-overlays");
            document.body.classList.remove("app-spatial-overlays");
            document.body.classList.remove("app-product-overlays");
        };
    }, [adminWorkspace, spatialWorkbench, productWorkspace]);

    const agentOpen = useGlobalAgentStore((state) => state.open);
    const hasAgentPrefill = useGlobalAgentStore((state) => Boolean(state.prefillRequest));
    const hasAgentBackgroundWork = useGlobalAgentStore((state) => state.activeBackgroundWork);
    const [mountedAgentUserId, setMountedAgentUserId] = useState<string | null>(null);
    const shouldMountAgent = Boolean(userId && !teamWorkspace && (agentOpen || hasAgentPrefill));
    useEffect(() => {
        if (!userId || teamWorkspace) {
            setMountedAgentUserId(null);
            return;
        }
        if (shouldMountAgent) {
            if (mountedAgentUserId !== userId) setMountedAgentUserId(userId);
            return;
        }
        if (mountedAgentUserId !== userId || hasAgentBackgroundWork) return;
        // 面板收起且完全空闲（无运行任务、审批、排队消息或草稿）时延后 5 秒卸载重型面板，释放内存与订阅。
        const timer = window.setTimeout(() => {
            setMountedAgentUserId((current) => (current === userId ? null : current));
        }, 5_000);
        return () => window.clearTimeout(timer);
    }, [hasAgentBackgroundWork, mountedAgentUserId, shouldMountAgent, teamWorkspace, userId]);
    const agentPanelMounted = Boolean(userId && !teamWorkspace && (shouldMountAgent || mountedAgentUserId === userId));

    // 所有登录页面共用同一个面板实例：首次打开或收到预填请求前只挂载轻量入口；
    // 面板一旦挂载即跨路由保留，对话、运行和事件流都不中断。
    const globalAgent =
        userId && !teamWorkspace ? (
            agentPanelMounted ? (
                <Suspense fallback={<GlobalAgentLauncher />}>
                    <GlobalAgentPanel key={userId} />
                </Suspense>
            ) : (
                <GlobalAgentLauncher />
            )
        ) : null;

    return (
        <ConfigProvider
            theme={productWorkspace ? workspaceTheme : undefined}
            select={productWorkspace ? WORKSPACE_SELECT_CONFIG : undefined}
            dropdown={productWorkspace ? WORKSPACE_POPUP_CONFIG : undefined}
            popover={productWorkspace ? WORKSPACE_POPUP_CONFIG : undefined}
        >
            {adminWorkspace ? (
                children
            ) : (
                <div
                    className={cn("app-user-workspace h-dvh overflow-hidden text-foreground", spatialWorkbench && "app-spatial-workspace", productWorkspace && "app-product-workspace")}
                    style={agentDocked ? { paddingRight: agentDock.width } : undefined}
                    data-agent-docked={agentDocked || undefined}
                >
                    <AppWorkspaceShell>{children}</AppWorkspaceShell>
                </div>
            )}
            {globalAgent}
            {userId ? <AgentPageActivity /> : null}
            {!adminWorkspace && userId && teamsEnabled ? (
                <>
                    <TeamSpaceDirectoryHost key={`directory:${userId}`} userId={userId} />
                    <TeamInvitationCenter key={userId} />
                </>
            ) : null}
        </ConfigProvider>
    );
}
