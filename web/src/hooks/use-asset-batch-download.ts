import { App } from "antd";
import { useLayoutEffect, useRef, useState } from "react";
import { deduplicateDownloadFileNames, formatAssetBatchDownloadNotice } from "@/lib/asset-media-download";
import { captureUserSession } from "@/lib/user-scope";
import { downloadBrowserMediaBatch, type BrowserMediaDownload } from "@/services/browser-download";
import { useUserStore } from "@/stores/use-user-store";

type Downloads = (BrowserMediaDownload | null)[];

export function useAssetBatchDownload(source: string, projectId?: string) {
    const { message } = App.useApp();
    const userId = useUserStore((state) => state.user?.id);
    const [downloading, setDownloading] = useState(false);
    const batch = useRef(0);
    useLayoutEffect(() => {
        setDownloading(false);
        return () => {
            batch.current++;
        };
    }, [source, projectId, userId]);

    const download = async (load: () => Downloads | Promise<Downloads>) => {
        if (downloading) return;
        const id = ++batch.current;
        setDownloading(true);
        try {
            const { signal } = captureUserSession();
            const isCurrent = () => id === batch.current && !signal.aborted;
            const entries = await load();
            if (!isCurrent()) return;
            const items = entries.filter((item) => item !== null);
            if (!items.length) {
                message.warning("所选素材没有可下载的媒体文件");
                return;
            }
            const result = await downloadBrowserMediaBatch(deduplicateDownloadFileNames(items), isCurrent);
            if (result.cancelled || !isCurrent()) return;
            const notice = formatAssetBatchDownloadNotice({ ...result, skipped: entries.length - items.length });
            message[notice.level](notice.text);
        } catch (error) {
            if (id === batch.current) message.error(error instanceof Error ? error.message : "素材下载失败");
        } finally {
            if (id === batch.current) setDownloading(false);
        }
    };
    return { downloading, download };
}
