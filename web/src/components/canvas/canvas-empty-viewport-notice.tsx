import { LocateFixed, X } from "lucide-react";

import { CanvasOverlayLayerContainer } from "./canvas-overlay-layer";
import "./canvas-empty-viewport-notice.css";

export function CanvasEmptyViewportNotice({ onReturnToNearestNode, onDismiss }: { onReturnToNearestNode: () => void; onDismiss: () => void }) {
    return (
        <CanvasOverlayLayerContainer
            overlayId="empty-viewport-notice"
            fallbackZIndex="var(--z-panel)"
            className="canvas-empty-viewport-notice absolute left-1/2 top-[calc(var(--canvas-topbar-h)+var(--space-2))] -translate-x-1/2"
            onMouseDown={(event) => event.stopPropagation()}
            onPointerDown={(event) => event.stopPropagation()}
            onWheel={(event) => event.stopPropagation()}
        >
            <div className="canvas-empty-viewport-pill" role="status">
                <span>当前视图没有节点</span>
                <button type="button" className="canvas-empty-viewport-return" onClick={onReturnToNearestNode}>
                    <LocateFixed size={14} />
                    返回最近节点
                </button>
                <button type="button" className="canvas-empty-viewport-close" aria-label="关闭提醒" onClick={onDismiss}>
                    <X size={14} />
                </button>
            </div>
        </CanvasOverlayLayerContainer>
    );
}
