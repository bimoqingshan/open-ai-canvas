import { useEffect } from "react";

import type { CanvasToolMode } from "@/types/canvas";

// 聚焦任何可交互控件时 V/H 不抢键：按钮、页签、输入框、菜单项、滑块、复选/开关都算。
const INTERACTIVE_TARGET_SELECTOR = [
    "input",
    "textarea",
    "select",
    "button",
    "a[href]",
    "summary",
    '[contenteditable]:not([contenteditable="false"])',
    "[role='button']",
    "[role='tab']",
    "[role='menuitem']",
    "[role='menuitemradio']",
    "[role='menuitemcheckbox']",
    "[role='option']",
    "[role='textbox']",
    "[role='combobox']",
    "[role='spinbutton']",
    "[role='slider']",
    "[role='checkbox']",
    "[role='switch']",
].join(",");

// 任何可见浮层打开时画布快捷键让位，避免菜单操作穿透到画布工具。
const OVERLAY_SELECTOR = [
    ".ant-modal-wrap",
    ".ant-dropdown",
    ".ant-select-dropdown",
    ".ant-popover",
    ".ant-picker-dropdown",
    "[role='dialog']",
    "[role='menu']",
    "[role='listbox']",
    "[data-canvas-context-menu]",
    "[data-canvas-fullscreen]",
    "[data-canvas-resource-mention-menu]",
    "[data-connection-create-menu]",
    ".canvas-toolbar-popover",
    ".canvas-node-toolbar-menu",
    ".canvas-command-menu-layer",
    ".canvas-view-menu",
    ".canvas-zoom-menu",
].join(",");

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
    if (target?.closest(INTERACTIVE_TARGET_SELECTOR)) return null;
    const activeElement = ownerDocument?.activeElement;
    if (activeElement && activeElement !== ownerDocument?.body && activeElement.closest?.(INTERACTIVE_TARGET_SELECTOR)) return null;
    if (ownerDocument) {
        const overlays = Array.from(ownerDocument.querySelectorAll<HTMLElement>(OVERLAY_SELECTOR));
        const hasVisibleOverlay = overlays.some((overlay) => {
            if (overlay.getClientRects().length === 0 || overlay.closest('[hidden],[aria-hidden="true"],[inert]')) return false;
            const style = overlay.ownerDocument?.defaultView?.getComputedStyle(overlay);
            return !style || (style.visibility !== "hidden" && style.display !== "none");
        });
        if (hasVisibleOverlay) return null;
    }
    return key === "h" ? "move" : "box-select";
}

export function useCanvasViewToolShortcuts({ canvasTool, onToolChange, enabled = true }: { canvasTool: CanvasToolMode; onToolChange: (tool: CanvasToolMode) => void; enabled?: boolean }) {
    useEffect(() => {
        if (!enabled) return;
        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.defaultPrevented) return;
            const next = resolveCanvasViewToolShortcut(event);
            if (!next || next === canvasTool) return;
            event.preventDefault();
            event.stopPropagation();
            onToolChange(next);
        };
        window.addEventListener("keydown", handleKeyDown);
        return () => window.removeEventListener("keydown", handleKeyDown);
    }, [canvasTool, enabled, onToolChange]);
}
