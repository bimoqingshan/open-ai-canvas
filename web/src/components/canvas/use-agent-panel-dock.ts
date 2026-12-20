import { useSyncExternalStore } from "react";

import { AGENT_DOCK_MIN_VIEWPORT, agentDockWidthBounds, clampAgentDockWidth } from "@/lib/canvas/agent-panel-dock";
import { useGlobalAgentStore } from "@/stores/use-global-agent-store";

function subscribeViewport(onChange: () => void) {
    let frame = 0;
    const handleResize = () => {
        if (frame) return;
        frame = window.requestAnimationFrame(() => {
            frame = 0;
            onChange();
        });
    };
    window.addEventListener("resize", handleResize);
    return () => {
        if (frame) window.cancelAnimationFrame(frame);
        window.removeEventListener("resize", handleResize);
    };
}

const noopSubscribe = () => () => {};
const viewportWidth = () => window.innerWidth;
const serverViewportWidth = () => 0;

/**
 * Agent 面板是否停靠在画布右侧。工作区布局和面板共用这一份判断，保证画布让出的宽度
 * 与面板宽度一致：只有在画布里、面板打开、用户选择停靠且视口足够宽时才生效。
 */
export function useAgentPanelDock(enabled = true) {
    const open = useGlobalAgentStore((state) => (enabled ? state.open : false));
    const onCanvas = useGlobalAgentStore((state) => (enabled ? state.canvas !== null : false));
    const docked = useGlobalAgentStore((state) => (enabled ? state.dock.docked : false));
    const watchViewport = enabled && open && onCanvas;
    const storedWidth = useGlobalAgentStore((state) => (watchViewport ? state.dock.width : 0));
    const width = useSyncExternalStore(watchViewport ? subscribeViewport : noopSubscribe, watchViewport ? viewportWidth : serverViewportWidth, serverViewportWidth);
    const available = watchViewport && width >= AGENT_DOCK_MIN_VIEWPORT;
    return {
        /** 当前页面可以停靠（在画布里且视口够宽）。 */
        available,
        /** 正在停靠：面板贴右侧全高，工作区让出 width。 */
        active: docked && available,
        width: watchViewport ? clampAgentDockWidth(storedWidth, width) : 0,
        bounds: agentDockWidthBounds(width),
    };
}

/** 工作区根布局专用的轻量订阅：只有停靠激活时才监听视口宽度变化与面板宽度。 */
export function useAgentPanelDockLayout(enabled: boolean) {
    const activeCandidate = useGlobalAgentStore((state) => enabled && state.open && state.canvas !== null && state.dock.docked);
    const storedWidth = useGlobalAgentStore((state) => (activeCandidate ? state.dock.width : 0));
    const width = useSyncExternalStore(activeCandidate ? subscribeViewport : noopSubscribe, activeCandidate ? viewportWidth : serverViewportWidth, serverViewportWidth);
    const active = activeCandidate && width >= AGENT_DOCK_MIN_VIEWPORT;
    return {
        active,
        width: active ? clampAgentDockWidth(storedWidth, width) : 0,
    };
}
