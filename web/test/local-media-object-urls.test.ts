import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { clearLocalMediaObjectUrls, localMediaSession, peekLocalMediaObjectUrl, storeLocalMediaObjectUrl } from "@/services/local-media-object-urls";

describe("local-media-object-urls version retention", () => {
    afterEach(() => {
        clearLocalMediaObjectUrls();
    });

    test("caps retained previous versions to 2 on replace and revokes older versions after grace period", async () => {
        const revoked: string[] = [];
        const revokeSpy = spyOn(URL, "revokeObjectURL").mockImplementation((url) => {
            revoked.push(String(url));
        });
        try {
            const session = localMediaSession();
            const blob = new Blob(["test"]);
            storeLocalMediaObjectUrl("image", "img-1", blob, session, { replace: true, url: "blob:v1", revokeGraceMs: 20 });
            storeLocalMediaObjectUrl("image", "img-1", blob, session, { replace: true, url: "blob:v2", revokeGraceMs: 20 });
            storeLocalMediaObjectUrl("image", "img-1", blob, session, { replace: true, url: "blob:v3", revokeGraceMs: 20 });
            // 1 current + 2 previous = 3 versions retained, nothing revoked yet.
            expect(peekLocalMediaObjectUrl("image", "img-1")).toBe("blob:v3");
            expect(revoked).toEqual([]);

            // 4th version evicts oldest (v1) after grace period while preserving v2, v3, v4.
            storeLocalMediaObjectUrl("image", "img-1", blob, session, { replace: true, url: "blob:v4", revokeGraceMs: 20 });
            expect(peekLocalMediaObjectUrl("image", "img-1")).toBe("blob:v4");
            expect(revoked).toEqual([]);

            await new Promise((resolve) => setTimeout(resolve, 40));
            expect(revoked).toEqual(["blob:v1"]);

            // Clearing session immediately revokes remaining active versions.
            clearLocalMediaObjectUrls();
            expect(revoked).toContain("blob:v2");
            expect(revoked).toContain("blob:v3");
            expect(revoked).toContain("blob:v4");
        } finally {
            revokeSpy.mockRestore();
        }
    });
});
