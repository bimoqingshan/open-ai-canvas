import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, test } from "bun:test";

import {
    canvasGraphicsPixelRatio,
    canvasImageLoaderLimits,
    effectiveCanvasImageDpr,
    isIOSWebKitEnvironment,
    isMobileCanvasEnvironment,
} from "../src/lib/canvas/canvas-device-profile";
import { canvasImagePreviewVariant } from "../src/lib/canvas/canvas-media-preview";
import { canvasImageObserverRootMargin, canvasNodeRenderBudget, canvasNodeRenderPadding } from "../src/lib/canvas/canvas-render-budget";

const readSrc = (rel: string) => readFileSync(resolve(import.meta.dir, "..", rel), "utf8");

describe("mobile canvas device profile", () => {
    test("defaults to desktop in non-browser test/SSR environment", () => {
        expect(isIOSWebKitEnvironment()).toBe(false);
        expect(isMobileCanvasEnvironment()).toBe(false);
    });

    test("detects iPhone Safari, iPhone Chrome, iPadOS, and Android mobile", () => {
        const iphoneSafari = {
            userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.2 Mobile/15E148 Safari/604.1",
            platform: "iPhone",
            maxTouchPoints: 5,
            coarsePointer: true,
            viewportWidth: 390,
        };
        const iphoneChrome = {
            userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 27_2_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/159.0.8154.57 Mobile/15E148 Safari/604.1",
            platform: "iPhone",
            maxTouchPoints: 5,
            coarsePointer: true,
            viewportWidth: 390,
        };
        const ipadOS = {
            userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
            platform: "MacIntel",
            maxTouchPoints: 5,
            coarsePointer: true,
            viewportWidth: 1024,
        };
        const androidPhone = {
            userAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Mobile Safari/537.36",
            platform: "Linux armv81",
            maxTouchPoints: 5,
            coarsePointer: true,
            viewportWidth: 412,
        };
        const desktopMac = {
            userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36",
            platform: "MacIntel",
            maxTouchPoints: 0,
            coarsePointer: false,
            viewportWidth: 1440,
        };

        expect(isIOSWebKitEnvironment(iphoneSafari)).toBe(true);
        expect(isMobileCanvasEnvironment(iphoneSafari)).toBe(true);
        expect(isIOSWebKitEnvironment(iphoneChrome)).toBe(true);
        expect(isMobileCanvasEnvironment(iphoneChrome)).toBe(true);
        expect(isIOSWebKitEnvironment(ipadOS)).toBe(true);
        expect(isMobileCanvasEnvironment(ipadOS)).toBe(true);
        expect(isIOSWebKitEnvironment(androidPhone)).toBe(false);
        expect(isMobileCanvasEnvironment(androidPhone)).toBe(true);
        expect(isIOSWebKitEnvironment(desktopMac)).toBe(false);
        expect(isMobileCanvasEnvironment(desktopMac)).toBe(false);
    });
});

describe("mobile canvas thumbnail and memory budgets", () => {
    test("keeps 720px image nodes on thumbnail at 26%..71% zoom on iPhone DPR 3", () => {
        const node720 = { width: 720, height: 404, metadata: { naturalWidth: 1456, naturalHeight: 816 } };
        const node5k = { width: 720, height: 405, metadata: { naturalWidth: 5440, naturalHeight: 3060 } };
        const mobileDpr = effectiveCanvasImageDpr(3, true);
        expect(mobileDpr).toBe(1);
        expect(effectiveCanvasImageDpr(3, false)).toBe(3);

        expect(canvasImagePreviewVariant(node720, 0.26, mobileDpr)).toBe("thumbnail");
        expect(canvasImagePreviewVariant(node720, 0.71, mobileDpr)).toBe("thumbnail");
        expect(canvasImagePreviewVariant(node720, 1.0, mobileDpr)).toBe("original");
        expect(canvasImagePreviewVariant(node5k, 1.0, mobileDpr)).toBe("thumbnail");
    });

    test("tightens render padding, node budget, observer rootMargin, Leafer pixel ratio, and loader limits on mobile", () => {
        expect(canvasNodeRenderPadding(false, true)).toBe(96);
        expect(canvasNodeRenderPadding(true, true)).toBe(160);
        expect(canvasNodeRenderPadding(false, false)).toBe(192);
        expect(canvasNodeRenderPadding(true, false)).toBe(384);

        expect(canvasNodeRenderBudget(0.1, true)).toBe(48);
        expect(canvasNodeRenderBudget(0.26, true)).toBe(64);
        expect(canvasNodeRenderBudget(1.0, true)).toBe(96);
        expect(canvasNodeRenderBudget(0.1, false)).toBe(280);
        expect(canvasNodeRenderBudget(0.26, false)).toBe(420);
        expect(canvasNodeRenderBudget(1.0, false)).toBe(720);

        expect(canvasImageObserverRootMargin(true)).toBe("120px");
        expect(canvasImageObserverRootMargin(false)).toBe("600px");

        expect(canvasGraphicsPixelRatio(3, true)).toBe(2);
        expect(canvasGraphicsPixelRatio(3, false)).toBe(3);

        expect(canvasImageLoaderLimits(true)).toEqual({
            maxActivePreparations: 2,
            maxCachedImages: 16,
            maxCachedPixels: 4_000_000,
        });
        expect(canvasImageLoaderLimits(false)).toEqual({
            maxActivePreparations: 4,
            maxCachedImages: 48,
            maxCachedPixels: 16_000_000,
        });
    });

    test("integrates mobile safeguards across canvas components and styles", () => {
        const mediaContent = readSrc("src/components/canvas/canvas-node-media-content.tsx");
        expect(mediaContent).toContain("effectiveCanvasImageDpr()");
        expect(mediaContent).toContain("canvasImageObserverRootMargin()");
        expect(mediaContent).toContain("width={0}");
        expect(mediaContent).toContain("height={0}");
        expect(mediaContent).toContain("canvas.width = 0");

        const canvasNode = readSrc("src/components/canvas/canvas-node.tsx");
        expect(canvasNode).toContain("isConnectionTarget && !disableMediaEffects && !dragOffset && !isMobileCanvasEnvironment()");
        expect(canvasNode).toContain("effectiveCanvasImageDpr()");

        const connections = readSrc("src/components/canvas/canvas-connections.tsx");
        expect(connections).toContain("if (isMobileCanvasEnvironment()) return null;");

        const leaferLayer = readSrc("src/components/canvas/canvas-leafer-graphics-layer.tsx");
        expect(leaferLayer).toContain("canvasGraphicsPixelRatio()");

        const resolvedRefs = readSrc("src/components/canvas/use-resolved-canvas-resource-references.ts");
        expect(resolvedRefs).toContain('"thumbnail"');
        expect(resolvedRefs).toContain("isRawResourceFileUrl");

        const promptRefs = readSrc("src/components/canvas/canvas-node-prompt-references.tsx");
        expect(promptRefs).toContain('loading="lazy" decoding="async"');

        const editorCss = readSrc("src/styles/features/canvas-editor.css");
        expect(editorCss).toContain("@media (hover: none), (pointer: coarse)");
    });
});
