export type CanvasZoomProfile = "auto" | "standard" | "sensitive";

/** 自动档沿用鼠标滚轮和触控板捏合各自的灵敏度，手动档统一按屏幕像素计。 */
export function canvasWheelZoomFactor(deltaPixels: number, profile: CanvasZoomProfile, trackpadPinch: boolean) {
    const sensitive = profile === "sensitive" || (profile === "auto" && trackpadPinch);
    return Math.pow(1.1, -deltaPixels / (sensitive ? 24 : 72));
}

/** Common discrete wheel steps, including Windows 125% display scaling. */
export function isDiscreteCanvasWheel(deltaY: number, deltaMode: number) {
    const amount = Math.abs(deltaY);
    if (!Number.isFinite(amount) || !amount) return false;
    if (deltaMode !== 0) return true;
    return amount >= 80 && [100, 120, 125].some((step) => Math.abs(amount - Math.round(amount / step) * step) < 1);
}
