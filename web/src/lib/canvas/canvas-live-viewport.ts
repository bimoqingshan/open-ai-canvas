import type { SelectionBox, ViewportTransform } from "@/types/canvas";
import type { CanvasBackgroundMode } from "@/lib/canvas-theme";

export const CANVAS_VIEWPORT_PREVIEW_EVENT = "canvas:viewport-preview";
export const CANVAS_NAVIGATION_START_EVENT = "canvas:navigation-start";
export const CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT = "canvas:graphics-viewport-preview";
export const CANVAS_SELECTION_PREVIEW_EVENT = "canvas:selection-preview";
export const CANVAS_NODE_DRAG_PREVIEW_EVENT = "canvas:node-drag-preview";
const CANVAS_INTERACTION_CHANGE_EVENT = "canvas:interaction-change";
const SCREEN_CONTROL_INVERSE_SCALE = "--canvas-control-inverse-scale";
export const CANVAS_SCREEN_CONTROL_INVERSE_SCALE = `var(${SCREEN_CONTROL_INVERSE_SCALE}, var(--canvas-live-inverse-scale, 1))`;
export const CANVAS_SCREEN_CONTROL_SCALE = `scale(${CANVAS_SCREEN_CONTROL_INVERSE_SCALE})`;
export const NODE_EXTERNAL_HEADER_MIN_SCALE = 0.35;
const TITLE_SCALE_DRIFT_LIMIT = 1.6;

export function setCanvasGestureActive(container: HTMLDivElement | null, attribute: "canvasNodeDragging" | "canvasViewportInteracting", active: boolean) {
    if (!container || (container.dataset[attribute] === "true") === active) return;
    if (active) container.dataset[attribute] = "true";
    else delete container.dataset[attribute];
    if (attribute === "canvasViewportInteracting") {
        container.closest("#canvas-main")?.toggleAttribute("data-canvas-reduce-effects", active);
        const state = liveViewportElements.get(container);
        if (!active && state) {
            // 取消或缩放回原倍率时可能没有 React 提交，标题也要恢复继承视口倍率。
            updateTitleGroup(state.activeTitles);
            updateTitleGroup(state.titles);
        }
    }
    container.ownerDocument.dispatchEvent(new Event(CANVAS_INTERACTION_CHANGE_EVENT));
}

export function observeCanvasGestureActive(doc: Document, listener: (active: boolean) => void, viewport?: HTMLDivElement) {
    const update = () => {
        if (viewport) {
            listener(viewport.dataset.canvasViewportInteracting === "true" || viewport.dataset.canvasNodeDragging === "true");
            return;
        }
        listener(Boolean(doc.querySelector('[data-canvas-viewport-interacting="true"],[data-canvas-node-dragging="true"]')));
    };
    doc.addEventListener(CANVAS_INTERACTION_CHANGE_EVENT, update);
    update();
    return () => doc.removeEventListener(CANVAS_INTERACTION_CHANGE_EVENT, update);
}

export type CanvasNodeDragPreview = {
    x: number;
    y: number;
    nodeIds: ReadonlySet<string>;
    guides?: { vertical?: number; horizontal?: number };
};

type NodeDragPreviewDomState = {
    elementsById: Map<string, HTMLElement>;
    previousIds: Set<string>;
    selectionBounds: HTMLElement | null;
};

type NodeSelectionPreviewDomState = {
    elementsById: Map<string, HTMLElement>;
    previousStates: Map<string, "include" | "remove">;
};

type TitleGroup = { elements: Set<HTMLElement>; scale?: number };

type LiveViewportDomState = {
    worldLayer: HTMLElement | null;
    gridLayer: HTMLElement | null;
    controlInverseScale?: string;
    screenControls: Set<HTMLElement>;
    titles: TitleGroup;
    activeTitles: TitleGroup;
    updateMs: number;
};

export type CanvasNodeSelectionPreview = {
    includeNodeIds: ReadonlySet<string>;
    removeNodeIds: ReadonlySet<string>;
};

const nodeDragPreviewDomStates = new WeakMap<HTMLDivElement, NodeDragPreviewDomState>();
const nodeSelectionPreviewDomStates = new WeakMap<HTMLDivElement, NodeSelectionPreviewDomState>();
const liveViewportElements = new WeakMap<HTMLDivElement, LiveViewportDomState>();

function liveViewportDomState(container: HTMLDivElement) {
    let state = liveViewportElements.get(container);
    if (!state) {
        state = { worldLayer: null, gridLayer: null, screenControls: new Set(), titles: { elements: new Set() }, activeTitles: { elements: new Set() }, updateMs: 0 };
        liveViewportElements.set(container, state);
    }
    return state;
}

