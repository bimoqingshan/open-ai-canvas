import { App, Button } from "antd";
import { CreditCard } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { PaymentCheckoutCode } from "@/components/payment-checkout-code";
import { AppModal } from "@/components/ui/product/app-modal";
import { translate } from "@/i18n";
import { createClientUUID } from "@/lib/client-id";
import { paymentOrderGrantLabel } from "@/lib/payment-order-grant";
import { closePaymentOrder, createPaymentOrder, formatPaymentAmount, getPaymentOrder, queryPaymentOrder, refreshPaymentCheckout, type PaymentOrder } from "@/services/api/payments";

function grantedText(order: PaymentOrder) {
    if (order.productKind === "membership") return translate("membership.confirmed");
    return order.productKind === "storage" ? translate("account.payment.grantedStorage") : translate("account.payment.grantedCredits");
}

function notGrantedText(order: PaymentOrder) {
    if (order.productKind === "membership") return translate("account.payment.orderClosed");
    return order.productKind === "storage" ? translate("account.payment.closedStorage") : translate("account.payment.closedCredits");
}

const POLL_INTERVAL_MS = 4_000;
const POLL_EXPIRY_GRACE_MS = 60_000;
const MAX_CONSECUTIVE_POLL_FAILURES = 5;

/**
 * 在线支付下单、扫码、轮询、关单与重建收银台的共用流程。
 * onGranted 对每个订单只触发一次，调用方在其中刷新余额或容量。
 */
