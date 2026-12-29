import { useState } from "react";
import { App, Button, InputNumber, Select, Switch } from "antd";
import { useMutation } from "@tanstack/react-query";
import { AppModal } from "@/components/ui/product/app-modal";
import { updateDramaSettings, type DramaProductionView } from "@/services/api/drama";

export function BatchSettings({ projectId, production, onClose, onChanged, onAdvanced }: { projectId: string; production: DramaProductionView; onClose: () => void; onChanged: () => void; onAdvanced: () => void }) {
    const { message } = App.useApp();
    const [source] = useState(production);
    const [settings, setSettings] = useState(source.settings);
    const save = useMutation({
        mutationFn: () => updateDramaSettings(projectId, { expectedRevision: source.revision, settings }),
        onSuccess: () => {
            onChanged();
            onClose();
            message.success("批产设置已保存");
        },
        onError: (err) => message.error(err.message),
    });
    const patch = (changes: Partial<typeof settings>) => setSettings((current) => ({ ...current, ...changes }));
    return (
        <AppModal
            open
            onCancel={onClose}
            title="批产设置"
            centered
            width={520}
            rootClassName="drama-root drama-batch-modal"
            footer={
                <div className="drama-batch-footer">
                    <Button onClick={onAdvanced}>完整制作设置</Button>
                    <div className="drama-batch-footer-actions">
                        <Button onClick={onClose}>取消</Button>
                        <Button type="primary" loading={save.isPending} onClick={() => save.mutate()}>
                            保存设置
                        </Button>
                    </div>
                </div>
            }
        >
            <div className="drama-batch-options">
                <section className="drama-batch-section">
                    <h3>自动重试与并发</h3>
                    <div className="drama-batch-row">
                        <div className="drama-batch-row-text">
                            <span>自动重试</span>
                            <small>前两次分别等待 5、15 秒，之后每次等待 30 秒。次数用尽后，失败项进入待处理。</small>
                        </div>
                        <Select aria-label="自动重试次数" value={settings.mediaRetries ?? 3} options={[1, 2, 3, 4, 5].map((v) => ({ value: v, label: `${v} 次` }))} onChange={(mediaRetries) => patch({ mediaRetries })} />
                    </div>
                    <div className="drama-batch-row">
                        <div className="drama-batch-row-text">
                            <span>自动切换备用模型</span>
                            <small>开启后文字任务也会重试。连续两次遇到限流或服务故障后，在剩余次数内优先选用兼容且报价不高于原模型的方案。按量计费以实际用量为准。</small>
                            {(settings.mediaRetries ?? 3) < 2 && <small>自动重试至少设为 2 次才能切换模型。</small>}
                        </div>
                        <Switch aria-label="自动切换备用模型" checked={!!settings.autoFallbackModel} onChange={(autoFallbackModel) => patch({ autoFallbackModel })} />
                    </div>
                    <div className="drama-batch-row">
                        <div className="drama-batch-row-text">
                            <span>主角参考图失败时等待</span>
                            <small>只暂停引用失败角色的剧情段。重试参考图或上传替代图后继续。</small>
                        </div>
                        <Switch aria-label="主角参考图失败时等待" checked={!!settings.strictCastReferences} onChange={(strictCastReferences) => patch({ strictCastReferences })} />
                    </div>
                    <div className="drama-batch-row">
                        <div className="drama-batch-row-text">
                            <span>关键帧先行</span>
                            <small>无需续接上一段尾帧、且模型支持图生视频时，先生成首帧。每段另计一张图片的费用。</small>
                        </div>
                        <Switch aria-label="关键帧先行" checked={!!settings.keyframeFirst} onChange={(keyframeFirst) => patch({ keyframeFirst })} />
                    </div>
                    {(
                        [
                            ["imageConcurrency", "参考图并发"],
                            ["videoConcurrency", "视频并发"],
                        ] as const
                    ).map(([key, label]) => (
                        <div className="drama-batch-row" key={key}>
                            <span className="drama-batch-row-text">{label}</span>
                            <InputNumber
                                aria-label={label}
                                min={1}
                                max={16}
                                precision={0}
                                value={settings[key] || settings.concurrency}
                                onChange={(v) => {
                                    if (v) patch({ [key]: v });
                                }}
                            />
                        </div>
                    ))}
                    <div className="drama-batch-row">
                        <div className="drama-batch-row-text">
                            <span>每段附图上限</span>
                            <small>0 表示使用模型上限。续接首帧会占用模型图片名额。</small>
                        </div>
                        <InputNumber
                            aria-label="每段附图上限"
                            min={0}
                            max={20}
                            precision={0}
                            value={settings.referenceLimit}
                            onChange={(v) => {
                                if (v != null) patch({ referenceLimit: v });
                            }}
                        />
                    </div>
                </section>
                <section className="drama-batch-section">
                    <h3>批量操作</h3>
                    <div className="drama-batch-row">
                        <span className="drama-batch-row-text">开工与放行免确认</span>
                        <Switch aria-label="开工与放行免确认" checked={!settings.confirmBatch} onChange={(v) => patch({ confirmBatch: !v })} />
                    </div>
                    <div className="drama-batch-row">
                        <span className="drama-batch-row-text">删除分镜免确认</span>
                        <Switch aria-label="删除分镜免确认" checked={!settings.confirmDelete} onChange={(v) => patch({ confirmDelete: !v })} />
                    </div>
                    <div className="drama-batch-row">
                        <span className="drama-batch-row-text">新增分集默认直通保真导入</span>
                        <Switch aria-label="直通保真导入" checked={!!settings.passthrough} onChange={(passthrough) => patch({ passthrough })} />
                    </div>
                </section>
            </div>
        </AppModal>
    );
}
