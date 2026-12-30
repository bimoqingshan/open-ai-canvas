const EDITABLE = 'input,textarea,select,[contenteditable]:not([contenteditable="false"]),[role="textbox"],[data-lexical-editor="true"],[data-slate-editor="true"]';
const INTERACTIVE_TARGET_SELECTOR = [
    EDITABLE,
    "[data-canvas-no-zoom]",
    "[data-canvas-wheel-scroll]",
    "button",
    "a[href]",
    "summary",
    "[role='button']",
    "[role='tab']",
    "[role='menuitem']",
    "[role='menuitemradio']",
    "[role='menuitemcheckbox']",
    "[role='option']",
    "[role='combobox']",
    "[role='spinbutton']",
    "[role='slider']",
    "[role='checkbox']",
    "[role='switch']",
].join(",");

// 任何可见浮层打开时画布快捷键让位，避免菜单操作穿透到画布工具。
const OVERLAY_SELECTOR = [
    ".ant-modal-wrap",
    ".ant-drawer-content-wrapper",
    "[role=alertdialog]",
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

export function isCanvasEditorTarget(target: Element | null) {
    return Boolean(target?.closest(EDITABLE));
}

export function isCanvasControlTarget(target: Element | null) {
    return Boolean(target?.closest(INTERACTIVE_TARGET_SELECTOR));
}

export function isCanvasNodeBodyTarget(target: EventTarget, shell: Element) {
    if (!(target instanceof Element) || !shell.contains(target)) return false;
    const control = target.closest(`${INTERACTIVE_TARGET_SELECTOR},label,[data-canvas-node-toolbar]`);
    return !control || !shell.contains(control);
}

export function belongsToCanvas(target: Element | null, viewport: HTMLElement | null) {
    if (!viewport?.isConnected) return false;
    const doc = viewport.ownerDocument;
    if (!target || target === doc.body || target === doc.documentElement) return true;
    const owner = target.closest("[data-canvas-viewport]");
    if (owner) return owner === viewport;
    return !!viewport.closest("main#canvas-main")?.contains(target);
}

export function hasVisibleCanvasOverlay(doc: Document) {
    return Array.from(doc.querySelectorAll<HTMLElement>(OVERLAY_SELECTOR)).some((overlay) => {
        // 常驻的工作区节点列表也使用 listbox，但不会接管整个画布的快捷键。
        if (overlay.getAttribute?.("role") === "listbox" && overlay.closest(".canvas-workspace-panel")) return false;
        if (overlay.getClientRects().length === 0 || overlay.closest('[hidden],[aria-hidden="true"],[inert]')) return false;
        const style = overlay.ownerDocument?.defaultView?.getComputedStyle(overlay);
        return !style || (style.visibility !== "hidden" && style.display !== "none");
    });
}