export function usePaymentOrderFlow({ onGranted }: { onGranted: (order: PaymentOrder) => Promise<void> | void }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const [order, setOrder] = useState<PaymentOrder | null>(null);
    const [open, setOpen] = useState(false);
    const [creating, setCreating] = useState(false);
    const [querying, setQuerying] = useState(false);
    const idempotencyKey = useRef("");
    const grantedOrderId = useRef("");
    const settlingRef = useRef<{ orderId: string; promise: Promise<void> } | null>(null);
    const creatingRef = useRef(false);
    const queryingRef = useRef(false);
    const pollingRef = useRef(false);
    const queryTokenRef = useRef(0);
    const activeOrderIdRef = useRef<string | null>(null);
    const orderAbortRef = useRef<AbortController | null>(null);
    const pollAbortRef = useRef<AbortController | null>(null);
    const mountedRef = useRef(true);
    const onGrantedRef = useRef(onGranted);
    onGrantedRef.current = onGranted;

    const abortBackgroundPoll = () => {
        pollAbortRef.current?.abort();
        pollAbortRef.current = null;
        pollingRef.current = false;
    };

    const resetOrderSession = (nextOrderId: string | null) => {
        abortBackgroundPoll();
        orderAbortRef.current?.abort();
        const controller = nextOrderId ? new AbortController() : null;
        orderAbortRef.current = controller;
        activeOrderIdRef.current = nextOrderId;
        queryTokenRef.current += 1;
        queryingRef.current = false;
        if (mountedRef.current) setQuerying(false);
        return controller?.signal;
    };

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
            abortBackgroundPoll();
            orderAbortRef.current?.abort();
            orderAbortRef.current = null;
            activeOrderIdRef.current = null;
        };
    }, []);

    const settle = async (next: PaymentOrder) => {
        if (next.status !== "credited" || grantedOrderId.current === next.id) return;
        if (settlingRef.current?.orderId === next.id) return settlingRef.current.promise;
        const promise = (async () => {
            try {
                await onGrantedRef.current(next);
                grantedOrderId.current = next.id;
            } finally {
                if (settlingRef.current?.orderId === next.id) settlingRef.current = null;
            }
        })();
        settlingRef.current = { orderId: next.id, promise };
        return promise;
    };

    const settleSafely = async (next: PaymentOrder) => {
        try {
            await settle(next);
        } catch (error) {
            // 订单已入账，权益刷新失败不覆盖订单成功状态，留待下次查询或手动刷新重试。
            console.warn("支付到账回调刷新失败", error);
        }
    };

    useEffect(() => {
        if (!open || !order || !["created", "pending", "closing"].includes(order.status)) return;
        const orderId = order.id;
        const expiresMs = Date.parse(order.expiresAt);
        if (activeOrderIdRef.current !== orderId || !orderAbortRef.current || orderAbortRef.current.signal.aborted) {
            resetOrderSession(orderId);
        }
        const signal = orderAbortRef.current?.signal;
        let active = true;
        let timer: number | undefined;
        let consecutiveFailures = 0;

        const shouldStopPolling = () => {
            if (!active || !mountedRef.current || signal?.aborted || activeOrderIdRef.current !== orderId) return true;
            if (consecutiveFailures >= MAX_CONSECUTIVE_POLL_FAILURES) return true;
            if (Number.isFinite(expiresMs) && Date.now() > expiresMs + POLL_EXPIRY_GRACE_MS) return true;
            return false;
        };

        const clearTimer = () => {
            if (timer !== undefined) {
                window.clearTimeout(timer);
                timer = undefined;
            }
        };

        const scheduleNext = () => {
            clearTimer();
            if (shouldStopPolling()) return;
            if (typeof document !== "undefined" && document.hidden) return;
            timer = window.setTimeout(() => {
                if (shouldStopPolling() || (typeof document !== "undefined" && document.hidden)) return;
                void refresh(orderId, true).then((outcome) => {
                    if (outcome === "ok") consecutiveFailures = 0;
                    else if (outcome === "error") consecutiveFailures += 1;
                    scheduleNext();
                });
            }, POLL_INTERVAL_MS);
        };

        const onVisibility = () => {
            if (document.hidden) {
                clearTimer();
                return;
            }
            if (shouldStopPolling()) return;
            void refresh(orderId, true).then((outcome) => {
                if (outcome === "ok") consecutiveFailures = 0;
                else if (outcome === "error") consecutiveFailures += 1;
                scheduleNext();
            });
        };

        const onAbort = () => {
            active = false;
            clearTimer();
        };
        signal?.addEventListener("abort", onAbort, { once: true });
        document.addEventListener("visibilitychange", onVisibility);
        scheduleNext();
        return () => {
            active = false;
            signal?.removeEventListener("abort", onAbort);
            document.removeEventListener("visibilitychange", onVisibility);
            clearTimer();
        };
    }, [open, order?.id, order?.status, order?.expiresAt]);

    /** 切换商品或支付方式后必须换新的幂等键，否则后端会拒绝“同键不同单”。 */
    const resetIdempotency = () => {
        idempotencyKey.current = "";
    };

    const start = async (productId: string, providerId: string, method?: string, membershipVersion?: string) => {
        if (creatingRef.current) return;
        creatingRef.current = true;
        setCreating(true);
        try {
            if (!idempotencyKey.current) idempotencyKey.current = createClientUUID();
            const result = await createPaymentOrder({ productId, providerId, method, membershipVersion, idempotencyKey: idempotencyKey.current });
            idempotencyKey.current = "";
            if (!mountedRef.current) return;
            const signal = resetOrderSession(result.order.id);
            setOrder(result.order);
            await settleSafely(result.order);
            if (!mountedRef.current || signal?.aborted || activeOrderIdRef.current !== result.order.id) return;
            if (result.order.checkout.mode === "redirect" && result.order.checkout.url) {
                window.location.assign(result.order.checkout.url);
                return;
            }
            setOpen(true);
        } catch (error) {
            if (mountedRef.current) message.error(error instanceof Error ? error.message : t("account.payment.createFailed"));
        } finally {
            creatingRef.current = false;
            if (mountedRef.current) setCreating(false);
        }
    };

    /** 支付跳转返回后展示指定订单的结果。 */
    const showOrder = async (orderId: string) => {
        const signal = resetOrderSession(orderId);
        try {
            const result = await getPaymentOrder(orderId, signal);
            if (!mountedRef.current || signal?.aborted || activeOrderIdRef.current !== orderId) return;
            setOrder(result.order);
            setOpen(true);
            await settleSafely(result.order);
        } catch (error) {
            if (mountedRef.current && !signal?.aborted && activeOrderIdRef.current === orderId) {
                message.error(error instanceof Error ? error.message : t("account.payment.loadFailed"));
            }
        }
    };

    async function refresh(orderId = order?.id, silent = false): Promise<"ok" | "error" | "skipped"> {
        if (!orderId) return "skipped";
        if (activeOrderIdRef.current && orderId !== activeOrderIdRef.current) return "skipped";
        const signal = orderAbortRef.current?.signal;
        if (signal?.aborted) return "skipped";
        if (silent) {
            if (pollingRef.current || queryingRef.current) return "skipped";
            pollingRef.current = true;
            const pollController = new AbortController();
            pollAbortRef.current = pollController;
            const forwardAbort = () => pollController.abort();
            signal?.addEventListener("abort", forwardAbort, { once: true });
            try {
                const result = await queryPaymentOrder(orderId, pollController.signal);
                if (!mountedRef.current || signal?.aborted || pollController.signal.aborted || activeOrderIdRef.current !== orderId || queryingRef.current) return "skipped";
                setOrder(result.order);
                if (result.order.status === "credited") await settleSafely(result.order);
                return "ok";
            } catch {
                return pollController.signal.aborted || signal?.aborted ? "skipped" : "error";
            } finally {
                signal?.removeEventListener("abort", forwardAbort);
                if (pollAbortRef.current === pollController) {
                    pollAbortRef.current = null;
                    pollingRef.current = false;
                }
            }
        }
        if (queryingRef.current) return "skipped";
        abortBackgroundPoll();
        queryingRef.current = true;
        const token = ++queryTokenRef.current;
        setQuerying(true);
        try {
            const result = await queryPaymentOrder(orderId, signal);
            if (!mountedRef.current || signal?.aborted || activeOrderIdRef.current !== orderId) return "skipped";
            setOrder(result.order);
            if (result.order.status === "credited") {
                await settleSafely(result.order);
                if (mountedRef.current && activeOrderIdRef.current === orderId) message.success(grantedText(result.order));
            } else if (result.order.status === "closed") message.warning(notGrantedText(result.order));
            else message.info(t("account.payment.notConfirmed"));
            return "ok";
        } catch (error) {
            if (mountedRef.current && !signal?.aborted && activeOrderIdRef.current === orderId) {
                message.error(error instanceof Error ? error.message : t("account.payment.queryFailed"));
            }
            return "error";
        } finally {
            if (queryTokenRef.current === token) {
                queryingRef.current = false;
                if (mountedRef.current) setQuerying(false);
            }
        }
    }

    const cancel = async () => {
        const currentOrder = order;
        if (!currentOrder || queryingRef.current) return;
        const orderId = currentOrder.id;
        const signal = orderAbortRef.current?.signal;
        if (signal?.aborted || activeOrderIdRef.current !== orderId) return;
        abortBackgroundPoll();
        queryingRef.current = true;
        const token = ++queryTokenRef.current;
        setQuerying(true);
        try {
            const result = await closePaymentOrder(orderId, signal);
            if (!mountedRef.current || signal?.aborted || activeOrderIdRef.current !== orderId) return;
            setOrder(result.order);
            if (result.order.status === "credited") await settleSafely(result.order);
            else if (result.order.status === "closed") message.success(t("account.payment.orderClosed"));
        } catch (error) {
            if (mountedRef.current && !signal?.aborted && activeOrderIdRef.current === orderId) {
                message.error(error instanceof Error ? error.message : t("account.payment.closeFailed"));
            }
        } finally {
            if (queryTokenRef.current === token) {
                queryingRef.current = false;
                if (mountedRef.current) setQuerying(false);
            }
        }
    };

    const retry = async () => {
        const currentOrder = order;
        if (!currentOrder || queryingRef.current) return;
        const orderId = currentOrder.id;
        const signal = orderAbortRef.current?.signal;
        if (signal?.aborted || activeOrderIdRef.current !== orderId) return;
        abortBackgroundPoll();
        queryingRef.current = true;
        const token = ++queryTokenRef.current;
        setQuerying(true);
        try {
            const result = await refreshPaymentCheckout(orderId, signal);
            if (!mountedRef.current || signal?.aborted || activeOrderIdRef.current !== orderId) return;
            setOrder(result.order);
            if (result.order.status === "credited") {
                await settleSafely(result.order);
                return;
            }
            if (result.order.checkout.mode === "redirect" && result.order.checkout.url && mountedRef.current && !signal?.aborted && activeOrderIdRef.current === orderId) {
                window.location.assign(result.order.checkout.url);
            }
        } catch (error) {
            if (mountedRef.current && !signal?.aborted && activeOrderIdRef.current === orderId) {
                message.error(error instanceof Error ? error.message : t("account.payment.refreshFailed"));
            }
        } finally {
            if (queryTokenRef.current === token) {
                queryingRef.current = false;
                if (mountedRef.current) setQuerying(false);
            }
        }
    };

    const close = () => {
        resetOrderSession(null);
        setOpen(false);
    };

    const dialog = (
        <AppModal
            open={open}
            title={
                order?.status === "credited"
                    ? order.productKind === "membership"
                        ? t("membership.confirmed")
                        : order.productKind === "storage"
                          ? t("account.payment.storageDone")
                          : t("account.payment.topupDone")
                    : order?.checkout.mode === "qr_code"
                      ? t("account.payment.scanTitle")
                      : t("account.payment.confirmTitle")
            }
            centered
            width={430}
            onCancel={close}
            footer={paymentFooter(
                order,
                querying,
                close,
                cancel,
                async () => {
                    await refresh();
                },
                retry,
            )}
        >
            {order ? (
                <div className="workspace-wallet-payment">
                    <span className="workspace-wallet-payment-icon">
                        <CreditCard />
                    </span>
                    <strong>{formatPaymentAmount(order.amountFen, order.currency)}</strong>
                    {order.chargeCurrency && order.chargeCurrency !== order.currency ? (
                        <span>
                            {order.exchangeRate
                                ? t("account.payment.chargeWithRate", { amount: formatPaymentAmount(order.chargeAmountFen, order.chargeCurrency), rate: order.exchangeRate })
                                : t("account.payment.charge", { amount: formatPaymentAmount(order.chargeAmountFen, order.chargeCurrency) })}
                        </span>
                    ) : null}
                    <p>
                        {order.productName} · {paymentOrderGrantLabel(order)}
                    </p>
                    {order.membershipStartsAt && order.membershipEndsAt && (
                        <p>
                            {new Date(order.membershipStartsAt).toLocaleString()} – {new Date(order.membershipEndsAt).toLocaleString()}
                        </p>
                    )}
                    {order.status === "pending" && order.checkout.mode === "qr_code" && order.checkout.value ? (
                        <>
                            <PaymentCheckoutCode value={order.checkout.value} />
                            <span>{t("account.payment.scanHint")}</span>
                        </>
                    ) : null}
                    {order.status === "pending" && order.checkout.mode === "redirect" && order.checkout.url ? (
                        <Button type="primary" href={order.checkout.url}>
                            {t("account.payment.continuePayment")}
                        </Button>
                    ) : null}
                    <PaymentStatus order={order} open={open} />
                </div>
            ) : null}
        </AppModal>
    );

    return { order, creating, start, showOrder, resetIdempotency, dialog };
}

