import { useEffect } from "react";

import type { CanvasToolMode } from "@/types/canvas";

import { belongsToCanvas, hasVisibleCanvasOverlay, isCanvasControlTarget } from "@/lib/canvas/canvas-keyboard-boundary";

export type CanvasViewToolShortcutInput = {
    key: string;
    ctrlKey: boolean;
    metaKey: boolean;
    altKey: boolean;
    shiftKey: boolean;
    repeat: boolean;
    isComposing?: boolean;
    target: EventTarget | null;
};

/**
 * V = 移动（框选/指针工具），H = 抓手。只在没有修饰键、非重复、非输入法合成，
 * 且焦点不在可交互控件或可见浮层内时返回目标工具；否则返回 null 表示不处理。
 */
export function resolveCanvasViewToolShortcut(input: CanvasViewToolShortcutInput, doc?: Document): CanvasToolMode | null {
    if (input.ctrlKey || input.metaKey || input.altKey || input.shiftKey || input.repeat || input.isComposing) return null;
    const key = input.key.toLowerCase();
    if (key !== "v" && key !== "h") return null;
    const target = input.target && typeof (input.target as Element).closest === "function" ? (input.target as Element) : null;
    const ownerDocument = doc ?? target?.ownerDocument ?? (typeof document !== "undefined" ? document : undefined);
    if (ownerDocument?.designMode === "on") return null;
    if (isCanvasControlTarget(target)) return null;
    const activeElement = ownerDocument?.activeElement;
    if (activeElement && activeElement !== ownerDocument?.body && isCanvasControlTarget(activeElement)) return null;
    if (ownerDocument && hasVisibleCanvasOverlay(ownerDocument)) return null;
    return key === "h" ? "move" : "box-select";
}

export function useCanvasViewToolShortcuts({ containerRef, canvasTool, onToolChange, enabled = true }: { containerRef?: { current: HTMLDivElement | null }; canvasTool: CanvasToolMode; onToolChange: (tool: CanvasToolMode) => void; enabled?: boolean }) {
    useEffect(() => {
        if (!enabled) return;
        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.defaultPrevented || (containerRef && !belongsToCanvas(event.target instanceof Element ? event.target : null, containerRef.current))) return;
            const next = resolveCanvasViewToolShortcut(event);
            if (!next || next === canvasTool) return;
            event.preventDefault();
            event.stopPropagation();
            onToolChange(next);
        };
        window.addEventListener("keydown", handleKeyDown);
        return () => window.removeEventListener("keydown", handleKeyDown);
    }, [containerRef, canvasTool, enabled, onToolChange]);
}
