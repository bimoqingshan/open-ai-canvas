import { expect, test } from "bun:test";
import { readZip } from "@/lib/zip";
import { buildAssetPackage } from "@/pages/assets/asset-transfer";
import type { ImageAsset } from "@/stores/use-asset-store";

const image: ImageAsset = {
    id: "image-a",
    kind: "image",
    title: "参考图.png",
    coverUrl: "",
    tags: [],
    createdAt: "",
    updatedAt: "",
    data: {
        dataUrl: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jf2kAAAAASUVORK5CYII=",
        mimeType: "image/png",
        width: 1,
        height: 1,
        bytes: 68,
    },
};

test("资产包会打包只有 URL 的文件，按标题和格式命名并保留同名文件", async () => {
    const assets: ImageAsset[] = [image, { ...image, id: "image-b" }];
    const archive = await readZip(await buildAssetPackage(assets));
    const manifest = JSON.parse(await archive.get("assets.json")!.text());
    expect(manifest.files.map(({ path }: { path: string }) => path)).toEqual(["files/参考图.png", "files/参考图 (2).png"]);
    const original = await (await fetch(image.data.dataUrl)).bytes();
    for (const [index, entry] of manifest.files.entries()) {
        expect(manifest.assets[index].data.storageKey).toBe(entry.storageKey);
        expect(entry.mimeType).toBe("image/png");
        expect(await archive.get(entry.path)!.bytes()).toEqual(original);
    }
    expect(image.data.storageKey).toBeUndefined();
});

test("缺少素材字节时导出失败", async () => {
    await expect(buildAssetPackage([{ ...image, data: { ...image.data, dataUrl: "" } }])).rejects.toThrow("参考图.png");
});
