import { Search, X } from "lucide-react";
import { useId, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { canvasThemes } from "@/lib/canvas-theme";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";

export type CanvasCreateCommand = {
    id: string;
    label: string;
    icon: ReactNode;
    badge?: string;
    section: "node" | "workflow" | "project" | "resource";
    onClick: () => void;
};

/** 添加节点菜单：展示项目操作和创作节点。 */
export function CanvasCreateMenu({ commands, autoFocus = false }: { commands: CanvasCreateCommand[]; autoFocus?: boolean }) {
    const { t } = useTranslation();
    const themeKey = useActiveTheme();
    const theme = canvasThemes[themeKey];
    const [query, setQuery] = useState("");
    const [searchHeight, setSearchHeight] = useState<number | null>(null);
    const searchOpen = searchHeight !== null;
    const search = useRef<HTMLInputElement>(null);
    const toggle = useRef<HTMLButtonElement>(null);
    const results = useRef<HTMLDivElement>(null);
    const resultsId = useId();
    const needle = query.trim().toLocaleLowerCase();
    const projectCommands = searchOpen ? [] : commands.filter((command) => command.section === "project");
    const nodeCommands = [...commands.filter((command) => command.section === "node"), ...commands.filter((command) => command.section === "workflow")].filter(
        (command) => !needle || `${command.label} ${command.badge ?? ""}`.toLocaleLowerCase().includes(needle),
    );
    const toggleSearch = () => {
        // 菜单沿中心或底边定位，筛选时保持原高度，避免输入框随结果数量跳动。
        if (!searchOpen) {
            setSearchHeight(results.current!.offsetHeight);
            return;
        }
        setQuery("");
        setSearchHeight(null);
        toggle.current?.focus();
    };
    const handleKey = (event: KeyboardEvent<HTMLDivElement>) => {
        if (event.nativeEvent.isComposing || event.keyCode === 229) {
            event.stopPropagation();
            return;
        }
        const fromInput = event.target === search.current;
        if (event.key === "Escape" && searchOpen) {
            event.preventDefault();
            event.stopPropagation();
            if (query) {
                setQuery("");
                search.current?.focus();
            } else toggleSearch();
            return;
        }
        if (fromInput && event.key === "Enter") {
            event.preventDefault();
            event.stopPropagation();
            if (!event.repeat) nodeCommands[0]?.onClick();
            return;
        }
        if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key) || (fromInput && (event.key === "Home" || event.key === "End"))) return;
        const buttons = Array.from(results.current!.querySelectorAll("button"));
        if (!buttons.length) return;
        event.preventDefault();
        event.stopPropagation();
        const index = buttons.indexOf(event.target as HTMLButtonElement);
        if (event.key === "Home") buttons[0].focus();
        else if (event.key === "End") buttons[buttons.length - 1].focus();
        else if (event.key === "ArrowDown") (buttons[index + 1] ?? search.current ?? buttons[0]).focus();
        else if (index === 0 && search.current) search.current.focus();
        else (buttons[index - 1] ?? buttons[buttons.length - 1]).focus();
    };
    const vars = {
        "--create-hover": theme.toolbar.itemHover,
        "--create-chip": theme.toolbar.itemHover,
        "--create-chip-hover": theme.toolbar.activeBg,
        "--tw-ring-color": theme.node.muted,
        color: theme.node.text,
    } as CSSProperties;

    return (
        <div className="flex flex-col" style={vars} data-canvas-no-zoom onKeyDown={handleKey}>
            <header className="flex h-8 items-center justify-between gap-2 pl-2 pr-1">
                {searchOpen ? (
                    <input
                        ref={search}
                        autoFocus
                        type="search"
                        aria-label={t("canvasA.createMenu.search")}
                        aria-controls={resultsId}
                        placeholder={t("canvasA.createMenu.search")}
                        className="h-7 min-w-0 flex-1 rounded-[var(--r-md)] bg-[var(--create-chip)] px-2 text-[var(--fs-caption)] outline-none focus-visible:ring-2"
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                    />
                ) : (
                    <h2 className="min-w-0 flex-1 truncate text-left font-semibold leading-none" style={{ fontSize: "var(--fs-ui)" }}>
                        {t("canvasA.createMenu.title")}
                    </h2>
                )}
                <button
                    ref={toggle}
                    type="button"
                    autoFocus={autoFocus}
                    aria-expanded={searchOpen}
                    aria-label={t(searchOpen ? "canvasA.createMenu.closeSearch" : "canvasA.createMenu.search")}
                    title={t(searchOpen ? "canvasA.createMenu.closeSearch" : "canvasA.createMenu.search")}
                    className="grid size-6 shrink-0 place-items-center rounded-[var(--r-md)] outline-none hover:bg-[var(--create-chip-hover)] focus-visible:ring-2"
                    onClick={toggleSearch}
                >
                    {searchOpen ? <X className="size-4" /> : <Search className="size-4" />}
                </button>
                {projectCommands.map((command) => (
                    <button
                        key={command.id}
                        type="button"
                        className="inline-flex h-6 min-w-0 items-center gap-1 rounded-[var(--r-md)] px-2 font-medium outline-none transition-colors hover:bg-[var(--create-chip-hover)] focus-visible:ring-2 [&_svg]:size-3.5"
                        style={{ color: theme.node.muted, background: "var(--create-chip)", fontSize: "var(--fs-label)" }}
                        title={command.label}
                        onMouseDown={(event) => event.stopPropagation()}
                        onClick={command.onClick}
                    >
                        {command.icon}
                        <span className="whitespace-nowrap">{command.label}</span>
                    </button>
                ))}
            </header>

            <div ref={results} id={resultsId} role="group" aria-label={t("canvasA.createMenu.nodesGroup")} className="mt-2 flex flex-col gap-0.5" style={{ minHeight: searchHeight ?? undefined }}>
                {searchOpen && nodeCommands.length === 0 ? (
                    <div role="status" className="p-3 text-center text-[var(--fs-caption)]" style={{ color: theme.node.muted }}>
                        {t("canvasA.createMenu.noResults")}
                    </div>
                ) : null}
                {nodeCommands.map((command) => (
                    <button
                        key={command.id}
                        type="button"
                        className="group flex min-h-9 w-full min-w-0 items-center gap-2.5 rounded-[var(--r-md)] px-2.5 text-left outline-none transition-colors hover:bg-[var(--create-hover)] focus-visible:ring-2"
                        title={command.badge ? t("canvasA.createMenu.commandWithBadge", { label: command.label, badge: command.badge }) : command.label}
                        onMouseDown={(event) => event.stopPropagation()}
                        onClick={command.onClick}
                    >
                        <span className="grid size-7 shrink-0 place-items-center opacity-75 transition-opacity group-hover:opacity-100 [&_svg]:size-[18px] [&_svg]:stroke-[1.75]">{command.icon}</span>
                        <span className="min-w-0 flex-1 truncate font-medium leading-none" style={{ fontSize: "var(--fs-caption)" }}>
                            {command.label}
                        </span>
                        {command.badge ? (
                            <span className="shrink-0 font-medium" style={{ color: theme.node.muted, fontSize: "var(--fs-label)" }}>
                                {command.badge}
                            </span>
                        ) : null}
                    </button>
                ))}
            </div>
        </div>
    );
}
