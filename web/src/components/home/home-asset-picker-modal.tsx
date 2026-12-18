import { useMemo } from "react";
import { useTranslation } from "react-i18next";

import { AssetLibraryPickerModal, type AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { useExternalAssetSources } from "@/hooks/use-external-asset-sources";
import type { CreationMode } from "@/pages/create/creation-assets";
import { creationLibraryDisabledReason } from "@/pages/create/creation-library";

type PickerVideoLimits = Parameters<typeof creationLibraryDisabledReason>[2];

export interface HomeAssetPickerModalProps {
    open: boolean;
    mode: CreationMode;
    pickerVideoLimits: PickerVideoLimits;
    localItems: AssetLibraryPickerItem[];
    categoryLabels: Record<string, string>;
    initialSelectedIds: string[];
    uploadAccept: string;
    uploadDescription: string;
    onUploadLocal: (files: FileList) => Promise<string[]>;
    onClose: () => void;
    onConfirm: (ids: string[], items: AssetLibraryPickerItem[]) => void;
}

export default function HomeAssetPickerModal({ open, mode, pickerVideoLimits, localItems, categoryLabels, initialSelectedIds, uploadAccept, uploadDescription, onUploadLocal, onClose, onConfirm }: HomeAssetPickerModalProps) {
    const { t } = useTranslation();
    const externalAssets = useExternalAssetSources(open);
    const externalItems = useMemo<AssetLibraryPickerItem[]>(
        () =>
            externalAssets.items.map((item) => ({
                ...item,
                disabledReason: creationLibraryDisabledReason(mode, item.external?.item.kind, pickerVideoLimits),
            })),
        [externalAssets.items, mode, pickerVideoLimits],
    );
    const items = useMemo<AssetLibraryPickerItem[]>(() => [...localItems, ...externalItems], [externalItems, localItems]);

    return (
        <AssetLibraryPickerModal
            remoteLibrary
            acceptRemoteItems
            remoteItemDisabledReason={(asset) => creationLibraryDisabledReason(mode, asset.kind, pickerVideoLimits)}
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