export function registerCanvasScreenControl(element: HTMLElement | null) {
    const viewport = element?.closest<HTMLDivElement>("[data-canvas-viewport]");
    if (!element || !viewport) return;
    const state = liveViewportDomState(viewport);
    state.screenControls.add(element);
    if (state.controlInverseScale !== undefined) element.style.setProperty(SCREEN_CONTROL_INVERSE_SCALE, state.controlInverseScale);
    return () => {
        state.screenControls.delete(element);
        element.style.removeProperty(SCREEN_CONTROL_INVERSE_SCALE);
    };
}

function setTitlePreviewScale(element: HTMLElement, scale?: number) {
    if (scale === undefined) {
        element.style.removeProperty("--canvas-live-scale");
        element.style.removeProperty("--canvas-live-inverse-scale");
        return;
    }
    // 标题可用宽度与文字反向缩放须配对更新，否则尺寸标签会越过卡片右缘。
    element.style.setProperty("--canvas-live-scale", String(scale));
    element.style.setProperty("--canvas-live-inverse-scale", String(1 / scale));
}

function updateTitleGroup(group: TitleGroup, scale?: number) {
    if (group.scale === scale) return;
    group.scale = scale;
    for (const title of group.elements) setTitlePreviewScale(title, scale);
}

function canvasTitleRef(key: "titles" | "activeTitles") {
    return (element: HTMLElement | null) => {
        const viewport = element?.closest<HTMLDivElement>("[data-canvas-viewport]");
        if (!element || !viewport) return;
        const group = liveViewportDomState(viewport)[key];
        group.elements.add(element);
        if (group.scale !== undefined) setTitlePreviewScale(element, group.scale);
        return () => {
            group.elements.delete(element);
            if (group.scale !== undefined) setTitlePreviewScale(element);
        };
    };
}

export const registerCanvasTitle = canvasTitleRef("titles");
export const registerActiveCanvasTitle = canvasTitleRef("activeTitles");

/** 网格层向左上多铺的像素，需大于最大网格间距，保证平移取模后仍覆盖视口。 */
export const CANVAS_GRID_BLEED = 64;
export type CanvasDotSpacing = "adaptive" | "sparse";

export function canvasGridSnapSize(mode: CanvasBackgroundMode, dotSpacing?: CanvasDotSpacing) {
    return mode === "dots" && dotSpacing === "sparse" ? 36 : 24;
}

/**
 * 网格跟随视口平移与缩放：间距随 k 缩放，并在 [base*2/3, base*4/3) 内按 2 倍折叠，
 * 保持屏幕密度稳定。平移只改 transform（合成层），缩放才改 background-size。
 */
export function canvasGridMetrics(viewport: ViewportTransform, base: number, centerDots = false) {
    let spacing = base * viewport.k;
    if (!Number.isFinite(spacing) || spacing <= 0) spacing = base;
    while (spacing < (base * 2) / 3) spacing *= 2;
    while (spacing >= (base * 4) / 3) spacing /= 2;
    // 径向渐变的点在每块背景中心。疏点样式让圆心对准世界坐标原点，旧样式保持原有相位。
    const phase = centerDots ? spacing / 2 : 0;
    const wrap = (value: number) => (((value - phase) % spacing) + spacing) % spacing;
    return { spacing, offsetX: wrap(viewport.x + CANVAS_GRID_BLEED), offsetY: wrap(viewport.y + CANVAS_GRID_BLEED) };
}

function applyCanvasGridViewport(gridLayer: HTMLElement, viewport: ViewportTransform) {
    const base = Number(gridLayer.dataset.canvasGridBase) || 24;
    const { spacing, offsetX, offsetY } = canvasGridMetrics(viewport, base, gridLayer.dataset.canvasGridSpacing === "sparse");
    const size = `${spacing}px ${spacing}px`;
    if (gridLayer.style.backgroundSize !== size) gridLayer.style.backgroundSize = size;
    gridLayer.style.transform = `translate3d(${offsetX}px, ${offsetY}px, 0)`;
}

export function takeCanvasViewportUpdateMs(container: HTMLDivElement) {
    const state = liveViewportElements.get(container);
    if (!state) return 0;
    const elapsed = state.updateMs;
    state.updateMs = 0;
    return elapsed;
}

