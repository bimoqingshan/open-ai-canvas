import { App, Button } from "antd";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { MediaPreview } from "@/components/media-preview";
import { generationMediaGroups } from "@/lib/generation-result-media";
import type { BackendGenerationResult } from "@/services/api/generation-task";
import { resourceIdFromStorageKey, resourceStorageKey } from "@/services/api/resources";
import { downloadBrowserMedia } from "@/services/browser-download";
import { resolveMediaUrl } from "@/services/file-storage";
import { resolveImageUrl } from "@/services/image-storage";

export function generationPreviewItems(result: BackendGenerationResult, taskType: string) {
    const groups = generationMediaGroups(result, taskType);
    // 纯图片任务保留原有缩略图画廊。
    if (!groups.some(({ kind }) => kind !== "image")) return [];
    return groups.flatMap(({ kind, files }) =>
        files.flatMap((file) => {
            if (!file || typeof file !== "object") return [];
            const storageKey = typeof file.storageKey === "string" && file.storageKey ? file.storageKey : typeof file.resourceId === "string" && file.resourceId ? resourceStorageKey(file.resourceId) : "";
            const url = typeof file.dataUrl === "string" && /^(https?:\/\/|blob:|\/|data:(?:image|video|audio)\/)/i.test(file.dataUrl) ? file.dataUrl : "";
            return storageKey || url ? [{ kind, storageKey, url }] : [];
        }),
    );
}

type PreviewItem = ReturnType<typeof generationPreviewItems>[number];

export function GenerationMediaPreview({ items, stageClassName }: { items: PreviewItem[]; stageClassName?: string }) {
    const { t } = useTranslation();
    const [selected, setSelected] = useState(0);
    const index = Math.min(selected, items.length - 1);
    const item = items[index];
    return (
        <div className="grid w-full min-w-0 gap-2">
            <SelectedResult key={`${index}:${item.storageKey || item.url}`} item={item} label={t("library.tasks.detail.generatedItem", { index: index + 1 })} stageClassName={stageClassName} />
            {items.length > 1 ? (
                <div role="group" aria-label={t("library.tasks.detail.generated")} className="flex flex-wrap gap-1">
                    {items.map(({ kind }, i) => (
                        <Button key={i} size="small" type={i === index ? "primary" : "default"} aria-pressed={i === index} onClick={() => setSelected(i)}>
                            {t(`library.assets.kind.${kind}`)} {i + 1}
                        </Button>
                    ))}
                </div>
            ) : null}
        </div>
    );
}

// 仅给选中项换取播放地址，不同时启动多路解码或使用播放变体下载原件。
function SelectedResult({ item, label, stageClassName }: { item: PreviewItem; label: string; stageClassName?: string }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const { kind, storageKey, url } = item;
    const [src, setSrc] = useState<string | null>(storageKey ? null : url);
    useEffect(() => {
        if (!storageKey) return;
        let active = true;
        const resolved = kind === "image" ? resolveImageUrl(storageKey, url) : resolveMediaUrl(storageKey, url, "playback");
        void resolved.then((value) => active && setSrc(value)).catch(() => active && setSrc(""));
        return () => {
            active = false;
        };
    }, [storageKey, url, kind]);
    const download = () => {
        void downloadBrowserMedia({ storageKey, url: src || url, fileName: "" }).catch(() => message.error(t("library.assets.downloadFailed")));
    };
    return (
        <>
            <div className={kind === "audio" ? undefined : stageClassName}>
                {src === null ? (
                    <span>{t("library.tasks.detail.loading")}</span>
                ) : !src ? (
                    <span>{t("library.tasks.row.previewUnavailable")}</span>
                ) : kind === "audio" ? (
                    <audio className="w-full" src={src} controls aria-label={label} onError={() => setSrc("")} />
                ) : (
                    <MediaPreview src={src} kind={kind} controls={kind === "video"} alt={label} fallbackLabel={t("library.tasks.row.previewUnavailable")} />
                )}
            </div>
            <Button size="small" className="justify-self-start" aria-label={`${t("library.tasks.detail.download")} ${label}`} onClick={download} disabled={!src && !url && !resourceIdFromStorageKey(storageKey)}>
                {t("library.tasks.detail.download")}
            </Button>
        </>
    );
}
