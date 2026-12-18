import { memo, useEffect, useMemo, useRef } from "react";
import { useTranslation } from "react-i18next";
import type { PrevisObject, PrevisScene } from "@/types/previs";

const DEFAULT_PIXELS_PER_UNIT = 18;
const MIN_PIXELS_PER_UNIT = 4;
const MAX_PIXELS_PER_UNIT = 32;

function drawTopDownScene(canvas: HTMLCanvasElement, scene: PrevisScene, visibleObjects: PrevisObject[]) {
    const width = canvas.clientWidth;
    const height = canvas.clientHeight;
    if (width <= 0 || height <= 0) return;
    const dpr = Math.min(typeof window !== "undefined" ? window.devicePixelRatio || 1 : 1, 2);
    const targetW = Math.max(1, Math.round(width * dpr));
    const targetH = Math.max(1, Math.round(height * dpr));
    if (canvas.width !== targetW || canvas.height !== targetH) {
        canvas.width = targetW;
        canvas.height = targetH;
    }
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, width, height);

    let maxExtent = 5;
    for (const object of visibleObjects) {
        const [x, , z] = object.transform.position;
        const radius = object.kind === "layout" && object.layout ? object.layout.size * 0.5 : Math.max(Math.abs(object.transform.scale[0]), Math.abs(object.transform.scale[2]), 1) * 0.75;
        maxExtent = Math.max(maxExtent, Math.abs(x) + radius, Math.abs(z) + radius);
    }
    const activeShot = scene.shots.find((shot) => shot.id === scene.activeShotId) || scene.shots[0];
    const activeCamera = scene.cameras.find((cam) => cam.id === activeShot?.cameraId);
    if (activeCamera) {
        maxExtent = Math.max(maxExtent, Math.abs(activeCamera.transform.position[0]) + 1, Math.abs(activeCamera.transform.position[2]) + 1);
    }
    const halfMinSide = Math.max(24, Math.min(width, height) * 0.42);
    const scale = Math.max(MIN_PIXELS_PER_UNIT, Math.min(MAX_PIXELS_PER_UNIT, halfMinSide / maxExtent || DEFAULT_PIXELS_PER_UNIT));

    const cx = width / 2;
    const cy = height / 2;
    const toScreenX = (worldX: number) => cx + worldX * scale;
    const toScreenY = (worldZ: number) => cy + worldZ * scale;

    // 俯视网格：保持原有浅灰青对比，不占任何 WebGL 上下文
    const gridExtent = 10;
    ctx.lineWidth = 1;
    for (let i = -gridExtent; i <= gridExtent; i++) {
        ctx.strokeStyle = i === 0 ? "rgba(101, 115, 138, 0.55)" : "rgba(43, 53, 68, 0.7)";
        const gx = Math.round(toScreenX(i)) + 0.5;
        const gy = Math.round(toScreenY(i)) + 0.5;
        ctx.beginPath();
        ctx.moveTo(gx, toScreenY(-gridExtent));
        ctx.lineTo(gx, toScreenY(gridExtent));
        ctx.stroke();
        ctx.beginPath();
        ctx.moveTo(toScreenX(-gridExtent), gy);
        ctx.lineTo(toScreenX(gridExtent), gy);
        ctx.stroke();
    }

    for (const object of visibleObjects) {
        const [x, , z] = object.transform.position;
        const sx = toScreenX(x);
        const sy = toScreenY(z);
        const yaw = -object.transform.rotation[1];
        const scaleX = Math.max(0.25, Math.abs(object.transform.scale[0] || 1));
        const scaleZ = Math.max(0.25, Math.abs(object.transform.scale[2] || 1));
        const color = object.color || "#d6d9dd";

        ctx.save();
        ctx.translate(sx, sy);
        ctx.rotate(yaw);

        if (object.kind === "layout" && object.layout) {
            const sizePx = Math.max(8, object.layout.size * scale);
            ctx.fillStyle = "rgba(127, 139, 120, 0.28)";
            ctx.strokeStyle = "rgba(173, 187, 165, 0.5)";
            ctx.lineWidth = 1;
            ctx.fillRect(-sizePx / 2, -sizePx / 2, sizePx, sizePx);
            ctx.strokeRect(-sizePx / 2, -sizePx / 2, sizePx, sizePx);
        } else if (object.kind === "actor" || object.primitive === "character") {
            const r = Math.max(4, 0.36 * scale * Math.max(scaleX, scaleZ));
            ctx.strokeStyle = color;
            ctx.globalAlpha = 0.32;
            ctx.lineWidth = 1.5;
            ctx.beginPath();
            ctx.arc(0, 0, r * 1.25, 0, Math.PI * 2);
            ctx.stroke();

            ctx.globalAlpha = 0.95;
            ctx.fillStyle = color;
            ctx.beginPath();
            ctx.arc(0, 0, r, 0, Math.PI * 2);
            ctx.fill();

            // 朝向箭头（默认面向 -Z）
            ctx.beginPath();
            ctx.moveTo(0, -r * 1.6);
            ctx.lineTo(-r * 0.48, -r * 0.72);
            ctx.lineTo(r * 0.48, -r * 0.72);
            ctx.closePath();
            ctx.fill();
        } else if (object.primitive === "sphere" || object.primitive === "cylinder") {
            const rx = Math.max(3.5, 0.48 * scale * scaleX);
            const rz = Math.max(3.5, 0.48 * scale * scaleZ);
            ctx.fillStyle = color;
            ctx.globalAlpha = 0.88;
            ctx.beginPath();
            ctx.ellipse(0, 0, rx, rz, 0, 0, Math.PI * 2);
            ctx.fill();
        } else if (object.primitive === "plane" || object.kind === "billboard") {
            const w = Math.max(8, 1.5 * scale * scaleX);
            const h = Math.max(5, 0.9 * scale * scaleZ);
            ctx.fillStyle = color;
            ctx.globalAlpha = 0.76;
            ctx.fillRect(-w / 2, -h / 2, w, h);
        } else {
            const w = Math.max(6, 0.85 * scale * scaleX);
            const h = Math.max(6, 0.85 * scale * scaleZ);
            ctx.fillStyle = color;
            ctx.globalAlpha = 0.9;
            ctx.fillRect(-w / 2, -h / 2, w, h);
        }
        ctx.restore();
    }

    if (activeCamera) {
        const camX = toScreenX(activeCamera.transform.position[0]);
        const camY = toScreenY(activeCamera.transform.position[2]);
        const targetX = toScreenX(activeCamera.target[0]);
        const targetY = toScreenY(activeCamera.target[2]);
        ctx.save();
        ctx.strokeStyle = "rgba(125, 211, 252, 0.75)";
        ctx.lineWidth = 1.25;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.moveTo(camX, camY);
        ctx.lineTo(targetX, targetY);
        ctx.stroke();
        ctx.setLineDash([]);
        ctx.fillStyle = "#7dd3fc";
        ctx.beginPath();
        ctx.arc(camX, camY, 3.5, 0, Math.PI * 2);
        ctx.fill();
        ctx.restore();
    }
}

