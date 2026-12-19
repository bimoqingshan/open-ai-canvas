import { useEffect, useRef, useState } from "react";
import { App, Button } from "antd";
import { Copy, FolderTree, Workflow, X } from "lucide-react";
import { useNavigate } from "react-router";
import { useTranslation } from "react-i18next";

import { AppModal } from "@/components/ui/product/app-modal";
import { useAuthEntry } from "@/hooks/use-auth-entry";
import { workspacePath } from "@/lib/workspace-routes";
import { publicCanvasShareToken, safeCommunityCanvasProcessUrl } from "@/pages/community/community-canvas-url";
import { getPublicCanvasShare } from "@/services/api/canvas-share";
import type { PublicCommunityWork } from "@/services/api/community";
import { ensureCanvasStoreHydrated, flushCanvasStorePersistence, useCanvasStore } from "@/stores/canvas/use-canvas-store";
import { useUserStore } from "@/stores/use-user-store";

import "./community-canvas-preview-modal.css";

type CommunityCanvasView = "canvas" | "assets";

export function CommunityCanvasPreviewModal({ work, onClose }: { work: PublicCommunityWork | null; onClose: () => void }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const { openAuth } = useAuthEntry();
    const userId = useUserStore((state) => state.user?.id);
    const navigate = useNavigate();
    const iframeRef = useRef<HTMLIFrameElement>(null);
    const [copying, setCopying] = useState(false);
    const [previewView, setPreviewView] = useState<CommunityCanvasView>("canvas");
    const copyAbortRef = useRef<AbortController | null>(null);
    const copyingRef = useRef(false);
    const mountedRef = useRef(true);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
            copyAbortRef.current?.abort();
            copyAbortRef.current = null;
        };
    }, []);

    useEffect(() => {
        setPreviewView("canvas");
        copyAbortRef.current?.abort();
        copyAbortRef.current = null;
        copyingRef.current = false;
        setCopying(false);
    }, [work?.id]);

    const closePreview = () => {
        copyAbortRef.current?.abort();
        copyAbortRef.current = null;
        copyingRef.current = false;
        setCopying(false);
        setPreviewView("canvas");
        onClose();
    };
    const sendPreviewView = (view: CommunityCanvasView) => {
        iframeRef.current?.contentWindow?.postMessage({ type: "community-canvas-view", view }, window.location.origin);
    };
    const changePreviewView = (view: CommunityCanvasView) => {
        setPreviewView(view);
        sendPreviewView(view);
    };
    const copyProject = async () => {
        if (!work?.canvasUrl || copyingRef.current) return;
        if (!userId) {
            openAuth({ preferDialog: true });
            return;
        }
        copyAbortRef.current?.abort();
        const controller = new AbortController();
        copyAbortRef.current = controller;
        copyingRef.current = true;
        setCopying(true);
        try {
            const token = publicCanvasShareToken(work.canvasUrl, window.location.origin);
            const { project } = await getPublicCanvasShare(token, { signal: controller.signal });
            if (controller.signal.aborted || !mountedRef.current) return;
            await ensureCanvasStoreHydrated();
            if (controller.signal.aborted || !mountedRef.current) return;
            const projectId = useCanvasStore.getState().importProject({ ...project, title: `${project.title || work.title}${t("create.home.copySuffix")}` });
            if (!projectId) throw new Error(t("create.home.copyCreated"));
            await flushCanvasStorePersistence().catch(() => undefined);
            if (controller.signal.aborted || !mountedRef.current) return;
            message.success(t("create.home.copiedToCanvas"));
            closePreview();
            navigate(workspacePath(`/canvas/${encodeURIComponent(projectId)}`));
        } catch (error) {
            if (controller.signal.aborted || !mountedRef.current || (error instanceof DOMException && error.name === "AbortError")) return;
            message.error(error instanceof Error ? error.message : t("create.home.copyFailed"));
        } finally {
            if (copyAbortRef.current === controller) {
                copyAbortRef.current = null;
                copyingRef.current = false;
                if (mountedRef.current) setCopying(false);
            }
        }
    };

    const previewUrl = work ? safeCommunityCanvasProcessUrl(work.canvasUrl, work.id, window.location.origin, true) || "" : "";

    return (
        <AppModal open={Boolean(work)} onCancel={closePreview} footer={null} closable={false} width="100vw" rootClassName="community-canvas-modal" flush>
            {work ? (
                <div className="community-canvas-modal__shell">
                    <div className="community-canvas-modal__bar">
                        <div>
                            <span>{t("create.home.readOnly")}</span>
                            <strong>{work.title}</strong>
                        </div>
                        {previewUrl ? (
                            <div className="community-canvas-modal__view-switch" role="group" aria-label={t("create.home.processView")}>
                                <button
                                    type="button"
                                    className={previewView === "canvas" ? "is-active" : ""}
                                    aria-label={t("create.home.canvasView")}
                                    aria-pressed={previewView === "canvas"}
                                    title={t("create.home.canvasView")}
                                    onClick={() => changePreviewView("canvas")}
                                >
                                    <Workflow aria-hidden="true" />
                                </button>
                                <button
                                    type="button"
                                    className={previewView === "assets" ? "is-active" : ""}
                                    aria-label={t("create.home.assetsView")}
                                    aria-pressed={previewView === "assets"}
                                    title={t("create.home.assetsView")}
                                    onClick={() => changePreviewView("assets")}
                                >
                                    <FolderTree aria-hidden="true" />
                                </button>
                            </div>
                        ) : null}
                        <div className="community-canvas-modal__actions">
                            {previewUrl ? (
                                <>
                                    <span>{t("create.home.createPrompt")}</span>
                                    <Button type="primary" className="community-canvas-modal__copy-button" size="small" icon={<Copy className="size-3.5" />} loading={copying} onClick={() => void copyProject()}>
                                        {t("create.home.copyProject")}
                                    </Button>
                                </>
                            ) : null}
                            <button type="button" aria-label={t("create.home.closeProcess")} onClick={closePreview}>
                                <X aria-hidden="true" />
                            </button>
                        </div>
                    </div>
                    {previewUrl ? (
                        <iframe ref={iframeRef} title={`${t("create.home.viewProcess")}: ${work.title}`} src={previewUrl} onLoad={() => sendPreviewView(previewView)} />
                    ) : (
                        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-sm text-foreground/65">
                            <p>公开画布地址无效或域名不匹配，暂无法预览制作过程。</p>
                            <Button onClick={closePreview}>{t("create.home.closeProcess")}</Button>
                        </div>
                    )}
                </div>
            ) : null}
        </AppModal>
    );
}
