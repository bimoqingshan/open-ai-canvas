import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router";
import { StudioFeaturedSkills } from "../src/components/home/studio-project-grid";
import { MediaParseResult } from "../src/pages/workbench/media-parse-result";
import { mediaParseQuery, type ParsedWork, type ParserConfig } from "../src/services/api/media-parse";

test("首页快捷入口同时受解析总开关和首页开关控制", () => {
    const render = (enabled: boolean, home: boolean) => {
        const client = new QueryClient();
        client.setQueryData<ParserConfig>(mediaParseQuery.queryKey, { enabled, home, platforms: [], priceMicrocredits: 0 });
        return renderToStaticMarkup(
            <MemoryRouter>
                <QueryClientProvider client={client}>
                    <StudioFeaturedSkills />
                </QueryClientProvider>
            </MemoryRouter>,
        );
    };
    expect(render(false, true)).not.toContain("/toolbox/media-parse");
    expect(render(true, false)).not.toContain("/toolbox/media-parse");
    const enabled = render(true, true);
    expect(enabled).toContain('href="/toolbox/media-parse"');
    expect(enabled).toContain('href="/skills"');
});

const base: ParsedWork = { platform: "抖音", title: "", description: "", author: "", authorId: "", chargedMicrocredits: 0, preview: false, items: [] };
test("只返回试听时不展示音频下载或收费提示", () => {
    const work: ParsedWork = { ...base, preview: true, items: [{ kind: "audio", url: "https://cdn.example.org/preview" }] };
    const html = renderToStaticMarkup(<MediaParseResult work={work} />);
    expect(html).toContain("本次未扣积分");
    expect(html).toContain("试听片段");
    expect(html).not.toContain("下载音频");
});

test("多图、实况照片与字幕展示实际扣费和导出操作", () => {
    const work: ParsedWork = {
        ...base,
        chargedMicrocredits: 100000,
        items: [
            { kind: "image", url: "https://cdn.example.org/one.jpg", liveUrl: "https://cdn.example.org/live.mp4" },
            { kind: "image", url: "https://cdn.example.org/two.jpg" },
        ],
        subtitles: [{ start: 0, end: 2.1, text: "字幕内容" }],
    };
    const html = renderToStaticMarkup(<MediaParseResult work={work} />);
    expect(html).toContain("已扣除 0.1 积分");
    expect(html).toContain("打包下载 2 张图片");
    expect(html).toContain("LIVE 实况");
    expect(html).toContain("下载 SRT");
});
