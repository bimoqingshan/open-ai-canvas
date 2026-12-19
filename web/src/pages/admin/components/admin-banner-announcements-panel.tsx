import { App, Button, DatePicker, Form, Input, InputNumber, Popconfirm, Switch } from "antd";
import { AdminModal } from "@/pages/admin/ui/overlays";
import type { ColumnsType } from "antd/es/table";
import { Trash2, Edit3, Search } from "lucide-react";
import dayjs, { type Dayjs } from "dayjs";
import { useCallback, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";

import { useDebouncedValue } from "@/hooks/use-debounced-value";

import { createAdminBanner, deleteAdminBanner, listAdminBanners, updateAdminBanner, type BannerAnnouncement } from "@/services/api/announcements";
import {
    BANNER_BACKGROUND_EFFECTS,
    BANNER_NOTICE_CUSTOM_DEFAULT_COLOR,
    BANNER_NOTICE_DEFAULT_TYPE,
    bannerNoticeTypeLabel,
    normalizeBannerBackgroundEffect,
    normalizeBannerNoticeColor,
    normalizeBannerNoticeType,
    type BannerBackgroundEffect,
    type BannerNoticeType,
} from "@/lib/announcements/banner-notice";
import { BannerAnnouncementCountdown, bannerAnnouncementBarStyle } from "@/components/layout/banner-announcement-content";
import { BANNER_TITLE_MAX_CHARS, bannerTitleCharCount, bannerTitlePlainText, normalizeBannerTitleRuns, type BannerTitleRun } from "@/lib/announcements/banner-title";
import { AdminDataTable, AdminTableEmpty } from "./admin-ui";
import { AdminFieldTag, AdminRecordCell, AdminRecordTime } from "../ui/record";
import { BannerNoticeTypeSelector } from "./banner-notice-type-selector";
import { BannerNoticePreview, BannerTitleEditor } from "./banner-title-editor";
import { Select } from "@/components/ui/base/select";

type FormValues = {
    noticeType: BannerNoticeType;
    customColor?: string;
    backgroundEffect: BannerBackgroundEffect;
    link?: string;
    status: boolean;
    sortOrder?: number;
    dateRange?: [Dayjs | null, Dayjs | null] | null;
};

type BannerDialog = { mode: "create" } | { mode: "edit"; banner: BannerAnnouncement };

export default function AdminBannerAnnouncementsPanel({ createOpen, onCreateOpenChange }: { createOpen: boolean; onCreateOpenChange: (open: boolean) => void }) {
    const { message, modal } = App.useApp();
    const queryClient = useQueryClient();
    const [form] = Form.useForm<FormValues>();
    const linkValue = Form.useWatch("link", form);
    const customColorValue = Form.useWatch("customColor", form);
    const dateRangeValue = Form.useWatch("dateRange", form);
    const backgroundEffectValue = normalizeBannerBackgroundEffect(Form.useWatch("backgroundEffect", form));
    const [banners, setBanners] = useState<BannerAnnouncement[]>([]);
    const [keyword, setKeyword] = useState("");
    const debouncedKeyword = useDebouncedValue(keyword);
    const [status, setStatus] = useState<string>("all");
    const [page, setPage] = useState(1);
    const [pageSize, setPageSize] = useState(20);
    const [total, setTotal] = useState(0);
    const [loading, setLoading] = useState(true);
    const [listError, setListError] = useState<string | null>(null);
    const [dialog, setDialog] = useState<BannerDialog | null>(null);
    const [titleRuns, setTitleRuns] = useState<BannerTitleRun[]>([]);
    const [noticeType, setNoticeType] = useState<BannerNoticeType>(BANNER_NOTICE_DEFAULT_TYPE);
    const [titleTouched, setTitleTouched] = useState(false);
    const [dirty, setDirty] = useState(false);
    const [submitting, setSubmitting] = useState(false);
    const reloadAbortRef = useRef<AbortController | null>(null);
    const reloadSeqRef = useRef(0);
    const submittingRef = useRef(false);
    const togglingIdsRef = useRef(new Set<string>());

    const reload = useCallback(
        async (targetPage = page, targetPageSize = pageSize, targetKeyword = debouncedKeyword, targetStatus = status) => {
            reloadAbortRef.current?.abort();
            const controller = new AbortController();
            reloadAbortRef.current = controller;
            const seq = (reloadSeqRef.current += 1);
            setLoading(true);
            setListError(null);
            try {
                const data = await listAdminBanners(
                    {
                        keyword: targetKeyword.trim() || undefined,
                        status: targetStatus === "all" ? undefined : targetStatus,
                        page: targetPage,
                        pageSize: targetPageSize,
                    },
                    { signal: controller.signal },
                );
                if (controller.signal.aborted || seq !== reloadSeqRef.current) return;
                setBanners(data.banners || []);
                setTotal(data.total || 0);
            } catch (error) {
                if (controller.signal.aborted || seq !== reloadSeqRef.current || (error instanceof DOMException && error.name === "AbortError")) return;
                const text = error instanceof Error ? error.message : "读取常驻通知列表失败";
                setListError(text);
                message.error(text);
            } finally {
                if (seq === reloadSeqRef.current) {
                    setLoading(false);
                }
            }
        },
        [debouncedKeyword, message, page, pageSize, status],
    );

    useEffect(() => {
        setPage(1);
        void reload(1, pageSize, debouncedKeyword, status);
    }, [debouncedKeyword, status]);

    useEffect(() => {
        return () => {
            reloadAbortRef.current?.abort();
        };
    }, []);

    const openCreate = useCallback(() => {
        setTitleRuns([]);
        setNoticeType(BANNER_NOTICE_DEFAULT_TYPE);
        setTitleTouched(false);
        setDirty(false);
        form.resetFields();
        form.setFieldsValue({
            noticeType: BANNER_NOTICE_DEFAULT_TYPE,
            backgroundEffect: "none",
            status: true,
            sortOrder: 0,
        });
        setDialog({ mode: "create" });
    }, [form]);

    // 父级的 createOpen 只是「请求新建」信号：消费后立即复位，避免它再次触发时把编辑中的内容重置掉。
    useEffect(() => {
        if (!createOpen) return;
        onCreateOpenChange(false);
        openCreate();
    }, [createOpen, onCreateOpenChange, openCreate]);

    const openEdit = (banner: BannerAnnouncement) => {
        const initialRuns = banner.titleRuns?.length ? banner.titleRuns : banner.title ? [{ text: banner.title }] : [];
        const type = normalizeBannerNoticeType(banner.noticeType);
        setTitleRuns(initialRuns);
        setNoticeType(type);
        setTitleTouched(false);
        setDirty(false);
        form.setFieldsValue({
            noticeType: type,
            customColor: type === "custom" ? normalizeBannerNoticeColor(banner.customColor) || BANNER_NOTICE_CUSTOM_DEFAULT_COLOR : undefined,
            backgroundEffect: normalizeBannerBackgroundEffect(banner.backgroundEffect),
            link: banner.link || undefined,
            status: banner.status === "active",
            sortOrder: banner.sortOrder ?? 0,
            dateRange: banner.startsAt || banner.endsAt ? [banner.startsAt ? dayjs(banner.startsAt) : null, banner.endsAt ? dayjs(banner.endsAt) : null] : null,
        });
        setDialog({ mode: "edit", banner });
    };

    const requestClose = () => {
        if (submitting) return;
        if (!dirty) {
            setDialog(null);
            return;
        }
        modal.confirm({
            title: "放弃未保存的修改？",
            content: "关闭后本次编辑的内容不会保留。",
            okText: "放弃修改",
            cancelText: "继续编辑",
            okButtonProps: { danger: true },
            onOk: () => setDialog(null),
        });
    };

    const handleDelete = async (id: string) => {
        try {
            await deleteAdminBanner(id);
            message.success("常驻通知已删除");
            void queryClient.invalidateQueries({ queryKey: ["active-banner-announcements"] });
            void reload(page, pageSize);
        } catch (error) {
            message.error(error instanceof Error ? error.message : "删除失败");
        }
    };

    const handleToggleStatus = async (banner: BannerAnnouncement, nextStatus: boolean) => {
        if (togglingIdsRef.current.has(banner.id)) return;
        togglingIdsRef.current.add(banner.id);
        try {
            const noticeType = normalizeBannerNoticeType(banner.noticeType);
            await updateAdminBanner(banner.id, {
                title: banner.title,
                // 必须带上样式分段与通知类型：后端更新走显式字段表，漏传会把它们清空。
                titleRuns: banner.titleRuns,
                noticeType,
                customColor: noticeType === "custom" ? normalizeBannerNoticeColor(banner.customColor) || BANNER_NOTICE_CUSTOM_DEFAULT_COLOR : undefined,
                backgroundEffect: normalizeBannerBackgroundEffect(banner.backgroundEffect),
                link: banner.link,
                status: nextStatus ? "active" : "disabled",
                sortOrder: banner.sortOrder ?? 0,
                startsAt: banner.startsAt,
                endsAt: banner.endsAt,
            });
            message.success(nextStatus ? "常驻通知已启用" : "常驻通知已禁用");
            void queryClient.invalidateQueries({ queryKey: ["active-banner-announcements"] });
            void reload(page, pageSize);
        } catch (error) {
            message.error(error instanceof Error ? error.message : "更新状态失败");
        } finally {
            togglingIdsRef.current.delete(banner.id);
        }
    };

    const handleSubmit = async (values: FormValues) => {
        if (submittingRef.current) return;
        setTitleTouched(true);
        const runs = normalizeBannerTitleRuns(titleRuns);
        const plain = bannerTitlePlainText(runs).trim();
        if (!plain || !runs.length) {
            message.error("请填写通知标题");
            return;
        }
        if (bannerTitleCharCount(runs) > BANNER_TITLE_MAX_CHARS) {
            message.error(`通知标题不能超过 ${BANNER_TITLE_MAX_CHARS} 个字符`);
            return;
        }
        const selectedNoticeType = values.noticeType || noticeType;
        const customColor = selectedNoticeType === "custom" ? normalizeBannerNoticeColor(values.customColor) : undefined;
        if (selectedNoticeType === "custom" && !customColor) {
            message.error("请选择有效的自定义通知条底色");
            return;
        }
        submittingRef.current = true;
        setSubmitting(true);
        try {
            const startsAt = values.dateRange?.[0] ? values.dateRange[0].toISOString() : undefined;
            const endsAt = values.dateRange?.[1] ? values.dateRange[1].toISOString() : undefined;
            const payload = {
                title: plain,
                titleRuns: runs,
                noticeType: selectedNoticeType,
                customColor,
                backgroundEffect: normalizeBannerBackgroundEffect(values.backgroundEffect),
                link: values.link?.trim() || undefined,
                status: (values.status ? "active" : "disabled") as "active" | "disabled",
                sortOrder: values.sortOrder || 0,
                startsAt,
                endsAt,
            };

            if (dialog?.mode === "edit") {
                await updateAdminBanner(dialog.banner.id, payload);
                message.success("常驻通知已更新");
            } else {
                await createAdminBanner(payload);
                message.success("常驻通知已新建");
            }
            setDialog(null);
            form.resetFields();
            void queryClient.invalidateQueries({ queryKey: ["active-banner-announcements"] });
            void reload(1, pageSize);
        } catch (error) {
            message.error(error instanceof Error ? error.message : "保存常驻通知失败");
        } finally {
            submittingRef.current = false;
            setSubmitting(false);
        }
    };

    const columns: ColumnsType<BannerAnnouncement> = [
        { title: "创建时间", dataIndex: "createdAt", key: "createdAt", width: 125, render: (date: string) => <AdminRecordTime value={date} /> },
        {
            title: "通知标题",
            dataIndex: "title",
            key: "title",
            render: (text: string, record) => <AdminRecordCell primary={text} secondary={record.link} />,
        },
        {
            title: "类型",
            key: "noticeType",
            width: 92,
            // 用真实底色渲染类型，和前台/预览看到的是同一个 token。
            render: (_, record) => (
                <span className="inline-flex items-center rounded-full px-2 py-0.5 text-[var(--fs-micro)] font-semibold text-white" style={bannerAnnouncementBarStyle(record.noticeType, record.customColor)}>
                    {bannerNoticeTypeLabel(record.noticeType)}
                </span>
            ),
        },
        {
            title: "状态",
            dataIndex: "status",
            key: "status",
            width: 110,
            render: (value: string, record) => <Switch size="small" aria-label={`启用通知 ${record.title}`} checkedChildren="启用" unCheckedChildren="停用" checked={value === "active"} onChange={(checked) => void handleToggleStatus(record, checked)} />,
        },
        {
            title: "有效期",
            key: "validity",
            width: 280,
            render: (_, record) => {
                if (!record.startsAt && !record.endsAt) {
                    return <AdminFieldTag>长期有效</AdminFieldTag>;
                }
                const startStr = record.startsAt ? dayjs(record.startsAt).format("YYYY-MM-DD HH:mm") : "不限";
                const endStr = record.endsAt ? dayjs(record.endsAt).format("YYYY-MM-DD HH:mm") : "不限";
                return <AdminRecordCell primary={`起 ${startStr}`} secondary={`止 ${endStr}`} />;
            },
        },
        {
            title: "操作",
            key: "action",
            width: 120,
            align: "right",
            render: (_, record) => (
                <div className="flex justify-end gap-1">
                    <Button type="text" size="small" icon={<Edit3 className="size-3.5" />} onClick={() => openEdit(record)}>
                        编辑
                    </Button>
                    <Popconfirm title="确认删除此常驻通知？" onConfirm={() => void handleDelete(record.id)}>
                        <Button type="text" size="small" danger icon={<Trash2 className="size-3.5" />}>
                            删除
                        </Button>
                    </Popconfirm>
                </div>
            ),
        },
    ];

    const hasFilters = Boolean(keyword.trim() || status !== "all");
    const titleMissing = titleTouched && (!titleRuns.length || !bannerTitlePlainText(titleRuns).trim());
    const titleTooLong = bannerTitleCharCount(titleRuns) > BANNER_TITLE_MAX_CHARS;

    return (
        <div className="flex min-h-0 flex-1 flex-col pb-4">
            <AdminDataTable
                toolbar={
                    <Input
                        allowClear
                        aria-label="搜索常驻通知标题"
                        className="app-list-search"
                        prefix={<Search className="size-4 text-foreground/40" />}
                        value={keyword}
                        placeholder="搜索常驻通知标题"
                        onChange={(event) => {
                            setKeyword(event.target.value);
                            setPage(1);
                        }}
                    />
                }
                toolbarActive={hasFilters}
                toolbarFilters={
                    <Select
                        aria-label="按状态筛选常驻通知"
                        className="w-32"
                        value={status}
                        onChange={(value) => {
                            setStatus(value);
                            setPage(1);
                        }}
                        options={[
                            { label: "全部状态", value: "all" },
                            { label: "已启用", value: "active" },
                            { label: "已禁用", value: "disabled" },
                        ]}
                    />
                }
                onReset={() => {
                    setKeyword("");
                    setStatus("all");
                    setPage(1);
                }}
                empty={<AdminTableEmpty filtered={hasFilters} title={listError ? "常驻通知读取失败" : undefined} description={listError || undefined} action={listError ? <Button onClick={() => void reload(page, pageSize)}>重试</Button> : undefined} />}
                table={{
                    rowKey: "id",
                    size: "small",
                    loading,
                    columns,
                    dataSource: banners,
                    tableLayout: "fixed",
                    scroll: { x: 960 },
                    pagination: {
                        current: page,
                        pageSize,
                        total,
                        onChange: (p, ps) => {
                            setPage(p);
                            setPageSize(ps);
                            void reload(p, ps);
                        },
                    },
                }}
            />

            <AdminModal
                title={dialog?.mode === "edit" ? "编辑常驻通知" : "新建常驻通知"}
                open={Boolean(dialog)}
                onCancel={requestClose}
                onOk={() => form.submit()}
                confirmLoading={submitting}
                centered
                destroyOnHidden
                width="min(880px, calc(100vw - 32px))"
            >
                <Form
                    form={form}
                    layout="vertical"
                    // 表单比弹窗高时在表单内部滚动，底部按钮始终可见；下拉层由 AntD 挂到 body，不会被裁剪。
                    style={{ maxHeight: "68vh", overflowY: "auto", paddingRight: 4 }}
                    onFinish={(values) => void handleSubmit(values)}
                    onValuesChange={() => setDirty(true)}
                >
                    <Form.Item name="noticeType" label="通知类型" extra="预设底色随浅色 / 深色主题变化；自定义颜色在两种主题下保持一致">
                        <BannerNoticeTypeSelector
                            value={noticeType}
                            customColor={customColorValue}
                            onChange={(next) => {
                                setNoticeType(next);
                                form.setFieldValue("noticeType", next);
                                if (next === "custom" && !normalizeBannerNoticeColor(customColorValue)) {
                                    form.setFieldValue("customColor", BANNER_NOTICE_CUSTOM_DEFAULT_COLOR);
                                }
                                setDirty(true);
                            }}
                            onCustomColorChange={(color) => {
                                setNoticeType("custom");
                                form.setFieldsValue({ noticeType: "custom", customColor: color });
                                setDirty(true);
                            }}
                        />
                    </Form.Item>
                    <Form.Item name="customColor" hidden>
                        <Input />
                    </Form.Item>

                    <Form.Item
                        label="通知标题"
                        required
                        validateStatus={titleMissing || titleTooLong ? "error" : undefined}
                        help={titleMissing ? "请输入常驻通知标题" : titleTooLong ? `已超出 ${BANNER_TITLE_MAX_CHARS} 个字符上限` : "支持按选区设置字号、字重、字体与颜色，用「图标」插入 emoji 素材；标题在通知条内固定单行展示"}
                    >
                        <BannerTitleEditor
                            key={dialog?.mode === "edit" ? dialog.banner.id : "create"}
                            value={titleRuns}
                            onChange={(runs) => {
                                setTitleRuns(runs);
                                setDirty(true);
                            }}
                        />
                    </Form.Item>

                    <Form.Item name="backgroundEffect" label="横条背景动效预设" extra="动效覆盖整条通知横幅背景，不改变标题文字；开启减少动态效果后会暂停">
                        <Select aria-label="横条背景动效预设" options={BANNER_BACKGROUND_EFFECTS.map((effect) => ({ value: effect.key, label: `${effect.label} · ${effect.hint}` }))} />
                    </Form.Item>

                    {/* 预览放在 Form 内但不用 Form.Item：避免 AntD 向非表单控件注入 value/onChange/ref。 */}
                    <div className="mb-6">
                        <div className="mb-2 text-sm text-foreground/85">前台效果预览</div>
                        <BannerNoticePreview runs={titleRuns} hasLink={Boolean(linkValue?.trim())} noticeType={noticeType} customColor={customColorValue} backgroundEffect={backgroundEffectValue} endsAt={dateRangeValue?.[1]?.toISOString()} />
                    </div>

                    <Form.Item name="link" label="跳转链接（可选）" extra="支持 https:// 外链或以 / 开头的站内路径（如 /projects）；留空表示不可点击" rules={[{ max: 500, message: "链接最多 500 字符" }]}>
                        <Input maxLength={500} placeholder="https://… 或 /projects" />
                    </Form.Item>

                    <Form.Item name="status" label="发布状态" valuePropName="checked">
                        <Switch checkedChildren="启用" unCheckedChildren="禁用" />
                    </Form.Item>
                    <Form.Item name="sortOrder" label="展示顺序" extra="数字越小越靠前；相同顺序按创建时间倒序">
                        <InputNumber min={0} max={999999} precision={0} className="w-full" />
                    </Form.Item>

                    <Form.Item name="dateRange" label="有效期（可选）" extra="留空表示长期有效；设置时间段后仅在有效期内于前台展示">
                        <DatePicker.RangePicker showTime format="YYYY-MM-DD HH:mm" className="w-full" />
                    </Form.Item>
                </Form>
            </AdminModal>
        </div>
    );
}
