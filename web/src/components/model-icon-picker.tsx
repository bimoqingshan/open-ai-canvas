import { createContext, useContext, useEffect, useMemo, useRef, useState } from "react";
import { Button, Input, type InputRef } from "antd";
import { AudioLines, Check, Cpu, Film, Grid2X2, Image, Layers3, MessageSquare, Search, X } from "lucide-react";

import { toc } from "@lobehub/icons/es/toc";

import { cn } from "@/lib/utils";
import { createModelLogoOption, MODEL_LOGO_CATEGORIES, MODEL_LOGO_FEATURED, type ModelLogoCategory } from "@/lib/model-logo-catalog";
import { AppModal } from "@/components/ui/product/app-modal";
import { ModelLogo } from "./model-logo";
import { getCachedModelLogo, iconLoaders, resolveModelLogoId } from "./model-logo-loaders";

const iconOptions = toc
    .filter((item) => item.group === "model" || item.group === "provider" || item.group === "application")
    .map(createModelLogoOption)
    .filter((item) => Boolean(iconLoaders[item.id]));

const logoFilters = [{ id: "all", label: "全部" } as const, ...MODEL_LOGO_CATEGORIES];
type ModelLogoFilter = ModelLogoCategory | "all";
const categoryIcons = { all: Layers3, image: Image, video: Film, llm: MessageSquare, audio: AudioLines, platform: Grid2X2 };
const pickerFocusClassName = "focus-visible:outline-2 focus-visible:outline-ring focus-visible:outline-offset-2";

const LogoObserverContext = createContext<((node: Element, onVisible: () => void) => () => void) | null>(null);

function LazyPickerLogo({ icon, size = 22 }: { icon: string; size?: number }) {
    const holderRef = useRef<HTMLSpanElement>(null);
    const observe = useContext(LogoObserverContext);
    const [visible, setVisible] = useState(() => Boolean(getCachedModelLogo(icon)) || typeof IntersectionObserver === "undefined");

    useEffect(() => {
        if (visible) return;
        const node = holderRef.current;
        if (!node || !observe) {
            setVisible(true);
            return;
        }
        return observe(node, () => setVisible(true));
    }, [observe, visible]);

    return (
        <span ref={holderRef} className="inline-flex shrink-0 items-center justify-center" style={{ width: size, height: size }}>
            {visible ? <ModelLogo icon={icon} size={size} /> : <Cpu size={Math.max(12, size - 4)} className="text-muted-foreground/50" aria-hidden />}
        </span>
    );
}

