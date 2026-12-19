import { lazy, memo, Suspense } from "react";
import type { Components } from "react-markdown";

const ReactMarkdownGfm = lazy(async () => {
    const [{ default: ReactMarkdown }, { default: remarkGfm }] = await Promise.all([import("react-markdown"), import("remark-gfm")]);
    const remarkPlugins = [remarkGfm];
    const MarkdownWithGfm = memo(function MarkdownWithGfm({ content, components }: { content: string; components?: Components }) {
        return (
            <ReactMarkdown remarkPlugins={remarkPlugins} components={components}>
                {content}
            </ReactMarkdown>
        );
    });
    return { default: MarkdownWithGfm };
});

export const LazyGfmMarkdown = memo(function LazyGfmMarkdown({ content, components }: { content: string; components?: Components }) {
    return (
        <Suspense fallback={<div className="whitespace-pre-wrap text-sm opacity-75">{content}</div>}>
            <ReactMarkdownGfm content={content} components={components} />
        </Suspense>
    );
});
