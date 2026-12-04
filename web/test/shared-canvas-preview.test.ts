import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { describe, expect, test } from "bun:test";

const sharedCanvasSource = readFileSync(resolve(import.meta.dir, "../src/pages/canvas/shared.tsx"), "utf8");
const canvasAssetViewSource = readFileSync(resolve(import.meta.dir, "../src/components/canvas/canvas-asset-view.tsx"), "utf8");
const videoMediaSource = readFileSync(resolve(import.meta.dir, "../src/components/canvas/canvas-node-media-content.tsx"), "utf8");

describe("embedded shared canvas preview", () => {
    test("hides the standalone share header and node toolbar", () => {
        expect(sharedCanvasSource).toContain('const embed = searchParams.get("embed") === "1";');
        expect(sharedCanvasSource).toContain("{!embed ? (");
        expect(sharedCanvasSource).toContain("node={!embed && !dragRef.current ? toolbarNode : null}");
    });

    test("handles the parent frame view-switch messages", () => {
        expect(sharedCanvasSource).toContain('window.addEventListener("message"');
        expect(sharedCanvasSource).toContain("event.source !== window.parent");
        expect(sharedCanvasSource).toContain('event.data.type !== "community-canvas-view"');
        expect(sharedCanvasSource).toContain("setCanvasView(event.data.view)");
    });

    test("uses viewport-bounded rendering with overview node detail", () => {
        expect(sharedCanvasSource).toContain("selectCanvasVisibleNodes({");
        expect(sharedCanvasSource).toContain("useCanvasProgressiveNodeMount(candidateNodes, immediateRenderNodeIds, renderBounds.view)");
        expect(sharedCanvasSource).toContain("canvasNodeRenderBudget(viewport.k)");
        expect(sharedCanvasSource).toContain("resolveCanvasNodeLOD(");
        expect(sharedCanvasSource).toContain('renderLOD={nodeRenderLODById.get(node.id) || "full"}');
    });

    test("opens the existing asset view in read-only mode", () => {
        expect(sharedCanvasSource).toContain("<CanvasAssetView");
        expect(sharedCanvasSource).toContain("readOnly");
        expect(sharedCanvasSource).toContain("onLocate={locateSharedAsset}");
        expect(canvasAssetViewSource).toContain("readOnly?: boolean");
    });

    test("captures local video posters without writing into a visitor account and connects playback", () => {
        expect(sharedCanvasSource).toContain("onMediaPlayRequest={(nodeId) => setActiveVideoNodeId(nodeId)}");
        expect(sharedCanvasSource).toContain("mediaActive={activeVideoNodeId === node.id}");
        expect(videoMediaSource).toContain("hydrateCanvasVideoPreview(node, controller.signal, { persist: persistVideoPreview })");
        expect(sharedCanvasSource).toContain("persistVideoPreview: false");
    });
});
