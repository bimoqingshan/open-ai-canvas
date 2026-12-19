import { ChevronRight } from "lucide-react";
import { useTranslation } from "react-i18next";

import { bannerBackgroundEffectClass, bannerNoticeSurfaceCSS } from "@/lib/announcements/banner-notice";
import { bannerTitleRunStyle, type BannerTitleRun } from "@/lib/announcements/banner-title";
import { useEffect, useState } from "react";

/**
 * 通知条的展示单元：底色、富文本标题、详情入口。
 *
 * 首页通知条与后台「前台效果预览」共用这里的每一个部件——后台 DIY 出来的结果之所以能原样回显，
 * 靠的就是两处不各写一份渲染，而不是靠两边样式对齐。
 * 图标素材（emoji）是标题文本的一部分，随 BannerAnnouncementTitle 一起渲染，这里不单独处理。
 */

/** 通知条底色：由通知类型决定，明暗两档交给 token 在各自主题下解析，组件不感知主题。 */
export function bannerAnnouncementBarStyle(noticeType?: string | null, customColor?: string | null) {
    return { backgroundColor: bannerNoticeSurfaceCSS(noticeType, customColor) };
}

export function bannerAnnouncementBarEffectClass(effect?: string | null) {
    const effectClass = bannerBackgroundEffectClass(effect);
    return effectClass ? `banner-background-effect ${effectClass}` : "";
}

/** 「详情 ›」入口；仅在通知可点击时由调用方渲染。 */
export function BannerAnnouncementLinkHint({ chevronClassName }: { chevronClassName?: string }) {
    const { t } = useTranslation();
    return (
        <span className="flex shrink-0 items-center gap-1 text-[var(--fs-label)] font-semibold text-white">
            <span>{t("account.layout.banner.details")}</span>
            <ChevronRight className={chevronClassName || "size-3.5"} aria-hidden="true" />
        </span>
    );
}

/**
 * 通知标题：按样式分段输出行内 span，未设置样式的维度沿用外层类名（通知条为白色 12px 半粗）。
 * 分段为空时回落到纯文本标题，避免旧数据不显示。
 */
export function BannerAnnouncementTitle({ runs, fallbackText }: { runs?: BannerTitleRun[] | null; fallbackText?: string }) {
    if (!runs || !runs.length) {
        return <>{fallbackText || ""}</>;
    }
    return (
        <>
            {runs.map((run, index) => {
                const style = bannerTitleRunStyle(run);
                return (
                    <span key={`${index}:${run.text}`} style={style} className={!run.color ? "text-white" : undefined}>
                        {run.text}
                    </span>
                );
            })}
        </>
    );
}

/** 有截止时间时展示日、时、分、秒；截止后自动收起。 */
export function BannerAnnouncementCountdown({ endsAt }: { endsAt?: string | null }) {
    const [now, setNow] = useState(() => Date.now());

    useEffect(() => {
        const deadline = endsAt ? Date.parse(endsAt) : NaN;
        if (!Number.isFinite(deadline)) return;
        let timer: number | undefined;
        const stop = () => {
            if (timer !== undefined) {
                window.clearInterval(timer);
                timer = undefined;
            }
        };
        const start = () => {
            stop();
            const current = Date.now();
            setNow(current);
            if (current >= deadline || (typeof document !== "undefined" && document.hidden)) return;
            timer = window.setInterval(() => {
                if (typeof document !== "undefined" && document.hidden) return;
                const tick = Date.now();
                setNow(tick);
                if (tick >= deadline) stop();
            }, 1000);
        };
        start();
        const onVisibility = () => {
            if (document.hidden) stop();
            else start();
        };
        document.addEventListener("visibilitychange", onVisibility);
        return () => {
            stop();
            document.removeEventListener("visibilitychange", onVisibility);
        };
    }, [endsAt]);

    const deadline = endsAt ? Date.parse(endsAt) : NaN;
    const remainingSeconds = Number.isFinite(deadline) ? Math.ceil((deadline - now) / 1000) : 0;
    if (remainingSeconds <= 0) return null;

    const days = Math.floor(remainingSeconds / 86_400);
    const hours = Math.floor((remainingSeconds % 86_400) / 3_600);
    const minutes = Math.floor((remainingSeconds % 3_600) / 60);
    const seconds = remainingSeconds % 60;
    const values = [String(days).padStart(2, "0"), ...[hours, minutes, seconds].map((value) => String(value).padStart(2, "0"))];
    return (
        <span className="flex shrink-0 items-center gap-1 font-mono text-[var(--fs-label)] font-bold tabular-nums" aria-label={`距通知截止还有 ${days} 天 ${hours} 小时 ${minutes} 分 ${seconds} 秒`}>
            {values.map((value, index) => (
                <span key={index} className="flex items-center gap-1">
                    {index > 0 ? (
                        <span aria-hidden="true" className="opacity-80">
                            :
                        </span>
                    ) : null}
                    <span aria-hidden="true" className="rounded bg-white px-1 py-0.5 text-black">
                        {value}
                    </span>
                </span>
            ))}
        </span>
    );
}
