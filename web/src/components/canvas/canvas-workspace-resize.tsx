import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from "react";
import { scopedLocalStorage } from "@/lib/user-scope";

export const CANVAS_WORKSPACE_PANEL_WIDTH_KEY = "open-ai-canvas:workspace-panel-width";
export const CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH = 320;
export const CANVAS_WORKSPACE_PANEL_MAX_WIDTH = 380;
export const CANVAS_WORKSPACE_PANEL_VIEWPORT_RESERVE = 48;
export const CANVAS_WORKSPACE_PANEL_RAIL_WIDTH = 56;
const CANVAS_WORKSPACE_PANEL_KEYBOARD_STEP = 16;

/** 视口允许的上限：min(380, 视口宽 − 左侧 Agent 占位 − 48)。 */
export function resolveCanvasWorkspacePanelMaxWidth(viewportWidth: number, leftInset = 0) {
    return Math.max(0, Math.min(CANVAS_WORKSPACE_PANEL_MAX_WIDTH, Math.round(viewportWidth) - Math.max(0, Math.round(leftInset)) - CANVAS_WORKSPACE_PANEL_VIEWPORT_RESERVE));
}

/**
 * 抽屉宽度公式：上限 n=min(380, 视口−左占位−48)，下界 min(320,n)；
 * 因此默认展开 320，桌面可拖到 380，窄窗上下界一起收缩并保留 48 余量。
 */
export function clampCanvasWorkspacePanelWidth(value: number, viewportWidth: number, leftInset = 0) {
    const limit = resolveCanvasWorkspacePanelMaxWidth(viewportWidth, leftInset);
    const lower = Math.min(CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH, limit);
    const requested = Number.isFinite(value) ? Math.round(value) : CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH;
    return Math.max(lower, Math.min(limit, requested));
}

/** 用户偏好只保存桌面 320–380 的意图宽度；窄窗显示另由视口钳制，不回写偏好。 */
export function normalizeCanvasWorkspacePanelPreferredWidth(value: number) {
    const requested = Number.isFinite(value) ? Math.round(value) : CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH;
    return Math.max(CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH, Math.min(CANVAS_WORKSPACE_PANEL_MAX_WIDTH, requested));
}

export function readCanvasWorkspacePanelPreferredWidth() {
    const raw = Number(scopedLocalStorage.getItem(CANVAS_WORKSPACE_PANEL_WIDTH_KEY));
    return normalizeCanvasWorkspacePanelPreferredWidth(Number.isFinite(raw) && raw > 0 ? raw : CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH);
}

export function CanvasWorkspaceResize() {
    const handle = useRef<HTMLDivElement>(null);
    const drag = useRef<{ id: number; startX: number; width: number } | null>(null);
    const [preferredWidth, setPreferredWidth] = useState(readCanvasWorkspacePanelPreferredWidth);
    const [dragWidth, setDragWidth] = useState<number | null>(null);
    const [availableWidth, setAvailableWidth] = useState(() => window.innerWidth);
    const maxWidth = resolveCanvasWorkspacePanelMaxWidth(availableWidth, CANVAS_WORKSPACE_PANEL_RAIL_WIDTH);
    const displayWidth = clampCanvasWorkspacePanelWidth(dragWidth ?? preferredWidth, availableWidth, CANVAS_WORKSPACE_PANEL_RAIL_WIDTH);

    useLayoutEffect(() => {
        const workspace = handle.current!.closest<HTMLElement>(".canvas-main-with-workspace")!;
        const measure = () => setAvailableWidth(workspace.clientWidth);
        const observer = new ResizeObserver(measure);
        observer.observe(workspace);
        measure();
        return () => observer.disconnect();
    }, []);

    // 面板、项目标题和底部控制共用宽度，窗口变窄时只收紧显示值。
    useLayoutEffect(() => {
        const workspace = handle.current!.closest<HTMLElement>(".canvas-main-with-workspace")!;
        workspace.style.setProperty("--canvas-workspace-open-width", `calc(var(--canvas-workspace-rail-width, 56px) + ${displayWidth}px)`);
        return () => {
            workspace.style.removeProperty("--canvas-workspace-open-width");
        };
    }, [displayWidth]);

    function cancel() {
        drag.current = null;
        setDragWidth(null);
    }

    useEffect(() => {
        window.addEventListener("blur", cancel);
        return () => window.removeEventListener("blur", cancel);
    }, []);

    function commit(value: number) {
        const width = normalizeCanvasWorkspacePanelPreferredWidth(value);
        setPreferredWidth(width);
        scopedLocalStorage.setItem(CANVAS_WORKSPACE_PANEL_WIDTH_KEY, String(width));
    }

    function keyDown(event: KeyboardEvent<HTMLDivElement>) {
        const step = CANVAS_WORKSPACE_PANEL_KEYBOARD_STEP * (event.shiftKey ? 4 : 1);
        let next = preferredWidth;
        if (event.key === "ArrowLeft") next -= step;
        else if (event.key === "ArrowRight") next += step;
        else if (event.key === "Home") next = CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH;
        else if (event.key === "End") next = CANVAS_WORKSPACE_PANEL_MAX_WIDTH;
        else return;
        event.preventDefault();
        event.stopPropagation();
        commit(next);
    }

    function cancelPointer(event: PointerEvent<HTMLDivElement>) {
        if (drag.current?.id === event.pointerId) cancel();
    }

    return (
        <div
            ref={handle}
            className="canvas-workspace-resize"
            role="separator"
            aria-orientation="vertical"
            aria-label="调整工作区宽度"
            aria-controls="canvas-workspace-details"
            aria-valuemin={Math.min(CANVAS_WORKSPACE_PANEL_DEFAULT_WIDTH, maxWidth)}
            aria-valuemax={maxWidth}
            aria-valuenow={displayWidth}
            tabIndex={0}
            data-dragging={dragWidth !== null || undefined}
            onPointerDown={(event) => {
                if (event.button !== 0 || drag.current) return;
                event.preventDefault();
                event.currentTarget.setPointerCapture(event.pointerId);
                drag.current = { id: event.pointerId, startX: event.clientX, width: preferredWidth };
                setDragWidth(preferredWidth);
            }}
            onPointerMove={(event) => {
                const state = drag.current;
                if (state?.id === event.pointerId) setDragWidth(normalizeCanvasWorkspacePanelPreferredWidth(state.width + event.clientX - state.startX));
            }}
            onPointerUp={(event) => {
                const state = drag.current;
                if (state?.id !== event.pointerId) return;
                cancel();
                commit(state.width + event.clientX - state.startX);
            }}
            onPointerCancel={cancelPointer}
            onLostPointerCapture={cancelPointer}
            onKeyDown={keyDown}
        />
    );
}
