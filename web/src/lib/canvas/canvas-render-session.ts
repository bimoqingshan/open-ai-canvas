import { observeCanvasGestureActive, takeCanvasViewportUpdateMs } from "./canvas-live-viewport";
import { CanvasRenderGovernor, registerCanvasRenderer } from "./canvas-render-motion";

const SETTLE_MS = 400;

export function startCanvasRenderSession(container: HTMLDivElement, changeTier: () => void) {
    const doc = container.ownerDocument;
    const device = navigator as Navigator & { deviceMemory?: number };
    const governor = new CanvasRenderGovernor(device.deviceMemory, device.hardwareConcurrency);
    const unregister = registerCanvasRenderer(container, governor);
    let active = false;
    let frame = 0;
    let settle = 0;
    let paintMs = 0;
    let updated = false;

    const sample = (time: number) => {
        // 指针按住不动时停止采样，静止时间不能用来判断机器能否升档。
        if (!updated) {
            frame = 0;
            governor.breakSequence();
            return;
        }
        updated = false;
        governor.sample(time, paintMs + takeCanvasViewportUpdateMs(container), window.devicePixelRatio);
        paintMs = 0;
        frame = requestAnimationFrame(sample);
    };
    const stop = () => {
        cancelAnimationFrame(frame);
        frame = 0;
        updated = false;
        window.clearTimeout(settle);
        governor.breakSequence();
        paintMs = 0;
        takeCanvasViewportUpdateMs(container);
    };
    const schedule = () => {
        stop();
        if (!doc.hidden && !active && governor.pending) {
            // 切换分辨率会重建两层位图，连续手势间的短暂停顿不切档。
            settle = window.setTimeout(() => {
                if (container.isConnected && governor.apply(performance.now())) changeTier();
            }, SETTLE_MS);
        }
    };
    const unsubscribe = observeCanvasGestureActive(
        doc,
        (next) => {
            if (active === next) return;
            active = next;
            schedule();
        },
        container,
    );
    doc.addEventListener("visibilitychange", schedule);

    return {
        recordUpdate(elapsed = 0) {
            if (!active || doc.hidden) return;
            paintMs += elapsed;
            updated = true;
            if (!frame) frame = requestAnimationFrame(sample);
        },
        dispose() {
            stop();
            unregister();
            unsubscribe();
            doc.removeEventListener("visibilitychange", schedule);
        },
    };
}