/**
 * 画布卡片的轻量场景缩略图：纯 2D Canvas 俯视示意，按需重绘，不占用 WebGL 上下文或 60fps 渲染循环。
 */
export const PrevisMiniViewport = memo(function PrevisMiniViewport({ scene }: { scene: PrevisScene }) {
    const { t } = useTranslation();
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const activeShot = useMemo(() => scene.shots.find((shot) => shot.id === scene.activeShotId) || scene.shots[0], [scene.shots, scene.activeShotId]);
    const visibleObjects = useMemo(() => scene.objects.filter((object) => object.visible !== false), [scene.objects]);

    useEffect(() => {
        const canvas = canvasRef.current;
        if (!canvas) return;
        drawTopDownScene(canvas, scene, visibleObjects);
        if (typeof ResizeObserver === "undefined") return;
        const observer = new ResizeObserver(() => {
            drawTopDownScene(canvas, scene, visibleObjects);
        });
        observer.observe(canvas);
        return () => observer.disconnect();
    }, [scene, visibleObjects]);

    return (
        <div className="relative h-full w-full overflow-hidden rounded-[inherit] bg-[radial-gradient(circle_at_50%_35%,#2e3949_0%,#151b25_58%,#0d1118_100%)]">
            <canvas ref={canvasRef} className="previs-mini-viewport-canvas block h-full w-full" />
            <div className="pointer-events-none absolute inset-x-3 top-3 flex items-center justify-between text-[var(--fs-label)] font-semibold uppercase tracking-[0.16em] text-white/55">
                <span>Top view</span><span>{activeShot?.name || t("canvasC.previsMini.noShot")}</span>
            </div>
            <div className="pointer-events-none absolute inset-x-3 bottom-3 flex items-center justify-between gap-2 rounded-lg border border-white/12 bg-[#0d1118cc] px-3 py-2 text-[var(--fs-label)] font-medium text-white/80 backdrop-blur-md">
                <Stat value={visibleObjects.length} label={t("canvasC.previsMini.objects")} />
                <Stat value={scene.cameras.length} label={t("canvasC.previsMini.cameras")} />
                <Stat value={`${activeShot?.duration ?? 0}s`} label={t("canvasC.previsMini.duration")} />
            </div>
        </div>
    );
});

function Stat({ value, label }: { value: number | string; label: string }) {
    return <span className="inline-flex min-w-0 items-center gap-1"><b className="text-white">{value}</b><span>{label}</span></span>;
}
