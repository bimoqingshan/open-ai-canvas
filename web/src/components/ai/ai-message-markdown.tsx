import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { memo, useMemo } from "react";
import { AiMessageCodeBlock } from "./ai-message-code-block";

import "@/styles/features/ai-markdown.css";

const REMARK_PLUGINS = [remarkGfm];

/** Close dangling triple-backtick code fences while streaming so blocks render cleanly mid-stream. */
function closeIncompleteCodeFence(source: string): string {
    const matches = source.match(/^ {0,3}(`{3,}|~{3,})/gm);
    if (!matches || matches.length % 2 === 0) return source;
    const lastFence = matches[matches.length - 1].trimStart();
    const char = lastFence[0];
    return `${source}\n${char.repeat(lastFence.length)}`;
}

type AIMessageMarkdownProps = {
    children: string;
    isStreaming?: boolean;
    streamingAnimation?: "word" | "char" | "none";
    className?: string;
    /** 仅覆盖当前调用方需要定制的 Markdown 渲染器，默认渲染行为保持不变。 */
    components?: Components;
};

function buildComponents(isStreaming: boolean): Components {
    return {
        h1: ({ children, ...props }) => (
            <h2 {...props} className="ai-message-markdown-heading ai-message-markdown-heading-1">
                {children}
            </h2>
        ),
        h2: ({ children, ...props }) => (
            <h3 {...props} className="ai-message-markdown-heading ai-message-markdown-heading-2">
                {children}
            </h3>
        ),
        h3: ({ children, ...props }) => (
            <h4 {...props} className="ai-message-markdown-heading ai-message-markdown-heading-3">
                {children}
            </h4>
        ),
        h4: ({ children, ...props }) => (
            <h5 {...props} className="ai-message-markdown-heading ai-message-markdown-heading-4">
                {children}
            </h5>
        ),
        p: ({ children, ...props }) => (
            <p {...props} className="ai-message-markdown-paragraph">
                {children}
            </p>
        ),
        ul: ({ children, ...props }) => (
            <ul {...props} className="ai-message-markdown-list ai-message-markdown-list-unordered">
                {children}
            </ul>
        ),
        ol: ({ children, ...props }) => (
            <ol {...props} className="ai-message-markdown-list ai-message-markdown-list-ordered">
                {children}
            </ol>
        ),
        li: ({ children, ...props }) => (
            <li {...props} className="ai-message-markdown-list-item">
                {children}
            </li>
        ),
        blockquote: ({ children, ...props }) => (
            <blockquote {...props} className="ai-message-markdown-blockquote">
                {children}
            </blockquote>
        ),
        pre: ({ children, ...props }) => (
            <AiMessageCodeBlock isStreaming={isStreaming} {...props}>
                {children}
            </AiMessageCodeBlock>
        ),
        code: ({ children, className, ...props }) => (
            <code {...props} className={`ai-message-markdown-code ${className || ""}`.trim()}>
                {children}
            </code>
        ),
        a: ({ children, ...props }) => (
            <a {...props} className="ai-message-markdown-link" target="_blank" rel="noreferrer">
                {children}
            </a>
        ),
        img: ({ alt, ...props }) => <img {...props} alt={alt || ""} className="ai-message-markdown-image" loading="lazy" />,
        hr: (props) => <hr {...props} className="ai-message-markdown-rule" />,
        table: ({ children, ...props }) => (
            <div className="ai-message-markdown-table-wrap">
                <table {...props} className="ai-message-markdown-table">
                    {children}
                </table>
            </div>
        ),
        th: ({ children, ...props }) => (
            <th {...props} className="ai-message-markdown-table-cell ai-message-markdown-table-header">
                {children}
            </th>
        ),
        td: ({ children, ...props }) => (
            <td {...props} className="ai-message-markdown-table-cell">
                {children}
            </td>
        ),
        input: ({ ...props }) => <input {...props} className="ai-message-markdown-task" disabled />,
    };
}

const staticComponents = buildComponents(false);
const streamingComponents = buildComponents(true);

export const AIMessageMarkdown = memo(function AIMessageMarkdown({ children, isStreaming = false, className = "", components }: AIMessageMarkdownProps) {
    const mergedComponents = useMemo(() => {
        const base = isStreaming ? streamingComponents : staticComponents;
        return components ? { ...base, ...components } : base;
    }, [components, isStreaming]);
    const content = useMemo(() => (isStreaming ? closeIncompleteCodeFence(children) : children), [children, isStreaming]);
    if (!children.trim()) return null;
    return (
        <div className={`ai-message-markdown ${isStreaming ? "ai-message-markdown-streaming" : ""} ${className}`.trim()} dir="auto">
            <ReactMarkdown remarkPlugins={REMARK_PLUGINS} skipHtml components={mergedComponents}>
                {content}
            </ReactMarkdown>
        </div>
    );
});