function PaymentStatus({ order, open }: { order: PaymentOrder; open: boolean }) {
    const { t } = useTranslation();
    const [now, setNow] = useState(() => Date.now());
    const expiresMs = Date.parse(order.expiresAt);
    const shouldTick = open && order.status === "pending" && Number.isFinite(expiresMs);

    useEffect(() => {
        if (!shouldTick) return;
        let interval: number | undefined;
        const stop = () => {
            if (interval !== undefined) {
                window.clearInterval(interval);
                interval = undefined;
            }
        };
        const start = () => {
            stop();
            const current = Date.now();
            setNow(current);
            if (current >= expiresMs || (typeof document !== "undefined" && document.hidden)) return;
            interval = window.setInterval(() => {
                if (typeof document !== "undefined" && document.hidden) return;
                const tick = Date.now();
                setNow(tick);
                if (tick >= expiresMs) stop();
            }, 1_000);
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
    }, [expiresMs, shouldTick]);

    if (order.status === "credited") return <div className="workspace-wallet-payment-status is-success">{grantedText(order)}</div>;
    if (order.status === "closed") return <div className="workspace-wallet-payment-status">{notGrantedText(order)}</div>;
    if (order.status === "create_failed") return <div className="workspace-wallet-payment-status is-error">{t("account.payment.createCheckoutFailed")}</div>;
    if (order.status === "closing" || order.status === "created") return <div className="workspace-wallet-payment-status">{t(`account.payment.status.${order.status}`)}</div>;
    if (!Number.isFinite(expiresMs)) return null;
    const remaining = Math.max(0, Math.floor((expiresMs - now) / 1000));
    const hours = Math.floor(remaining / 3600);
    const minutes = Math.floor((remaining % 3600) / 60);
    const seconds = remaining % 60;
    return <div className="workspace-wallet-payment-status">{t("account.payment.remaining", { time: `${String(hours).padStart(2, "0")}:${String(minutes).padStart(2, "0")}:${String(seconds).padStart(2, "0")}` })}</div>;
}

function paymentFooter(order: PaymentOrder | null, loading: boolean, close: () => void, cancel: () => Promise<void>, query: () => Promise<void>, retry: () => Promise<void>) {
    if (order && ["created", "pending", "closing"].includes(order.status))
        return [
            <Button key="cancel" danger disabled={loading} onClick={() => void cancel()}>
                {translate("account.payment.closeOrder")}
            </Button>,
            <Button key="query" type="primary" loading={loading} onClick={() => void query()}>
                {translate("account.payment.paid")}
            </Button>,
        ];
    if (order?.status === "create_failed")
        return [
            <Button key="cancel" danger disabled={loading} onClick={() => void cancel()}>
                {translate("account.payment.closeOrder")}
            </Button>,
            <Button key="retry" type="primary" loading={loading} onClick={() => void retry()}>
                {translate("account.payment.regenerate")}
            </Button>,
        ];
    return [
        <Button key="done" type="primary" onClick={close}>
            {translate("account.payment.done")}
        </Button>,
    ];
}
