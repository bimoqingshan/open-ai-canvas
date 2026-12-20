import { useEffect, useMemo, useRef } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { isTerminalPollError } from "@/lib/poll-backoff";
import { listDramaCast, type DramaCast, type DramaSummary } from "@/services/api/drama";
import { dramaKeys } from "./drama-query-keys";

const EMPTY_CAST: DramaCast[] = [];

export function dramaIsWorking(summary?: DramaSummary) {
    if (!summary) return false;
    const activeJobs = (summary.jobCounts.running || 0) + (summary.jobCounts.queued || 0);
    return (summary.jobCounts.running || 0) > 0 || (summary.production.status === "running" && (activeJobs > 0 || summary.production.nextAction?.action !== "edit_final"));
}

export function useDramaCast(projectId: string, summary?: DramaSummary) {
    const client = useQueryClient();
    const active = dramaIsWorking(summary);
    const query = useQuery({
        queryKey: dramaKeys.cast(projectId),
        queryFn: ({ signal }) => listDramaCast(projectId, signal),
        enabled: Boolean(projectId),
        refetchInterval: ({ state: { error } }) => (isTerminalPollError(error) ? false : active ? 12_000 : false),
        refetchIntervalInBackground: false,
    });
    const previous = useRef<{ projectId: string; active: boolean; castSignature?: string } | null>(null);
    const data = query.data;
    const casts = data?.cast;
    const castSignature = useMemo(() => (casts ? JSON.stringify(casts) : undefined), [casts]);
    useEffect(() => {
        const prior = previous.current;
        previous.current = { projectId, active, castSignature };
        if (!projectId || prior?.projectId !== projectId) return;
        if (prior.active && !active) void client.invalidateQueries({ queryKey: dramaKeys.cast(projectId), exact: true }, { cancelRefetch: false });
        if (!prior.castSignature || !castSignature || prior.castSignature === castSignature) return;
        void client.invalidateQueries({ queryKey: dramaKeys.episodes(projectId) }, { cancelRefetch: false });
        void client.invalidateQueries({ queryKey: ["drama", projectId, "cast-impact"] });
        void client.invalidateQueries({ queryKey: ["drama", projectId, "takes", "cast"] });
        void client.invalidateQueries({ queryKey: ["project-asset-picker", projectId] });
    }, [active, castSignature, client, projectId]);
    const cast = casts ?? EMPTY_CAST;
    const byId = useMemo(() => new Map(cast.map((item) => [item.id, item] as const)), [cast]);
    return {
        data,
        cast,
        byId,
        get isLoading() {
            return query.isLoading;
        },
        get isPending() {
            return query.isPending;
        },
        get isFetching() {
            return query.isFetching;
        },
        get isError() {
            return query.isError;
        },
        refetch: query.refetch,
    };
}
