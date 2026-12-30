import { afterAll, expect, spyOn, test } from "bun:test";
import { Window } from "happy-dom";
import type { AdminPaymentOrder } from "../../src/services/api/payments";

const dom = new Window({ url: "http://localhost/admin/payments" });
for (const key of [
    "document",
    "navigator",
    "HTMLElement",
    "HTMLBodyElement",
    "HTMLHtmlElement",
    "HTMLAnchorElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "Element",
    "SVGElement",
    "ShadowRoot",
    "Node",
    "Event",
    "CustomEvent",
    "MutationObserver",
    "ResizeObserver",
] as const) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: dom[key] });
}
Object.assign(globalThis, {
    window: dom,
    localStorage: dom.localStorage,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
    __APP_VERSION__: "test",
});
afterAll(() => dom.happyDOM.abort());

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App, ConfigProvider } = await import("antd");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { default: AdminPaymentsPage } = await import("../../src/pages/admin/payments/payments-page");
const { http } = await import("../../src/services/api/request");

const order: AdminPaymentOrder = {
    id: "test-order",
    merchantOrderNo: "abc-123",
    user: null,
    providerId: "alipay",
    productId: "product",
    productName: "积分包",
    productKind: "credits",
    amountFen: 1000,
    chargeAmountFen: 1000,
    currency: "CNY",
    chargeCurrency: "CNY",
    creditsMicrocredits: 10000000,
    status: "credited",
    checkout: { mode: "" },
    createdAt: "2026-12-01T00:00:00Z",
    updatedAt: "2026-12-01T00:05:00Z",
    expiresAt: "2026-12-01T00:30:00Z",
};

async function selectLastOption(label: string) {
    const filter = document.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
    await act(async () => filter.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true })));
    // 下拉列表采用虚拟滚动，从首项向上切换到末项。
    for (const [key, keyCode] of [
        ["ArrowUp", 38],
        ["Enter", 13],
    ] as const) {
        const event = new dom.KeyboardEvent("keydown", { bubbles: true, key });
        Object.defineProperty(event, "keyCode", { value: keyCode });
        await act(async () => filter.dispatchEvent(event));
    }
}

