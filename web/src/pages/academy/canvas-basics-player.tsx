import { CheckCircle2, ChevronLeft, ChevronRight, Compass, Pause, Play, RotateCcw, Sparkles } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router";

import { CANVAS_BASICS_CHAPTERS, CANVAS_BASICS_EPISODES, CANVAS_BASICS_TOTAL_SECONDS, formatTutorialDuration, formatTutorialMinutes, type CanvasTutorialChapter, type CanvasTutorialEpisode } from "@/lib/tutorials/canvas-basics";
import { markEpisodeWatched, useCanvasBasicsProgress } from "@/lib/tutorials/guide-onboarding";
import { useUserStore } from "@/stores/use-user-store";
import "./canvas-basics-player.css";

const PLAYBACK_RATES = [1, 1.25, 1.5, 2] as const;

export function CanvasBasicsPlayer() {
    const [searchParams, setSearchParams] = useSearchParams();
    const userId = useUserStore((state) => state.user?.id);
    const { watchedIds, watchedCount, totalCount } = useCanvasBasicsProgress(userId);
    const pageRef = useRef<HTMLElement>(null);
    const videoRef = useRef<HTMLVideoElement>(null);
    const activeRowRef = useRef<HTMLButtonElement>(null);
    const shouldAutoPlayRef = useRef(false);

    const [isPlaying, setIsPlaying] = useState(false);
    const [hasEnded, setHasEnded] = useState(false);
    const [autoAdvance, setAutoAdvance] = useState(true);
    const [playbackRate, setPlaybackRate] = useState<(typeof PLAYBACK_RATES)[number]>(1);

    const episodeById = useMemo(() => new Map(CANVAS_BASICS_EPISODES.map((ep) => [ep.id, ep])), []);
    const watchedSet = useMemo(() => new Set(watchedIds), [watchedIds]);

    const requestedEpId = searchParams.get("ep");
    const activeEpisode: CanvasTutorialEpisode = useMemo(() => {
        if (requestedEpId && episodeById.has(requestedEpId)) {
            return episodeById.get(requestedEpId)!;
        }
        return CANVAS_BASICS_EPISODES[0];
    }, [episodeById, requestedEpId]);

    const activeIndex = activeEpisode.index - 1;
    const prevEpisode = activeIndex > 0 ? CANVAS_BASICS_EPISODES[activeIndex - 1] : null;
    const nextEpisode = activeIndex < CANVAS_BASICS_EPISODES.length - 1 ? CANVAS_BASICS_EPISODES[activeIndex + 1] : null;

    const markWatched = useCallback(
        (id: string) => {
            markEpisodeWatched(id, userId);
        },
        [userId],
    );

    const selectEpisode = useCallback(
        (episodeId: string, options?: { autoplay?: boolean; scrollTop?: boolean }) => {
            if (!episodeById.has(episodeId)) return;
            const isSame = episodeId === activeEpisode.id;
            setHasEnded(false);
            if (isSame) {
                const video = videoRef.current;
                if (video && options?.autoplay) {
                    if (video.ended) video.currentTime = 0;
                    void video.play().catch(() => undefined);
                }
            } else {
                shouldAutoPlayRef.current = Boolean(options?.autoplay);
                setSearchParams(
                    (current) => {
                        const next = new URLSearchParams(current);
                        next.set("ep", episodeId);
                        return next;
                    },
                    { replace: false },
                );
            }
            if (options?.scrollTop) {
                pageRef.current?.scrollTo({ top: 0, behavior: "smooth" });
            }
        },
        [activeEpisode.id, episodeById, setSearchParams],
    );

    useEffect(() => {
        const video = videoRef.current;
        if (!video) return;
        video.defaultPlaybackRate = playbackRate;
        video.playbackRate = playbackRate;
    }, [playbackRate, activeEpisode.id]);

    useEffect(() => {
        const video = videoRef.current;
        if (!video) return;
        setIsPlaying(false);
        setHasEnded(false);
        video.defaultPlaybackRate = playbackRate;
        video.playbackRate = playbackRate;
        if (shouldAutoPlayRef.current) {
            shouldAutoPlayRef.current = false;
            void video.play().catch(() => undefined);
        }
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [activeEpisode.id]);

    useEffect(() => {
        activeRowRef.current?.scrollIntoView({ block: "nearest", behavior: "smooth" });
    }, [activeEpisode.id]);

    const togglePlay = () => {
        const video = videoRef.current;
        if (!video) return;
        if (video.paused || video.ended) {
            if (video.ended) video.currentTime = 0;
            void video.play().catch(() => undefined);
        } else {
            video.pause();
        }
    };

    const handleTimeUpdate = () => {
        const video = videoRef.current;
        if (!video || !Number.isFinite(video.duration) || video.duration <= 0) return;
        if (video.currentTime / video.duration >= 0.75) {
            markWatched(activeEpisode.id);
        }
    };

    const handleEnded = () => {
        setIsPlaying(false);
        setHasEnded(true);
        markWatched(activeEpisode.id);
        if (autoAdvance && nextEpisode) {
            selectEpisode(nextEpisode.id, { autoplay: true });
        }
    };

    const openChapter = (chapter: CanvasTutorialChapter) => {
        const nextUnwatched = chapter.episodeIds.find((id) => !watchedSet.has(id)) || chapter.episodeIds[0];
        selectEpisode(nextUnwatched, { autoplay: true, scrollTop: true });
    };

    return (
        <main className="canvas-tutorial-page" ref={pageRef} aria-labelledby="canvas-tutorial-episode-title">
            <div className="canvas-tutorial-shell">
                <header className="canvas-tutorial-topbar">
                    <div className="canvas-tutorial-page-heading">
                        <span className="canvas-tutorial-heading-icon" aria-hidden="true">
                            <Compass />
                        </span>
                        <div>
                            <strong className="canvas-tutorial-heading-title">操作指引</strong>
                            <span className="canvas-tutorial-heading-sub">画布入门基础视频教程</span>
                        </div>
                    </div>
                    <div className="canvas-tutorial-topbar-meta">
                        <span className="canvas-tutorial-series-pill">
                            {CANVAS_BASICS_CHAPTERS.length} 个章节 · {totalCount} 集
                        </span>
                        <span className="canvas-tutorial-progress-text">
                            已学 {watchedCount} / {totalCount} 节 · {formatTutorialMinutes(CANVAS_BASICS_TOTAL_SECONDS)}
                        </span>
                    </div>
                </header>

                <section className="canvas-tutorial-stage" aria-label="教程视频播放器与章节目录">
                    <div className="canvas-tutorial-video-column">
                        <div className="canvas-tutorial-video-frame">
                            <video
                                ref={videoRef}
                                key={activeEpisode.id}
                                className="canvas-tutorial-video"
                                src={activeEpisode.videoUrl}
                                poster={activeEpisode.posterUrl}
                                width={1920}
                                height={1080}
                                controls
                                playsInline
                                preload="metadata"
                                onPlay={() => {
                                    setIsPlaying(true);
                                    setHasEnded(false);
                                }}
                                onPause={() => setIsPlaying(false)}
                                onTimeUpdate={handleTimeUpdate}
                                onEnded={handleEnded}
                            />
                        </div>

                        <div className="canvas-tutorial-player-bar">
                            <div className="canvas-tutorial-nav-controls">
                                <button type="button" className="canvas-tutorial-ghost-btn" disabled={!prevEpisode} onClick={() => prevEpisode && selectEpisode(prevEpisode.id, { autoplay: true })}>
                                    <ChevronLeft aria-hidden="true" />
                                    上一节
                                </button>
                                <button type="button" className="canvas-tutorial-ghost-btn" disabled={!nextEpisode} onClick={() => nextEpisode && selectEpisode(nextEpisode.id, { autoplay: true })}>
                                    下一节
                                    <ChevronRight aria-hidden="true" />
                                </button>
                            </div>

                            <div className="canvas-tutorial-playback-tools">
                                <div className="canvas-tutorial-rate-group" role="group" aria-label="播放倍速">
                                    {PLAYBACK_RATES.map((rate) => (
                                        <button key={rate} type="button" className={`canvas-tutorial-rate-btn ${playbackRate === rate ? "is-active" : ""}`} aria-pressed={playbackRate === rate} onClick={() => setPlaybackRate(rate)}>
                                            {rate}x
                                        </button>
                                    ))}
                                </div>
                                <label className="canvas-tutorial-autonext">
                                    <input type="checkbox" checked={autoAdvance} onChange={(event) => setAutoAdvance(event.target.checked)} />
                                    <span>自动连播</span>
                                </label>
                            </div>
                        </div>
                    </div>

                    <aside className="canvas-tutorial-panel" aria-label="当前播放与课程目录">
                        <div className="canvas-tutorial-panel-head">
                            <div className="canvas-tutorial-now-meta">
                                <span className={`canvas-tutorial-live-dot ${isPlaying ? "is-playing" : ""}`} aria-hidden="true" />
                                <span>
                                    正在播放 · 第 {String(activeEpisode.index).padStart(2, "0")} / {totalCount} 节 · {formatTutorialDuration(activeEpisode.durationSeconds)}
                                </span>
                            </div>
                            <h1 id="canvas-tutorial-episode-title">{activeEpisode.title}</h1>
                            <p className="canvas-tutorial-episode-desc">{activeEpisode.subtitle}</p>
                            <div className="canvas-tutorial-actions">
                                <button type="button" className="canvas-tutorial-primary-btn" onClick={togglePlay}>
                                    {hasEnded ? (
                                        <>
                                            <RotateCcw aria-hidden="true" />
                                            重播本节
                                        </>
                                    ) : isPlaying ? (
                                        <>
                                            <Pause aria-hidden="true" />
                                            暂停播放
                                        </>
                                    ) : (
                                        <>
                                            <Play aria-hidden="true" />
                                            播放本节
                                        </>
                                    )}
                                </button>
                                <Link to="/canvas" className="canvas-tutorial-secondary-btn">
                                    <Sparkles aria-hidden="true" />
                                    去画布试试
                                </Link>
                            </div>
                        </div>

                        <div className="canvas-tutorial-playlist-header">
                            <span>章节 · {totalCount} 节 · 点一下从这节看</span>
                            <span>{activeEpisode.chapterTitle}</span>
                        </div>

                        <div className="canvas-tutorial-playlist" role="list" aria-label="课程播放列表">
                            {CANVAS_BASICS_EPISODES.map((episode) => {
                                const isActive = episode.id === activeEpisode.id;
                                const isWatched = watchedSet.has(episode.id);
                                return (
                                    <button
                                        key={episode.id}
                                        ref={isActive ? activeRowRef : undefined}
                                        type="button"
                                        role="listitem"
                                        aria-current={isActive ? "true" : undefined}
                                        className={`canvas-tutorial-playlist-item ${isActive ? "is-active" : ""} ${isWatched ? "is-watched" : ""}`}
                                        onClick={() => selectEpisode(episode.id, { autoplay: true })}
                                    >
                                        <span className="canvas-tutorial-playlist-index" aria-hidden="true">
                                            {isActive ? <Play className="canvas-tutorial-play-glyph" /> : isWatched ? <CheckCircle2 className="canvas-tutorial-check-glyph" /> : String(episode.index).padStart(2, "0")}
                                        </span>
                                        <span className="canvas-tutorial-playlist-copy">
                                            <span className="canvas-tutorial-playlist-title">{episode.title}</span>
                                            <span className="canvas-tutorial-playlist-chapter">{episode.chapterBadge}</span>
                                        </span>
                                        <span className="canvas-tutorial-playlist-duration">{formatTutorialDuration(episode.durationSeconds)}</span>
                                    </button>
                                );
                            })}
                        </div>
                    </aside>
                </section>

                <section className="canvas-tutorial-chapters" aria-labelledby="canvas-tutorial-chapters-heading">
                    <div className="canvas-tutorial-chapters-head">
                        <div>
                            <h2 id="canvas-tutorial-chapters-heading">课程章节</h2>
                            <p>按真实创作顺序拆解为 5 个模块，每节 1 分钟左右，看完就能直接上手画布。</p>
                        </div>
                    </div>

                    <div className="canvas-tutorial-chapter-list">
                        {CANVAS_BASICS_CHAPTERS.map((chapter) => {
                            const episodes = chapter.episodeIds.map((id) => episodeById.get(id)).filter((ep): ep is CanvasTutorialEpisode => Boolean(ep));
                            const chapterSeconds = episodes.reduce((sum, ep) => sum + ep.durationSeconds, 0);
                            const chapterWatched = episodes.filter((ep) => watchedSet.has(ep.id)).length;
                            const isCurrentChapter = chapter.id === activeEpisode.chapterId;
                            const allDone = chapterWatched === episodes.length && episodes.length > 0;
                            const actionText = isCurrentChapter ? "正在学习" : chapterWatched > 0 && !allDone ? "接着学" : allDone ? "再看一遍" : "进入本章";

                            return (
                                <article key={chapter.id} className={`canvas-tutorial-chapter-card ${isCurrentChapter ? "is-active" : ""}`}>
                                    <button type="button" className="canvas-tutorial-chapter-thumb" onClick={() => openChapter(chapter)} aria-label={`播放 ${chapter.badge} ${chapter.title}`}>
                                        <img src={chapter.coverUrl} alt="" loading="lazy" width={960} height={540} />
                                        <span className="canvas-tutorial-chapter-badge">{chapter.badge}</span>
                                        <span className="canvas-tutorial-chapter-play" aria-hidden="true">
                                            <Play />
                                        </span>
                                    </button>

                                    <div className="canvas-tutorial-chapter-body">
                                        <div className="canvas-tutorial-chapter-meta">
                                            <span>{chapter.badge}</span>
                                            <span aria-hidden="true">·</span>
                                            <span>{episodes.length} 集</span>
                                            <span aria-hidden="true">·</span>
                                            <span>{formatTutorialDuration(chapterSeconds)}</span>
                                        </div>
                                        <h3>{chapter.title}</h3>
                                        <p>{chapter.description}</p>
                                        <div className="canvas-tutorial-chapter-lessons">
                                            {episodes.map((ep) => {
                                                const active = ep.id === activeEpisode.id;
                                                const done = watchedSet.has(ep.id);
                                                return (
                                                    <button
                                                        key={ep.id}
                                                        type="button"
                                                        className={`canvas-tutorial-lesson-chip ${active ? "is-active" : ""} ${done ? "is-watched" : ""}`}
                                                        onClick={() => selectEpisode(ep.id, { autoplay: true, scrollTop: true })}
                                                    >
                                                        <span className="canvas-tutorial-lesson-chip-code">{ep.code}</span>
                                                        <span>{ep.title}</span>
                                                    </button>
                                                );
                                            })}
                                        </div>
                                    </div>

                                    <div className="canvas-tutorial-chapter-aside">
                                        <div className="canvas-tutorial-chapter-progress">
                                            <span>
                                                已学 {chapterWatched} / {episodes.length} 集
                                            </span>
                                            <div className="canvas-tutorial-chapter-bar" aria-hidden="true">
                                                <span style={{ width: `${episodes.length ? (chapterWatched / episodes.length) * 100 : 0}%` }} />
                                            </div>
                                        </div>
                                        <button type="button" className={`canvas-tutorial-chapter-cta ${isCurrentChapter ? "is-active" : ""}`} onClick={() => openChapter(chapter)}>
                                            {actionText}
                                            <ChevronRight aria-hidden="true" />
                                        </button>
                                    </div>
                                </article>
                            );
                        })}
                    </div>
                </section>
            </div>
        </main>
    );
}
