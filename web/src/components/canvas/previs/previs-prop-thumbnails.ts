import { useEffect, useState } from "react";
import { ACESFilmicToneMapping, Color, DirectionalLight, HemisphereLight, Mesh, PerspectiveCamera, Scene, SRGBColorSpace, Vector3, WebGLRenderer } from "three";

import { PREVIS_PROP_CATALOG } from "@/lib/canvas/previs/previs-prop-catalog";
import { buildPrevisPropParts, defaultPrevisPropColor, previsPropMaterial, previsPropPartsBounds, releasePrevisPropMaterial, releasePrevisPropParts, retainPrevisPropMaterial, retainPrevisPropParts } from "@/lib/canvas/previs/previs-prop-geometry";
import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";

/**
 * 道具库缩略图：首次打开添加弹窗时用一个临时 WebGL 上下文把全部道具渲染成 PNG，
 * 结果在会话内缓存，渲染完立即释放上下文，不长期多占一个 GPU 上下文。
 */
let cachedThumbnails: Map<string, string> | null = null;
let pending: Promise<Map<string, string>> | null = null;

export function clearPrevisPropThumbnailCache() {
    cachedThumbnails = null;
    pending = null;
}

registerSessionCacheCleaner(clearPrevisPropThumbnailCache);

const THUMBNAIL_BATCH_SIZE = 2;

async function renderThumbnails(): Promise<Map<string, string>> {
    const result = new Map<string, string>();
    const canvas = document.createElement("canvas");
    const renderer = new WebGLRenderer({ canvas, antialias: true, alpha: true, preserveDrawingBuffer: true });
    try {
        renderer.setPixelRatio(1);
        renderer.setSize(176, 132, false);
        renderer.outputColorSpace = SRGBColorSpace;
        renderer.toneMapping = ACESFilmicToneMapping;
        renderer.setClearColor(new Color("#000000"), 0);
        const scene = new Scene();
        scene.add(new HemisphereLight("#ffffff", "#8a939c", 1.6));
        const sun = new DirectionalLight("#fff4e2", 2.4);
        sun.position.set(4, 8, 5);
        scene.add(sun);
        const camera = new PerspectiveCamera(28, 176 / 132, 0.05, 5000);
        const centerVec = new Vector3();
        const sizeVec = new Vector3();
        const direction = new Vector3(1, 0.75, 1.25).normalize();
        const offsetVec = new Vector3();
        for (let index = 0; index < PREVIS_PROP_CATALOG.length; index += 1) {
            const prop = PREVIS_PROP_CATALOG[index];
            const parts = buildPrevisPropParts(prop.id, 0);
            const materials = parts.map((part) => previsPropMaterial(part.key, defaultPrevisPropColor(prop.id)));
            retainPrevisPropParts(parts);
            materials.forEach(retainPrevisPropMaterial);
            const meshes = parts.map((part, partIndex) => new Mesh(part.geometry, materials[partIndex]));
            try {
                meshes.forEach((mesh) => scene.add(mesh));
                const bounds = previsPropPartsBounds(parts);
                bounds.min.y = Math.max(bounds.min.y, 0);
                const center = bounds.getCenter(centerVec);
                const radius = Math.max(0.3, bounds.getSize(sizeVec).length() / 2);
                offsetVec.copy(direction).multiplyScalar((radius / Math.sin((camera.fov * Math.PI) / 360)) * 0.92);
                camera.position.copy(center).add(offsetVec);
                camera.lookAt(center);
                renderer.render(scene, camera);
                result.set(prop.id, canvas.toDataURL("image/png"));
            } finally {
                meshes.forEach((mesh) => scene.remove(mesh));
                materials.forEach(releasePrevisPropMaterial);
                releasePrevisPropParts(parts);
            }
            // 分片让出主线程，避免 20 个道具一次性同步渲染卡住弹窗首帧交互。
            if ((index + 1) % THUMBNAIL_BATCH_SIZE === 0 && index + 1 < PREVIS_PROP_CATALOG.length) {
                await new Promise<void>((resolve) => {
                    window.setTimeout(resolve, 0);
                });
            }
        }
    } finally {
        renderer.dispose();
        renderer.forceContextLoss();
    }
    return result;
}

export function usePrevisPropThumbnails(enabled: boolean) {
    const [value, setValue] = useState<Map<string, string> | null>(() => (enabled ? cachedThumbnails : null));
    useEffect(() => {
        if (!enabled) {
            setValue(null);
            return;
        }
        if (cachedThumbnails) {
            setValue(cachedThumbnails);
            return;
        }
        let alive = true;
        pending ??= new Promise((resolve, reject) => {
            // 让弹窗先完成首帧，再分片异步渲染。
            window.setTimeout(() => {
                renderThumbnails().then(
                    (map) => {
                        cachedThumbnails = map;
                        resolve(map);
                    },
                    (error) => {
                        pending = null;
                        reject(error);
                    },
                );
            }, 60);
        });
        pending.then(
            (map) => alive && setValue(map),
            () => undefined,
        );
        return () => {
            alive = false;
        };
    }, [enabled]);
    return value;
}
