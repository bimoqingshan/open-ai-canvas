import { useQuery } from "@tanstack/react-query";
import { Button } from "antd";
import { Scissors, Film } from "lucide-react";
import { cutLayout, formatClock } from "@/lib/drama/episode-cut";

export function CanvasCutNode({ storageKey, onOpen }: { storageKey?: string; onOpen?: () => void }) {
    const draft = useQuery({
        queryKey: ["canvas-cut", storageKey],
        enabled: Boolean(storageKey),
        queryFn: async () => {
            const { readCutDraft } = await import("@/services/drama-cut-media");
            const cut = await readCutDraft(storageKey!);
            return cut ? cutLayout(cut.clips).map(({ start, end }) => end - start) : [];
        },
        retry: false,
    });
    const durations = draft.data ?? [];
    return (
        <div
            className="flex size-full flex-col items-center justify-center gap-3 px-6 text-center"
            onDoubleClick={(event) => {
                event.stopPropagation();
                onOpen?.();
            }}
        >
            {durations.length > 1 ? (
                <div aria-hidden className="flex h-8 w-full gap-0.5 overflow-hidden rounded-md bg-primary/10">
                    {durations.map((ms, i) => (
                        <div key={i} className="rounded-sm bg-primary/50 even:bg-primary/30" style={{ flex: ms }} />
                    ))}
                </div>
            ) : durations.length ? (
                <Film aria-hidden className="size-7 text-primary" />
            ) : (
                <Scissors aria-hidden className="size-7 text-primary" />
            )}
            <div className="text-sm font-medium tabular-nums">{durations.length ? `${durations.length} 个片段 · ${formatClock(durations.reduce((sum, ms) => sum + ms, 0))}` : "在线剪辑"}</div>
            <div className="text-xs text-muted-foreground">{!onOpen ? "剪辑稿仅保存在创作者的浏览器中" : draft.isError ? "本机草稿读取失败" : durations.length ? "本机草稿" : "可用画布素材或本机文件，连线素材优先"}</div>
            {onOpen && (
                <Button type="primary" data-canvas-no-drag className="min-w-28" onMouseDown={(event) => event.stopPropagation()} onClick={onOpen}>
                    {durations.length ? "继续剪辑" : "打开剪辑器"}
                </Button>
            )}
        </div>
    );
}
