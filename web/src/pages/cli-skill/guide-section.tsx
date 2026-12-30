import { App, Button, Skeleton, Tag } from "antd";
import { BookOpen, Check, Copy, Download, FileCode2, Plug, ShieldCheck, Terminal } from "lucide-react";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";

import { externalCLIDownloadUrls, fetchSkillMarkdownPreview } from "@/services/api/cli-skill";

type GuideMode = "mcp" | "cli";
type McpClient = "claude-code" | "cursor" | "codex" | "desktop";
type InstallPlatform = "unix" | "windows" | "manual";
type AgentClient = "claude" | "codex" | "cursor" | "generic";

export function CodeSnippet({ label, code, onCopy }: { label: string; code: string; onCopy?: () => void }) {
    const { message } = App.useApp();
    const [copied, setCopied] = useState(false);

    const handleCopy = async () => {
        try {
            await navigator.clipboard.writeText(code);
            setCopied(true);
            message.success("已复制到剪贴板");
            onCopy?.();
            window.setTimeout(() => setCopied(false), 1800);
        } catch {
            message.warning("当前浏览器不支持自动复制，请手动选择复制");
        }
    };

    return (
        <div className="cli-skill-code-block">
            <div className="cli-skill-code-toolbar">
                <span>{label}</span>
                <Button size="small" type="text" icon={copied ? <Check className="size-3.5" aria-hidden="true" /> : <Copy className="size-3.5" aria-hidden="true" />} onClick={() => void handleCopy()}>
                    {copied ? "已复制" : "复制"}
                </Button>
            </div>
            <pre className="cli-skill-code-pre">
                <code>{code}</code>
            </pre>
        </div>
    );
}

const MCP_TOOL_GROUPS = [
    {
        group: "账号、模型与任务 (read / generate)",
        tools: "linghua_whoami, linghua_list_models, linghua_get_model, linghua_generate_media, linghua_list_tasks, linghua_get_task, linghua_cancel_task",
    },
    {
        group: "素材管理 (read / assets)",
        tools: "linghua_list_assets, linghua_list_resources, linghua_get_resource, linghua_import_asset_url",
    },
    {
        group: "画布与节点编辑 (canvas)",
        tools: "linghua_list_canvases, linghua_get_canvas, linghua_batch_canvas, linghua_create_canvas, linghua_add_canvas_node, linghua_update_canvas_node, linghua_delete_canvas_node, linghua_connect_canvas_nodes",
    },
    {
        group: "短剧项目与分镜 (drama)",
        tools: "linghua_list_dramas, linghua_create_drama, linghua_get_drama, linghua_control_drama, linghua_add_drama_episode, linghua_get_drama_episode, linghua_approve_drama_episode, linghua_update_drama_shot, linghua_list_drama_cast, linghua_create_drama_cast, linghua_update_drama_cast",
    },
    {
        group: "平台技能库 (skills)",
        tools: "linghua_list_skills, linghua_get_skill",
    },
];

export const MCP_TOOL_COUNT = MCP_TOOL_GROUPS.reduce((total, group) => total + group.tools.split(",").length, 0);

