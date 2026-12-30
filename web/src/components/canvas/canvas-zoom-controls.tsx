import { AnimatePresence, motion } from "motion/react";
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { Compass, Eye, EyeOff, Focus, Grid3X3, HelpCircle, Images, Layers3, LayoutTemplate } from "lucide-react";
import { FloatingDock, type FloatingDockEntry } from "@/components/ui/aceternity/floating-dock";
import { aceternityMotion } from "@/lib/aceternity-motion";
import { canvasDockStyle } from "@/lib/canvas/canvas-aceternity-style";
import { canvasThemes } from "@/lib/canvas-theme";
import { subscribeCanvasViewportPreview } from "@/lib/canvas/canvas-live-viewport";
import { CANVAS_MIN_SCALE, CANVAS_MAX_SCALE, clampCanvasScale } from "@/lib/canvas/canvas-viewport";
import { canvasBottomRowLayout } from "@/lib/canvas/canvas-overlay-layout";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import "./canvas-bottom-toolbar.css";
import "./canvas-zoom-controls.css";

type CanvasZoomControlsProps = {
    scale: number;
    onScaleChange: (scale: number) => void;
    onFitContent: () => void;
    onFitSelection?: () => void;
    onAutoArrange?: () => void;
    onFinishAutoArrange?: (restore: boolean) => void;
    snapToGrid?: boolean;
    onSnapToGridChange?: (value: boolean) => void;
    hideNodeConnections?: boolean;
    onHideNodeConnectionsChange?: (value: boolean) => void;
    isMiniMapOpen: boolean;
    onToggleMiniMap: () => void;
    workspacePanelOpen?: boolean;
    workspacePanelTab?: "nodes" | "assets" | "tasks" | "history";
    onOpenWorkspaceNodes?: () => void;
    onOpenWorkspaceAssets?: () => void;
    onOpenShortcuts: () => void;
    containerRef?: RefObject<HTMLDivElement | null>;
};

const QUICK_ZOOM_LEVELS = [0.25, 0.5, 1, 2] as const;
/** 主工具条（canvas-toolbar.tsx）读取这个变量，从整行居中右移（让开左侧轨道、视图控制条，或在停靠 Agent 时两侧等距）。 */
const MAIN_TOOLBAR_SHIFT = "--canvas-main-toolbar-shift";
const MAIN_TOOLBAR_MAX_WIDTH = "--canvas-main-toolbar-max-width";

