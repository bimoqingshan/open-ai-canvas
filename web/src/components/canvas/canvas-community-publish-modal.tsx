import { useEffect, useRef, useState, type ChangeEvent } from "react";
import { App, Button, Checkbox, Input, Modal, Progress, Select, Switch } from "antd";
import { Check, ImagePlus, LoaderCircle, Upload, Video } from "lucide-react";
import { Link } from "react-router";
import { useQueryClient } from "@tanstack/react-query";

import { AppModal } from "@/components/ui/product/app-modal";
import { getCommunityWorkOptions, getMyCommunityWorks, myCommunityWorksKey, submitCommunityWork, type CommunityWorkRecord, type CreatorChallenge } from "@/services/api/community";
import { uploadResourceFile, type RemoteResource } from "@/services/api/resources";
import { useUserStore } from "@/stores/use-user-store";
import "./canvas-community-publish-modal.css";

export type CanvasCommunityPublishProjectOption = { id: string; title: string };

type Props = {
    projectId?: string;
    projectOptions?: CanvasCommunityPublishProjectOption[];
    teamId?: string;
    projectTitle?: string;
    open: boolean;
    onClose: () => void;
    beforeSubmit: () => Promise<boolean | void>;
};

type UploadState = { resource: RemoteResource | null; name: string; preview: string; progress: number; uploading: boolean };

const emptyUpload: UploadState = { resource: null, name: "", preview: "", progress: 0, uploading: false };

function videoDuration(file: File, signal?: AbortSignal) {
    return new Promise<number>((resolve, reject) => {
        if (signal?.aborted) {
            reject(new DOMException("Aborted", "AbortError"));
            return;
        }
        const video = document.createElement("video");
        const objectUrl = URL.createObjectURL(file);
        let settled = false;
        const cleanup = () => {
            signal?.removeEventListener("abort", onAbort);
            URL.revokeObjectURL(objectUrl);
            video.removeAttribute("src");
            video.load();
        };
        const onAbort = () => {
            if (settled) return;
            settled = true;
            cleanup();
            reject(new DOMException("Aborted", "AbortError"));
        };
        signal?.addEventListener("abort", onAbort, { once: true });
        video.preload = "metadata";
        video.onloadedmetadata = () => {
            if (settled) return;
            settled = true;
            const duration = video.duration;
            cleanup();
            if (!Number.isFinite(duration) || duration <= 0) reject(new Error("无法读取视频时长"));
            else resolve(Math.floor(duration * 1000));
        };
        video.onerror = () => {
            if (settled) return;
            settled = true;
            cleanup();
            reject(new Error("视频无法读取，请更换文件"));
        };
        video.src = objectUrl;
    });
}

