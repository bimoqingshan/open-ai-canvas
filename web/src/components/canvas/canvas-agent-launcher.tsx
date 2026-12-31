import { type CSSProperties, lazy, memo, Suspense, useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { matchPath, useLocation } from "react-router";
import { Button } from "antd";
import { Maximize2, Minus } from "lucide-react";
import { motion, useReducedMotion } from "motion/react";

import { AgentAvatarVideo } from "@/components/canvas/agent-avatar-video";
import { useAgentLauncherPosition } from "@/components/canvas/use-agent-launcher-position";
import { AgentOrb, agentOrbStateForAvatar } from "@/components/ui/agent-orb";
import { canvasThemes, type CanvasTheme } from "@/lib/canvas-theme";
import { agentAvatarClipForState, agentAvatarStateForRunStatus, isAgentAvatarBundleManifest, type AgentAvatarBundleManifest } from "@/lib/canvas/agent-appearance";
import { AGENT_LAUNCHER_COMPACT_VIEWPORT_WIDTH, resolveAgentLauncherAvatarHeight, resolveAgentLauncherOrbSize } from "@/lib/canvas/agent-launcher-position";
import { cn } from "@/lib/utils";
import { workspacePagePath } from "@/lib/workspace-routes";
import { agentAvatarBundleFileURL, assistantImageURL, live2DModelURL } from "@/services/api/appearance";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import { useEffectiveCanvasAppearance, usePersonalAppearancePreferences } from "@/stores/use-appearance-preferences-store";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useGlobalAgentStore } from "@/stores/use-global-agent-store";
import { useThemePack } from "@/themes/use-theme-pack";
import "./canvas-agent-launcher.css";

const LazyLive2DAvatar = lazy(() => import("./live2d-avatar").then((module) => ({ default: module.Live2DAvatar })));

const AGENT_LAUNCHER_COLLAPSED_KEY = "canvas:agent-launcher-collapsed:v1";
const AGENT_LAUNCHER_COLLAPSED_SIZE = 48;
/** 大形象身体热区相对外框的内缩比例（上 / 左右 / 下），大致覆盖人物躯干与头部。 */
const AGENT_LAUNCHER_HIT_INSET = { top: 0.15, side: 0.22, bottom: 0.04 };

function readAgentLauncherCollapsed() {
    try {
        return localStorage.getItem(AGENT_LAUNCHER_COLLAPSED_KEY) === "1";
    } catch {
        return false;
    }
}

