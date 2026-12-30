import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, type PointerEvent, type RefObject } from "react";

import { useTranslation } from "react-i18next";
import { canvasThemes } from "@/lib/canvas-theme";
import { isFrameNode, visibleCanvasMinimapNodes } from "@/lib/canvas/canvas-frame";
import { CANVAS_NAVIGATION_START_EVENT, subscribeCanvasViewportPreview } from "@/lib/canvas/canvas-live-viewport";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import { CanvasNodeType, type CanvasNodeData, type ViewportTransform } from "@/types/canvas";

const MINIMAP_WIDTH = 240;
const MINIMAP_HEIGHT = 160;
const DRAG_THRESHOLD_PX = 3;

type MinimapGesture = {
    pointerId: number;
    startX: number;
    startY: number;
    bounds: DOMRect;
    initial: ViewportTransform;
    target: ViewportTransform | null;
    frame: number | null;
    previewed: boolean;
};

type MinimapProps = {
    nodes: CanvasNodeData[];
    viewport: ViewportTransform;
    viewportSize: { width: number; height: number };
    canvasContainerRef?: RefObject<HTMLDivElement | null>;
    locked?: boolean;
    onNavigate: (viewport: ViewportTransform) => (() => void) | undefined;
    onCancelPreview: (viewport: ViewportTransform) => void;
    onViewportPreviewChange: (viewport: ViewportTransform) => void;
    onViewportChange: (viewport: ViewportTransform) => void;
};