const COMMUNITY_SOCIAL_URL_PATTERN = /https?:\/\/[^\s<>"'（）()【】[\]，。！？、；：]+/;

export function normalizeCommunitySocialUrl(raw: string): string | null {
    const value = raw.trim();
    if (!value) return "";
    let candidate = value;
    const lower = candidate.toLowerCase();
    if (/\s/.test(candidate) || (!lower.startsWith("http://") && !lower.startsWith("https://"))) {
        const match = candidate.match(COMMUNITY_SOCIAL_URL_PATTERN);
        if (match) {
            candidate = match[0].replace(/[.,;:!?]+$/, "");
        } else if (!/\s/.test(candidate) && !candidate.includes(":") && candidate.includes(".")) {
            candidate = `https://${candidate}`;
        }
    }
    try {
        const parsed = new URL(candidate);
        if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return null;
        if (parsed.username || parsed.password) return null;
        if (!parsed.hostname || !parsed.hostname.includes(".") || parsed.hostname.startsWith(".") || parsed.hostname.endsWith(".")) return null;
        const normalized = parsed.toString();
        return normalized.length <= 2048 ? normalized : null;
    } catch {
        return null;
    }
}

export function CanvasCommunityPublishModal({ projectId, projectOptions, teamId, projectTitle, open, onClose, beforeSubmit }: Props) {
    const { message } = App.useApp();
    const userId = useUserStore((state) => state.user?.id);
    const runtimeLimits = useUserStore((state) => state.runtimeLimits);
    const communityVideoLimitMB = Math.max(1, runtimeLimits.communityWorkVideoUploadMB || 500);
    const coverLimitMB = Math.max(1, runtimeLimits.resourceUploadMB || 50);
    const queryClient = useQueryClient();
    const videoInput = useRef<HTMLInputElement>(null);
    const coverInput = useRef<HTMLInputElement>(null);
    const [video, setVideo] = useState<UploadState>(emptyUpload);
    const [cover, setCover] = useState<UploadState>(emptyUpload);
    const [selectedProjectId, setSelectedProjectId] = useState(projectId);
    const [title, setTitle] = useState(projectTitle || "未命名画布");
    const [description, setDescription] = useState("");
    const [socialUrl, setSocialUrl] = useState("");
    const [challenges, setChallenges] = useState<CreatorChallenge[]>([]);
    const [challengeId, setChallengeId] = useState<string>();
    const [trackId, setTrackId] = useState<string>();
    const [publicCanvas, setPublicCanvas] = useState(false);
    const [termsAccepted, setTermsAccepted] = useState(false);
    const [termsOpen, setTermsOpen] = useState(false);
    const [submitting, setSubmitting] = useState(false);
    const [submitError, setSubmitError] = useState("");
    const [myWorks, setMyWorks] = useState<CommunityWorkRecord[] | null>(null);
    const projectOptionsRef = useRef(projectOptions);
    projectOptionsRef.current = projectOptions;
    const uploadControllersRef = useRef<{ video: AbortController | null; image: AbortController | null }>({ video: null, image: null });
    const uploadSeqRef = useRef({ video: 0, image: 0 });
    const previewUrlsRef = useRef<{ video: string; image: string }>({ video: "", image: "" });
    const prevOpenRef = useRef(false);
    const submittingRef = useRef(false);
    const mountedRef = useRef(true);

    const replacePreviewUrl = (kind: "video" | "image", nextUrl: string) => {
        const prevUrl = previewUrlsRef.current[kind];
        if (prevUrl && prevUrl !== nextUrl) {
            URL.revokeObjectURL(prevUrl);
        }
        previewUrlsRef.current[kind] = nextUrl;
    };

    const revokeAllPreviewUrls = () => {
        replacePreviewUrl("video", "");
        replacePreviewUrl("image", "");
    };

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    const abortAllUploads = () => {
        uploadControllersRef.current.video?.abort();
        uploadControllersRef.current.video = null;
        uploadControllersRef.current.image?.abort();
        uploadControllersRef.current.image = null;
    };

    const selectedChallenge = challenges.find((item) => item.id === challengeId);
    const boundProjectId = projectId || selectedProjectId;
    const existingSubmission = myWorks === null ? undefined : myWorks.find((work) => work.canvasProjectId === boundProjectId && (work.teamId || "") === (teamId || "")) || null;

    useEffect(() => {
        if (!open) {
            prevOpenRef.current = false;
            abortAllUploads();
            uploadSeqRef.current.video += 1;
            uploadSeqRef.current.image += 1;
            revokeAllPreviewUrls();
            setVideo(emptyUpload);
            setCover(emptyUpload);
            return;
        }
        if (prevOpenRef.current) return;
        prevOpenRef.current = true;
        const options = projectOptionsRef.current;
        const initialProjectId = projectId || options?.[0]?.id;
        const initialProject = options?.find((item) => item.id === initialProjectId);
        setSelectedProjectId(initialProjectId);
        setTitle(projectTitle || initialProject?.title || "未命名画布");
        setDescription("");
        setSubmitError("");
        setSocialUrl("");
        setChallengeId(undefined);
        setTrackId(undefined);
        setPublicCanvas(false);
        setTermsAccepted(false);
        revokeAllPreviewUrls();
        setVideo(emptyUpload);
        setCover(emptyUpload);
        setMyWorks(null);
    }, [open, projectId, projectTitle]);

    useEffect(() => {
        if (!open) return;
        const controller = new AbortController();
        getCommunityWorkOptions({ signal: controller.signal })
            .then((result) => {
                if (!controller.signal.aborted) setChallenges(result.challenges);
            })
            .catch((error) => {
                if (!controller.signal.aborted) message.error(error instanceof Error ? error.message : "读取创作者挑战赛失败");
            });
        getMyCommunityWorks(controller.signal)
            .then((result) => {
                if (!controller.signal.aborted) setMyWorks(result.works);
            })
            .catch((error) => {
                if (!controller.signal.aborted) {
                    setMyWorks([]);
                    message.error(error instanceof Error ? error.message : "读取投稿状态失败");
                }
            });
        return () => {
            controller.abort();
        };
    }, [message, open]);

    useEffect(
        () => () => {
            abortAllUploads();
            revokeAllPreviewUrls();
        },
        [],
    );

    const upload = async (file: File, kind: "video" | "image") => {
        if (kind === "video") {
            if (!boundProjectId) {
                message.warning("请先选择要绑定的画布项目后再上传作品视频");
                return;
            }
            if (file.size > communityVideoLimitMB * 1024 * 1024) {
                message.error(`作品视频大小不能超过 ${communityVideoLimitMB}MB`);
                return;
            }
        } else if (file.size >= coverLimitMB * 1024 * 1024) {
            message.error(`封面图片必须小于 ${coverLimitMB}MB`);
            return;
        }
        uploadControllersRef.current[kind]?.abort();
        const controller = new AbortController();
        uploadControllersRef.current[kind] = controller;
        const seq = ++uploadSeqRef.current[kind];
        const setState = kind === "video" ? setVideo : setCover;
        const localPreview = URL.createObjectURL(file);
        replacePreviewUrl(kind, localPreview);
        setState({ resource: null, name: file.name, preview: localPreview, progress: 0, uploading: true });
        try {
            const durationMs = kind === "video" ? await videoDuration(file, controller.signal) : undefined;
            if (controller.signal.aborted || uploadSeqRef.current[kind] !== seq || !mountedRef.current) {
                if (previewUrlsRef.current[kind] === localPreview) replacePreviewUrl(kind, "");
                else URL.revokeObjectURL(localPreview);
                return;
            }
            if (kind === "video" && (durationMs ?? 0) < 30_000) throw new Error("视频时长不能少于 30 秒");
            const resource = await uploadResourceFile(
                file,
                kind,
                {
                    fileName: file.name,
                    durationMs,
                    signal: controller.signal,
                    ...(kind === "video" ? { purpose: "community_work_video" as const, canvasProjectId: boundProjectId } : {}),
                },
                (uploaded, total) => {
                    if (controller.signal.aborted || uploadSeqRef.current[kind] !== seq || !mountedRef.current) return;
                    setState((current) => ({ ...current, progress: total ? Math.round((uploaded / total) * 100) : 0 }));
                },
            );
            if (controller.signal.aborted || uploadSeqRef.current[kind] !== seq || !mountedRef.current) {
                if (previewUrlsRef.current[kind] === localPreview) replacePreviewUrl(kind, "");
                else URL.revokeObjectURL(localPreview);
                return;
            }
            setState({ resource, name: file.name, preview: localPreview, progress: 100, uploading: false });
        } catch (error) {
            if (previewUrlsRef.current[kind] === localPreview) replacePreviewUrl(kind, "");
            else URL.revokeObjectURL(localPreview);
            if (controller.signal.aborted || uploadSeqRef.current[kind] !== seq || !mountedRef.current || (error instanceof DOMException && error.name === "AbortError")) {
                return;
            }
            setState(emptyUpload);
            message.error(error instanceof Error ? error.message : "文件上传失败");
        } finally {
            if (uploadControllersRef.current[kind] === controller) {
                uploadControllersRef.current[kind] = null;
            }
        }
    };

    const chooseVideo = (event: ChangeEvent<HTMLInputElement>) => {
        const file = event.currentTarget.files?.[0];
        event.currentTarget.value = "";
        if (file) void upload(file, "video");
    };

    const chooseCover = (event: ChangeEvent<HTMLInputElement>) => {
        const file = event.currentTarget.files?.[0];
        event.currentTarget.value = "";
        if (!file) return;
        if (!file.type.startsWith("image/")) {
            message.error("封面必须是图片文件");
            return;
        }
        void upload(file, "image");
    };

    const publish = async () => {
        if (submittingRef.current) return;
        if (!boundProjectId) {
            message.warning("请选择要绑定的画布项目");
            return;
        }
        if (!video.resource || !cover.resource || video.uploading || cover.uploading) {
            message.warning("请先上传视频和封面");
            return;
        }
        if (!title.trim() || !description.trim() || !termsAccepted) {
            message.warning("请填写必填信息并同意发布协议");
            return;
        }
        const normalizedSocialUrl = normalizeCommunitySocialUrl(socialUrl);
        if (normalizedSocialUrl === null) {
            message.warning("请填写有效的社媒作品链接（以 http:// 或 https:// 开头），或留空");
            return;
        }
        submittingRef.current = true;
        setSubmitError("");
        setSubmitting(true);
        let savingCanvas = true;
        try {
            const saved = await beforeSubmit();
            if (saved === false) throw new Error("请先完成画布同步后重试");
            savingCanvas = false;
            const result = await submitCommunityWork({
                canvasProjectId: boundProjectId,
                ...(teamId ? { teamId } : {}),
                videoResourceId: video.resource.id,
                coverResourceId: cover.resource.id,
                title: title.trim(),
                description: description.trim(),
                socialUrl: normalizedSocialUrl,
                challengeId,
                trackId,
                publicCanvas,
                termsAccepted,
            });
            if (!mountedRef.current) return;
            setMyWorks((current) => [{ ...result.work, canvasProjectId: boundProjectId }, ...(current || []).filter((work) => work.id !== result.work.id)]);
            void queryClient.invalidateQueries({ queryKey: myCommunityWorksKey(userId) });
            message.success("作品已提交，审核通过后将在社区展示");
            onClose();
        } catch (error) {
            if (!mountedRef.current) return;
            const reason = error instanceof Error ? error.message : "请稍后重试";
            setSubmitError(savingCanvas ? `画布保存失败，作品尚未提交。${reason}` : `提交作品失败。${reason}`);
        } finally {
            submittingRef.current = false;
            if (mountedRef.current) setSubmitting(false);
        }
    };

    const status = existingSubmission?.status;
    const showSubmissionStatus = status === "pending" || status === "approved";

    return (
        <>
            <AppModal
                rootClassName="canvas-community-publish-modal"
                open={open}
                centered
                width="min(900px, calc(100vw - 24px))"
                title="发布社区作品"
                closable={!submitting}
                maskClosable={!submitting}
                onCancel={() => {
                    if (!submitting) onClose();
                }}
                footer={null}
            >
                {existingSubmission === undefined ? (
                    <div className="community-publish-status" role="status">
                        <LoaderCircle className="animate-spin" aria-hidden="true" />
                        正在查询投稿状态…
                    </div>
                ) : showSubmissionStatus ? (
                    <div className="community-publish-status" role="status">
                        <div className="community-publish-status-icon">
                            <Check aria-hidden="true" />
                        </div>
                        <h2>{status === "pending" ? "作品已提交审核" : "作品已通过审核"}</h2>
                        <p>{status === "pending" ? "该画布已有投稿记录，正在等待管理员审核。" : "该作品已在社区展示，无需重复提交。"}</p>
                        <div className="community-publish-status-actions">
                            <Button onClick={onClose}>知道了</Button>
                            <Button type="primary">
                                <Link to="/linghua/community/mine" onClick={onClose}>
                                    查看我的投稿
                                </Link>
                            </Button>
                        </div>
                    </div>
                ) : (
                    <div className="community-publish-form">
                        <p className="community-publish-intro">作品审核通过后将展示在社区作品中。</p>
                        {existingSubmission?.status === "rejected" ? (
                            <p className="community-publish-rejected" role="status">
                                上次投稿未通过审核{existingSubmission.reviewNote ? `：${existingSubmission.reviewNote}` : "，请修改后重新提交。"}
                            </p>
                        ) : null}
                        <div className="community-publish-grid">
                            <div className="community-publish-uploads">
                                <div>
                                    <div className="community-publish-label">
                                        作品视频 <span>时长不少于 30 秒 · 上限 {communityVideoLimitMB}MB</span>
                                    </div>
                                    <input ref={videoInput} className="sr-only" type="file" accept="video/*" onChange={chooseVideo} />
                                    <button type="button" className="community-upload-tile community-upload-video" onClick={() => videoInput.current?.click()} aria-label="上传作品视频">
                                        {video.preview ? <video src={video.preview} muted playsInline preload="metadata" /> : <Video aria-hidden="true" />}
                                        <span>
                                            {video.uploading ? (
                                                <>
                                                    <LoaderCircle className="animate-spin" /> 上传中 {video.progress}%
                                                </>
                                            ) : (
                                                video.name || "点击上传视频"
                                            )}
                                        </span>
                                    </button>
                                    {video.uploading ? <Progress percent={video.progress} size="small" showInfo={false} /> : null}
                                </div>
                                <div>
                                    <div className="community-publish-label">
                                        作品封面 <span>推荐 16:9</span>
                                    </div>
                                    <input ref={coverInput} className="sr-only" type="file" accept="image/*" onChange={chooseCover} />
                                    <button type="button" className="community-upload-tile community-upload-cover" onClick={() => coverInput.current?.click()} aria-label="上传作品封面">
                                        {cover.preview ? (
                                            <img src={cover.preview} alt="封面预览" />
                                        ) : (
                                            <>
                                                <ImagePlus aria-hidden="true" />
                                                <span>点击上传图片</span>
                                            </>
                                        )}
                                        {cover.uploading ? (
                                            <span className="community-upload-progress">
                                                <LoaderCircle className="animate-spin" /> {cover.progress}%
                                            </span>
                                        ) : null}
                                    </button>
                                </div>
                            </div>
                            <div className="community-publish-fields">
                                {projectOptions ? (
                                    <label className="community-publish-project-select">
                                        <span className="community-publish-label">
                                            绑定画布项目 <b>*</b>
                                        </span>
                                        <Select
                                            showSearch
                                            optionFilterProp="label"
                                            value={selectedProjectId}
                                            placeholder="选择要绑定的画布项目"
                                            options={projectOptions.map((project) => ({ value: project.id, label: project.title || "未命名画布" }))}
                                            onChange={(value) => {
                                                if (value !== selectedProjectId) {
                                                    uploadControllersRef.current.video?.abort();
                                                    uploadControllersRef.current.video = null;
                                                    uploadSeqRef.current.video += 1;
                                                    replacePreviewUrl("video", "");
                                                    setVideo(emptyUpload);
                                                    if (videoInput.current) videoInput.current.value = "";
                                                }
                                                setSelectedProjectId(value);
                                                const selectedProject = projectOptions.find((project) => project.id === value);
                                                if (selectedProject) setTitle(selectedProject.title || "未命名画布");
                                            }}
                                        />
                                    </label>
                                ) : null}
                                <label className="community-publish-label" htmlFor="community-work-title">
                                    作品名称 <b>*</b>
                                </label>
                                <Input id="community-work-title" maxLength={80} showCount value={title} onChange={(event) => setTitle(event.target.value)} placeholder="请输入作品名称" />
                                <label className="community-publish-label" htmlFor="community-work-description">
                                    作品描述 <b>*</b>
                                </label>
                                <Input.TextArea id="community-work-description" maxLength={500} showCount rows={4} value={description} onChange={(event) => setDescription(event.target.value)} placeholder="介绍作品的创作思路和看点" />
                                <div className="community-publish-selects">
                                    <label>
                                        <span className="community-publish-label">活动标签</span>
                                        <Select
                                            allowClear
                                            value={challengeId}
                                            placeholder="选择活动（选填）"
                                            options={challenges.map((item) => ({ value: item.id, label: item.activityTag }))}
                                            onChange={(value) => {
                                                setChallengeId(value);
                                                setTrackId(undefined);
                                                setPublicCanvas(Boolean(value));
                                            }}
                                        />
                                    </label>
                                    <label>
                                        <span className="community-publish-label">参赛赛道</span>
                                        <Select allowClear disabled={!selectedChallenge} value={trackId} placeholder="选择参赛赛道" options={selectedChallenge?.tracks.map((track) => ({ value: track.id, label: track.name })) || []} onChange={setTrackId} />
                                    </label>
                                </div>
                                <label className="community-publish-label" htmlFor="community-work-social">
                                    社媒作品链接 <span>选填</span>
                                </label>
                                <Input id="community-work-social" type="text" value={socialUrl} onChange={(event) => setSocialUrl(event.target.value)} placeholder="选填，支持粘贴抖音/小红书/B站作品链接或分享文案" />
                                <div className="community-publish-toggle">
                                    <div>
                                        <strong>公开画布</strong>
                                        <span>创建长期有效的只读分享链接</span>
                                    </div>
                                    <Switch checked={Boolean(challengeId) || publicCanvas} disabled={Boolean(challengeId)} onChange={setPublicCanvas} aria-label="公开画布" />
                                </div>
                                <div className="community-publish-terms">
                                    <Checkbox checked={termsAccepted} onChange={(event) => setTermsAccepted(event.target.checked)}>
                                        我已确认拥有作品发布权限并同意
                                    </Checkbox>
                                    <Button type="link" onClick={() => setTermsOpen(true)}>
                                        《社区作品发布协议》
                                    </Button>
                                </div>
                                {submitError && (
                                    <div role="alert" className="text-sm text-destructive">
                                        {submitError}
                                    </div>
                                )}
                                <div className="community-publish-actions">
                                    <Button disabled={submitting} onClick={onClose}>
                                        取消
                                    </Button>
                                    <Button type="primary" icon={<Upload className="size-4" />} loading={submitting} disabled={!termsAccepted || !video.resource || !cover.resource} onClick={() => void publish()}>
                                        发布并提交审核
                                    </Button>
                                </div>
                            </div>
                        </div>
                    </div>
                )}
            </AppModal>
            <Modal
                rootClassName="community-publish-terms-modal"
                open={termsOpen}
                title="社区作品发布协议"
                onCancel={() => setTermsOpen(false)}
                footer={
                    <Button
                        type="primary"
                        onClick={() => {
                            setTermsAccepted(true);
                            setTermsOpen(false);
                        }}
                        icon={<Check className="size-4" />}
                    >
                        我已阅读
                    </Button>
                }
            >
                <div className="space-y-3 text-sm leading-6 text-foreground/75">
                    <p>您保留作品及画布内容的权利，并确认拥有上传视频、封面和公开分享所需的授权。</p>
                    <p>作品经平台审核通过后，会展示在社区作品页；平台仅为展示和传播作品而使用您提交的媒体与作品信息。</p>
                    <p>开启“公开画布”会为当前画布创建长期有效的只读链接，任何获得链接的人都可以查看画布内容。</p>
                </div>
            </Modal>
        </>
    );
}