export function ModelIconPicker({ value, onChange }: { value?: string; onChange?: (value: string) => void }) {
    const [open, setOpen] = useState(false);
    const [keyword, setKeyword] = useState("");
    const [category, setCategory] = useState<ModelLogoFilter>("all");
    const searchInputRef = useRef<InputRef>(null);
    const resultsRef = useRef<HTMLDivElement>(null);
    const observerRef = useRef<IntersectionObserver | null>(null);
    const observerCallbacksRef = useRef(new Map<Element, () => void>());
    useEffect(() => {
        if (!open || typeof IntersectionObserver === "undefined") return;
        const observer = new IntersectionObserver(
            (entries) => {
                for (const entry of entries) {
                    if (!entry.isIntersecting) continue;
                    const cb = observerCallbacksRef.current.get(entry.target);
                    observerCallbacksRef.current.delete(entry.target);
                    observer.unobserve(entry.target);
                    cb?.();
                }
            },
            { root: resultsRef.current, rootMargin: "120px" },
        );
        observerRef.current = observer;
        for (const el of observerCallbacksRef.current.keys()) observer.observe(el);
        return () => {
            observer.disconnect();
            observerRef.current = null;
        };
    }, [open]);
    const observeLogo = useMemo(
        () => (node: Element, onVisible: () => void) => {
            observerCallbacksRef.current.set(node, onVisible);
            observerRef.current?.observe(node);
            return () => {
                observerCallbacksRef.current.delete(node);
                observerRef.current?.unobserve(node);
            };
        },
        [],
    );
    const query = keyword.trim().toLowerCase();

    useEffect(() => {
        if (resultsRef.current) resultsRef.current.scrollTop = 0;
    }, [category, query]);

    const filteredIcons = useMemo(() => {
        if (query) return iconOptions.filter((item) => item.searchText.includes(query));
        if (category === "all") return iconOptions;
        const featured = MODEL_LOGO_FEATURED[category];
        const rank = (id: string) => {
            const index = featured.indexOf(id);
            return index === -1 ? featured.length : index;
        };
        return iconOptions.filter((item) => item.categories.includes(category)).sort((a, b) => rank(a.id) - rank(b.id));
    }, [query, category]);

    const selectedId = resolveModelLogoId(value);
    const selectedOption = iconOptions.find((item) => item.id === selectedId);
    const categoryLabel = logoFilters.find((item) => item.id === category)?.label;

    const close = () => setOpen(false);
    const clear = () => {
        onChange?.("");
        close();
    };

    return (
        <>
            <div className="flex min-w-0 items-center rounded-md border border-border bg-background">
                <button
                    type="button"
                    className={cn("flex min-h-8 min-w-0 flex-1 items-center gap-2 rounded-md px-2 py-2 text-left text-sm transition-colors duration-150 hover:bg-surface-hover motion-reduce:transition-none pointer-coarse:min-h-11", pickerFocusClassName)}
                    aria-label="选择模型 Logo"
                    aria-haspopup="dialog"
                    aria-expanded={open}
                    onClick={() => {
                        setKeyword("");
                        setCategory(selectedOption?.categories[0] ?? "all");
                        setOpen(true);
                    }}
                >
                    <ModelLogo icon={value} size={18} />
                    <span className="min-w-0 flex-1 truncate">{selectedOption?.label || value || "选择 Logo"}</span>
                    {!value ? <span className="text-xs text-muted-foreground">浏览</span> : null}
                </button>
                {value ? (
                    <button type="button" className={cn("mr-1 grid size-6 shrink-0 place-items-center rounded-sm text-muted-foreground hover:bg-surface-hover pointer-coarse:size-11", pickerFocusClassName)} onClick={clear} aria-label="清除 Logo">
                        <X size={12} aria-hidden />
                    </button>
                ) : null}
            </div>

            <AppModal
                flush
                title={null}
                aria-label="选择模型 Logo"
                open={open}
                onCancel={close}
                width={640}
                centered
                closable={false}
                footer={null}
                afterOpenChange={(visible) => {
                    if (visible) searchInputRef.current?.focus({ preventScroll: true });
                }}
            >
                <section className="bg-surface text-foreground" aria-label="选择模型 Logo">
                    <header className="flex items-center justify-between gap-3 px-5 pt-4 pb-3">
                        <h2 className="m-0 text-base font-semibold">选择模型 Logo</h2>
                        <Button type="text" size="small" icon={<X size={16} aria-hidden />} onClick={close} aria-label="关闭 Logo 选择器" />
                    </header>
                    <div className="px-5 pb-4">
                        <Input
                            ref={searchInputRef}
                            prefix={<Search size={14} className="text-muted-foreground" aria-hidden />}
                            value={keyword}
                            onChange={(event) => setKeyword(event.target.value)}
                            placeholder="搜索模型 Logo"
                            aria-label="搜索全部模型 Logo"
                            allowClear
                        />
                    </div>
                    <div className="grid grid-cols-[calc(var(--space-10)*3)_minmax(0,1fr)] border-t border-border max-[520px]:grid-cols-1">
                        <nav className="flex flex-col gap-1 border-r border-border px-2 py-3 max-[520px]:flex-row max-[520px]:border-r-0 max-[520px]:border-b max-[520px]:py-2" aria-label="Logo 分类">
                            {logoFilters.map((item) => {
                                const Icon = categoryIcons[item.id];
                                return (
                                    <button
                                        key={item.id}
                                        type="button"
                                        className={cn(
                                            "flex min-h-10 items-center gap-2.5 rounded-md px-3 py-2 text-left text-[length:var(--typ-caption)] text-muted-foreground transition-colors duration-150 hover:bg-surface-hover hover:text-foreground aria-pressed:bg-[var(--control-selected-bg)] aria-pressed:text-[var(--control-selected-fg)] max-[520px]:flex-1 max-[520px]:justify-center max-[520px]:gap-1 max-[520px]:px-1 motion-reduce:transition-none pointer-coarse:min-h-11",
                                            pickerFocusClassName,
                                        )}
                                        aria-pressed={query ? item.id === "all" : category === item.id}
                                        onClick={() => {
                                            setCategory(item.id);
                                            setKeyword("");
                                        }}
                                    >
                                        <Icon size={15} className="shrink-0 max-[520px]:hidden" aria-hidden />
                                        <span>{item.label}</span>
                                    </button>
                                );
                            })}
                        </nav>
                        <div className="h-[min(360px,48dvh)] min-w-0 overflow-y-auto overscroll-contain p-3 [scrollbar-color:var(--control-selected-border)_transparent] [scrollbar-width:thin] max-[520px]:h-[min(320px,44dvh)]" ref={resultsRef}>
                            <div className="mb-2 flex items-center justify-between gap-2 text-[length:var(--typ-caption)] font-medium">
                                <span>{query ? "搜索结果" : categoryLabel}</span>
                                <span className="text-xs font-normal text-muted-foreground" role="status">
                                    {query ? "全部分类 · " : ""}
                                    {filteredIcons.length} 个 Logo
                                </span>
                            </div>
                            {filteredIcons.length ? (
                                <LogoObserverContext.Provider value={observeLogo}>
                                    <ul className="m-0 grid list-none grid-cols-4 gap-1 p-0 max-[520px]:grid-cols-3" aria-label={query ? "Logo 搜索结果" : `${categoryLabel} Logo`}>
                                        {filteredIcons.map((item) => {
                                            const selected = selectedId === item.id;
                                            return (
                                                <li key={item.id} className="min-w-0" style={{ contentVisibility: "auto", containIntrinsicSize: "auto 76px" }}>
                                                    <button
                                                        type="button"
                                                        title={item.title}
                                                        aria-pressed={selected}
                                                        aria-label={`选择 ${item.label}`}
                                                        className={cn(
                                                            "relative flex h-full min-h-16 w-full flex-col items-center justify-center gap-1 rounded-md border border-transparent px-1 py-2 transition-colors duration-150 hover:bg-surface-hover aria-pressed:border-[var(--control-selected-border)] aria-pressed:bg-[var(--control-selected-bg)] aria-pressed:text-[var(--control-selected-fg)] motion-reduce:transition-none",
                                                            pickerFocusClassName,
                                                        )}
                                                        onClick={() => {
                                                            onChange?.(item.id);
                                                            close();
                                                        }}
                                                    >
                                                        <LazyPickerLogo icon={item.id} size={22} />
                                                        <span className="line-clamp-2 min-h-4 max-w-full text-xs leading-4 [overflow-wrap:anywhere]">{item.label}</span>
                                                        {selected ? <Check size={12} className="absolute top-1 right-1" aria-hidden /> : null}
                                                    </button>
                                                </li>
                                            );
                                        })}
                                    </ul>
                                </LogoObserverContext.Provider>
                            ) : (
                                <div className="flex flex-col items-center gap-3 px-2 py-10 text-center text-xs text-muted-foreground [overflow-wrap:anywhere]">
                                    <Search size={20} aria-hidden />
                                    <span>未找到与“{keyword.trim()}”相关的 Logo</span>
                                    <Button type="text" size="small" onClick={() => setKeyword("")}>
                                        清空搜索
                                    </Button>
                                </div>
                            )}
                        </div>
                    </div>
                    <footer className="flex items-center justify-between gap-3 border-t border-border px-5 py-3 text-xs max-[520px]:flex-wrap max-[520px]:px-3">
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                            <ModelLogo icon={value} size={16} />
                            <span className="shrink-0 text-muted-foreground">{value ? "当前" : "尚未设置 Logo"}</span>
                            {value ? <span className="min-w-0 flex-1 truncate">{selectedOption?.label || value}</span> : null}
                        </div>
                        <div className="flex min-w-0 shrink-0 items-center gap-2">
                            <span className="text-muted-foreground max-[520px]:hidden">单击图标即选用</span>
                            {value ? (
                                <Button type="text" size="small" onClick={clear}>
                                    清除 Logo
                                </Button>
                            ) : null}
                        </div>
                    </footer>
                </section>
            </AppModal>
        </>
    );
}
