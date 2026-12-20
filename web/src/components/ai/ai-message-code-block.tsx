import { useEffect, useRef, useState, type ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import "@/styles/features/ai-markdown.css";

type AiMessageCodeBlockProps = {
    children?: ReactNode;
    className?: string;
    isStreaming?: boolean;
};

type ShikiHighlighter = Awaited<ReturnType<typeof import("shiki/core").createHighlighterCore>>;

let highlighterPromise: Promise<ShikiHighlighter> | null = null;
const loadedLangPromises = new Map<string, Promise<void>>();

const SHIKI_LANG_LOADERS: Record<string, () => Promise<{ default: unknown }>> = {
    javascript: () => import("shiki/langs/javascript.mjs"),
    typescript: () => import("shiki/langs/typescript.mjs"),
    jsx: () => import("shiki/langs/jsx.mjs"),
    tsx: () => import("shiki/langs/tsx.mjs"),
    json: () => import("shiki/langs/json.mjs"),
    html: () => import("shiki/langs/html.mjs"),
    css: () => import("shiki/langs/css.mjs"),
    scss: () => import("shiki/langs/scss.mjs"),
    bash: () => import("shiki/langs/bash.mjs"),
    shellscript: () => import("shiki/langs/shellscript.mjs"),
    python: () => import("shiki/langs/python.mjs"),
    sql: () => import("shiki/langs/sql.mjs"),
    markdown: () => import("shiki/langs/markdown.mjs"),
    yaml: () => import("shiki/langs/yaml.mjs"),
    diff: () => import("shiki/langs/diff.mjs"),
    xml: () => import("shiki/langs/xml.mjs"),
    java: () => import("shiki/langs/java.mjs"),
    go: () => import("shiki/langs/go.mjs"),
    rust: () => import("shiki/langs/rust.mjs"),
    c: () => import("shiki/langs/c.mjs"),
    cpp: () => import("shiki/langs/cpp.mjs"),
    csharp: () => import("shiki/langs/csharp.mjs"),
    ruby: () => import("shiki/langs/ruby.mjs"),
    php: () => import("shiki/langs/php.mjs"),
    kotlin: () => import("shiki/langs/kotlin.mjs"),
    swift: () => import("shiki/langs/swift.mjs"),
    docker: () => import("shiki/langs/docker.mjs"),
};

/** 用户常见语言写法 → shiki 语言名；未知语言回退纯文本（无高亮但外壳不变）。 */
const LANGUAGE_ALIASES: Record<string, string> = {
    sh: "shellscript",
    shell: "shellscript",
    zsh: "shellscript",
    js: "javascript",
    mjs: "javascript",
    cjs: "javascript",
    ts: "typescript",
    mts: "typescript",
    py: "python",
    yml: "yaml",
    md: "markdown",
    mdx: "markdown",
    rb: "ruby",
    rs: "rust",
    go: "go",
    "c++": "cpp",
    "c#": "csharp",
    cs: "csharp",
    kt: "kotlin",
    dockerfile: "docker",
    text: "text",
};

function loadHighlighter(): Promise<ShikiHighlighter> {
    if (!highlighterPromise) {
        highlighterPromise = Promise.all([import("shiki/core"), import("shiki/engine/javascript"), import("shiki/themes/github-light.mjs"), import("shiki/themes/github-dark.mjs")])
            .then(([{ createHighlighterCore }, { createJavaScriptRegexEngine }, githubLight, githubDark]) =>
                createHighlighterCore({
                    langs: [],
                    themes: [githubLight.default, githubDark.default],
                    engine: createJavaScriptRegexEngine(),
                }),
            )
            .catch((error) => {
                // 失败时清空单例缓存，避免一次网络抖动导致整页代码高亮永久失效。
                highlighterPromise = null;
                throw error;
            });
    }
    return highlighterPromise;
}

async function ensureHighlighterLang(highlighter: ShikiHighlighter, lang: string): Promise<string> {
    if (lang === "text" || !SHIKI_LANG_LOADERS[lang]) return "text";
    if (highlighter.getLoadedLanguages().includes(lang)) return lang;
    let pending = loadedLangPromises.get(lang);
    if (!pending) {
        pending = SHIKI_LANG_LOADERS[lang]()
            .then((mod) => highlighter.loadLanguage(mod.default as Parameters<ShikiHighlighter["loadLanguage"]>[0]))
            .catch((error) => {
                loadedLangPromises.delete(lang);
                throw error;
            });
        loadedLangPromises.set(lang, pending);
    }
    await pending;
    return lang;
}

function collectText(node: ReactNode): string {
    if (node == null || typeof node === "boolean") return "";
    if (typeof node === "string" || typeof node === "number") return String(node);
    if (Array.isArray(node)) return node.map(collectText).join("");
    if (typeof node === "object" && "props" in node) {
        return collectText((node.props as { children?: ReactNode }).children);
    }
    return "";
}

function detectLanguage(children: ReactNode, ownClassName?: string): string {
    const pattern = /language-([^\s]+)/;
    const own = typeof ownClassName === "string" ? ownClassName.match(pattern) : null;
    if (own) return own[1];
    const first = Array.isArray(children) ? children[0] : children;
    if (first && typeof first === "object" && "props" in first) {
        const className = (first.props as { className?: unknown }).className;
        const match = typeof className === "string" ? className.match(pattern) : null;
        if (match) return match[1];
    }
    return "";
}

/**
 * 自研代码块：语言标签 + 复制按钮 + 统一圆角/边框/底色；
 * 消息结束后用 shiki 对代码上色（懒加载，github-light/dark 双主题 CSS 变量，
 * 由 .dark 类切换），流式期间保持单色避免逐帧闪烁。
 */
export function AiMessageCodeBlock({ children, className, isStreaming = false, ...props }: AiMessageCodeBlockProps) {
    const [copied, setCopied] = useState(false);
    const [highlightHtml, setHighlightHtml] = useState<string | null>(null);
    const timerRef = useRef<number | undefined>(undefined);
    const codeText = collectText(children);
    const language = detectLanguage(children, className).toLowerCase();

    useEffect(() => {
        if (isStreaming || !codeText.trim()) {
            setHighlightHtml(null);
            return;
        }
        let cancelled = false;
        const timer = window.setTimeout(() => {
            void loadHighlighter()
                .then(async (highlighter) => {
                    if (cancelled) return;
                    const candidate = LANGUAGE_ALIASES[language] ?? (SHIKI_LANG_LOADERS[language] ? language : "text");
                    const lang = await ensureHighlighterLang(highlighter, candidate);
                    if (cancelled) return;
                    const html = highlighter.codeToHtml(codeText.trimEnd(), {
                        lang,
                        themes: { light: "github-light", dark: "github-dark" },
                        defaultColor: false,
                        cssVariablePrefix: "--shiki-",
                    });
                    if (!cancelled) setHighlightHtml(html);
                })
                .catch(() => {});
        }, 120);
        return () => {
            cancelled = true;
            window.clearTimeout(timer);
        };
    }, [codeText, language, isStreaming]);

    useEffect(() => () => window.clearTimeout(timerRef.current), []);

    const handleCopy = () => {
        const payload = codeText.trimEnd();
        void navigator.clipboard?.writeText(payload).catch(() => {});
        setCopied(true);
        window.clearTimeout(timerRef.current);
        timerRef.current = window.setTimeout(() => setCopied(false), 1600);
    };

    return (
        <div className="ai-message-codeblock">
            <div className="ai-message-codeblock-header">
                <span className="ai-message-codeblock-lang">{language || "code"}</span>
                <button type="button" className="ai-message-codeblock-copy" aria-label={copied ? "已复制" : "复制代码"} onClick={handleCopy}>
                    {copied ? <Check /> : <Copy />}
                    <span>{copied ? "已复制" : "复制"}</span>
                </button>
            </div>
            {highlightHtml ? (
                <div className="ai-message-codeblock-pre" dangerouslySetInnerHTML={{ __html: highlightHtml }} />
            ) : (
                <pre {...props} className="ai-message-codeblock-pre">
                    {children}
                </pre>
            )}
        </div>
    );
}
