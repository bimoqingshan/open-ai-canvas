import { AutoComplete, Input, type GetRef } from "antd";
import { Search } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useNavigate } from "react-router";

import { adminPreloadHandlers } from "../admin-page-loader";
import { searchAdminNavigation, type AdminSearchEntry } from "../lib/navigation-search";
import "./admin-global-search.css";

export function AdminGlobalSearch({ entries }: { entries: readonly AdminSearchEntry[] }) {
    const navigate = useNavigate();
    const searchRef = useRef<GetRef<typeof AutoComplete>>(null);
    const [query, setQuery] = useState("");
    const results = searchAdminNavigation(entries, query);
    const shortcut = /Mac|iPhone|iPad|iPod/u.test(navigator.platform || navigator.userAgent) ? "⌘K" : "Ctrl+K";

    useEffect(() => {
        const onKeyDown = (event: KeyboardEvent) => {
            if (event.defaultPrevented || event.isComposing || event.altKey || event.shiftKey) return;
            if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
                event.preventDefault();
                searchRef.current?.focus();
            }
        };
        window.addEventListener("keydown", onKeyDown);
        return () => window.removeEventListener("keydown", onKeyDown);
    }, []);

    return (
        <div className="admin-global-search" role="search" aria-label="后台页面搜索">
            <AutoComplete<string, { value: string; label: ReactNode; disabled?: boolean }>
                ref={searchRef}
                value={query}
                onChange={setQuery}
                allowClear
                virtual={false}
                showSearch={{ filterOption: false }}
                options={
                    results.length
                        ? results.map((entry) => ({
                              value: entry.path,
                              label: (
                                  <span className="admin-global-search-result" {...adminPreloadHandlers(entry.path)}>
                                      <strong>{entry.label}</strong>
                                      <small>{entry.group}</small>
                                  </span>
                              ),
                          }))
                        : [{ value: "", disabled: true, label: <span role="status">未找到对应后台页面，请更换关键词</span> }]
                }
                onSelect={(path) => {
                    if (!entries.some((entry) => entry.path === path)) return;
                    setQuery("");
                    navigate(path);
                }}
            >
                <Input
                    aria-label="搜索后台页面"
                    aria-keyshortcuts="Control+k Meta+k"
                    placeholder="搜索后台页面或功能…"
                    prefix={<Search className="size-4" aria-hidden="true" />}
                    suffix={
                        <kbd hidden={Boolean(query)} aria-hidden="true" className="text-xs whitespace-nowrap text-[var(--admin-text-muted)]">
                            {shortcut}
                        </kbd>
                    }
                />
            </AutoComplete>
        </div>
    );
}
