import { App, Button, Checkbox, Input, Select, Skeleton, Tag } from "antd";
import { AlertTriangle, Check, CheckCircle2, Copy, Download, KeyRound, Play, Plug, Plus, RefreshCw, ShieldOff, TerminalSquare, Trash2 } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { AppModal } from "@/components/ui/product/app-modal";
import { EmptyState } from "@/components/ui/product/empty-state";
import {
    createExternalToken,
    deleteExternalToken,
    EXTERNAL_SCOPE_OPTIONS,
    externalCLIDownloadUrls,
    getExternalCLIModels,
    listExternalTokens,
    revokeExternalToken,
    verifyExternalCLIToken,
    verifyExternalMCPEndpoint,
    type CreateExternalAccessTokenResult,
    type ExternalAccessToken,
    type ExternalCLIWhoAmI,
    type ExternalMCPVerifyResult,
    type ExternalScope,
} from "@/services/api/cli-skill";
import { http } from "@/services/api/request";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useUserStore } from "@/stores/use-user-store";
import { CliSkillGuideSection, CodeSnippet, MCP_TOOL_COUNT } from "./guide-section";
import "./cli-skill.css";

const ALL_SCOPES: ExternalScope[] = ["read", "generate", "assets", "canvas", "drama", "skills"];

const EXPIRY_OPTIONS = [
    { value: 7, label: "7 天" },
    { value: 30, label: "30 天（推荐）" },
    { value: 90, label: "90 天" },
    { value: 365, label: "365 天" },
    { value: 0, label: "永不过期" },
];

function formatDateTime(value?: string) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return value;
    return date.toLocaleString("zh-CN", {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
    });
}

function statusTag(status: ExternalAccessToken["status"]) {
    if (status === "active") return <Tag color="success">有效</Tag>;
    if (status === "revoked") return <Tag color="default">已吊销</Tag>;
    return <Tag color="warning">已过期</Tag>;
}

