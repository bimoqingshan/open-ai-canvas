import { Button, Select, Switch } from "antd";
import { dramaChoiceKey, dramaVideoOptionFits } from "@/lib/drama/model-choice";
import type { DramaModelChoice, DramaSettings } from "@/services/api/drama";
import { useDramaModelCatalog } from "../drama-model-picker";

const labels = { text: "文字备用模型", image: "图片备用模型", video: "视频备用模型" } as const;

function choiceName(choice: DramaModelChoice) {
    return choice.label || choice.modelKey || choice.logicalModelId;
}

export function FallbackModelSettings({ settings, onChange }: { settings: DramaSettings; onChange: (patch: Partial<DramaSettings>) => void }) {
    const visible = !!settings.autoFallbackModel || !!settings.fallbackModels;
    const catalog = useDramaModelCatalog(visible);
    return (
        <div className="grid min-w-0 gap-3">
            <div className="drama-batch-row">
                <div className="drama-batch-row-text">
                    <span>自动切换备用模型</span>
                    <small>开启后文字任务也会重试。连续两次遇到限流或服务故障后，优先尝试指定模型，不合适时自动选择。只切换到兼容且报价不高于原模型的方案，按量计费以实际用量为准。</small>
                    {(settings.mediaRetries ?? 3) < 2 && <small>自动重试至少设为 2 次才能切换模型。</small>}
                </div>
                <Switch aria-label="自动切换备用模型" checked={!!settings.autoFallbackModel} onChange={(autoFallbackModel) => onChange({ autoFallbackModel })} />
            </div>
            {visible && catalog.isError && (
                <div role="alert" className="drama-batch-row">
                    <span>备用模型列表加载失败</span>
                    <Button size="small" onClick={() => catalog.refetch()}>
                        重新加载
                    </Button>
                </div>
            )}
            {visible &&
                (Object.keys(labels) as Array<keyof typeof labels>).map((capability) => {
                    const selected = settings.fallbackModels?.[capability];
                    const value = dramaChoiceKey(selected);
                    const primary = dramaChoiceKey(settings.models[capability]);
                    const options = catalog.data?.options[capability] || [];
                    const items = options.map((option) => {
                        const key = dramaChoiceKey(option.choice);
                        const incompatible = capability === "video" && !dramaVideoOptionFits(option, settings.aspectRatio, settings.videoContinuity || "tail_frame");
                        const detail = key === primary ? "当前主模型" : incompatible ? "不支持当前画幅或续接方式" : option.priceLabel;
                        return { value: key, label: [option.label || choiceName(option.choice), detail].filter(Boolean).join(" · "), disabled: key === primary || incompatible };
                    });
                    if (value && selected && !items.some((item) => item.value === value)) {
                        items.unshift({ value, label: choiceName(selected) + (catalog.isSuccess ? " · 已不可用" : ""), disabled: true });
                    }
                    return (
                        <div className="drama-batch-row" key={capability}>
                            <span className="drama-batch-row-text">{labels[capability]}</span>
                            <Select
                                aria-label={labels[capability]}
                                className="w-3/5 min-w-0"
                                value={value}
                                loading={catalog.isFetching}
                                showSearch={{ optionFilterProp: "label" }}
                                options={[{ value: "", label: "自动选择" }, ...items]}
                                onChange={(key) => {
                                    const fallbackModels = { ...settings.fallbackModels };
                                    const option = options.find((item) => dramaChoiceKey(item.choice) === key);
                                    if (option) fallbackModels[capability] = option.choice;
                                    else delete fallbackModels[capability];
                                    onChange({ fallbackModels: Object.keys(fallbackModels).length ? fallbackModels : undefined });
                                }}
                            />
                        </div>
                    );
                })}
        </div>
    );
}
