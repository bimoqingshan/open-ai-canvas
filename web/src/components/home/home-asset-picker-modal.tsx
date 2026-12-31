import { useMemo } from "react";
import { useTranslation } from "react-i18next";

import { AssetLibraryPickerModal, type AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { useExternalAssetSources } from "@/hooks/use-external-asset-sources";
import { creationLibraryDisabledReason, type CreationPickerMode } from "@/pages/create/creation-library";

export interface HomeAssetPickerModalProps {
    open: boolean;
    mode: CreationPickerMode;
    localItems: AssetLibraryPickerItem[];
    categoryLabels: Record<string, string>;
    initialSelectedIds: string[];
    singleImage?: boolean;
    uploadAccept: string;
    uploadDescription: string;
    onUploadLocal: (files: FileList) => Promise<string[]>;
    onClose: () => void;
    onConfirm: (ids: string[], items: AssetLibraryPickerItem[]) => void;
}

export default function HomeAssetPickerModal({ open, mode, localItems, categoryLabels, initialSelectedIds, singleImage, uploadAccept, uploadDescription, onUploadLocal, onClose, onConfirm }: HomeAssetPickerModalProps) {
    const { t } = useTranslation();
    const externalAssets = useExternalAssetSources(open);
    const externalItems = useMemo<AssetLibraryPickerItem[]>(
        () =>
            externalAssets.items.map((item) => ({
                ...item,
                disabledReason: item.disabledReason || creationLibraryDisabledReason(mode, item.external?.item.kind),
            })),
        [externalAssets.items, mode],
    );
    const items = useMemo<AssetLibraryPickerItem[]>(() => [...localItems, ...externalItems], [externalItems, localItems]);

    return (
        <AssetLibraryPickerModal
            remoteLibrary
            remoteKind={singleImage ? "image" : undefined}
            multiple={!singleImage}
            acceptRemoteItems
            remoteItemDisabledReason={(asset) => creationLibraryDisabledReason(mode, asset.kind)}
            open={open}
            items={items}
            categoryLabels={{ ...categoryLabels, ...externalAssets.categoryLabels }}
            folders={externalAssets.folders}
            initialSelectedIds={initialSelectedIds}
            upload={{
                accept: uploadAccept,
                description: uploadDescription,
                onUpload: onUploadLocal,
                external: {
                    accept: "image/*",
                    description: t("create.composer.uploadEagleHint"),
                    onUpload: (files, folderId) => externalAssets.uploadExternalFiles(files, folderId),
                },
            }}
            onClose={onClose}
            onConfirm={(ids, pickedItems) => onConfirm(ids, pickedItems ?? items)}
        />
    );
}
