export type AgentPanelLayout = { left: number; top: number; width: number; height: number };
export type AgentPanelViewport = { width: number; height: number };
export type AgentPanelGesture = "move" | "north" | "west" | "northwest";

// v2：默认窗口改为拉满顶栏下方的可用高度；v1 里每位用户都存过旧的 640px 窗口，换键让新默认生效。
export const AGENT_PANEL_LAYOUT_KEY = "canvas:agent-panel-layout:v2";
export const AGENT_PANEL_COMPACT_WIDTH = 640;
const MARGIN = 12;
const MIN_WIDTH = 360;
const MIN_HEIGHT = 420;
// 编辑器的 --canvas-topbar-h 为 64px，默认窗口再留 8px 间距。
const TOPBAR_HEIGHT = 64;
const DEFAULT_TOP = TOPBAR_HEIGHT + 8;
const minTop = (compact: boolean) => (compact ? MARGIN : TOPBAR_HEIGHT);
const clamp = (value: number, min: number, max: number) => Math.min(Math.max(value, min), max);

export function clampAgentPanelLayout(layout: AgentPanelLayout, viewport: AgentPanelViewport): AgentPanelLayout {
    const maxWidth = Math.max(1, viewport.width - MARGIN * 2);
    const topInset = minTop(viewport.width < AGENT_PANEL_COMPACT_WIDTH);
    const maxHeight = Math.max(1, viewport.height - topInset - MARGIN);
    const width = clamp(layout.width, Math.min(MIN_WIDTH, maxWidth), maxWidth);
    const height = clamp(layout.height, Math.min(MIN_HEIGHT, maxHeight), maxHeight);
    return {
        width,
        height,
        left: clamp(layout.left, MARGIN, Math.max(MARGIN, viewport.width - width - MARGIN)),
        top: clamp(layout.top, topInset, Math.max(topInset, viewport.height - height - MARGIN)),
    };
}

export function restoreAgentPanelLayout(raw: string | null, viewport: AgentPanelViewport): AgentPanelLayout {
    const fallback = defaultAgentPanelLayout(viewport);
    if (!raw) return clampAgentPanelLayout(fallback, viewport);
    try {
        const parsed: unknown = JSON.parse(raw);
        if (parsed && typeof parsed === "object" && ["left", "top", "width", "height"].every((key) => typeof (parsed as Record<string, unknown>)[key] === "number" && Number.isFinite((parsed as Record<string, unknown>)[key]))) {
            return clampAgentPanelLayout(parsed as AgentPanelLayout, viewport);
        }
    } catch {
        // UI 偏好损坏不影响对话或服务端数据，恢复可见的默认窗口。
    }
    return clampAgentPanelLayout(fallback, viewport);
}

export function defaultAgentPanelLayout(viewport: AgentPanelViewport): AgentPanelLayout {
    const width = 420;
    const height = viewport.height - DEFAULT_TOP - MARGIN;
    return clampAgentPanelLayout({ width, height, left: viewport.width - width - MARGIN, top: DEFAULT_TOP }, viewport);
}

export function agentPanelResizeBounds(layout: AgentPanelLayout, compact: boolean) {
    return {
        width: { min: Math.min(MIN_WIDTH, layout.width), max: layout.left + layout.width - MARGIN },
        height: { min: Math.min(MIN_HEIGHT, layout.height), max: layout.top + layout.height - minTop(compact) },
    };
}

export function changeAgentPanelLayout(start: AgentPanelLayout, gesture: AgentPanelGesture, dx: number, dy: number, viewport: AgentPanelViewport): AgentPanelLayout {
    if (gesture === "move") return clampAgentPanelLayout({ ...start, left: start.left + dx, top: start.top + dy }, viewport);
    const right = start.left + start.width;
    const bottom = start.top + start.height;
    const bounds = agentPanelResizeBounds(start, viewport.width < AGENT_PANEL_COMPACT_WIDTH);
    const width = gesture === "north" ? start.width : clamp(start.width - dx, bounds.width.min, bounds.width.max);
    const height = gesture === "west" ? start.height : clamp(start.height - dy, bounds.height.min, bounds.height.max);
    return { left: right - width, top: bottom - height, width, height };
}