export function CanvasZoomControls({
    scale,
    onScaleChange,
    onFitContent,
    onFitSelection,
    onAutoArrange,
    onFinishAutoArrange,
    snapToGrid = false,
    onSnapToGridChange,
    hideNodeConnections = false,
    onHideNodeConnectionsChange,
    isMiniMapOpen,
    onToggleMiniMap,
    workspacePanelOpen,
    workspacePanelTab,
    onOpenWorkspaceNodes,
    onOpenWorkspaceAssets,
    onOpenShortcuts,
    containerRef,
}: CanvasZoomControlsProps) {
    const theme = canvasThemes[useActiveTheme()];
    const rootRef = useRef<HTMLDivElement>(null);
    const liveScaleRef = useRef(scale);
    const rangeRef = useRef<HTMLInputElement>(null);
    const dockLabelRef = useRef<HTMLSpanElement>(null);
    const zoomInputRef = useRef<HTMLInputElement>(null);
    const precisionPanelRef = useRef<HTMLDivElement>(null);
    const [precisionAnchor, setPrecisionAnchor] = useState<HTMLButtonElement | null>(null);
    const precisionOpen = precisionAnchor !== null;

    useLayoutEffect(() => {
        const root = rootRef.current;
        const shell = root?.closest<HTMLElement>(".canvas-workspace-zoom-controls");
        const main = root?.closest("main");
        const toolbar = main?.querySelector<HTMLElement>(".canvas-main-toolbar");
        const dock = toolbar?.querySelector<HTMLElement>(":scope > .canvas-floating-dock");
        if (!root || !shell || !main || !toolbar || !dock) return;
        if (toolbar.classList.contains("is-rail")) {
            shell.style.removeProperty("bottom");
            shell.style.removeProperty("max-width");
            delete shell.dataset.bottomLayout;
            toolbar.style.removeProperty(MAIN_TOOLBAR_SHIFT);
            toolbar.style.removeProperty(MAIN_TOOLBAR_MAX_WIDTH);
            return;
        }
        // 停靠的 Agent 会让工作区让出右侧宽度（user-layout 写 data-agent-docked）；收起或浮窗时 Agent 悬浮在画布上，不占宽度。
        const workspace = main.closest<HTMLElement>(".app-user-workspace");
        // Share one bottom row with the main toolbar, measured from real widths (toolbar preferences, side panels, docked Agent):
        // with a docked Agent the main toolbar is centered in the space right of these controls, so its gaps to them and to the Agent stay even;
        // otherwise it is centered on the canvas like the top bar and only moves right to clear these controls.
        // Align the compact view bar and the main toolbar by their middle line.
        const measure = () => {
            const container = shell.offsetParent?.getBoundingClientRect();
            // Measure the complete view controls when avoiding the main toolbar.
            const controls = shell.getBoundingClientRect();
            const bar = dock.getBoundingClientRect();
            if (!container || !bar.width || !bar.height) return;
            // The gap to these controls equals the row's own inset, so both sides of the main toolbar get the same space.
            const row = toolbar.getBoundingClientRect();
            const gap = parseFloat(getComputedStyle(toolbar).left) || 0;
            const availableWidth = `${Math.max(0, Math.floor(row.right - controls.left))}px`;
            if (shell.style.maxWidth !== availableWidth) shell.style.maxWidth = availableWidth;
            if (toolbar.style.getPropertyValue(MAIN_TOOLBAR_MAX_WIDTH) !== availableWidth) toolbar.style.setProperty(MAIN_TOOLBAR_MAX_WIDTH, availableWidth);
            const layout = canvasBottomRowLayout(controls, row, bar.width, gap, { evenGaps: workspace?.dataset.agentDocked === "true" });
            const bottom = layout.stacked ? `${Math.round(container.bottom - bar.top + gap)}px` : `${Math.round(container.bottom - (bar.top + bar.height / 2) - controls.height / 2)}px`;
            shell.dataset.bottomLayout = layout.stacked ? "stacked" : "inline";
            if (shell.style.bottom !== bottom) shell.style.bottom = bottom;
            const shift = layout.shift ? `${layout.shift}px` : "";
            if (toolbar.style.getPropertyValue(MAIN_TOOLBAR_SHIFT) === shift) return;
            if (shift) toolbar.style.setProperty(MAIN_TOOLBAR_SHIFT, shift);
            else toolbar.style.removeProperty(MAIN_TOOLBAR_SHIFT);
        };
        const resize = new ResizeObserver(measure);
        for (const element of [shell, main, toolbar, dock, ...main.querySelectorAll(".canvas-workspace-shell,.canvas-project-sidebar")]) resize.observe(element);
        const state = new MutationObserver(measure);
        state.observe(main, { attributes: true, attributeFilter: ["class"] });
        if (workspace) state.observe(workspace, { attributes: true, attributeFilter: ["data-agent-docked"] });
        window.addEventListener("resize", measure);
        measure();
        return () => {
            resize.disconnect();
            state.disconnect();
            window.removeEventListener("resize", measure);
            shell.style.removeProperty("bottom");
            shell.style.removeProperty("max-width");
            delete shell.dataset.bottomLayout;
            toolbar.style.removeProperty(MAIN_TOOLBAR_SHIFT);
            toolbar.style.removeProperty(MAIN_TOOLBAR_MAX_WIDTH);
        };
    }, []);

    const updateScaleDisplay = useCallback((nextScale: number) => {
        liveScaleRef.current = nextScale;
        const percent = String(Math.round(nextScale * 100));
        if (rangeRef.current && rangeRef.current.value !== percent) rangeRef.current.value = percent;
        if (dockLabelRef.current && dockLabelRef.current.textContent !== percent) dockLabelRef.current.textContent = percent;
        const input = zoomInputRef.current;
        if (input && !input.dataset.edited) input.value = percent;
    }, []);

    useEffect(() => updateScaleDisplay(scale), [scale, updateScaleDisplay]);

    useEffect(() => {
        const container = containerRef?.current;
        if (!container) return;
        return subscribeCanvasViewportPreview(container, (viewport) => updateScaleDisplay(viewport.k));
    }, [containerRef, updateScaleDisplay]);

    useLayoutEffect(() => {
        const root = rootRef.current;
        const panel = precisionPanelRef.current;
        const input = zoomInputRef.current;
        if (!precisionAnchor || !root || !panel || !input) return;
        const viewport = containerRef?.current;
        const topBar = root.closest("main")?.querySelector(".canvas-topbar");
        const dock = precisionAnchor.closest("[data-canvas-wheel-scroll]");
        const place = () => {
            const box = root.getBoundingClientRect();
            const button = precisionAnchor.getBoundingClientRect();
            const width = panel.offsetWidth;
            const center = button.left + button.width / 2 - box.left;
            const top = Math.max(0, viewport?.getBoundingClientRect().top ?? 0, topBar?.getBoundingClientRect().bottom ?? 0);
            panel.style.left = `${Math.max(0, Math.min(center - width / 2, box.width - width))}px`;
            // 面板贴在工具条上方，预留 8px 间距与 12px 视口边距。
            panel.style.maxHeight = `${Math.max(0, box.top - top - 20)}px`;
        };
        const closeOutside = (event: Event) => {
            if (!(event.target instanceof Node) || panel.contains(event.target) || precisionAnchor.contains(event.target)) return;
            if (event.type === "pointerdown") input.blur();
            setPrecisionAnchor(null);
        };
        const closeOnEscape = (event: KeyboardEvent) => {
            if (event.key !== "Escape" || event.isComposing || event.repeat) return;
            event.preventDefault();
            event.stopPropagation();
            delete input.dataset.edited;
            input.value = String(Math.round(liveScaleRef.current * 100));
            setPrecisionAnchor(null);
            precisionAnchor.focus({ preventScroll: true });
        };
        panel.inert = false;
        place();
        input.focus({ preventScroll: true });
        const resize = new ResizeObserver(place);
        resize.observe(root);
        resize.observe(precisionAnchor);
        if (viewport) resize.observe(viewport);
        dock?.addEventListener("scroll", place);
        window.addEventListener("resize", place);
        document.addEventListener("pointerdown", closeOutside, true);
        document.addEventListener("focusin", closeOutside, true);
        document.addEventListener("keydown", closeOnEscape, true);
        return () => {
            panel.inert = true;
            resize.disconnect();
            dock?.removeEventListener("scroll", place);
            window.removeEventListener("resize", place);
            document.removeEventListener("pointerdown", closeOutside, true);
            document.removeEventListener("focusin", closeOutside, true);
            document.removeEventListener("keydown", closeOnEscape, true);
        };
    }, [precisionAnchor, containerRef]);

    function commitScale(nextScale: number) {
        const clampedScale = clampCanvasScale(nextScale);
        updateScaleDisplay(clampedScale);
        onScaleChange(clampedScale);
    }

    function submitZoom(input: HTMLInputElement) {
        const previous = Math.round(liveScaleRef.current * 100);
        const percent = Number.parseInt(input.value, 10);
        const changed = input.dataset.edited && Number.isFinite(percent);
        delete input.dataset.edited;
        input.value = String(previous);
        if (changed && percent !== previous) commitScale(percent / 100);
    }

    const items: FloatingDockEntry[] = [
        ...(onOpenWorkspaceAssets ? [{ id: "workspace-assets", label: "资产管理", icon: <Images />, active: workspacePanelOpen === true && workspacePanelTab === "assets", onClick: onOpenWorkspaceAssets }] : []),
        ...(onOpenWorkspaceNodes ? [{ id: "workspace-nodes", label: "画布节点", icon: <Layers3 />, active: workspacePanelOpen === true && workspacePanelTab === "nodes", onClick: onOpenWorkspaceNodes }] : []),
        ...(onOpenWorkspaceNodes || onOpenWorkspaceAssets ? [{ kind: "separator" as const, id: "workspace-separator" }] : []),
        { id: "zoom-minimap", label: isMiniMapOpen ? "关闭小地图" : "打开小地图", icon: <Compass />, active: isMiniMapOpen, onClick: onToggleMiniMap },
        { id: "zoom-fit", label: "适应画布", icon: <Focus />, onClick: onFitContent },
        ...(onAutoArrange
            ? [
                  {
                      id: "zoom-auto-arrange",
                      label: "自动整理节点",
                      icon: <LayoutTemplate />,
                      active: !!onFinishAutoArrange,
                      onClick: () => {
                          setPrecisionAnchor(null);
                          if (!onFinishAutoArrange) onAutoArrange();
                      },
                  },
              ]
            : []),
        ...(onSnapToGridChange ? [{ id: "zoom-snap-to-grid", label: snapToGrid ? "关闭网格吸附" : "开启网格吸附", icon: <Grid3X3 />, active: snapToGrid, onClick: () => onSnapToGridChange(!snapToGrid) }] : []),
        ...(onHideNodeConnectionsChange
            ? [
                  {
                      id: "zoom-hide-node-connections",
                      label: hideNodeConnections ? "显示全部连线" : "设置隐藏节点连线",
                      icon: hideNodeConnections ? <Eye /> : <EyeOff />,
                      active: hideNodeConnections,
                      onClick: () => onHideNodeConnectionsChange(!hideNodeConnections),
                  },
              ]
            : []),
        { kind: "separator", id: "zoom-separator" },
        {
            id: "zoom-precision",
            label: "精确缩放",
            expands: true,
            wide: true,
            quiet: true,
            icon: (
                <span className="inline-flex h-full items-center justify-center whitespace-nowrap text-[var(--fs-caption)] font-semibold leading-none tabular-nums">
                    <span ref={dockLabelRef}>{Math.round(scale * 100)}</span>
                    <span className="ml-px text-[var(--fs-micro)] font-medium leading-none opacity-50">%</span>
                </span>
            ),
            active: precisionOpen,
            onClick: (event) => setPrecisionAnchor(precisionOpen ? null : event.currentTarget),
        },
        { kind: "separator", id: "help-separator" },
        { id: "zoom-shortcuts", label: "画布快捷键", icon: <HelpCircle />, onClick: onOpenShortcuts },
    ];

    return (
        <div ref={rootRef} data-canvas-no-zoom className="canvas-zoom-controls relative z-[var(--z-toolbar)]" onMouseDown={(event) => event.stopPropagation()} onPointerDown={(event) => event.stopPropagation()} onWheel={(event) => event.stopPropagation()}>
            {onFinishAutoArrange && !precisionOpen ? (
                <div
                    role="group"
                    aria-label="自动整理节点"
                    className="aceternity-floating-panel absolute bottom-full left-0 mb-2 flex items-center gap-2 whitespace-nowrap rounded-[var(--panel-radius)] border p-2 text-[var(--fs-caption)]"
                    style={{ background: theme.node.panel, borderColor: theme.toolbar.border, color: theme.node.text, boxShadow: "var(--elevation-overlay)" }}
                >
                    <span>已自动整理</span>
                    <button type="button" className="px-2 py-1" onClick={() => onFinishAutoArrange(true)}>
                        还原
                    </button>
                    <button type="button" className="px-2 py-1" style={{ color: theme.accent.primary }} onClick={() => onFinishAutoArrange(false)}>
                        保留
                    </button>
                </div>
            ) : null}
            <AnimatePresence>
                {precisionOpen ? (
                    <motion.div
                        ref={precisionPanelRef}
                        role="dialog"
                        aria-label="画布缩放比例"
                        initial={{ opacity: 0, y: 4 }}
                        animate={{ opacity: 1, y: 0 }}
                        exit={{ opacity: 0 }}
                        transition={{ duration: aceternityMotion.duration.panel }}
                        className="aceternity-floating-panel absolute bottom-full mb-2 w-[220px] max-w-full overflow-y-auto overscroll-contain rounded-[var(--panel-radius)] border p-2"
                        style={{ background: theme.node.panel, borderColor: theme.toolbar.border, color: theme.node.text, boxShadow: "var(--elevation-overlay)" }}
                        data-canvas-wheel-scroll
                        onKeyDown={(event) => event.stopPropagation()}
                    >
                        <div className="flex items-center justify-between gap-3">
                            <span>
                                <span className="block text-[var(--fs-tiny)] font-semibold">画布尺度</span>
                                <span className="mt-0.5 block text-[var(--fs-micro)]" style={{ color: theme.node.muted }}>
                                    精确控制视野密度
                                </span>
                            </span>
                            <label className="inline-flex items-center rounded-[var(--r-sm)] px-2 py-1 text-[var(--fs-caption)] font-medium tabular-nums" style={{ background: theme.spatial.surface, color: theme.accent.primary }}>
                                <input
                                    ref={zoomInputRef}
                                    aria-label="缩放百分比"
                                    type="text"
                                    inputMode="numeric"
                                    className="w-[4ch] bg-transparent text-right"
                                    defaultValue={Math.round(scale * 100)}
                                    onFocus={(event) => event.currentTarget.select()}
                                    onInput={(event) => {
                                        event.currentTarget.value = event.currentTarget.value.replace(/\D/g, "");
                                        event.currentTarget.dataset.edited = "true";
                                    }}
                                    onBlur={(event) => submitZoom(event.currentTarget)}
                                    onKeyDown={(event) => {
                                        if (event.key !== "Enter" || event.repeat || event.nativeEvent.isComposing || event.keyCode === 229) return;
                                        event.preventDefault();
                                        submitZoom(event.currentTarget);
                                        event.currentTarget.select();
                                    }}
                                />
                                <span aria-hidden="true">%</span>
                            </label>
                        </div>
                        <input
                            ref={rangeRef}
                            type="range"
                            min={CANVAS_MIN_SCALE * 100}
                            max={CANVAS_MAX_SCALE * 100}
                            step="1"
                            defaultValue={Math.round(scale * 100)}
                            className="aceternity-zoom-range mt-3 h-4 w-full"
                            style={{ accentColor: theme.accent.primary }}
                            onChange={(event) => commitScale(Number(event.target.value) / 100)}
                            aria-label="精确缩放画布"
                        />
                        <div className="mt-2 grid grid-cols-4 gap-1">
                            {QUICK_ZOOM_LEVELS.map((level) => (
                                <motion.button
                                    key={level}
                                    type="button"
                                    className="h-7 rounded-[var(--dock-item-radius)] border text-[var(--fs-micro)] font-semibold tabular-nums outline-none focus-visible:ring-2"
                                    style={{ background: theme.spatial.surface, borderColor: theme.toolbar.border, color: theme.node.muted }}
                                    onClick={() => commitScale(level)}
                                >
                                    {Math.round(level * 100)}%
                                </motion.button>
                            ))}
                        </div>
                        {onFitSelection ? (
                            <button
                                type="button"
                                className="mt-2 w-full rounded-[var(--dock-item-radius)] border py-1 text-[var(--fs-caption)]"
                                style={{ background: theme.spatial.surface, borderColor: theme.toolbar.border }}
                                onClick={() => {
                                    onFitSelection();
                                    setPrecisionAnchor(null);
                                }}
                            >
                                适应选区
                            </button>
                        ) : null}
                    </motion.div>
                ) : null}
            </AnimatePresence>
            <FloatingDock items={items} variant="toolbar" size="compact" className="canvas-floating-dock canvas-bottom-dock is-bare" style={canvasDockStyle(theme, theme.node.text)} ariaLabel="画布视图控制" />
        </div>
    );
}
