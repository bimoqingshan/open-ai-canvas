import { useMemo } from "react";
import { useTranslation } from "react-i18next";

import { AssetLibraryPickerModal, type AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { useExternalAssetSources } from "@/hooks/use-external-asset-sources";
import { ASSET_CATEGORY_LABELS, normalizeAssetCategory } from "@/lib/asset-category";
import { assetPickerItemsToInsertPayloads, assetPickerSelectionToInsertPayloads, externalAssetToInsertPayload, officialAssetToInsertPayload, type InsertAssetPayload } from "@/lib/canvas/asset-insert-payloads";
import { useAssetStore, type Asset } from "@/stores/use-asset-store";

export { assetPickerItemsToInsertPayloads, assetPickerSelectionToInsertPayloads, externalAssetToInsertPayload, officialAssetToInsertPayload, type InsertAssetPayload };

type InsertableAsset = Extract<Asset, { kind: "text" | "image" | "video" | "audio" }>;

type Props = {
    open: boolean;
    multiple?: boolean;
    onInsert: (payloads: InsertAssetPayload[]) => Promise<void> | void;
    onClose: () => void;
};

export function AssetPickerModal({ open, multiple = true, onInsert, onClose }: Props) {
    const { t } = useTranslation();
    const assets = useAssetStore((state) => state.assets);
    const externalAssetSources = useExternalAssetSources(open);
    const insertableAssets = useMemo(() => assets.filter((asset): asset is InsertableAsset => asset.kind === "text" || asset.kind === "image" || asset.kind === "video" || asset.kind === "audio"), [assets]);
    const items = useMemo<AssetLibraryPickerItem[]>(
        () => [
            ...insertableAssets.map((asset) => ({
                id: asset.id,
                title: asset.title,
                category: normalizeAssetCategory(asset.category),
                archived: asset.status === "archived",
                kindLabel: t(asset.kind === "image" ? "canvasA.media.image" : asset.kind === "video" ? "canvasA.media.video" : asset.kind === "audio" ? "canvasA.media.audio" : "canvasA.media.text"),
                mediaKind: asset.kind,
                asset,
                searchText: (asset.tags || []).join(" "),
            })),
            ...externalAssetSources.items,
        ],
        [externalAssetSources.items, insertableAssets, t],
    );

    const categoryLabels: Record<string, string> = { all: t("canvasA.assetPicker.allAssets"), ...ASSET_CATEGORY_LABELS, archived: t("canvasA.assetPicker.trash") };

    return (
        <AssetLibraryPickerModal
            remoteLibrary
            allowCharacters
            allowOfficial
            acceptRemoteItems
            open={open}
            mediaKinds={["image", "video", "audio", "text"]}
            items={items}
            categoryLabels={{ ...categoryLabels, ...externalAssetSources.categoryLabels }}
            folders={externalAssetSources.folders}
            footerNote={externalAssetSources.error || undefined}
            multiple={multiple}
            confirmLabel={(count) => (count ? t("canvasA.assetPicker.insertSelectedCount", { count }) : t("canvasA.assetPicker.insertSelected"))}
            emptyDescription={t("canvasA.assetPicker.emptyDescription")}
            onClose={onClose}
            onConfirm={async (ids, pickedItems) => {
                await onInsert(await assetPickerSelectionToInsertPayloads(ids, pickedItems || items));
                onClose();
            }}
        />
    );
}
