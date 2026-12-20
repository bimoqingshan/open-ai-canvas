import { describe, expect, test } from "bun:test";

import { buildPrevisPropParts, previsPropMaterial, releasePrevisPropMaterial, releasePrevisPropParts, retainPrevisPropMaterial, retainPrevisPropParts } from "@/lib/canvas/previs/previs-prop-geometry";

describe("previs prop geometry/material ref-counted LRU", () => {
    test("does not dispose retained parts when cache exceeds limit and disposes after release", () => {
        const pinned = buildPrevisPropParts("bench", 0, { w: 1.01 });
        retainPrevisPropParts(pinned);
        let disposedCount = 0;
        const originalDispose = pinned[0].geometry.dispose.bind(pinned[0].geometry);
        pinned[0].geometry.dispose = () => {
            disposedCount += 1;
            originalDispose();
        };

        const extras: ReturnType<typeof buildPrevisPropParts>[] = [];
        for (let i = 0; i < 420; i += 1) {
            extras.push(buildPrevisPropParts("bench", 0, { w: 2 + i * 0.01 }));
        }
        expect(disposedCount).toBe(0);

        // Releasing lets the very next insertion evict the oldest (now unreferenced) entry.
        releasePrevisPropParts(pinned);
        buildPrevisPropParts("bench", 0, { w: 99 });
        expect(disposedCount).toBe(1);
    });

    test("does not dispose retained material when cache exceeds limit", () => {
        const pinned = previsPropMaterial("accent", "#010203", false);
        retainPrevisPropMaterial(pinned);
        let disposedCount = 0;
        const originalDispose = pinned.dispose.bind(pinned);
        pinned.dispose = () => {
            disposedCount += 1;
            originalDispose();
        };

        for (let i = 0; i < 280; i += 1) {
            const hex = `#${i.toString(16).padStart(6, "0")}`;
            previsPropMaterial("accent", hex, false);
        }
        expect(disposedCount).toBe(0);

        releasePrevisPropMaterial(pinned);
        previsPropMaterial("accent", "#fedcba", false);
        expect(disposedCount).toBe(1);
    });
});
