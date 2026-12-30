import { Bot, Command, Home, Image as ImageIcon, Search, ShoppingBag, Video, X } from "lucide-react";
import { useQueries } from "@tanstack/react-query";
import { useGlobalAgentStore } from "@/stores/use-global-agent-store";
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ComponentType, type KeyboardEvent } from "react";
import { useLocation, useNavigate } from "react-router";

import { navigationTools } from "@/constant/navigation-tools";
import { Kbd } from "@/components/ui/base/kbd";
import { AppModal } from "@/components/ui/product/app-modal";
import { cn } from "@/lib/utils";
import { openWorkspaceWallet } from "@/lib/workspace-wallet";
import { useUserStore } from "@/stores/use-user-store";
import { useSkillLibraryAccess } from "@/lib/skill-access";
import { useTranslation } from "react-i18next";
import { teamIdFromPath } from "@/lib/team-query-keys";
import { listWorkbenchDirectory, type WorkbenchKind } from "@/services/api/workbench";
import { trackSiteTrafficAction } from "@/services/site-traffic";

// 内置场景可以改名。别名仅用于匹配，跳转以当前账号可见的目录为准。
const workbenchAliases = new Map([
    ["14a4559e-6d12-5f0a-a445-80266fd13587", "换装"],
    ["0361faa9-520d-5105-80bd-f029a6d2755e", "换背景"],
    ["b4f3ffae-7978-5b3b-a2d8-f13740ad2217", "角色设定"],
    ["e542f1a6-ca81-5293-be0c-0fbcae8dc21a", "分镜九宫格"],
    ["e1f294a0-7092-513f-a605-d6a26987f530", "商品展示"],
    ["9ee6fd62-7c75-5b07-8a0f-3b562b79bc9b", "穿搭展示"],
    ["634f8b83-e169-538f-a431-7fc0a019fd3e", "场景空镜"],
    ["97abc156-6508-50c0-a03f-1a0db92c601a", "角色短剧"],
]);

type PaletteEntry = {
    id: string;
    title: string;
    hint?: string;
    icon: ComponentType<{ className?: string; strokeWidth?: number }>;
    to?: string;
    run?: () => void;
};