export default function CliSkillPage({ embedded = false }: { embedded?: boolean } = {}) {
    const { message, modal } = App.useApp();
    const queryClient = useQueryClient();
    const user = useUserStore((state) => state.user);
    const brandName = useAppearanceStore((state) => state.appearance.brandName) || "LingHuaTV";
    const userId = user?.id;

    const [createOpen, setCreateOpen] = useState(false);
    const [tokenName, setTokenName] = useState("");
    const [selectedScopes, setSelectedScopes] = useState<ExternalScope[]>(ALL_SCOPES);
    const [expiresInDays, setExpiresInDays] = useState<number>(30);
    const [newlyCreated, setNewlyCreated] = useState<CreateExternalAccessTokenResult | null>(null);
    const [copiedMcpUrl, setCopiedMcpUrl] = useState(false);

    const [testTokenInput, setTestTokenInput] = useState("");
    const [testResult, setTestResult] = useState<{ whoami: ExternalCLIWhoAmI; mcp: ExternalMCPVerifyResult } | null>(null);
    const [testError, setTestError] = useState<string | null>(null);

    const tokensQuery = useQuery({
        queryKey: ["external-cli-tokens", userId],
        queryFn: ({ signal }) => listExternalTokens(signal),
        enabled: Boolean(userId),
    });

    const whoamiQuery = useQuery({
        queryKey: ["external-cli-whoami", userId],
        queryFn: ({ signal }) => http.get<ExternalCLIWhoAmI>("/linghua/cli/whoami", { params: { includeModelCounts: "0" }, signal }),
        enabled: Boolean(userId),
        staleTime: 30_000,
    });

    const modelsQuery = useQuery({
        queryKey: ["external-cli-models", userId],
        queryFn: ({ signal }) => getExternalCLIModels(undefined, signal),
        enabled: Boolean(userId),
        staleTime: 60_000,
    });

    const creatingRef = useRef(false);

    const createMutation = useMutation({
        mutationFn: createExternalToken,
        onSuccess: (result) => {
            setNewlyCreated(result);
            setTestTokenInput(result.plainToken);
            setCreateOpen(false);
            setTokenName("");
            setSelectedScopes(ALL_SCOPES);
            setExpiresInDays(30);
            void queryClient.invalidateQueries({ queryKey: ["external-cli-tokens", userId] });
            message.success("接入密钥已创建，请及时复制保存明文");
        },
        onError: (err) => {
            message.error(err instanceof Error ? err.message : "创建密钥失败");
        },
        onSettled: () => {
            creatingRef.current = false;
        },
    });

    const revokeMutation = useMutation({
        mutationFn: revokeExternalToken,
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ["external-cli-tokens", userId] });
            message.success("密钥已吊销，CLI 与 MCP 请求将立即失效");
        },
        onError: (err) => {
            message.error(err instanceof Error ? err.message : "吊销密钥失败");
        },
    });

    const deleteMutation = useMutation({
        mutationFn: deleteExternalToken,
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ["external-cli-tokens", userId] });
            message.success("密钥记录已删除");
        },
        onError: (err) => {
            message.error(err instanceof Error ? err.message : "删除密钥失败");
        },
    });

    const verifySeqRef = useRef(0);

    const verifyMutation = useMutation({
        mutationFn: async ({ plainToken }: { plainToken: string; seq: number }) => {
            const [whoami, mcp] = await Promise.all([verifyExternalCLIToken(plainToken), verifyExternalMCPEndpoint(plainToken)]);
            return { whoami, mcp };
        },
        onSuccess: (result, variables) => {
            if (variables.seq !== verifySeqRef.current) return;
            setTestResult(result);
            setTestError(null);
            void queryClient.invalidateQueries({ queryKey: ["external-cli-tokens", userId] });
            message.success(`CLI 与 MCP Server 连通性校验通过（已解锁 ${result.mcp.tools.length} 个 MCP 工具）`);
        },
        onError: (err, variables) => {
            if (variables.seq !== verifySeqRef.current) return;
            setTestResult(null);
            const msg = err instanceof Error ? err.message : "验证失败";
            setTestError(msg);
            message.error(msg);
        },
    });

    const handleVerifyToken = () => {
        if (verifyMutation.isPending || !testTokenInput.trim()) return;
        const seq = ++verifySeqRef.current;
        verifyMutation.mutate({ plainToken: testTokenInput, seq });
    };

    const origin = useMemo(() => {
        if (typeof window !== "undefined" && window.location.origin) {
            return window.location.origin;
        }
        return whoamiQuery.data?.serverOrigin || "";
    }, [whoamiQuery.data?.serverOrigin]);

    const downloads = useMemo(() => externalCLIDownloadUrls(origin), [origin]);
    const tokens = tokensQuery.data?.items || [];
    const activeTokenCount = tokens.filter((item) => item.status === "active").length;
    const totalModels = modelsQuery.data?.total ?? 0;
    const modelCounts = modelsQuery.data?.counts || {};

    const sampleImageModel = useMemo(() => modelsQuery.data?.models.find((item) => item.capability === "image" && item.available)?.modelKey, [modelsQuery.data?.models]);
    const sampleVideoModel = useMemo(() => modelsQuery.data?.models.find((item) => item.capability === "video" && item.available)?.modelKey, [modelsQuery.data?.models]);

    const copyMcpUrl = async () => {
        try {
            await navigator.clipboard.writeText(downloads.mcpEndpoint);
            setCopiedMcpUrl(true);
            message.success("MCP Server 地址已复制");
            window.setTimeout(() => setCopiedMcpUrl(false), 1800);
        } catch {
            message.warning("复制失败，请手动复制");
        }
    };

    const toggleScope = (scope: ExternalScope) => {
        setSelectedScopes((prev) => (prev.includes(scope) ? prev.filter((item) => item !== scope) : [...prev, scope]));
    };

    const handleCreateSubmit = () => {
        if (creatingRef.current || createMutation.isPending) return;
        const trimmed = tokenName.trim();
        if (!trimmed) {
            message.warning("请先填写密钥名称");
            return;
        }
        if (selectedScopes.length === 0) {
            message.warning("请至少选择一个权限范围");
            return;
        }
        creatingRef.current = true;
        createMutation.mutate({
            name: trimmed,
            scopes: selectedScopes,
            expiresInDays,
        });
    };

    const confirmRevoke = (item: ExternalAccessToken) => {
        modal.confirm({
            title: `吊销密钥「${item.name}」？`,
            content: "吊销后，所有正在使用该密钥的 CLI、MCP 客户端与外部 Agent 将立即失去访问权限，且无法恢复。",
            okText: "确认吊销",
            okButtonProps: { danger: true },
            cancelText: "取消",
            onOk: () => revokeMutation.mutateAsync(item.id),
        });
    };

    const confirmDelete = (item: ExternalAccessToken) => {
        modal.confirm({
            title: `删除密钥「${item.name}」？`,
            content: "删除后密钥立即失效并从列表中移除。",
            okText: "确认删除",
            okButtonProps: { danger: true },
            cancelText: "取消",
            onOk: () => deleteMutation.mutateAsync(item.id),
        });
    };

    return (
        <main className={`cli-skill-page${embedded ? " is-embedded" : ""}`}>
            <div className="cli-skill-container">
                {/* Hero Header */}
                <header className="cli-skill-hero">
                    <div className="cli-skill-hero-title">
                        <span className="cli-skill-hero-icon" aria-hidden="true">
                            <TerminalSquare className="size-5" />
                        </span>
                        <div>
                            <p className="cli-skill-eyebrow">外部 Agent 接入 · CLI / Skill / MCP Server</p>
                            <div className="cli-skill-heading-row">
                                <h1>CLI + MCP</h1>
                                <Tag color="blue">BETA</Tag>
                            </div>
                            <p className="cli-skill-subtitle">
                                使用同一把个人接入密钥，通过远程 Streamable HTTP MCP Server 或本地零依赖 CLI + Agent Skill，将 Claude Code、Codex、Cursor、Claude Desktop、Cherry Studio 等外部 Agent 接入 {brandName}
                                （支持生图生视频、画布节点编辑与短剧项目操作）。
                            </p>
                        </div>
                    </div>

                    <div className="cli-skill-hero-actions">
                        <Button icon={copiedMcpUrl ? <Check className="size-4" aria-hidden="true" /> : <Plug className="size-4" aria-hidden="true" />} onClick={() => void copyMcpUrl()}>
                            {copiedMcpUrl ? "已复制 MCP 地址" : "复制 MCP 地址"}
                        </Button>
                        <Button icon={<Download className="size-4" aria-hidden="true" />} href={downloads.skillMdDownload}>
                            下载 SKILL.md
                        </Button>
                        <Button type="primary" icon={<Plus className="size-4" aria-hidden="true" />} onClick={() => setCreateOpen(true)}>
                            创建接入密钥
                        </Button>
                    </div>
                </header>

                {/* Status Overview Cards */}
                <section className="cli-skill-stats-grid" aria-label="接入概览">
                    <div className="cli-skill-stat-card">
                        <span className="cli-skill-stat-label">有效接入密钥</span>
                        <span className="cli-skill-stat-value">{tokensQuery.isPending ? "…" : activeTokenCount}</span>
                        <span className="cli-skill-stat-meta">共 {tokens.length} 条记录 · CLI 与 MCP 共用</span>
                    </div>
                    <div className="cli-skill-stat-card">
                        <span className="cli-skill-stat-label">可调用模型</span>
                        <span className="cli-skill-stat-value">{modelsQuery.isPending ? "…" : totalModels}</span>
                        <span className="cli-skill-stat-meta">
                            图 {modelCounts.image || 0} · 视 {modelCounts.video || 0} · 文 {modelCounts.text || 0} · 音 {modelCounts.audio || 0}
                        </span>
                    </div>
                    <div className="cli-skill-stat-card">
                        <span className="cli-skill-stat-label">可用积分</span>
                        <span className="cli-skill-stat-value">{whoamiQuery.isPending ? "…" : whoamiQuery.data?.wallet.enabled ? whoamiQuery.data.wallet.availableCredits : "未启用"}</span>
                        <span className="cli-skill-stat-meta">与网页端实时共享积分与任务队列</span>
                    </div>
                    <div className="cli-skill-stat-card">
                        <span className="cli-skill-stat-label">MCP Server Endpoint</span>
                        <span className="cli-skill-stat-value" title={downloads.mcpEndpoint}>
                            /api/linghua/mcp
                        </span>
                        <span className="cli-skill-stat-meta">Streamable HTTP · {MCP_TOOL_COUNT} 个工具 · 4 个资源</span>
                    </div>
                </section>

                {/* Access Tokens Management */}
                <section className="cli-skill-card" aria-labelledby="cli-tokens-heading">
                    <div className="cli-skill-card-header">
                        <div>
                            <h2 id="cli-tokens-heading">
                                <KeyRound className="size-4" aria-hidden="true" />
                                接入密钥管理
                            </h2>
                            <p>
                                密钥以 <code>lhtv_</code> 开头，同时用于 CLI 与 MCP Server 的 <code>Authorization: Bearer</code> 鉴权；明文仅在创建瞬间展示一次。
                            </p>
                        </div>
                        <div className="cli-skill-hero-actions">
                            <Button size="small" icon={<RefreshCw className="size-3.5" aria-hidden="true" />} loading={tokensQuery.isFetching} onClick={() => void tokensQuery.refetch()}>
                                刷新
                            </Button>
                            <Button size="small" type="primary" icon={<Plus className="size-3.5" aria-hidden="true" />} onClick={() => setCreateOpen(true)}>
                                新建密钥
                            </Button>
                        </div>
                    </div>

                    {newlyCreated ? (
                        <div className="cli-skill-reveal-box" role="status" aria-live="polite">
                            <div className="cli-skill-reveal-header">
                                <span className="cli-skill-reveal-title">
                                    <CheckCircle2 className="size-4" aria-hidden="true" />
                                    密钥「{newlyCreated.token.name}」已创建 — 请立即复制保存，关闭后无法再次查看明文
                                </span>
                                <Button size="small" type="text" onClick={() => setNewlyCreated(null)}>
                                    我已保存，收起提示
                                </Button>
                            </div>
                            <CodeSnippet label="个人接入密钥（明文仅展示一次）" code={newlyCreated.plainToken} />
                            <CodeSnippet label="一键接入 Claude Code MCP（无需装本地 CLI）" code={`claude mcp add --transport http linghua-tv ${downloads.mcpEndpoint} --header "Authorization: Bearer ${newlyCreated.plainToken}"`} />
                            <CodeSnippet label="或一键登录本地 linghua CLI" code={`linghua auth login --url ${origin} --token ${newlyCreated.plainToken}`} />
                        </div>
                    ) : null}

                    {tokensQuery.isPending ? (
                        <Skeleton active paragraph={{ rows: 4 }} />
                    ) : tokensQuery.isError ? (
                        <EmptyState icon={AlertTriangle} title="加载接入密钥失败" description={tokensQuery.error instanceof Error ? tokensQuery.error.message : "请稍后重试"} action={<Button onClick={() => void tokensQuery.refetch()}>重新加载</Button>} />
                    ) : tokens.length === 0 ? (
                        <EmptyState
                            icon={KeyRound}
                            title="尚未创建接入密钥"
                            description="创建一个个人接入密钥后，即可在终端 CLI 或 Claude Code / Codex / Cursor / Claude Desktop 等 MCP 客户端中调用创作能力。"
                            action={
                                <Button type="primary" icon={<Plus className="size-4" aria-hidden="true" />} onClick={() => setCreateOpen(true)}>
                                    创建第一个密钥
                                </Button>
                            }
                        />
                    ) : (
                        <div className="cli-skill-token-list">
                            {tokens.map((item) => (
                                <div key={item.id} className="cli-skill-token-row">
                                    <div className="cli-skill-token-info">
                                        <div className="cli-skill-token-name-row">
                                            <span className="cli-skill-token-name">{item.name}</span>
                                            {statusTag(item.status)}
                                            <span className="cli-skill-token-prefix">{item.tokenPrefix}</span>
                                        </div>
                                        <div className="cli-skill-token-scopes">
                                            {item.scopes.map((scope) => (
                                                <Tag key={scope}>{scope}</Tag>
                                            ))}
                                        </div>
                                        <div className="cli-skill-token-meta">
                                            <span>创建于：{formatDateTime(item.createdAt)}</span>
                                            <span>有效期：{item.expiresAt ? formatDateTime(item.expiresAt) : "永不过期"}</span>
                                            <span>
                                                最近使用：
                                                {item.lastUsedAt ? `${formatDateTime(item.lastUsedAt)}${item.lastUsedIp ? ` (${item.lastUsedIp})` : ""}` : "尚未使用"}
                                            </span>
                                        </div>
                                    </div>
                                    <div className="cli-skill-token-actions">
                                        {item.status === "active" ? (
                                            <Button size="small" icon={<ShieldOff className="size-3.5" aria-hidden="true" />} loading={revokeMutation.isPending && revokeMutation.variables === item.id} onClick={() => confirmRevoke(item)}>
                                                吊销
                                            </Button>
                                        ) : null}
                                        <Button size="small" danger icon={<Trash2 className="size-3.5" aria-hidden="true" />} loading={deleteMutation.isPending && deleteMutation.variables === item.id} onClick={() => confirmDelete(item)}>
                                            删除
                                        </Button>
                                    </div>
                                </div>
                            ))}
                        </div>
                    )}
                </section>

                {/* Live Bearer Token Connectivity Tester (CLI + MCP) */}
                <section className="cli-skill-card" aria-labelledby="cli-tester-heading">
                    <div className="cli-skill-card-header">
                        <div>
                            <h2 id="cli-tester-heading">
                                <Play className="size-4" aria-hidden="true" />
                                CLI &amp; MCP 在线连接测试
                            </h2>
                            <p>
                                使用纯 Bearer Token（不带浏览器 Cookie）同时校验 <code>GET /api/linghua/cli/whoami</code> 与 <code>POST /api/linghua/mcp</code>（<code>initialize</code> + <code>tools/list</code>）。
                            </p>
                        </div>
                    </div>
                    <div className="cli-skill-tester-row">
                        <Input.Password value={testTokenInput} onChange={(e) => setTestTokenInput(e.target.value)} placeholder="粘贴以 lhtv_ 开头的接入密钥..." aria-label="测试用接入密钥" style={{ flex: "1 1 320px" }} onPressEnter={handleVerifyToken} />
                        <Button type="primary" icon={<Play className="size-4" aria-hidden="true" />} loading={verifyMutation.isPending} disabled={verifyMutation.isPending} onClick={handleVerifyToken}>
                            测试 CLI + MCP
                        </Button>
                    </div>
                    {testError ? (
                        <div className="cli-skill-tester-result" role="alert">
                            <span className="cli-skill-tester-summary">
                                <Tag color="error">校验失败</Tag>
                                <span>{testError}</span>
                            </span>
                        </div>
                    ) : null}
                    {testResult ? (
                        <div className="cli-skill-tester-result" role="status" aria-live="polite">
                            <div className="cli-skill-tester-summary">
                                <Tag color="success">CLI + MCP 均正常</Tag>
                                <span>
                                    账号：<strong>{testResult.whoami.user.displayName || testResult.whoami.user.username}</strong> (@{testResult.whoami.user.username})
                                </span>
                                {testResult.whoami.wallet.enabled ? (
                                    <span>
                                        可用积分：<strong>{testResult.whoami.wallet.availableCredits}</strong>
                                    </span>
                                ) : null}
                                <span>
                                    MCP 协议：<strong>{testResult.mcp.protocolVersion}</strong> · 已解锁 <strong>{testResult.mcp.tools.length}</strong> 个工具
                                </span>
                            </div>
                            <div className="cli-skill-token-scopes">
                                {testResult.mcp.tools.map((tool) => (
                                    <Tag key={tool.name}>{tool.name}</Tag>
                                ))}
                            </div>
                            <CodeSnippet
                                label="实时校验结果 JSON（whoami + mcp）"
                                code={JSON.stringify({ whoami: testResult.whoami, mcp: { protocolVersion: testResult.mcp.protocolVersion, serverName: testResult.mcp.serverName, toolCount: testResult.mcp.tools.length } }, null, 2)}
                            />
                        </div>
                    ) : null}
                </section>

                {/* Complete Interactive Usage Guide (MCP + CLI/Skill) */}
                <CliSkillGuideSection origin={origin} brandName={brandName} sampleToken={newlyCreated?.plainToken} sampleImageModel={sampleImageModel} sampleVideoModel={sampleVideoModel} />
            </div>

            {/* Create Token Modal */}
            <AppModal open={createOpen} title="创建外部接入密钥" okText="生成密钥" cancelText="取消" confirmLoading={createMutation.isPending} onOk={handleCreateSubmit} onCancel={() => setCreateOpen(false)} width={580}>
                <div className="flex flex-col gap-4 py-2">
                    <div className="flex flex-col gap-1.5">
                        <label htmlFor="cli-token-name" className="text-sm font-medium">
                            密钥名称
                        </label>
                        <Input id="cli-token-name" value={tokenName} maxLength={60} placeholder="例如：Claude Code - MacBook、Cursor MCP、短剧自动化脚本" onChange={(e) => setTokenName(e.target.value)} onPressEnter={handleCreateSubmit} />
                    </div>

                    <div className="flex flex-col gap-1.5">
                        <div className="flex items-center justify-between gap-2 flex-wrap">
                            <span className="text-sm font-medium">权限范围（Scope）</span>
                            <div className="flex items-center gap-2">
                                <Button size="small" type="link" onClick={() => setSelectedScopes(ALL_SCOPES)}>
                                    全部权限
                                </Button>
                                <Button size="small" type="link" onClick={() => setSelectedScopes(["read", "generate", "assets", "canvas", "drama"])}>
                                    创作与短剧
                                </Button>
                                <Button size="small" type="link" onClick={() => setSelectedScopes(["read", "skills"])}>
                                    仅只读与技能
                                </Button>
                            </div>
                        </div>
                        <div className="cli-skill-scope-grid">
                            {EXTERNAL_SCOPE_OPTIONS.map((opt) => {
                                const checked = selectedScopes.includes(opt.value);
                                return (
                                    <label key={opt.value} className={`cli-skill-scope-option${checked ? " is-checked" : ""}`}>
                                        <Checkbox checked={checked} onChange={() => toggleScope(opt.value)} />
                                        <div>
                                            <div className="cli-skill-scope-option-title">{opt.label}</div>
                                            <div className="cli-skill-scope-option-desc">{opt.description}</div>
                                        </div>
                                    </label>
                                );
                            })}
                        </div>
                    </div>

                    <div className="flex flex-col gap-1.5">
                        <label htmlFor="cli-token-expiry" className="text-sm font-medium">
                            有效期
                        </label>
                        <Select id="cli-token-expiry" value={expiresInDays} options={EXPIRY_OPTIONS} onChange={(val) => setExpiresInDays(val)} />
                    </div>
                </div>
            </AppModal>
        </main>
    );
}
