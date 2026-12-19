import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { App } from "antd";
import { LoaderCircle, Upload } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";

import { useAuthEntry } from "@/hooks/use-auth-entry";
import { listRemoteCanvasProjectsPage, type CanvasLibrarySummary } from "@/services/api/user-data";
import { useUserStore } from "@/stores/use-user-store";

const CanvasCommunityPublishModal = lazy(() => import("@/components/canvas/canvas-community-publish-modal").then((module) => ({ default: module.CanvasCommunityPublishModal })));

export function CommunityPublishButton({ className }: { className: string }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const navigate = useNavigate();
    const queryClient = useQueryClient();
    const { openAuth } = useAuthEntry();
    const [searchParams] = useSearchParams();
    const userId = useUserStore((state) => state.user?.id);
    const [publishProjects, setPublishProjects] = useState<CanvasLibrarySummary[]>([]);
    const [publishResolving, setPublishResolving] = useState(false);
    const publishResolvingRef = useRef(false);
    const mountedRef = useRef(true);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    const recentCanvasQueryOptions = userId
        ? {
              queryKey: ["canvas-library", userId, "community-publish"] as const,
              queryFn: ({ signal }: { signal: AbortSignal }) => listRemoteCanvasProjectsPage({ page: 1, pageSize: 40, sort: "updated", signal }),
              staleTime: 30_000,
          }
        : null;

    const prefetchRecentCanvases = () => {
        if (!recentCanvasQueryOptions) return;
        void queryClient.prefetchQuery(recentCanvasQueryOptions);
    };

    const openPublishModal = async () => {
        if (!userId || !recentCanvasQueryOptions) {
            openAuth();
            return;
        }
        if (publishResolvingRef.current) return;
        publishResolvingRef.current = true;
        setPublishResolving(true);
        try {
            const data = await queryClient.fetchQuery(recentCanvasQueryOptions);
            if (!mountedRef.current) return;
            const projects = data?.projects || [];
            if (!projects.length) {
                message.info(t("create.home.createCanvasFirst"));
                navigate("/canvas");
                return;
            }
            setPublishProjects(projects);
        } catch (error) {
            if (!mountedRef.current) return;
            message.error(error instanceof Error ? error.message : t("create.home.recentCanvasError"));
        } finally {
            publishResolvingRef.current = false;
            if (mountedRef.current) setPublishResolving(false);
        }
    };

    return (
        <>
            <button type="button" className={className} onPointerEnter={prefetchRecentCanvases} onFocus={prefetchRecentCanvases} onClick={() => void openPublishModal()} disabled={publishResolving} aria-busy={publishResolving}>
                {publishResolving ? <LoaderCircle className="animate-spin" aria-hidden="true" /> : <Upload aria-hidden="true" />}
                <span>{publishResolving ? t("create.home.preparing") : t("create.home.publishWork")}</span>
            </button>
            {publishProjects.length ? (
                <Suspense fallback={null}>
                    <CanvasCommunityPublishModal
                        projectOptions={publishProjects}
                        teamId={searchParams.get("teamId") || undefined}
                        projectTitle={publishProjects[0].title || t("create.home.unnamedCanvas")}
                        open
                        onClose={() => setPublishProjects([])}
                        beforeSubmit={async () => true}
                    />
                </Suspense>
            ) : null}
        </>
    );
}