/** 顶栏搜索 / ⌘K 命令面板：按功能开关过滤当前可用页面入口。 */
export function WorkspaceCommandPalette({ open, onClose }: { open: boolean; onClose: () => void }) {
    const navigate = useNavigate();
    const { pathname, search } = useLocation();
    const userId = useUserStore((state) => (state.hydrated ? state.user?.id : undefined));
    const features = useUserStore((state) => state.features);
    const canUseSkills = useSkillLibraryAccess();
    const [query, setQuery] = useState("");
    const [highlight, setHighlight] = useState(0);
    const [trigger] = useState(() => document.activeElement);
    const inputRef = useRef<HTMLInputElement>(null);
    const listId = useId();
    const listRef = useRef<HTMLUListElement>(null);
    const { t, i18n } = useTranslation();
    const keyword = query.trim().toLocaleLowerCase();
    const shortcut = /Mac|iPhone|iPad|iPod/u.test(navigator.platform || navigator.userAgent) ? "⌘K" : "Ctrl K";
    const personalWorkspace = open && userId && !teamIdFromPath(pathname);
    const workbenches: Array<{ kind: WorkbenchKind; title: string; icon: typeof Video; keywords: string }> = [];
    if (personalWorkspace) {
        if (features.imageWorkbenchEnabled) workbenches.push({ kind: "image", title: t("create.workbenchSearch.image"), icon: ImageIcon, keywords: t("nav.sidebar.toolboxImage") });
        if (features.videoWorkbenchEnabled) workbenches.push({ kind: "video", title: t("create.workbenchSearch.video"), icon: Video, keywords: t("nav.sidebar.toolboxVideo") });
    }
    const directories = useQueries({
        queries: workbenches.map(({ kind }) => ({
            queryKey: ["palette-workbench", userId, kind],
            queryFn: ({ signal }: { signal: AbortSignal }) => listWorkbenchDirectory(kind, signal),
            enabled: Boolean(keyword),
            staleTime: Infinity,
            gcTime: 0,
            retry: false,
        })),
    });
    const entries = useMemo<PaletteEntry[]>(() => {
        const toolEntry = (slug: string, to?: string): PaletteEntry => {
            const tool = navigationTools.find((item) => item.slug === slug);
            return { id: slug, title: tool ? t(tool.labelKey) : slug, icon: tool?.icon ?? Home, to };
        };
        return [
            { id: "home", title: t("shell.palette.home"), icon: Home, to: "/" },
            ...(features.shortDramaEnabled ? [toolEntry("projects", "/projects")] : []),
            toolEntry("canvas", "/canvas"),
            ...(features.taskCenterEnabled ? [toolEntry("tasks", "/tasks")] : []),
            ...(features.assetsEnabled ? [toolEntry("assets", "/assets")] : []),
            ...(canUseSkills ? [toolEntry("skills", "/skills")] : []),
            ...(features.creditsEnabled ? [{ ...toolEntry("wallet"), run: () => openWorkspaceWallet() }] : []),
            toolEntry("settings", "/settings"),
            // 与 ⌘/Ctrl+J 相同：打开平台 Agent 面板。
            { id: "agent", title: t("shell.palette.agent"), icon: Bot, run: () => useGlobalAgentStore.getState().openAgent() },
        ];
    }, [features, t, i18n.language, canUseSkills]);

    const filtered = entries.filter((entry) => entry.title.toLocaleLowerCase().includes(keyword));
    const secondary: PaletteEntry[] = [];
    workbenches.forEach(({ kind, title, icon, keywords }, index) => {
        const to = "/toolbox/" + kind;
        if ((title + " " + keywords).toLocaleLowerCase().includes(keyword)) filtered.push({ id: to, title, icon, to });
        const directory = directories[index];
        if (!keyword || !directory.isSuccess) return;
        for (const tool of directory.data) {
            const alias = workbenchAliases.get(tool.id);
            const direct = tool.name.toLocaleLowerCase().includes(keyword) || alias?.includes(keyword);
            if (!direct && ![tool.subtitle, tool.description, ...(tool.searchKeywords || [])].join(" ").toLocaleLowerCase().includes(keyword)) continue;
            const target = to + "?tool=" + encodeURIComponent(tool.id);
            (direct ? filtered : secondary).push({ id: target, title: tool.name, icon, hint: title, to: target });
        }
    });
    if (personalWorkspace && features.ecommerceEnabled) {
        const hint = t("nav.sidebar.ecommerce");
        for (const scene of ["product", "detail", "marketing"] as const) {
            const title = t(`shell.palette.ecommerce.${scene}`);
            if (!`${title} ${hint}`.toLocaleLowerCase().includes(keyword)) continue;
            filtered.push({
                id: `ecommerce-${scene}`,
                icon: ShoppingBag,
                title,
                hint,
                run: () => {
                    // 站内切换只更新场景，保留项目、画布来源和未保存草稿的会话。
                    const inWorkspace = pathname === "/ecommerce";
                    const params = new URLSearchParams(inWorkspace ? search : "");
                    params.set("scene", scene);
                    trackSiteTrafficAction("open_ecommerce");
                    navigate(`/ecommerce?${params}`, { replace: inWorkspace });
                },
            });
        }
    }
    filtered.push(...secondary);
    const loading = Boolean(keyword) && directories.some((directory) => directory.isFetching);
    const failed = Boolean(keyword) && directories.some((directory) => directory.isError);

    const activateEntry = useCallback(
        (entry: PaletteEntry) => {
            onClose();
            if (entry.run) {
                entry.run();
                return;
            }
            if (entry.to) navigate(entry.to);
        },
        [navigate, onClose],
    );

    useLayoutEffect(() => {
        if (!open) return;
        setQuery("");
        const frame = window.requestAnimationFrame(() => inputRef.current?.focus({ preventScroll: true }));
        return () => {
            window.cancelAnimationFrame(frame);
            // 钱包或助手可能已接管焦点，只有焦点随面板卸载丢失时才归还给入口。
            window.requestAnimationFrame(() => {
                if (document.activeElement === document.body && trigger instanceof HTMLElement && trigger.isConnected) trigger.focus({ preventScroll: true });
            });
        };
    }, [open, trigger]);

    useEffect(() => {
        setHighlight(0);
    }, [query, filtered.length, open]);

    useLayoutEffect(() => {
        listRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
    }, [open, highlight, query, filtered.length]);

    const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
        if (event.defaultPrevented || event.nativeEvent.isComposing || event.keyCode === 229) return;
        if (event.key === "Escape") {
            event.preventDefault();
            event.stopPropagation();
            onClose();
            return;
        }
        if (event.target !== inputRef.current || !filtered.length) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            event.preventDefault();
            event.stopPropagation();
            const step = event.key === "ArrowDown" ? 1 : -1;
            setHighlight((index) => Math.max(0, Math.min(index + step, filtered.length - 1)));
        } else if (event.key === "Enter" && filtered[highlight]) {
            event.preventDefault();
            event.stopPropagation();
            if (!event.repeat) activateEntry(filtered[highlight]);
        }
    };

    if (!open) return null;

    // 搜索打开时才挂载。直接使用已连接的容器，确保弹窗首次测量定位时即可启用焦点锁。
    return (
        <AppModal
            flush
            open={open}
            getContainer={document.body}
            onCancel={onClose}
            keyboard={false}
            wrapProps={{ onKeyDown: handleKeyDown }}
            title={t("shell.palette.placeholder")}
            classNames={{ header: "sr-only" }}
            closable={false}
            footer={null}
            width={576}
            style={{ top: "min(12dvh, 128px)" }}
        >
            <div className="bg-[var(--workspace-surface-strong)]">
                <div className="p-3 pb-2">
                    <div className="flex h-10 items-center gap-2 rounded-[var(--r-md)] border border-[var(--workspace-border)] bg-foreground/5 px-3 transition-colors hover:border-[var(--workspace-border-strong)] focus-within:border-[var(--workspace-border-strong)] focus-within:bg-foreground/[.06]">
                        <Search className="size-4 shrink-0 text-foreground/45" strokeWidth={1.6} />
                        <input
                            ref={inputRef}
                            role="combobox"
                            aria-label={t("shell.palette.placeholder")}
                            aria-expanded={Boolean(filtered.length)}
                            aria-autocomplete="list"
                            aria-controls={filtered.length ? listId : undefined}
                            aria-activedescendant={filtered[highlight] ? `${listId}-${highlight}` : undefined}
                            value={query}
                            onChange={(event) => setQuery(event.target.value)}
                            className="min-w-0 flex-1 bg-transparent text-[var(--fs-body)] outline-none placeholder:text-foreground/45"
                            placeholder={t("shell.palette.placeholder")}
                        />
                        <Kbd onClick={onClose} className="hidden shrink-0 cursor-pointer transition-colors hover:bg-surface-hover hover:text-foreground sm:inline-flex">
                            {shortcut}
                        </Kbd>
                        <button type="button" onClick={onClose} className="ml-0.5 shrink-0 rounded-md p-1 text-foreground/50 transition-colors hover:bg-surface-hover hover:text-foreground" aria-label={t("shell.palette.close")}>
                            <X className="size-4" strokeWidth={1.6} />
                        </button>
                    </div>
                </div>

                <div className="max-h-[min(20rem,55dvh)] overflow-y-auto p-2">
                    {filtered.length ? (
                        <ul id={listId} ref={listRef} role="listbox" aria-label={t("shell.palette.placeholder")} className="flex flex-col gap-0.5">
                            {filtered.map((entry, index) => {
                                const Icon = entry.icon;
                                return (
                                    <li key={entry.id} role="none">
                                        <button
                                            type="button"
                                            role="option"
                                            id={`${listId}-${index}`}
                                            aria-selected={index === highlight}
                                            tabIndex={-1}
                                            onMouseEnter={() => setHighlight(index)}
                                            onClick={() => activateEntry(entry)}
                                            className={cn("flex w-full items-center gap-2 rounded-[var(--r-sm)] px-3 py-2 text-left text-[var(--fs-body)] transition-colors", index === highlight ? "bg-surface-hover text-foreground" : "text-foreground/65")}
                                        >
                                            <Icon className={cn("size-4 shrink-0", index === highlight ? "text-foreground" : "text-foreground/55")} strokeWidth={1.6} />
                                            <span className="truncate">{entry.title}</span>
                                            {entry.hint && <span className="ml-auto shrink-0 text-[var(--fs-caption)] text-foreground/55">{entry.hint}</span>}
                                        </button>
                                    </li>
                                );
                            })}
                        </ul>
                    ) : (
                        !loading &&
                        !failed && (
                            <div role="status" className="flex flex-col items-center justify-center py-8">
                                <Command className="mb-2 size-6 text-foreground/30" strokeWidth={1.5} />
                                <p className="text-[var(--fs-caption)] font-medium text-foreground/55">{t("shell.palette.empty", { query })}</p>
                            </div>
                        )
                    )}
                    {loading && (
                        <p role="status" className="px-3 py-2 text-[var(--fs-caption)] text-foreground/55">
                            {t("nav.sidebar.loading")}
                        </p>
                    )}
                    {failed && (
                        <p role="status" className="px-3 py-2 text-[var(--fs-caption)] text-foreground/65">
                            {t("create.workbenchSearch.failed")}
                        </p>
                    )}
                </div>
            </div>
        </AppModal>
    );
}
