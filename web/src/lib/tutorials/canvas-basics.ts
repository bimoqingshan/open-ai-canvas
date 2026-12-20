export type CanvasTutorialEpisode = {
    id: string;
    index: number;
    chapterId: string;
    chapterBadge: string;
    chapterTitle: string;
    code: string;
    title: string;
    subtitle: string;
    durationSeconds: number;
    videoUrl: string;
    posterUrl: string;
};

export type CanvasTutorialChapter = {
    id: string;
    badge: string;
    title: string;
    description: string;
    coverUrl: string;
    episodeIds: string[];
};

export const CANVAS_BASICS_COURSE_ID = "canvas-basics";
export const CANVAS_BASICS_ROUTE = "/linghua/guide";

const TUTORIAL_CDN_BASE_URL = (import.meta.env.VITE_TUTORIAL_CDN_BASE_URL ?? "").trim().replace(/\/+$/, "");

export function resolveTutorialAssetUrl(path: string): string {
    if (!TUTORIAL_CDN_BASE_URL || /^https?:\/\//i.test(path)) return path;
    return `${TUTORIAL_CDN_BASE_URL}${path.startsWith("/") ? path : `/${path}`}`;
}

export const CANVAS_BASICS_COVER_URL = resolveTutorialAssetUrl("/tutorials/canvas-basics/cover.webp");

export const CANVAS_BASICS_EPISODES: CanvasTutorialEpisode[] = (
    [
        {
            id: "00-intro",
            index: 1,
            chapterId: "intro",
            chapterBadge: "先导",
            chapterTitle: "先导 · 认识画布",
            code: "先导",
            title: "画布能帮你做什么",
            subtitle: "看清楚画布长什么样，再动手：画布、节点、连线，五步走完就是一条片子。",
            durationSeconds: 60,
            videoUrl: "/tutorials/canvas-basics/00-intro.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/00-intro.webp",
        },
        {
            id: "01-1-create-canvas",
            index: 2,
            chapterId: "chapter-1",
            chapterBadge: "CH.01",
            chapterTitle: "第一章 · 上手画布",
            code: "1-1",
            title: "新建你的第一张画布",
            subtitle: "这一节学完，你会新建画布、修改名称，并随时在工作区找回来。",
            durationSeconds: 67,
            videoUrl: "/tutorials/canvas-basics/01-1-create-canvas.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/01-1-create-canvas.webp",
        },
        {
            id: "01-2-five-nodes",
            index: 3,
            chapterId: "chapter-1",
            chapterBadge: "CH.01",
            chapterTitle: "第一章 · 上手画布",
            code: "1-2",
            title: "画布上的五种节点",
            subtitle: "快速认识文本、表格、图片、视频、音频五类核心节点，一个方块只做一件事。",
            durationSeconds: 51,
            videoUrl: "/tutorials/canvas-basics/01-2-five-nodes.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/01-2-five-nodes.webp",
        },
        {
            id: "01-3-connect-nodes",
            index: 4,
            chapterId: "chapter-1",
            chapterBadge: "CH.01",
            chapterTitle: "第一章 · 上手画布",
            code: "1-3",
            title: "连线：上一步交给下一步",
            subtitle: "理解节点间的连线逻辑——连线决定下游节点读取哪些上游信息。",
            durationSeconds: 45,
            videoUrl: "/tutorials/canvas-basics/01-3-connect-nodes.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/01-3-connect-nodes.webp",
        },
        {
            id: "01-4-zoom-pan-reset",
            index: 5,
            chapterId: "chapter-1",
            chapterBadge: "CH.01",
            chapterTitle: "第一章 · 上手画布",
            code: "1-4",
            title: "缩放、平移、找回来",
            subtitle: "画布无限大，学会缩放视图、拖动画布以及一键回到全部节点。",
            durationSeconds: 45,
            videoUrl: "/tutorials/canvas-basics/01-4-zoom-pan-reset.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/01-4-zoom-pan-reset.webp",
        },
        {
            id: "02-1-choose-style",
            index: 6,
            chapterId: "chapter-2",
            chapterBadge: "CH.02",
            chapterTitle: "第二章 · 第一次生成",
            code: "2-1",
            title: "第一步：选画风",
            subtitle: "一条片子从头到尾只用一种视觉基调，先定好画风再往下展开。",
            durationSeconds: 54,
            videoUrl: "/tutorials/canvas-basics/02-1-choose-style.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/02-1-choose-style.webp",
        },
        {
            id: "02-2-write-synopsis",
            index: 7,
            chapterId: "chapter-2",
            chapterBadge: "CH.02",
            chapterTitle: "第二章 · 第一次生成",
            code: "2-2",
            title: "第二步：写故事梗概",
            subtitle: "用三句话把核心情节说清楚，为后续拆解分镜表提供明确上下文。",
            durationSeconds: 60,
            videoUrl: "/tutorials/canvas-basics/02-2-write-synopsis.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/02-2-write-synopsis.webp",
        },
        {
            id: "02-3-generate-storyboard",
            index: 8,
            chapterId: "chapter-2",
            chapterBadge: "CH.02",
            chapterTitle: "第二章 · 第一次生成",
            code: "2-3",
            title: "第三步：生成分镜表",
            subtitle: "把画风与故事梗概连进分镜表，一镜一行、五列说清每个镜头。",
            durationSeconds: 70,
            videoUrl: "/tutorials/canvas-basics/02-3-generate-storyboard.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/02-3-generate-storyboard.webp",
        },
        {
            id: "02-4-generate-frames",
            index: 9,
            chapterId: "chapter-2",
            chapterBadge: "CH.02",
            chapterTitle: "第二章 · 第一次生成",
            code: "2-4",
            title: "第四步：出分镜图",
            subtitle: "先出图再出视频，逐镜确认构图、人物和光影是否符合预期。",
            durationSeconds: 62,
            videoUrl: "/tutorials/canvas-basics/02-4-generate-frames.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/02-4-generate-frames.webp",
        },
        {
            id: "03-1-image-to-video",
            index: 10,
            chapterId: "chapter-3",
            chapterBadge: "CH.03",
            chapterTitle: "第三章 · 让画面动起来",
            code: "3-1",
            title: "图生视频",
            subtitle: "想让视频精准对准这一镜，先把分镜图连上并加入参考素材。",
            durationSeconds: 58,
            videoUrl: "/tutorials/canvas-basics/03-1-image-to-video.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/03-1-image-to-video.webp",
        },
        {
            id: "03-2-camera-duration",
            index: 11,
            chapterId: "chapter-3",
            chapterBadge: "CH.03",
            chapterTitle: "第三章 · 让画面动起来",
            code: "3-2",
            title: "运镜与时长",
            subtitle: "画面怎么动、节奏怎么控，用清晰的提示词与时长参数精准表达。",
            durationSeconds: 55,
            videoUrl: "/tutorials/canvas-basics/03-2-camera-duration.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/03-2-camera-duration.webp",
        },
        {
            id: "03-3-voice-sfx",
            index: 12,
            chapterId: "chapter-3",
            chapterBadge: "CH.03",
            chapterTitle: "第三章 · 让画面动起来",
            code: "3-3",
            title: "配音与音效",
            subtitle: "声音也是画布上的一个方块，为画面补齐台词配音与氛围音效。",
            durationSeconds: 57,
            videoUrl: "/tutorials/canvas-basics/03-3-voice-sfx.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/03-3-voice-sfx.webp",
        },
        {
            id: "05-cleanup-canvas",
            index: 13,
            chapterId: "outro",
            chapterBadge: "收尾",
            chapterTitle: "收尾 · 画布整理",
            code: "收尾",
            title: "画布乱了怎么办",
            subtitle: "节点越做越多也不怕，掌握三招快速整理布局、保持画布清晰有序。",
            durationSeconds: 48,
            videoUrl: "/tutorials/canvas-basics/05-cleanup-canvas.mp4",
            posterUrl: "/tutorials/canvas-basics/posters/05-cleanup-canvas.webp",
        },
    ] as CanvasTutorialEpisode[]
).map((episode) => ({
    ...episode,
    videoUrl: resolveTutorialAssetUrl(episode.videoUrl),
    posterUrl: resolveTutorialAssetUrl(episode.posterUrl),
}));

export const CANVAS_BASICS_CHAPTERS: CanvasTutorialChapter[] = (
    [
        {
            id: "intro",
            badge: "先导",
            title: "画布能帮你做什么",
            description: "60 秒全局俯瞰无限画布：认识节点与连线协作方式，看清从想法到成片的五步路径。",
            coverUrl: "/tutorials/canvas-basics/chapters/ch-intro.webp",
            episodeIds: ["00-intro"],
        },
        {
            id: "chapter-1",
            badge: "第一章",
            title: "上手画布",
            description: "从新建第一张画布开始，掌握五种基础节点、连线传参以及缩放平移找回视图的基本功。",
            coverUrl: "/tutorials/canvas-basics/chapters/ch-01.webp",
            episodeIds: ["01-1-create-canvas", "01-2-five-nodes", "01-3-connect-nodes", "01-4-zoom-pan-reset"],
        },
        {
            id: "chapter-2",
            badge: "第二章",
            title: "第一次生成",
            description: "用一个完整案例跑通前四步：定画风、写故事梗概、生成结构化分镜表并产出稳定分镜图。",
            coverUrl: "/tutorials/canvas-basics/chapters/ch-02.webp",
            episodeIds: ["02-1-choose-style", "02-2-write-synopsis", "02-3-generate-storyboard", "02-4-generate-frames"],
        },
        {
            id: "chapter-3",
            badge: "第三章",
            title: "让画面动起来",
            description: "把分镜图连入视频节点，控制运镜节奏与镜头时长，再搭配配音与音效完成视听输出。",
            coverUrl: "/tutorials/canvas-basics/chapters/ch-03.webp",
            episodeIds: ["03-1-image-to-video", "03-2-camera-duration", "03-3-voice-sfx"],
        },
        {
            id: "outro",
            badge: "收尾",
            title: "画布乱了怎么办",
            description: "项目做大、节点变多时的三招实用整理技巧，让整张创作画布始终一目了然。",
            coverUrl: "/tutorials/canvas-basics/chapters/ch-05.webp",
            episodeIds: ["05-cleanup-canvas"],
        },
    ] as CanvasTutorialChapter[]
).map((chapter) => ({
    ...chapter,
    coverUrl: resolveTutorialAssetUrl(chapter.coverUrl),
}));

export const CANVAS_BASICS_TOTAL_SECONDS = CANVAS_BASICS_EPISODES.reduce((total, ep) => total + ep.durationSeconds, 0);

export function formatTutorialDuration(seconds: number): string {
    const safe = Math.max(0, Math.round(seconds));
    const mins = Math.floor(safe / 60);
    const secs = safe % 60;
    return `${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
}

export function formatTutorialMinutes(seconds: number): string {
    const mins = Math.max(1, Math.round(seconds / 60));
    return `约 ${mins} 分钟`;
}
