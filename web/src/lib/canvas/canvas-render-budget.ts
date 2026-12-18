import { isMobileCanvasEnvironment } from "./canvas-device-profile";

export const CANVAS_MAX_RENDERED_NODES = 720;
export const CANVAS_MAX_RENDERED_CONNECTIONS = 5000;

export function canvasNodeRenderPadding(previouslyRendered: boolean, mobile = isMobileCanvasEnvironment()) {
    if (mobile) return previouslyRendered ? 160 : 96;
    return previouslyRendered ? 384 : 192;
}

export function canvasNodeRenderBudget(scale: number, mobile = isMobileCanvasEnvironment()) {
    if (mobile) {
        if (scale < 0.14) return 48;
        if (scale < 0.28) return 64;
        return 96;
    }
    if (scale < 0.14) return 280;
    if (scale < 0.28) return 420;
    return CANVAS_MAX_RENDERED_NODES;
}

export function canvasImageObserverRootMargin(mobile = isMobileCanvasEnvironment()): string {
    return mobile ? "120px" : "600px";
}
