import { App } from "antd";
import { Heart } from "lucide-react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { useAuthEntry } from "@/hooks/use-auth-entry";
import { getCommunityWorkLike, myCommunityActivityKey, setCommunityWorkLike } from "@/services/api/community";
import { useUserStore } from "@/stores/use-user-store";

export function CommunityWorkLikeButton({ workId }: { workId: string }) {
    const { message } = App.useApp();
    const { t } = useTranslation();
    const { openAuth } = useAuthEntry();
    const userId = useUserStore((state) => state.user?.id);
    const queryClient = useQueryClient();
    const queryKey = ["community-work-like", userId, workId] as const;
    const query = useQuery({
        queryKey,
        queryFn: ({ signal }) => getCommunityWorkLike(workId, Boolean(userId), signal),
        staleTime: 0,
        refetchOnWindowFocus: true,
    });
    const mutation = useMutation({
        mutationFn: (liked: boolean) => setCommunityWorkLike(workId, liked),
        onMutate: () => queryClient.cancelQueries({ queryKey, exact: true }),
        onSuccess: (state) => {
            queryClient.setQueryData(queryKey, state);
            void queryClient.invalidateQueries({ queryKey: myCommunityActivityKey(userId, "liked") });
        },
        onError: (error) => {
            if (error instanceof DOMException && error.name === "AbortError") return;
            message.error(error.message || t("errors.requestFailed"));
            void queryClient.invalidateQueries({ queryKey, exact: true });
        },
    });
    const state = query.data;
    const liked = state?.liked ?? false;
    const action = t(liked ? "create.home.unlike" : "create.home.like");
    const label = query.isError && !state ? t("create.home.likeRetry") : state ? `${action} · ${state.likeCount.toLocaleString()}` : action;

    return (
        <button
            type="button"
            className={`community-detail__toolbar-icon community-detail__like${liked ? " is-active" : ""}`}
            aria-label={label}
            aria-pressed={state ? liked : undefined}
            title={label}
            disabled={query.isPending || mutation.isPending}
            aria-busy={query.isPending || mutation.isPending}
            onClick={() => {
                if (!state) void query.refetch();
                else if (!userId) openAuth({ next: `/linghua/community/${encodeURIComponent(workId)}` });
                else mutation.mutate(!liked);
            }}
        >
            <Heart aria-hidden="true" />
            <span aria-hidden="true">{state ? state.likeCount.toLocaleString() : query.isError ? "—" : "…"}</span>
        </button>
    );
}