// hidden 为 true 时入口保持挂载但不显示：Live2D 模型加载开销大，面板开合不能卸载它，
// 否则每次重新挂载都要重新下载模型并重建渲染上下文。隐藏期间形象动画暂停。
// props 都是基本值或稳定回调，memo 后面板输入、流式输出都不会带着它重渲染。
export const AgentLauncher = memo(function AgentLauncher({
    theme,
    statusColor,
    approvalPending,
    reducedMotion,
    status,
    hidden = false,
    onOpen,
}: {
    theme: CanvasTheme;
    statusColor: string;
    approvalPending: boolean;
    reducedMotion: boolean;
    status: string;
    hidden?: boolean;
    onOpen: () => void;
}) {
    const appearance = useEffectiveCanvasAppearance();
    const appearanceResolved = useAppearanceStore((state) => state.resolved);
    const appearanceRevision = useAppearanceStore((state) => state.appearance.revision);
    const pack = useThemePack();
    const { avatar: avatarPreference } = usePersonalAppearancePreferences();
    const themeCapsule = avatarPreference === "site" && pack?.launcher?.defaultForm === "capsule" && appearance.avatarType === "bundle" && !appearance.avatarBundleResourceId && appearance.avatarAssetScope !== "personal";
    const live = appearance.avatarType === "live2d" && Boolean(appearance.live2dResourceId && appearance.live2dEntry);
    const imageURL = appearance.avatarType !== "image" ? "" : appearance.avatarImagePreset ? `/doll/presets/${appearance.avatarImagePreset}.webp` : appearance.avatarImageResourceId ? assistantImageURL(appearance.avatarImageResourceId) : "";
    const avatarState = agentAvatarStateForRunStatus(status);
    const assetScope = appearance.avatarAssetScope ?? "public";
    const bundleManifestURL = appearance.avatarBundleResourceId ? agentAvatarBundleFileURL(appearance.avatarBundleResourceId, "avatar.json", assetScope, appearanceRevision) : "/doll/avatar.json";
    const [launcherHovered, setLauncherHovered] = useState(false);
    // 默认内置形象在空闲且未悬停时不创建 WebGL2 上下文、不拉取循环视频，直接展示静态 WebP 海报。
    const builtinIdlePosterOnly = !themeCapsule && appearance.avatarType === "bundle" && !appearance.avatarBundleResourceId && avatarState === "idle" && !approvalPending && !launcherHovered;
    const [bundleManifestState, setBundleManifestState] = useState<{ url: string; manifest: AgentAvatarBundleManifest | null } | null>(null);
    useEffect(() => {
        if (themeCapsule || appearance.avatarType !== "bundle") {
            setBundleManifestState(null);
            return;
        }
        if (builtinIdlePosterOnly) {
            return;
        }
        const controller = new AbortController();
        void (async () => {
            try {
                const response = await fetch(bundleManifestURL, { credentials: "include", signal: controller.signal });
                if (!response.ok) throw new Error(`无法读取 Agent 动画包（HTTP ${response.status}）`);
                const manifest: unknown = await response.json();
                if (!isAgentAvatarBundleManifest(manifest)) throw new Error("avatar.json 格式无效");
                setBundleManifestState({ url: bundleManifestURL, manifest });
            } catch {
                if (!controller.signal.aborted) setBundleManifestState({ url: bundleManifestURL, manifest: null });
            }
        })();
        return () => controller.abort();
    }, [appearance.avatarType, builtinIdlePosterOnly, bundleManifestURL, themeCapsule]);
    const currentBundleManifestState = bundleManifestState?.url === bundleManifestURL ? bundleManifestState : null;
    const bundleManifest = currentBundleManifestState?.manifest ?? null;
    const bundleManifestLoading = !themeCapsule && !builtinIdlePosterOnly && appearance.avatarType === "bundle" && currentBundleManifestState === null;
    const clip = bundleManifest ? agentAvatarClipForState(appearance, avatarState, bundleManifest) : "";
    const clipFile = bundleManifest?.clips[clip] || "";
    const mediaURL =
        !themeCapsule && !builtinIdlePosterOnly && appearance.avatarType === "bundle" && clipFile
            ? appearance.avatarBundleResourceId
                ? agentAvatarBundleFileURL(appearance.avatarBundleResourceId, clipFile, assetScope, appearanceRevision)
                : `/doll/${encodeURIComponent(clipFile)}`
            : "";
    const [mediaError, setMediaError] = useState(false);
    const [readyBundleURL, setReadyBundleURL] = useState("");
    useEffect(() => setMediaError(false), [mediaURL, imageURL]);
    const [live2DError, setLive2DError] = useState("");
    const [viewport, setViewport] = useState(() => ({ width: window.innerWidth, height: window.innerHeight }));
    useEffect(() => {
        let timer: ReturnType<typeof setTimeout> | undefined;
        const resize = () => {
            clearTimeout(timer);
            timer = setTimeout(() => {
                setViewport({ width: window.innerWidth, height: window.innerHeight });
            }, 150);
        };
        window.addEventListener("resize", resize);
        return () => {
            clearTimeout(timer);
            window.removeEventListener("resize", resize);
        };
    }, []);
    const pathname = workspacePagePath(useLocation().pathname);
    const compactEntry = viewport.width < AGENT_LAUNCHER_COMPACT_VIEWPORT_WIDTH && ["/ecommerce", "/toolbox/image", "/toolbox/video", "/toolbox/media-parse"].includes(pathname);
    // 窄屏创作区临时展开助手时保留桌面和画布的偏好。
    const [compactCollapsed, setCompactCollapsed] = useState(true);
    const [preferredCollapsed, setPreferredCollapsed] = useState(readAgentLauncherCollapsed);
    const collapsed = compactEntry ? compactCollapsed : preferredCollapsed;
    const toggleCollapsed = () => {
        const next = !collapsed;
        if (next) setReadyBundleURL("");
        if (compactEntry) {
            setCompactCollapsed(next);
            return;
        }
        setPreferredCollapsed(next);
        try {
            if (next) localStorage.setItem(AGENT_LAUNCHER_COLLAPSED_KEY, "1");
            else localStorage.removeItem(AGENT_LAUNCHER_COLLAPSED_KEY);
        } catch (error) {
            console.warn("Agent 形象收起状态无法保存", error);
        }
    };
    const media = Boolean(mediaURL && !mediaError);
    const staticImage = Boolean(imageURL && !mediaError);
    // 动作切换保留上一帧，只在首次加载或更换动画包时展示占位。
    const avatarLoading = !collapsed && (bundleManifestLoading || !appearanceResolved || (media && readyBundleURL !== bundleManifestURL));
    const showBuiltinPoster = appearanceResolved && !collapsed && appearance.avatarType === "bundle" && !appearance.avatarBundleResourceId && (builtinIdlePosterOnly || bundleManifestLoading || media);
    const aspectRatio = live ? 0.75 : bundleManifest ? bundleManifest.width / bundleManifest.height : appearance.avatarType === "bundle" ? 480 / 432 : 1;
    const largeAvatar = live || media || staticImage || bundleManifestLoading || builtinIdlePosterOnly;
    const inCanvasEditor = Boolean(matchPath("/canvas/:id", pathname));
    // 正文距右边缘 20px，额外留出滚动条和拖动热区。
    const capsule = themeCapsule && !inCanvasEditor && !collapsed && viewport.width >= 640;
    const compactOrb = themeCapsule && !capsule;
    const capsuleText = `问${appearance.agentName}`;
    const minRight = matchPath("/admin/channels", pathname) ? 44 : 0;
    // 收起后只留小圆球入口：不加载 Live2D / 动画，也不挡画布。位置以右下角为锚点，收起展开不跳位。
    const keepsAvatarSize = largeAvatar && !collapsed;
    const orbSize = resolveAgentLauncherOrbSize(appearance.avatarHeight);
    const height = capsule ? 40 : compactOrb ? 48 : collapsed ? AGENT_LAUNCHER_COLLAPSED_SIZE : keepsAvatarSize ? resolveAgentLauncherAvatarHeight(appearance.avatarHeight, aspectRatio, viewport, inCanvasEditor) : orbSize;
    const width = capsule ? Math.min(180, 52 + Array.from(capsuleText).length * 14) : compactOrb ? 48 : collapsed ? AGENT_LAUNCHER_COLLAPSED_SIZE : keepsAvatarSize ? Math.round(height * aspectRatio) : orbSize;
    const { position, dragging, handlers } = useAgentLauncherPosition(onOpen, width, height, inCanvasEditor, minRight);
    const { onClick, onKeyDown, onDoubleClick, ...pointerHandlers } = handlers;
    // 大形象的外框大多是透明像素：外框不接收指针，只有身体热区可点、可拖，透明处的点击落到下面的页面。
    // 键盘聚焦与激活仍在按钮上；小圆球和默认 76px 入口整块可点。
    const bodyHitOnly = keepsAvatarSize;
    const hitInset = bodyHitOnly && (!avatarLoading || showBuiltinPoster) ? AGENT_LAUNCHER_HIT_INSET : null;
    const showToggle = !hidden && (compactEntry ? !themeCapsule || viewport.width >= 640 : largeAvatar || collapsed) && (!avatarLoading || showBuiltinPoster);
    const live2DFallback = <AgentOrb state={agentOrbStateForAvatar(avatarState)} size={60} color="#7164f6" />;
    return (
        <>
            <motion.button
                type="button"
                aria-label={`打开${appearance.agentName}`}
                title={live && live2DError ? live2DError : `${approvalPending ? "Agent 等待你的审批" : "打开 Agent 助手"} · 拖动可调整位置，聚焦后可用方向键移动`}
                className={cn(
                    "canvas-agent-launcher fixed z-[var(--z-panel-floating)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-current/35",
                    dragging && "is-dragging",
                    collapsed && "is-collapsed",
                    capsule && "is-capsule",
                    compactOrb && "is-orb",
                    avatarLoading && "is-loading",
                    reducedMotion && "is-reduced-motion",
                    bodyHitOnly && "is-body-hit",
                    keepsAvatarSize && live && "canvas-agent-launcher-live2d",
                    keepsAvatarSize && (media || staticImage || bundleManifestLoading || builtinIdlePosterOnly) && "canvas-agent-launcher-media",
                    keepsAvatarSize && builtinIdlePosterOnly && "is-poster-only",
                )}
                style={{ ...position, width, height, color: theme.node.text, "--canvas-agent-launcher-shadow": theme.spatial.shadow, ...(hidden ? { display: "none" } : null) } as CSSProperties}
                aria-hidden={hidden || undefined}
                tabIndex={hidden ? -1 : undefined}
                data-canvas-no-zoom
                onDragStart={(event) => event.preventDefault()}
                {...(bodyHitOnly ? null : pointerHandlers)}
                onClick={onClick}
                onKeyDown={onKeyDown}
                onDoubleClick={onDoubleClick}
                onPointerEnter={() => setLauncherHovered(true)}
                onPointerLeave={() => setLauncherHovered(false)}
                onFocus={() => setLauncherHovered(true)}
                onBlur={() => setLauncherHovered(false)}
                whileHover={reducedMotion || dragging ? undefined : { scale: 1.035 }}
                whileTap={reducedMotion || dragging ? undefined : { scale: 0.96 }}
                transition={{ duration: reducedMotion ? 0 : 0.18 }}
            >
                {hitInset ? <span className="canvas-agent-launcher-hit" aria-hidden="true" style={{ inset: `${hitInset.top * 100}% ${hitInset.side * 100}% ${hitInset.bottom * 100}%` }} {...pointerHandlers} /> : null}
                {showBuiltinPoster ? <img src="/doll/mascot-idle.webp" className="canvas-agent-launcher-poster" alt="" aria-hidden="true" draggable={false} width={320} height={288} /> : null}
                {capsule ? (
                    <>
                        <AgentOrb state={agentOrbStateForAvatar(avatarState)} size={22} />
                        <span className="canvas-agent-launcher-capsule-text">{capsuleText}</span>
                    </>
                ) : collapsed || compactOrb ? (
                    <AgentOrb state={agentOrbStateForAvatar(avatarState)} size={30} color="#7164f6" />
                ) : !appearanceResolved ? null : staticImage ? (
                    <img key={imageURL} src={imageURL} alt="" aria-hidden="true" draggable={false} className="rounded-xl" onError={() => setMediaError(true)} />
                ) : live ? (
                    <Suspense fallback={live2DFallback}>
                        <LazyLive2DAvatar
                            url={live2DModelURL(appearance.live2dResourceId, appearance.live2dEntry, assetScope)}
                            width={width}
                            height={height}
                            reducedMotion={reducedMotion}
                            fallback={live2DFallback}
                            onReady={() => setLive2DError("")}
                            onError={setLive2DError}
                        />
                    </Suspense>
                ) : mediaURL && !mediaError ? (
                    <AgentAvatarVideo
                        src={mediaURL}
                        loop={!["completed", "failed", "cancelled", "rejected"].includes(avatarState)}
                        paused={hidden}
                        pauseDuringCanvasGesture
                        onReady={() => setReadyBundleURL(bundleManifestURL)}
                        onError={() => setMediaError(true)}
                    />
                ) : builtinIdlePosterOnly || bundleManifestLoading ? null : (
                    <AgentOrb state={agentOrbStateForAvatar(avatarState)} size={orbSize} color="#7164f6" />
                )}
                {avatarLoading ? (
                    <span className="canvas-agent-launcher-label canvas-agent-launcher-loading" role="status" aria-busy="true" {...pointerHandlers}>
                        <span className="canvas-agent-launcher-loading-dots" aria-hidden="true">
                            <span />
                            <span />
                            <span />
                        </span>
                        <span aria-hidden="true">正在唤醒…</span>
                        <span className="sr-only">正在加载助手形象</span>
                    </span>
                ) : !themeCapsule && appearance.launcherLabel && !collapsed ? (
                    <span className="canvas-agent-launcher-label">{appearance.launcherLabel}</span>
                ) : null}
                {imageURL && mediaError ? (
                    <span className="sr-only" role="status">
                        助手图片加载失败
                    </span>
                ) : null}
                {live && live2DError ? (
                    <span className="sr-only" role="status">
                        {live2DError}
                    </span>
                ) : null}
                {!avatarLoading ? <span className={cn("canvas-agent-launcher-status", approvalPending && "is-pending")} style={{ "--canvas-agent-status-color": statusColor } as CSSProperties} /> : null}
                {approvalPending ? <span className="canvas-agent-launcher-badge">待审批</span> : null}
            </motion.button>
            {showToggle ? (
                <button
                    type="button"
                    className="canvas-agent-launcher-toggle fixed z-[calc(var(--z-panel-floating)+1)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-current/35"
                    // 只有身体热区可点时，按钮贴在热区左上角，而不是悬在透明外框的角上。
                    style={{ right: position.right + width * (1 - (hitInset?.side ?? 0)) - 14, bottom: position.bottom + height * (1 - (hitInset?.top ?? 0)) - 14, color: theme.node.text } as CSSProperties}
                    aria-label={collapsed ? `展开${appearance.agentName}形象` : `收起${appearance.agentName}形象`}
                    aria-pressed={collapsed}
                    title={collapsed ? "展开形象" : "收起形象，只保留小入口"}
                    data-canvas-no-zoom
                    onPointerDown={(event) => event.stopPropagation()}
                    onClick={(event) => {
                        event.stopPropagation();
                        toggleCollapsed();
                    }}
                >
                    {collapsed ? <Maximize2 className="size-3" aria-hidden="true" /> : <Minus className="size-3" aria-hidden="true" />}
                </button>
            ) : null}
        </>
    );
});