export const Minimap = memo(function Minimap({ nodes, viewport, viewportSize, canvasContainerRef, locked, onNavigate, onCancelPreview, onViewportPreviewChange, onViewportChange }: MinimapProps) {
    const theme = canvasThemes[useActiveTheme()];
    const containerRef = useRef<HTMLDivElement>(null);
    const canvasRef = useRef<HTMLCanvasElement>(null);
    const staticLayerRef = useRef<HTMLCanvasElement | null>(null);
    const liveViewportRef = useRef(viewport);
    const gestureRef = useRef<MinimapGesture | null>(null);
    const stopNavigation = useRef<(() => void) | undefined>(undefined);
    const { t } = useTranslation();
    const width = MINIMAP_WIDTH;
    const height = MINIMAP_HEIGHT;
    const displayNodes = useMemo(() => visibleCanvasMinimapNodes(nodes), [nodes]);
    const { worldBounds, scale, offset } = useMemo(() => {
        if (!displayNodes.length) return { worldBounds: { x: -500, y: -500, w: 1000, h: 1000 }, scale: 0.16, offset: { x: 40, y: 0 } };
        let minX = Infinity;
        let minY = Infinity;
        let maxX = -Infinity;
        let maxY = -Infinity;
        displayNodes.forEach((node) => {
            minX = Math.min(minX, node.position.x);
            minY = Math.min(minY, node.position.y);
            maxX = Math.max(maxX, node.position.x + node.width);
            maxY = Math.max(maxY, node.position.y + node.height);
        });
        minX -= 500;
        minY -= 500;
        maxX += 500;
        maxY += 500;
        const boundsWidth = Math.max(maxX - minX, 1);
        const boundsHeight = Math.max(maxY - minY, 1);
        const nextScale = Math.min(width / boundsWidth, height / boundsHeight);
        return {
            worldBounds: { x: minX, y: minY, w: boundsWidth, h: boundsHeight },
            scale: nextScale,
            offset: { x: (width - boundsWidth * nextScale) / 2, y: (height - boundsHeight * nextScale) / 2 },
        };
    }, [displayNodes, height, width]);
    const toMinimap = useCallback((worldX: number, worldY: number) => ({ x: (worldX - worldBounds.x) * scale + offset.x, y: (worldY - worldBounds.y) * scale + offset.y }), [offset.x, offset.y, scale, worldBounds.x, worldBounds.y]);
    const toWorld = useCallback((minimapX: number, minimapY: number) => ({ x: (minimapX - offset.x) / scale + worldBounds.x, y: (minimapY - offset.y) / scale + worldBounds.y }), [offset.x, offset.y, scale, worldBounds.x, worldBounds.y]);

    // 仅在节点布局或主题变更时重绘静态节点离屏层，平移缩放期间每帧只合成一次视口框。
    useEffect(() => {
        if (typeof document === "undefined") return;
        let layer = staticLayerRef.current;
        if (!layer) {
            layer = document.createElement("canvas");
            layer.width = width;
            layer.height = height;
            staticLayerRef.current = layer;
        }
        drawMinimapNodes(layer, displayNodes, toMinimap, theme);
        drawMinimapFrame(canvasRef.current, layer, toMinimap, liveViewportRef.current, viewportSize, theme);
    }, [displayNodes, height, theme, toMinimap, viewportSize, width]);

    const updateViewportRect = useCallback(
        (nextViewport: ViewportTransform) => {
            liveViewportRef.current = nextViewport;
            drawMinimapFrame(canvasRef.current, staticLayerRef.current, toMinimap, nextViewport, viewportSize, theme);
        },
        [theme, toMinimap, viewportSize],
    );

    useEffect(() => updateViewportRect(viewport), [updateViewportRect, viewport]);
    useEffect(() => {
        const canvasContainer = canvasContainerRef?.current;
        if (!canvasContainer) return;
        return subscribeCanvasViewportPreview(canvasContainer, updateViewportRect);
    }, [canvasContainerRef, updateViewportRect]);

    const targetFor = (event: PointerEvent, gesture: MinimapGesture) => {
        const world = toWorld(event.clientX - gesture.bounds.left, event.clientY - gesture.bounds.top);
        const { k } = gesture.initial;
        return { x: viewportSize.width / 2 - world.x * k, y: viewportSize.height / 2 - world.y * k, k };
    };

    const releaseGesture = useCallback(() => {
        const gesture = gestureRef.current;
        if (!gesture) return;
        gestureRef.current = null;
        if (gesture.frame !== null) cancelAnimationFrame(gesture.frame);
        const element = containerRef.current;
        if (element?.hasPointerCapture(gesture.pointerId)) element.releasePointerCapture(gesture.pointerId);
    }, []);

    const cancelGesture = useCallback(() => {
        const gesture = gestureRef.current;
        releaseGesture();
        if (gesture?.previewed) onCancelPreview(gesture.initial);
        stopNavigation.current?.();
        stopNavigation.current = undefined;
    }, [onCancelPreview, releaseGesture]);

    useLayoutEffect(() => {
        if (locked) return;
        window.addEventListener("blur", cancelGesture);
        return () => {
            window.removeEventListener("blur", cancelGesture);
            cancelGesture();
        };
    }, [cancelGesture, locked]);

    const cancelPointer = (event: PointerEvent) => {
        if (gestureRef.current?.pointerId === event.pointerId) cancelGesture();
    };

    return (
        <div
            className="absolute bottom-[calc(var(--canvas-inset-y)+var(--space-16)+var(--space-10))] left-6 z-[var(--z-panel)] overflow-hidden rounded-lg shadow-2xl backdrop-blur-sm lg:bottom-[calc(var(--canvas-inset-y)+var(--space-12))]"
            style={{ width, height, background: theme.toolbar.panel }}
            data-canvas-no-zoom
            data-canvas-wheel-scroll
            onWheel={(event) => event.stopPropagation()}
            onPointerDown={(event) => event.stopPropagation()}
        >
            <div
                ref={containerRef}
                className={`relative h-full w-full touch-none ${locked ? "cursor-not-allowed" : "cursor-crosshair"}`}
                aria-disabled={locked}
                onPointerDown={(event) => {
                    if (locked || event.button !== 0 || gestureRef.current) return;
                    event.preventDefault();
                    stopNavigation.current?.();
                    stopNavigation.current = undefined;
                    canvasContainerRef?.current?.dispatchEvent(new Event(CANVAS_NAVIGATION_START_EVENT));
                    event.currentTarget.setPointerCapture(event.pointerId);
                    gestureRef.current = {
                        pointerId: event.pointerId,
                        startX: event.clientX,
                        startY: event.clientY,
                        bounds: event.currentTarget.getBoundingClientRect(),
                        initial: liveViewportRef.current,
                        target: null,
                        frame: null,
                        previewed: false,
                    };
                }}
                onPointerMove={(event) => {
                    const gesture = gestureRef.current;
                    if (!gesture || gesture.pointerId !== event.pointerId || locked) return;
                    if (!gesture.target && Math.hypot(event.clientX - gesture.startX, event.clientY - gesture.startY) < DRAG_THRESHOLD_PX) return;
                    gesture.target = targetFor(event, gesture);
                    if (gesture.frame !== null) return;
                    gesture.frame = requestAnimationFrame(() => {
                        gesture.frame = null;
                        gesture.previewed = true;
                        onViewportPreviewChange(gesture.target!);
                    });
                }}
                onPointerUp={(event) => {
                    const gesture = gestureRef.current;
                    if (!gesture || gesture.pointerId !== event.pointerId || locked) return;
                    releaseGesture();
                    const target = targetFor(event, gesture);
                    if (!gesture.target) {
                        stopNavigation.current = onNavigate(target);
                        return;
                    }
                    // 松手可能早于下一帧绘制，以实际松手坐标收尾。
                    onViewportPreviewChange(target);
                    onViewportChange(target);
                }}
                onPointerCancel={cancelPointer}
                onLostPointerCapture={cancelPointer}
            >
                <canvas ref={canvasRef} width={width} height={height} className="pointer-events-none block size-full" aria-label={t("canvasB.miniMap.label")} />
            </div>
        </div>
    );
});