export function applyCanvasLiveViewport(container: HTMLDivElement | null, viewport: ViewportTransform, notify = true) {
    if (!container) return;
    const interacting = container.dataset.canvasViewportInteracting === "true";
    const started = interacting ? performance.now() : 0;
    const committedScale = Number(container.style.getPropertyValue("--canvas-committed-scale")) || viewport.k;
    const elements = liveViewportDomState(container);
    if (!elements.worldLayer?.isConnected) elements.worldLayer = container.querySelector<HTMLElement>("[data-canvas-world-layer]");
    // 网格层会随“点/线/空白”切换挂载与卸载，失联后重新查找。
    if (!elements.gridLayer?.isConnected) elements.gridLayer = container.querySelector<HTMLElement>("[data-canvas-grid-layer]");
    const worldLayer = elements.worldLayer;
    if (worldLayer) {
        // 平移期间直接更新合成层，避免修改容器继承变量导致所有节点重新计算样式。
        worldLayer.style.transformOrigin = "0 0";
        worldLayer.style.transform = `translate3d(${viewport.x}px, ${viewport.y}px, 0) scale(${viewport.k / committedScale})`;
        const willChange = interacting ? "transform" : "";
        if (worldLayer.style.willChange !== willChange) worldLayer.style.willChange = willChange;
    }
    if (elements.gridLayer) applyCanvasGridViewport(elements.gridLayer, viewport);
    const inverseScale = String(1 / Math.max(viewport.k, 0.05));
    // 连线控件在缩放预览中逐帧定尺寸，只更新控件自己的样式，平移时无需更新。
    if (elements.controlInverseScale !== inverseScale) {
        elements.controlInverseScale = inverseScale;
        for (const control of elements.screenControls) control.style.setProperty(SCREEN_CONTROL_INVERSE_SCALE, inverseScale);
    }
    // 交互期不要修改根容器上的继承变量。它们会让整棵节点 DOM 子树失效并
    // 触发样式重算；交互结束后由 CanvasViewport 的 committed render 一次性校正。
    if (interacting) {
        // 只逐帧补偿活动标题。普通标题随世界层缩放，超出可读范围才批量校正。
        const scale = viewport.k === committedScale ? undefined : Math.max(viewport.k, NODE_EXTERNAL_HEADER_MIN_SCALE);
        updateTitleGroup(elements.activeTitles, scale);
        const drift = (scale ?? committedScale) / (elements.titles.scale ?? committedScale);
        if (scale === undefined || drift > TITLE_SCALE_DRIFT_LIMIT || drift < 1 / TITLE_SCALE_DRIFT_LIMIT) updateTitleGroup(elements.titles, scale);
        elements.updateMs += performance.now() - started;
    } else {
        container.style.setProperty("--canvas-live-scale", String(viewport.k));
        container.style.setProperty("--canvas-live-inverse-scale", inverseScale);
    }
    // 图形层必须逐帧跟随 DOM 世界层；浮层和滚动通知仍可按原频率节流。
    container.dispatchEvent(new CustomEvent<ViewportTransform>(CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT, { detail: viewport }));
    if (notify) {
        container.dispatchEvent(new CustomEvent<ViewportTransform>(CANVAS_VIEWPORT_PREVIEW_EVENT, { detail: viewport }));
        // Ant Design overlays watch scrollable ancestors, but CSS transforms do not emit layout events.
        container.dispatchEvent(new Event("scroll"));
    }
}

export function subscribeCanvasGraphicsViewportPreview(container: HTMLDivElement, listener: (viewport: ViewportTransform) => void) {
    const handlePreview = (event: Event) => listener((event as CustomEvent<ViewportTransform>).detail);
    container.addEventListener(CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT, handlePreview);
    return () => container.removeEventListener(CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT, handlePreview);
}

export function subscribeCanvasViewportPreview(container: HTMLDivElement, listener: (viewport: ViewportTransform) => void) {
    const handlePreview = (event: Event) => listener((event as CustomEvent<ViewportTransform>).detail);
    container.addEventListener(CANVAS_VIEWPORT_PREVIEW_EVENT, handlePreview);
    return () => container.removeEventListener(CANVAS_VIEWPORT_PREVIEW_EVENT, handlePreview);
}

/**
 * Applies transient node movement without changing React state. Only nodes
 * currently mounted in the virtualized world are touched; the committed
 * positions are still written by the drag-end path.
 */