export function CliSkillGuideSection({ origin, brandName, sampleToken, sampleImageModel, sampleVideoModel }: { origin: string; brandName: string; sampleToken?: string; sampleImageModel?: string; sampleVideoModel?: string }) {
    const [guideMode, setGuideMode] = useState<GuideMode>("mcp");
    const [mcpClient, setMcpClient] = useState<McpClient>("claude-code");
    const [platform, setPlatform] = useState<InstallPlatform>("unix");
    const [agentClient, setAgentClient] = useState<AgentClient>("claude");
    const [showSkillPreview, setShowSkillPreview] = useState(false);

    const downloads = externalCLIDownloadUrls(origin);
    const tokenPlaceholder = sampleToken || "lhtv_你的个人接入密钥";
    const imageModel = sampleImageModel || "<modelKey>";
    const videoModel = sampleVideoModel || "<modelKey>";

    const skillPreviewQuery = useQuery({
        queryKey: ["cli-skill-markdown-preview", origin],
        queryFn: ({ signal }) => fetchSkillMarkdownPreview(signal),
        enabled: showSkillPreview,
        staleTime: 60_000,
    });

    const mcpClientConfigs: Record<McpClient, { title: string; note: string; label: string; code: string; prompt: string }> = {
        "claude-code": {
            title: "Claude Code",
            note: "一条命令注册远程 Streamable HTTP MCP Server，无需本地安装任何包。",
            label: "Claude Code 终端添加 MCP",
            code: `claude mcp add --transport http linghua-tv ${downloads.mcpEndpoint} \\\n  --header "Authorization: Bearer ${tokenPlaceholder}"\n\n# 验证连接\nclaude mcp list`,
            prompt: `调用 linghua-tv 的 MCP 工具：先查我的积分和可用图片模型，再创建一个名为「科幻预告片」的画布并添加剧情文本节点和参考图节点。`,
        },
        cursor: {
            title: "Cursor / Windsurf",
            note: "将以下配置写入全局 ~/.cursor/mcp.json 或项目根目录 .cursor/mcp.json 后刷新 MCP 列表。",
            label: ".cursor/mcp.json 配置",
            code: JSON.stringify(
                {
                    mcpServers: {
                        "linghua-tv": {
                            url: downloads.mcpEndpoint,
                            headers: {
                                Authorization: `Bearer ${tokenPlaceholder}`,
                            },
                        },
                    },
                },
                null,
                2,
            ),
            prompt: `使用 linghua-tv MCP 列出我的短剧项目，帮我查看最新一集的分镜镜头并优化第一镜头的画面提示词。`,
        },
        codex: {
            title: "Codex CLI",
            note: "在 ~/.codex/config.toml 中添加 Streamable HTTP MCP Server（推荐配合环境变量保存密钥）。",
            label: "~/.codex/config.toml 配置",
            code: `export LINGHUA_TOKEN="${tokenPlaceholder}"\n\n# 写入 ~/.codex/config.toml\n[mcp_servers.linghua_tv]\nurl = "${downloads.mcpEndpoint}"\nbearer_token_env_var = "LINGHUA_TOKEN"`,
            prompt: `通过 linghua_tv MCP 查看我的短剧角色设定列表，并新增主角「林夜」的外貌与生图提示词设定。`,
        },
        desktop: {
            title: "Claude Desktop / Cherry Studio / Dify / 通用客户端",
            note: "任意支持 Streamable HTTP MCP（协议 2025-03-26 / 2024-11-05）的客户端，只需填写 Endpoint 与 Authorization 请求头即可零安装接入。",
            label: "通用 Streamable HTTP MCP 参数 & cURL 调试",
            code: `# Endpoint URL:\n${downloads.mcpEndpoint}\n\n# Request Header:\nAuthorization: Bearer ${tokenPlaceholder}\n\n# cURL 手动测试 MCP tools/list:\ncurl -s -X POST ${downloads.mcpEndpoint} \\\n  -H "Authorization: Bearer ${tokenPlaceholder}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'`,
            prompt: `使用 ${brandName} MCP 工具，先创建一个叫「雨夜追击」的短剧草稿，再为它添加主角和雨夜街景设定。`,
        },
    };

    const installCommands: Record<InstallPlatform, { label: string; code: string; note: string }> = {
        unix: {
            label: "macOS / Linux 一键安装（需要 Node.js 18+）",
            code: `curl -fsSL ${downloads.installSh} | bash\n\n# 验证安装\nlinghua --version`,
            note: "将 CLI 安装到 ~/.local/bin/linghua，将完整 Skill 安装到 ~/.agents/skills/linghua-tv/。已有 ~/.claude 时也会安装到 Claude Code。",
        },
        windows: {
            label: "Windows PowerShell 一键安装（需要 Node.js 18+）",
            code: `irm ${downloads.installPs1} | iex\n\n# 如未自动加入 PATH，请将 $HOME\\.local\\bin 加入系统环境变量后重新打开终端\nlinghua --version`,
            note: "将 linghua.mjs 与 linghua.cmd 安装到 %USERPROFILE%\\.local\\bin，并将完整 Skill 安装到 %USERPROFILE%\\.agents\\skills\\linghua-tv。",
        },
        manual: {
            label: "手动下载单文件脚本（零外部依赖）",
            code: `curl -fsSL ${downloads.cliMjs} -o linghua.mjs\nchmod +x linghua.mjs\nnode ./linghua.mjs --help`,
            note: "CLI 基于 Node.js 18+ 原生 fetch / FormData 实现，不依赖任何第三方 npm 包，可直接放进项目仓库或 CI 容器运行。",
        },
    };

    const clientGuides: Record<AgentClient, { title: string; installCmd: string; promptExample: string; pathNote: string }> = {
        claude: {
            title: "Claude Code",
            pathNote: "安装到 ~/.claude/skills/linghua-tv/ 后，新建会话即可自动识别。",
            installCmd: "linghua skill install-self --target claude",
            promptExample: `使用 ${brandName} CLI 帮我生成一张赛博朋克雨夜 16:9 封面保存到 ./cover.png，再创建一个画布把这张图添加为图片节点。`,
        },
        codex: {
            title: "Codex CLI",
            pathNote: "Codex 自动发现 ~/.agents/skills/ 与 ~/.codex/skills/ 下的 SKILL.md。",
            installCmd: `linghua skill install-self --target agents\nlinghua skill install-self --target codex`,
            promptExample: `用 linghua-tv 技能读取本地 ./story.txt 创建短剧项目，新增主角设定并把 ./hero.png 设为角色参考图。`,
        },
        cursor: {
            title: "Cursor / Windsurf",
            pathNote: "全局安装到 ~/.cursor/skills/linghua-tv/。要随项目共享，可将上方 ZIP 解压到仓库的 .agents/skills/ 目录。",
            installCmd: "linghua skill install-self --target cursor",
            promptExample: `参考 linghua-tv Skill，把 ./assets/hero.png 上传并生成 5 秒推镜视频保存到 ./intro.mp4。`,
        },
        generic: {
            title: "Antigravity / OpenClaw / 通用 Agent",
            pathNote: "标准 SKILL.md（含 scripts/linghua.mjs 与 references/api.md）ZIP 包，解压即可导入。",
            installCmd: `curl -fsSL ${downloads.skillBundleZip} -o linghua-tv-skill.zip\nunzip -n linghua-tv-skill.zip -d ~/.agents/skills/`,
            promptExample: `调用 linghua-tv 技能，先运行 linghua whoami --json 确认连接，再帮我拉取平台上的分镜技能到本地目录。`,
        },
    };

    const currentMcp = mcpClientConfigs[mcpClient];
    const currentClient = clientGuides[agentClient];
    const currentInstall = installCommands[platform];

    return (
        <section className="cli-skill-card" aria-labelledby="cli-guide-heading">
            <div className="cli-skill-card-header">
                <div>
                    <h2 id="cli-guide-heading">
                        <BookOpen className="size-4" aria-hidden="true" />
                        完整使用指南
                    </h2>
                    <p>
                        同一把 <code>lhtv_</code> 个人密钥同时支持「远程 MCP Server」和「本地 CLI + Skill」两种接入方式，按你的客户端场景任选其一或同时使用。
                    </p>
                </div>
                <div className="cli-skill-hero-actions">
                    <Button size="small" icon={<FileCode2 className="size-3.5" aria-hidden="true" />} onClick={() => setShowSkillPreview((prev) => !prev)}>
                        {showSkillPreview ? "收起 SKILL.md 预览" : "在线预览 SKILL.md"}
                    </Button>
                    <Button size="small" icon={<Download className="size-3.5" aria-hidden="true" />} href={downloads.skillBundleZip}>
                        下载 Skill 包 (.zip)
                    </Button>
                </div>
            </div>

            {/* Mode Switcher: MCP Server vs CLI + Skill */}
            <div className="cli-skill-tab-bar" role="tablist" aria-label="选择接入模式指南">
                <button type="button" role="tab" aria-selected={guideMode === "mcp"} className={`cli-skill-tab-btn${guideMode === "mcp" ? " is-active" : ""}`} onClick={() => setGuideMode("mcp")}>
                    方式一：MCP Server（零本地安装 · 推荐桌面/对话客户端）
                </button>
                <button type="button" role="tab" aria-selected={guideMode === "cli"} className={`cli-skill-tab-btn${guideMode === "cli" ? " is-active" : ""}`} onClick={() => setGuideMode("cli")}>
                    方式二：CLI + Skill（支持本地文件上传下载与脚本批处理）
                </button>
            </div>

            {showSkillPreview ? (
                <div className="cli-skill-step-body">
                    {skillPreviewQuery.isPending ? (
                        <Skeleton active paragraph={{ rows: 6 }} />
                    ) : skillPreviewQuery.isError ? (
                        <p className="cli-skill-step-desc">加载 SKILL.md 预览失败，请稍后重试或直接点击右侧按钮下载。</p>
                    ) : (
                        <CodeSnippet label="SKILL.md 实时预览（已自动注入当前站点地址）" code={skillPreviewQuery.data || ""} />
                    )}
                </div>
            ) : null}

            {guideMode === "mcp" ? (
                <div className="cli-skill-step-list">
                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            1
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>配置 Streamable HTTP MCP 客户端</h3>
                            <p className="cli-skill-step-desc">{currentMcp.note}</p>
                            <div className="cli-skill-tab-bar" role="tablist" aria-label="选择 MCP 客户端">
                                {(
                                    [
                                        ["claude-code", "Claude Code"],
                                        ["cursor", "Cursor / Windsurf"],
                                        ["codex", "Codex CLI"],
                                        ["desktop", "Claude Desktop / Cherry Studio / 通用"],
                                    ] as const
                                ).map(([key, label]) => (
                                    <button key={key} type="button" role="tab" aria-selected={mcpClient === key} className={`cli-skill-tab-btn${mcpClient === key ? " is-active" : ""}`} onClick={() => setMcpClient(key)}>
                                        {label}
                                    </button>
                                ))}
                            </div>
                            <CodeSnippet label={currentMcp.label} code={currentMcp.code} />
                            <CodeSnippet label={`连接后在 ${currentMcp.title} 中可直接这样对话`} code={currentMcp.prompt} />
                        </div>
                    </div>

                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            2
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>MCP Server 已开放的 {MCP_TOOL_COUNT} 个工具与 4 个资源</h3>
                            <p className="cli-skill-step-desc">
                                服务端会根据当前密钥的 <code>scopes</code> 动态过滤 <code>tools/list</code> 返回结果，只暴露已授权工具，节省上下文 Token 并保障最小权限。同时支持读取 <code>linghua://whoami</code>、<code>linghua://models</code>、
                                <code>linghua://canvases</code>、<code>linghua://dramas</code> 资源。
                            </p>
                            <div className="cli-skill-faq-grid">
                                {MCP_TOOL_GROUPS.map((item) => (
                                    <div key={item.group} className="cli-skill-faq-item">
                                        <h4>{item.group}</h4>
                                        <p>
                                            <code>{item.tools}</code>
                                        </p>
                                    </div>
                                ))}
                            </div>
                        </div>
                    </div>
                </div>
            ) : (
                <div className="cli-skill-step-list">
                    {/* Step 1 */}
                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            1
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>安装 linghua CLI</h3>
                            <p className="cli-skill-step-desc">{currentInstall.note}</p>
                            <div className="cli-skill-tab-bar" role="tablist" aria-label="选择操作系统">
                                {(
                                    [
                                        ["unix", "macOS / Linux"],
                                        ["windows", "Windows PowerShell"],
                                        ["manual", "单文件脚本"],
                                    ] as const
                                ).map(([key, label]) => (
                                    <button key={key} type="button" role="tab" aria-selected={platform === key} className={`cli-skill-tab-btn${platform === key ? " is-active" : ""}`} onClick={() => setPlatform(key)}>
                                        {label}
                                    </button>
                                ))}
                            </div>
                            <CodeSnippet label={currentInstall.label} code={currentInstall.code} />
                        </div>
                    </div>

                    {/* Step 2 */}
                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            2
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>登录并验证接入密钥</h3>
                            <p className="cli-skill-step-desc">
                                在上方创建一个个人密钥后执行登录（凭证以 0600 权限保存在 <code>~/.config/linghua/config.json</code>），或直接通过环境变量 <code>LINGHUA_URL</code> / <code>LINGHUA_TOKEN</code> 注入。
                            </p>
                            <CodeSnippet
                                label="终端登录与验证"
                                code={`linghua auth login --url ${origin} --token ${tokenPlaceholder}\nlinghua whoami\n\n# 无头 / CI 环境可直接用环境变量\nexport LINGHUA_URL="${origin}"\nexport LINGHUA_TOKEN="${tokenPlaceholder}"\nlinghua whoami --json`}
                            />
                        </div>
                    </div>

                    {/* Step 3 */}
                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            3
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>为本地 Agent 安装 Skill</h3>
                            <p className="cli-skill-step-desc">{currentClient.pathNote}</p>
                            <div className="cli-skill-tab-bar" role="tablist" aria-label="选择外部 Agent 客户端">
                                {(
                                    [
                                        ["claude", "Claude Code"],
                                        ["codex", "Codex CLI"],
                                        ["cursor", "Cursor / Windsurf"],
                                        ["generic", "Antigravity / OpenClaw / 通用"],
                                    ] as const
                                ).map(([key, label]) => (
                                    <button key={key} type="button" role="tab" aria-selected={agentClient === key} className={`cli-skill-tab-btn${agentClient === key ? " is-active" : ""}`} onClick={() => setAgentClient(key)}>
                                        {label}
                                    </button>
                                ))}
                            </div>
                            <CodeSnippet label={`${currentClient.title} Skill 安装命令`} code={currentClient.installCmd} />
                            <p className="cli-skill-step-desc">
                                安装命令会补齐 <code>SKILL.md</code>、<code>scripts/linghua.mjs</code> 和 <code>references/api.md</code>。遇到内容冲突时先检查并备份本地修改，确认要替换后再给 <code>install-self</code> 加上 <code>--force</code>。
                            </p>
                            <CodeSnippet label="只读检查各客户端的 Skill 文件与站点版本" code={`linghua skill status\n\n# 离线查看本地版本和缺少的文件\nlinghua skill status --offline`} />
                            <CodeSnippet label={`在 ${currentClient.title} 中可以直接这样对话`} code={currentClient.promptExample} />
                        </div>
                    </div>

                    {/* Step 4 */}
                    <div className="cli-skill-step">
                        <span className="cli-skill-step-index" aria-hidden="true">
                            4
                        </span>
                        <div className="cli-skill-step-body">
                            <h3>常用命令速查（生成 · 画布节点 · 短剧项目 · 技能）</h3>
                            <p className="cli-skill-step-desc">
                                所有命令均可追加 <code>--json</code> 输出标准 JSON。生成或等待任务时，默认每 2.5 秒查询一次，等待时间不限。超时后服务端仍会继续处理，请使用原任务 ID 查询进度，避免重复提交。
                            </p>
                            <div className="cli-skill-command-grid">
                                <CodeSnippet
                                    label="按名称或 ID 搜索模型，核对渠道、默认参数和计价"
                                    code={`linghua models --type image --q "${imageModel}" --json\n\n# 使用同一条结果的 id 和 channelId\nlinghua models get <id> --channel <channelId> --json`}
                                />
                                <CodeSnippet
                                    label="图片 / 视频生成（支持本地参考图直传）"
                                    code={`# 查看可用模型\nlinghua models --type image\n\n# 文生图并下载\nlinghua image "赛博雨夜街头，宽银幕电影感" \\\n  --model ${imageModel} --ratio 16:9 --out ./scene.png\n\n# 图生视频并等待下载\nlinghua video "镜头缓慢推进，微风拂过发丝" \\\n  --model ${videoModel} --ref ./scene.png \\\n  --duration 5 --quality 1080p --out ./clip.mp4`}
                                />
                                <CodeSnippet label="等待已有任务，最多等 10 分钟，每 3 秒查询一次" code="linghua task get <taskId> --wait --timeout 10m --interval 3s --json" />
                                <CodeSnippet
                                    label="搜索与创建画布、增删改节点 / 连线"
                                    code={`# 按标题搜索已有画布\nlinghua canvas list --q "分镜" --page 1 --limit 20 --json\n\n# 1. 创建新画布\nlinghua canvas create "赛博短剧分镜板" --json\n\n# 2. 添加文本节点与图片节点并自动连线\nlinghua canvas add-node <canvasId> --type text --title "开场脚本" --content "雨夜追逐"\nlinghua canvas add-node <canvasId> --type image --title "分镜01" --ref ./scene.png --from <textNodeId>\n\n# 3. 编辑节点内容或坐标 / 删除节点\nlinghua canvas edit-node <canvasId> <nodeId> --title "分镜01-定稿" --x 520 --y 160\nlinghua canvas delete-node <canvasId> <nodeId>`}
                                />
                                <CodeSnippet
                                    label="读取画布摘要、单个节点与批量编辑"
                                    code={`linghua canvas get <canvasId> --mode summary --json\nlinghua canvas get <canvasId> --node <nodeId> --json\n\n# 将下面的 JSON 保存为 batch.json，版本号替换成刚读取的 revision\n{"expectedRevision":3,"operations":[{"type":"create_node","node":{"type":"text","title":"下一镜"}}]}\nlinghua canvas batch <canvasId> --file batch.json --json`}
                                />
                                <CodeSnippet
                                    label="操作短剧项目（分集 · 分镜 · 角色 · 生产控制）"
                                    code={`# 创建短剧（支持直接传本地小说/剧本文件）\nlinghua drama create "霓虹迷城" --file ./story.txt --format novel\n\n# 查看进度 / 启动 / 暂停 / 重试失败\nlinghua drama get <dramaId>\nlinghua drama start <dramaId>\nlinghua drama pause <dramaId>\n\n# 按集号读取，编辑或审批时使用返回的 episode.id\nlinghua drama episode get <dramaId> 2 --json\n\n# 只看场景设定，也可传 character 或 prop\nlinghua drama cast list <dramaId> --kind scene --json\n\n# 管理分集、镜头和角色设定\nlinghua drama episode add <dramaId> --title "第2集" --text "..."\nlinghua drama shot edit <dramaId> <shotId> --dialogue "台词" --image-prompt "画面描述"\nlinghua drama cast add <dramaId> --kind character --name "林夜" --appearance "黑衣短发"\nlinghua drama cast set-image <dramaId> <castId> ./hero.png`}
                                />
                                <CodeSnippet
                                    label="素材上传下载与平台技能拉取"
                                    code={`# 素材管理\nlinghua asset upload ./character.png\nlinghua asset list --kind image --limit 10\n\n# 查找云端文件，包括未加入素材库的文件。用文件的 id 查询详情或下载\nlinghua resource list --kind image --limit 10 --json\nlinghua resource get <resourceId> --json\nlinghua asset download <resourceId> --out ./file.png\n\n# 同步平台技能到本地 Agent\nlinghua skill list --scope public --q "分镜"\nlinghua skill get <skillId>\nlinghua skill pull <skillId>`}
                                />
                            </div>
                        </div>
                    </div>
                </div>
            )}

            <div className="cli-skill-card-header">
                <div>
                    <h2>
                        <ShieldCheck className="size-4" aria-hidden="true" />
                        安全边界与常见问题
                    </h2>
                </div>
                <div className="cli-skill-token-scopes">
                    <Tag icon={<Plug className="size-3" aria-hidden="true" />}>Streamable HTTP MCP</Tag>
                    <Tag icon={<Terminal className="size-3" aria-hidden="true" />}>零依赖 CLI</Tag>
                    <Tag>与网页端共享积分与配额</Tag>
                </div>
            </div>

            <div className="cli-skill-faq-grid">
                <div className="cli-skill-faq-item">
                    <h4>MCP Server 和 CLI 该选哪个？</h4>
                    <p>
                        如果你在用 Claude Desktop、Cherry Studio、Dify 或不想在本地装 Node.js，选 <strong>MCP Server</strong> 填入地址和密钥即可即连即用；如果你在终端写脚本或需要频繁传本地图片/下载视频到硬盘，选 <strong>CLI + Skill</strong> 更高效。
                    </p>
                </div>
                <div className="cli-skill-faq-item">
                    <h4>CLI / MCP 修改画布或短剧后，网页端会同步吗？</h4>
                    <p>
                        会的。画布节点增删改全部走平台正式的 <code>ApplyUserCanvasOperations</code> 变更管线，短剧操作复用同一套短剧业务服务与计费体系，改动会实时持久化并在网页端可见。
                    </p>
                </div>
                <div className="cli-skill-faq-item">
                    <h4>密钥泄露了怎么办？</h4>
                    <p>在上方「接入密钥管理」中点击「吊销」即可立即失效，CLI 与 MCP Server 均会立刻拒绝请求。密钥无法管理其他密钥，也无法访问管理员或修改密码接口。</p>
                </div>
                <div className="cli-skill-faq-item">
                    <h4>为什么 MCP 里看不到短剧或画布工具？</h4>
                    <p>
                        MCP Server 的 <code>tools/list</code> 会按当前密钥的 Scope 自动过滤工具。若需操作画布或短剧，请确保创建密钥时勾选了 <code>canvas</code> 与 <code>drama</code> 权限。
                    </p>
                </div>
            </div>
        </section>
    );
}
