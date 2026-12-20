import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { activeConnectionPath, CanvasConnectionBeam } from "./canvas-connections";
import { CANVAS_CONNECTION_STROKE_WIDTH, type CanvasTheme } from "@/lib/canvas-theme";
import type { CanvasBatchConnectionPreview } from "@/lib/canvas/canvas-batch-connection";
import type { BatchScroll } from "@/lib/canvas/canvas-batch-references";
import type { CanvasInteractionChannel } from "@/lib/canvas/canvas-interaction-channel";
import { subscribeCanvasGraphicsViewportPreview } from "@/lib/canvas/canvas-live-viewport";
import type { CanvasNodeData, ConnectionHandle, Position, ViewportTransform } from "@/types/canvas";

type CanvasConnectionDraftsProps = {
    containerRef: RefObject<HTMLDivElement | null>;
    viewport: ViewportTransform;
    theme: CanvasTheme;
    connectingParams: ConnectionHandle | null;
    batchConnectionPreview: CanvasBatchConnectionPreview | null;
    mouseWorld?: Position;
    getMouseWorld?: () => Position;
    subscribeMouseWorld?: (listener: () => void) => () => void;
    nodeById: Map<string, CanvasNodeData>;
    scriptScrollTopById?: Record<string, number>;
    batchScrollById?: Record<string, BatchScroll>;
    interactionChannel?: CanvasInteractionChannel;
};

export function CanvasConnectionDrafts(props: CanvasConnectionDraftsProps) {
    const worldRef = useRef<HTMLDivElement>(null);
    const batch = props.batchConnectionPreview;
    const handles: ConnectionHandle[] = batch ? batch.sourceNodeIds.map((nodeId) => ({ nodeId, handleType: "source" })) : props.connectingParams ? [props.connectingParams] : [];
    const active = handles.length > 0;
    const { subscribeMouseWorld, getMouseWorld, interactionChannel } = props;
    const [liveMouseWorld, setLiveMouseWorld] = useState<Position>(() => getMouseWorld?.() || props.mouseWorld || { x: 0, y: 0 });
    const [, setScrollTick] = useState(0);
    useEffect(() => {
        if (!active || !subscribeMouseWorld || !getMouseWorld) return;
        setLiveMouseWorld(getMouseWorld());
        return subscribeMouseWorld(() => {
            setLiveMouseWorld(getMouseWorld());
        });
    }, [active, getMouseWorld, subscribeMouseWorld]);
    useEffect(() => {
        if (!active || !interactionChannel) return;
        return interactionChannel.subscribeScroll(() => {
            setScrollTick((tick) => tick + 1);
        });
    }, [active, interactionChannel]);
    const currentMouseWorld = subscribeMouseWorld && getMouseWorld ? liveMouseWorld : batch?.mouseWorld || props.mouseWorld || { x: 0, y: 0 };
    const scriptScrollTopById = interactionChannel ? interactionChannel.getScriptScrollTopById() : props.scriptScrollTopById || {};
    const batchScrollById = interactionChannel ? interactionChannel.getBatchScrollById() : props.batchScrollById;
    useLayoutEffect(() => {
        const world = worldRef.current;
        const container = props.containerRef.current || world?.parentElement?.parentElement;
        if (!world || !container) return;
        const sync = (viewport: ViewportTransform) => {
            const scale = Number(container.style.getPropertyValue("--canvas-committed-scale")) || props.viewport.k;
            world.style.transform = `translate3d(${viewport.x}px, ${viewport.y}px, 0) scale(${viewport.k / scale})`;
        };
        sync(props.viewport);
        return subscribeCanvasGraphicsViewportPreview(container as HTMLDivElement, sync);
    }, [active, props.containerRef, props.viewport]);
    if (!active) return null;
    const stroke = batch?.status === "invalid" ? props.theme.accent.danger : batch?.status === "partial" ? props.theme.node.activeStroke : props.theme.connection.stroke;
    // 与节点世界层分开，整条草稿（底线和流光）都覆盖卡片；复用实时视口变换。
    return (
        <div data-canvas-connection-drafts aria-hidden className="pointer-events-none absolute inset-0 z-[var(--z-canvas-overlay)] overflow-hidden">
            <div ref={worldRef} className="canvas-world-layer absolute origin-top-left">
                <div className="canvas-world-raster-layer absolute origin-top-left">
                    <svg width={1} height={1} className="absolute overflow-visible">
                        {handles.map((handle) => {
                            const pathD = activeConnectionPath(props.nodeById.get(handle.nodeId), handle, currentMouseWorld, scriptScrollTopById[handle.nodeId] || 0, batchScrollById?.[handle.nodeId]);
                            return pathD ? (
                                <g key={handle.nodeId}>
                                    <path d={pathD} fill="none" stroke={stroke} strokeWidth={CANVAS_CONNECTION_STROKE_WIDTH} strokeOpacity={0.72} strokeLinecap="round" vectorEffect="non-scaling-stroke" />
                                    <CanvasConnectionBeam pathD={pathD} color={props.theme.connection.beam} />
                                </g>
                            ) : null;
                        })}
                    </svg>
                </div>
            </div>
        </div>
    );
}
