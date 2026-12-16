import { expect, spyOn, test } from "bun:test";

import { http } from "@/services/api/request";
import { clearResourceAccessCache, getResourceBlob } from "@/services/api/resources";

test("整段视频绕过播放分段缓存，图片仍使用浏览器缓存", async () => {
    const access = spyOn(http, "post")
        .mockResolvedValueOnce({ items: [{ access: { url: "https://media.example.test/clip.mp4?v=1", delivery: "origin" } }] })
        .mockResolvedValueOnce({ items: [{ access: { url: "https://media.example.test/poster.jpg?v=1", delivery: "origin" } }] });
    const request = spyOn(globalThis, "fetch").mockImplementation(async () => new Response("content"));
    try {
        await getResourceBlob("resource:frame-video");
        await getResourceBlob("resource:frame-poster");
        expect(request.mock.calls[0][1]).toMatchObject({ credentials: "omit", mode: "cors", cache: "no-store" });
        expect(request.mock.calls[1][1]).toMatchObject({ credentials: "omit", mode: "cors", cache: "default" });
    } finally {
        request.mockRestore();
        access.mockRestore();
        clearResourceAccessCache();
    }
});