function drawMinimapNodes(canvas: HTMLCanvasElement, nodes: CanvasNodeData[], toMinimap: (x: number, y: number) => { x: number; y: number }, theme: (typeof canvasThemes)[keyof typeof canvasThemes]) {
    const context = canvas.getContext("2d");
    if (!context) return;
    context.clearRect(0, 0, canvas.width, canvas.height);
    for (const node of nodes) {
        const pos = toMinimap(node.position.x, node.position.y);
        const frame = isFrameNode(node);
        const color =
            node.type === CanvasNodeType.Image
                ? "#10b981"
                : node.type === CanvasNodeType.Video
                  ? "#f97316"
                  : node.type === CanvasNodeType.Audio
                    ? "#a855f7"
                    : node.type === CanvasNodeType.Config
                      ? "#60a5fa"
                      : node.type === CanvasNodeType.Skill
                        ? "#818cf8"
                        : frame
                          ? theme.frame.stroke
                          : theme.node.muted;
        const p2 = toMinimap(node.position.x + node.width, node.position.y + node.height);
        const rectWidth = Math.max(p2.x - pos.x, 2);
        const rectHeight = Math.max(p2.y - pos.y, 2);
        context.globalAlpha = frame ? 0.95 : 0.8;
        context.fillStyle = frame && !node.metadata?.frame?.collapsed ? "transparent" : color;
        context.strokeStyle = color;
        context.lineWidth = frame ? 1 : 0;
        if (context.fillStyle !== "transparent") context.fillRect(pos.x, pos.y, rectWidth, rectHeight);
        if (frame) context.strokeRect(pos.x, pos.y, rectWidth, rectHeight);
    }
}

function drawMinimapFrame(
    canvas: HTMLCanvasElement | null,
    staticLayer: HTMLCanvasElement | null,
    toMinimap: (x: number, y: number) => { x: number; y: number },
    viewport: ViewportTransform,
    viewportSize: { width: number; height: number },
    theme: (typeof canvasThemes)[keyof typeof canvasThemes],
) {
    if (!canvas) return;
    const context = canvas.getContext("2d");
    if (!context) return;
    context.clearRect(0, 0, canvas.width, canvas.height);
    if (staticLayer) {
        context.globalAlpha = 1;
        context.drawImage(staticLayer, 0, 0);
    }
    const vx = -viewport.x / viewport.k;
    const vy = -viewport.y / viewport.k;
    const p1 = toMinimap(vx, vy);
    const p2 = toMinimap(vx + viewportSize.width / viewport.k, vy + viewportSize.height / viewport.k);
    const rw = Math.max(p2.x - p1.x, 4);
    const rh = Math.max(p2.y - p1.y, 4);
    context.globalAlpha = 1;
    context.fillStyle = `${theme.node.activeStroke}12`;
    context.fillRect(p1.x, p1.y, rw, rh);
    context.strokeStyle = theme.node.activeStroke;
    context.lineWidth = 1;
    context.strokeRect(p1.x, p1.y, rw, rh);
}
