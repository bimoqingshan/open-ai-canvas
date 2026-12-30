export const CANVAS_WHEEL_HOVER_MS = 160;
export const CANVAS_WHEEL_GESTURE_IDLE_MS = 180;
const CANVAS_WHEEL_POINTER_SLOP = 6;

export const CANVAS_WHEEL_INTENT_SELECTOR = "[data-canvas-wheel-intent]";
export const CANVAS_WHEEL_POPUP_SELECTOR = ".ant-modal,.ant-popover,.ant-dropdown,.ant-select-dropdown,.ant-picker-dropdown,[role='dialog'],[role='menu'],[role='listbox'],[data-canvas-resource-mention-menu]";
const CANVAS_EDITOR_ZOOM_SCOPE_SELECTOR = "[data-canvas-viewport],[data-canvas-node-panel],.canvas-prompt-editor-modal";

type WheelPoint = { clientX: number; clientY: number };

/** A settled hover can claim the next gesture, never the tail of a canvas pan. */
export function createCanvasWheelIntent<T>() {
    let hovered: T | null = null;
    let settledAt = 0;
    let anchorX = 0;
    let anchorY = 0;
    let lastWheelAt = -Infinity;
    let scrollOwner: T | null = null;
    let gestureActive = false;

    const move = (target: T | null, point: WheelPoint, now: number) => {
        if (target !== hovered || Math.hypot(point.clientX - anchorX, point.clientY - anchorY) > CANVAS_WHEEL_POINTER_SLOP) {
            hovered = target;
            settledAt = now;
            anchorX = point.clientX;
            anchorY = point.clientY;
        }
    };

    return {
        move,
        resolve(target: T | null, point: WheelPoint, now: number, forceCanvas = false): "canvas" | "scroll" {
            move(target, point, now);
            if (forceCanvas) {
                scrollOwner = null;
                gestureActive = true;
            } else if (!gestureActive || now - lastWheelAt >= CANVAS_WHEEL_GESTURE_IDLE_MS) {
                scrollOwner = target && now - settledAt >= CANVAS_WHEEL_HOVER_MS ? target : null;
                gestureActive = true;
            } else if (scrollOwner !== target) {
                scrollOwner = null;
            }
            lastWheelAt = now;
            return scrollOwner ? "scroll" : "canvas";
        },
        reset() {
            hovered = null;
            scrollOwner = null;
            lastWheelAt = -Infinity;
            gestureActive = false;
        },
    };
}

/** 模板画布本身嵌在弹窗中，只有比画布视口更近的浮层才应拦截手势。 */
export function isCanvasPopupTarget(target: Element | null) {
    const boundary = target?.closest(`[data-canvas-viewport],${CANVAS_WHEEL_POPUP_SELECTOR}`);
    return Boolean(boundary && !boundary.hasAttribute("data-canvas-viewport"));
}

export function canvasWheelIntentTarget(target: Element | null) {
    if (isCanvasPopupTarget(target) || target?.closest("input,select")) return null;
    return target?.closest(CANVAS_WHEEL_INTENT_SELECTOR) ?? null;
}

/** Node panels are siblings of the viewport; unrelated page controls stay outside. */
export function canvasWheelBelongsToViewport(target: Element | null, viewport: HTMLElement) {
    if (!target) return false;
    if (viewport.contains(target)) return true;
    return canvasOverlayBelongsToViewport(target.closest("[data-canvas-node-panel]"), viewport);
}

function canvasOverlayBelongsToViewport(overlay: Element | null, viewport: HTMLElement) {
    let host = overlay?.parentElement;
    while (host) {
        const viewports = host.querySelectorAll("[data-canvas-viewport]");
        if (viewports.length) return viewports.length === 1 && viewports[0] === viewport;
        host = host.parentElement;
    }
    return false;
}

// 弹层通过 Portal 挂载到 body，只有从节点面板和工具条打开的弹层才继承这个标记。
const popupClass = "canvas-node-wheel-popup";
const popup = { classNames: { root: popupClass } };
const picker = { classNames: { popup: { root: popupClass } } };
export const canvasNodePopupConfig = { dropdown: popup, popover: popup, select: picker, datePicker: picker };

export function canvasMenuWheelBoundary(target: Element | null, viewport: HTMLElement) {
    const boundary = target?.closest(`[data-canvas-node-panel],[data-canvas-node-toolbar],.${popupClass}`);
    if (!boundary) return null;
    return boundary.classList.contains(popupClass) || viewport.contains(boundary) || canvasOverlayBelongsToViewport(boundary, viewport) ? boundary : null;
}

/** 只沿菜单内部向外找可滚区域，滚到最外层边缘也不传给画布。 */
export function scrollCanvasMenuWheel(boundary: Element, target: Element | null, deltaX: number, deltaY: number) {
    for (let current = target; current; current = current.parentElement) {
        const maxY = current.scrollHeight - current.clientHeight;
        const maxX = current.scrollWidth - current.clientWidth;
        if ((deltaY && maxY > 0) || (deltaX && maxX > 0)) {
            const style = getComputedStyle(current);
            const top = current.scrollTop;
            const left = current.scrollLeft;
            if (deltaY && maxY > 0 && (style.overflowY === "auto" || style.overflowY === "scroll")) current.scrollTop = Math.min(maxY, Math.max(0, top + deltaY));
            if (deltaX && maxX > 0 && (style.overflowX === "auto" || style.overflowX === "scroll")) current.scrollLeft = Math.min(maxX, Math.max(0, left + deltaX));
            if (current.scrollTop !== top || current.scrollLeft !== left) return;
        }
        if (current === boundary) return;
    }
}

/** Portalled prompt editors also need a non-passive guard against page zoom. */
export function observeCanvasEditorWheelZoom(container: HTMLElement) {
    const guard = (event: WheelEvent) => {
        if ((event.ctrlKey || event.metaKey) && container.closest(CANVAS_EDITOR_ZOOM_SCOPE_SELECTOR)) event.preventDefault();
    };
    container.addEventListener("wheel", guard, { passive: false, capture: true });
    return () => container.removeEventListener("wheel", guard, true);
}