export function applyCanvasNodeDragPreview(container: HTMLDivElement | null, preview: CanvasNodeDragPreview | null, selectionBounds: HTMLElement | null = null) {
    if (!container) return;
    const started = preview ? performance.now() : 0;
    setCanvasGestureActive(container, "canvasNodeDragging", Boolean(preview));

    let state = nodeDragPreviewDomStates.get(container);
    if (!state) {
        state = { elementsById: new Map(), previousIds: new Set(), selectionBounds: null };
        nodeDragPreviewDomStates.set(container, state);
    }

    for (const nodeId of state.previousIds) {
        if (!preview?.nodeIds.has(nodeId)) state.elementsById.get(nodeId)?.style.removeProperty("translate");
    }
    if (state.selectionBounds !== selectionBounds) state.selectionBounds?.style.removeProperty("translate");
    state.selectionBounds = selectionBounds;

    state.previousIds.clear();
    if (preview) {
        // Build the lookup once per drag session. A single DOM scan is much
        // cheaper than one selector query per selected node on every frame.
        if (state.elementsById.size === 0) {
            container.querySelectorAll<HTMLElement>("[data-node-id]").forEach((element) => {
                const nodeId = element.dataset.nodeId;
                if (nodeId) state?.elementsById.set(nodeId, element);
            });
        }
        for (const nodeId of preview.nodeIds) {
            const element = state.elementsById.get(nodeId);
            if (!element || !element.isConnected) continue;
            element.style.setProperty("translate", `${preview.x}px ${preview.y}px`);
            state.previousIds.add(nodeId);
        }
        state.selectionBounds?.style.setProperty("translate", `${preview.x}px ${preview.y}px`);
        liveViewportDomState(container).updateMs += performance.now() - started;
    } else {
        state.elementsById.clear();
        state.selectionBounds = null;
    }

    container.dispatchEvent(new CustomEvent<CanvasNodeDragPreview | null>(CANVAS_NODE_DRAG_PREVIEW_EVENT, { detail: preview }));
}

export function subscribeCanvasNodeDragPreview(container: HTMLDivElement, listener: (preview: CanvasNodeDragPreview | null) => void) {
    const handlePreview = (event: Event) => listener((event as CustomEvent<CanvasNodeDragPreview | null>).detail);
    container.addEventListener(CANVAS_NODE_DRAG_PREVIEW_EVENT, handlePreview);
    return () => container.removeEventListener(CANVAS_NODE_DRAG_PREVIEW_EVENT, handlePreview);
}

/**
 * Shows the selection delta on mounted nodes without changing React state.
 * The controller commits the final Set once on pointer-up.
 */
export function applyCanvasNodeSelectionPreview(container: HTMLDivElement | null, preview: CanvasNodeSelectionPreview | null) {
    if (!container) return;

    let state = nodeSelectionPreviewDomStates.get(container);
    if (!state) {
        state = { elementsById: new Map(), previousStates: new Map() };
        nodeSelectionPreviewDomStates.set(container, state);
    }

    const nextStates = new Map<string, "include" | "remove">();
    if (preview) {
        for (const nodeId of preview.includeNodeIds) nextStates.set(nodeId, "include");
        for (const nodeId of preview.removeNodeIds) nextStates.set(nodeId, "remove");
    }

    if (state.elementsById.size === 0 && nextStates.size > 0) {
        container.querySelectorAll<HTMLElement>("[data-node-id]").forEach((element) => {
            const nodeId = element.dataset.nodeId;
            if (nodeId) state?.elementsById.set(nodeId, element);
        });
    }

    for (const [nodeId, previousState] of state.previousStates) {
        if (nextStates.get(nodeId) === previousState) continue;
        state.elementsById.get(nodeId)?.removeAttribute("data-canvas-selection-preview");
    }
    for (const [nodeId, nextState] of nextStates) {
        if (state.previousStates.get(nodeId) === nextState) continue;
        const element = state.elementsById.get(nodeId);
        if (!element || !element.isConnected) continue;
        element.dataset.canvasSelectionPreview = nextState;
    }

    state.previousStates = nextStates;
    if (!preview) state.elementsById.clear();
}

export function applyCanvasSelectionPreview(container: HTMLDivElement | null, selection: SelectionBox) {
    container?.dispatchEvent(new CustomEvent<SelectionBox>(CANVAS_SELECTION_PREVIEW_EVENT, { detail: selection }));
}

export function subscribeCanvasSelectionPreview(container: HTMLDivElement, listener: (selection: SelectionBox) => void) {
    const handlePreview = (event: Event) => listener((event as CustomEvent<SelectionBox>).detail);
    container.addEventListener(CANVAS_SELECTION_PREVIEW_EVENT, handlePreview);
    return () => container.removeEventListener(CANVAS_SELECTION_PREVIEW_EVENT, handlePreview);
}