/** 轻量悬浮入口壳：Agent 面板首次打开前仅渲染入口，避免首屏加载完整 Agent 聊天与流式渲染模块。 */
export function GlobalAgentLauncher() {
    const theme = canvasThemes[useActiveTheme()];
    const reducedMotion = Boolean(useReducedMotion());
    const launcherHost = useGlobalAgentStore((state) => (!state.canvas ? state.page?.launcherHost : null));
    const open = useGlobalAgentStore((state) => state.open);
    const onOpen = useGlobalAgentStore((state) => state.openAgent);
    const onCollapse = useGlobalAgentStore((state) => state.closeAgent);

    if (launcherHost) {
        return createPortal(
            <Button
                type="text"
                className="drama-topbar-icon drama-topbar-command"
                data-agent-entry
                aria-label={`${open ? "收起" : "打开"}灵画助手`}
                title={`${open ? "收起" : "打开"}灵画助手`}
                aria-expanded={open}
                onClick={open ? onCollapse : onOpen}
                icon={
                    <svg aria-hidden="true" focusable="false" className="size-4" viewBox="0 0 24 24" fill="none">
                        <path d="M3 10h18v8.5A2.5 2.5 0 0 1 18.5 21h-13A2.5 2.5 0 0 1 3 18.5z" fill="var(--product-accent-blue)" />
                        <g transform="rotate(-12 3 9)">
                            <rect x="3" y="4.5" width="18" height="4.5" rx="1" fill="var(--foreground)" />
                            <path d="m7 4.5 2.5 4.5m4-4.5L16 9" stroke="var(--workspace-surface)" strokeWidth="2" />
                        </g>
                        <path d="M9 14v2m5-2v2" stroke="var(--workspace-surface)" strokeWidth="2.2" strokeLinecap="round" />
                    </svg>
                }
            >
                灵画
            </Button>,
            launcherHost,
        );
    }

    return <AgentLauncher theme={theme} statusColor={theme.node.muted} approvalPending={false} reducedMotion={reducedMotion} status="idle" hidden={false} onOpen={onOpen} />;
}