test("支付订单直达和历史导航保留其他参数，按需读取订单和对账，筛选后查询第一页", async () => {
    const orders: unknown[] = [];
    const details: unknown[] = [];
    const run = { id: "run-1", providerId: order.providerId, billDate: "2026-12-01", status: "completed", totalItems: 1, errorItems: 1, matchItems: 0, recoveredItems: 0, startedAt: order.createdAt, completedAt: order.updatedAt };
    const runs: unknown[] = [];
    const slowFilter = Promise.withResolvers<void>();
    const get = spyOn(http, "get").mockImplementation(async (path, options) => {
        switch (path) {
            case "/admin/payments/providers":
                return { providers: [] };
            case "/admin/payments/products":
                return { products: [] };
            case "/admin/payments/settings":
                return { settings: { defaultCurrency: "CNY", usdCnyRate: "" } };
            case "/admin/payments/orders":
                orders.push(options?.params);
                return { orders: [order], total: 1, page: 1, pageSize: 30 };
            case "/admin/payments/reconciliations":
                runs.push(options?.params);
                if (options?.params?.status === "failed") {
                    await slowFilter.promise;
                    return { runs: [], total: 0, page: 1, pageSize: 30 };
                }
                return { runs: [run], total: 1, page: 1, pageSize: 30 };
            case "/admin/payments/reconciliations/run-1/items":
                details.push(options?.params);
                return { run, items: [{ id: "item-1", merchantOrderNo: order.merchantOrderNo, amountFen: order.amountFen, currency: order.currency, result: "referral_review", resolved: false, detail: "请核对历史比例" }], total: 1, page: 1, pageSize: 30 };
            default:
                throw new Error(`未声明的请求：${path}`);
        }
    });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const router = createMemoryRouter([{ path: "/admin/payments", element: <AdminPaymentsPage /> }], { initialEntries: ["/admin/payments?source=alert&tab=orders"] });
    const selectedTab = () => host.querySelector('[role="tab"][aria-selected="true"]')?.textContent;
    const clickTab = async (name: string) => {
        const tab = [...host.querySelectorAll<HTMLElement>('[role="tab"]')].find((entry) => entry.textContent === name);
        await act(async () => tab!.click());
    };
    try {
        await act(async () =>
            root.render(
                <ConfigProvider theme={{ token: { motion: false } }}>
                    <App>
                        <RouterProvider router={router} />
                    </App>
                </ConfigProvider>,
            ),
        );
        expect(selectedTab()).toBe("支付订单");
        expect(orders).toHaveLength(1);
        expect(runs).toHaveLength(0);
        await clickTab("支付对账");
        expect(router.state.location.search).toBe("?source=alert&tab=reconciliation");
        expect(runs).toHaveLength(1);
        await clickTab("支付渠道");
        expect(router.state.location.search).toBe("?source=alert");
        await act(async () => router.navigate(-1));
        expect(selectedTab()).toBe("支付对账");
        await act(async () => router.navigate(1));
        expect(selectedTab()).toBe("支付渠道");
        await act(async () => router.navigate(-2));
        expect(selectedTab()).toBe("支付订单");
        expect(orders).toHaveLength(1);
        expect(runs).toHaveLength(1);

        const input = host.querySelector<HTMLInputElement>('[aria-label="搜索支付订单"]')!;
        const exportButton = host.querySelector<HTMLButtonElement>('[title^="导出筛选后的全部订单"] button')!;
        expect(exportButton.disabled).toBe(false);
        for (const value of ["abc", " abc-123 "]) {
            await act(async () => {
                Object.getOwnPropertyDescriptor(dom.HTMLInputElement.prototype, "value")!.set!.call(input, value);
                input.dispatchEvent(new Event("input", { bubbles: true }));
            });
        }
        expect(exportButton.disabled).toBe(true);
        expect(orders).toHaveLength(1);
        await act(async () => Bun.sleep(350));
        expect(orders).toHaveLength(2);
        expect(orders[1]).toMatchObject({ page: 1, keyword: "abc-123" });
        expect(exportButton.disabled).toBe(false);
        const reset = [...host.querySelectorAll<HTMLButtonElement>("button")].find((element) => element.textContent?.replace(/\s/g, "") === "重置");
        await act(async () => reset!.click());
        await clickTab("支付对账");
        await act(async () => Bun.sleep(350));
        expect(orders).toHaveLength(2);
        await clickTab("支付订单");
        expect(orders).toHaveLength(3);
        expect(orders[2]).not.toHaveProperty("keyword");
        await act(async () => router.navigate("/admin/payments?tab=redemption"));
        expect(selectedTab()).toBe("支付渠道");

        await clickTab("支付对账");
        const runExport = host.querySelector<HTMLButtonElement>('[title^="导出筛选后的全部对账"] button')!;
        await selectLastOption("对账执行状态");
        expect(runs).toHaveLength(2);
        expect(runs.at(-1)).toMatchObject({ page: 1, status: "failed" });
        expect(runExport.disabled).toBe(true);
        const resetRuns = [...runExport.closest(".admin-data-table")!.querySelectorAll<HTMLButtonElement>("button")].find((element) => element.textContent?.replace(/\s/g, "") === "重置");
        await act(async () => resetRuns!.click());
        expect(runs).toHaveLength(3);
        expect(runs.at(-1)).toEqual({ page: 1, pageSize: 30 });
        await act(async () => slowFilter.resolve());
        expect(runExport.disabled).toBe(false);
        const view = [...host.querySelectorAll<HTMLButtonElement>("button")].find((element) => element.textContent?.replace(/\s/g, "") === "查看");
        await act(async () => view!.click());
        expect(document.body.textContent).toContain("请核对历史比例");
        expect(document.body.textContent).toContain("返佣待复核");
        await selectLastOption("对账结果");
        expect(details.at(-1)).toMatchObject({ page: 1, result: "referral_review" });
    } finally {
        await act(async () => root.unmount());
        router.dispose();
        host.remove();
        get.mockRestore();
    }
});
