import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { AccountFileStorageUsage } from "../../src/services/api/resources";
import type { WalletHistoryEntry, WalletHistoryType, WalletSummary } from "../../src/services/api/wallet";

const dom = new Window({ url: "https://canvas.example/" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    HTMLElement: dom.HTMLElement,
    HTMLBodyElement: dom.HTMLBodyElement,
    HTMLHtmlElement: dom.HTMLHtmlElement,
    SVGElement: dom.SVGElement,
    Element: dom.Element,
    ShadowRoot: dom.ShadowRoot,
    ResizeObserver: dom.ResizeObserver,
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    Event: dom.Event,
    CustomEvent: dom.CustomEvent,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App } = await import("antd");
const { MemoryRouter } = await import("react-router");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { WorkspaceWalletModal } = await import("../../src/components/layout/workspace-wallet-modal");
const { apiClient } = await import("../../src/services/api/request");
const { accountFileStorageUsageQueryKey } = await import("../../src/lib/account-storage-usage");

afterAll(() => dom.happyDOM.abort());

type WalletRequest = {
    type: WalletHistoryType;
    page: number;
    reply: (entries: WalletHistoryEntry[], total?: number, balance?: Partial<WalletSummary["account"]>) => void;
    fail: (message: string) => void;
};
const createdAt = "2026-11-17T10:47:32+08:00";
const billing: WalletHistoryEntry = {
    id: "billing",
    type: "billing",
    billingOrderId: "billing",
    billingStatus: "settled",
    reservedMicrocredits: 11_666,
    chargedMicrocredits: 3_904,
    refundedMicrocredits: 7_762,
    createdAt,
};
const income: WalletHistoryEntry = {
    id: "income",
    type: "payment_topup",
    amountMicrocredits: 1_000_000,
    paymentProviderId: "wechat-native",
    paymentProviderName: "微信支付",
    createdAt,
};

const GB = 1024 ** 3;
const initialUsage = { usedBytes: 0, totalBytes: GB, baseBytes: GB, purchasedBytes: 0, overLimit: false, readOnly: false };

async function renderWallet(initialTab: "income" | "history" | "topup" = "history", loadProducts?: () => unknown[], creditsEnabled = true, loadUsage: () => AccountFileStorageUsage | Promise<AccountFileStorageUsage> = () => initialUsage) {
    const requests: WalletRequest[] = [];
    apiClient.defaults.adapter = async (request) => {
        const response = (data: unknown) => ({ status: 200, statusText: "OK", headers: {}, config: request, data: { code: 0, data } });
        if (request.url === "/wallet") {
            return new Promise((resolve, reject) => {
                requests.push({
                    type: request.params.type,
                    page: request.params.page,
                    reply: (entries, total = entries.length, balance) =>
                        resolve(
                            response({
                                account: { userId: "member", availableMicrocredits: 1_000_000, reservedMicrocredits: 0, version: 1, createdAt, updatedAt: createdAt, ...balance },
                                entries,
                                total,
                                page: request.params.page,
                                pageSize: request.params.pageSize,
                                policy: { signupBonusMicrocredits: 0, checkinBonusMicrocredits: 0, checkedInToday: false },
                            } satisfies WalletSummary),
                        ),
                    fail: (message) => reject(new Error(message)),
                });
            });
        }
        switch (request.url) {
            case "/payments/products":
                return response({ products: loadProducts?.() ?? [] });
            case "/payments/providers":
                return response({ providers: [] });
            case "/payments/orders":
                return response({ orders: [], total: 0 });
            case "/payments/settings":
                return response({ settings: { defaultCurrency: "CNY", usdCnyRate: "" } });
            case "/resources/storage-grants":
                return response({ grants: [] });
            case "/resources/storage-usage":
                return response({ usage: await loadUsage() });
            default:
                throw new Error(`Unexpected request ${request.url}`);
        }
    };
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    await act(async () => {
        root.render(
            <MemoryRouter>
                <QueryClientProvider client={queryClient}>
                    <App>
                        <WorkspaceWalletModal open initialTab={initialTab} creditsEnabled={creditsEnabled} onClose={() => {}} />
                    </App>
                </QueryClientProvider>
            </MemoryRouter>,
        );
    });
    return {
        requests,
        queryClient,
        close: async () => {
            await act(async () => root.unmount());
            queryClient.clear();
            host.remove();
        },
    };
}

async function clickButton(label: string) {
    const button = [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.replace(/\s/g, "") === label || item.getAttribute("aria-label") === label);
    expect(button).toBeDefined();
    expect(button!.disabled).toBe(false);
    await act(async () => button!.click());
}

async function navigate(group: string, key: string, expectedIndex: number) {
    const tabs = [...document.querySelectorAll<HTMLButtonElement>(group + ' [role="tab"]')];
    const current = tabs.find((tab) => tab.getAttribute("aria-selected") === "true")!;
    await act(async () => {
        current.focus();
        current.dispatchEvent(new dom.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
    });
    expect(document.activeElement).toBe(tabs[expectedIndex]);
    expect(tabs.filter((tab) => tab.tabIndex === 0)).toEqual([tabs[expectedIndex]!]);
    expect(tabs[expectedIndex]!.getAttribute("aria-selected")).toBe("true");
    if (group === ".wallet-topup-nav") {
        const panel = document.getElementById(tabs[expectedIndex]!.getAttribute("aria-controls")!)!;
        expect(panel.getAttribute("role")).toBe("tabpanel");
        expect(panel.querySelector(".workspace-wallet-content")).not.toBeNull();
        expect(document.getElementById(panel.getAttribute("aria-labelledby")!)).toBe(tabs[expectedIndex]);
        for (const tab of tabs) expect(tab.getAttribute("aria-controls")).toBe(panel.id);
    }
}

test("wallet keyboard navigation wraps within each tab list and skips the redeem dialog", async () => {
    const modal = await renderWallet("topup", () => [{ id: "basic", name: "基础积分包", kind: "credits", enabled: true, canPurchase: true, creditsMicrocredits: 100_000_000, currency: "CNY", amountFen: 1000, saleStrategy: "unlimited" }]);
    try {
        await act(async () => modal.requests[0]!.reply([]));
        await navigate(".wallet-topup-category-nav", "ArrowLeft", 1);
        await navigate(".wallet-topup-category-nav", "ArrowRight", 0);
        await navigate(".wallet-topup-nav", "ArrowRight", 1);
        await navigate(".wallet-topup-nav", "ArrowRight", 2);
        expect(document.querySelector('.wallet-topup-nav [aria-haspopup="dialog"]')?.getAttribute("aria-expanded")).toBe("false");
        await navigate(".wallet-topup-nav", "End", 3);
        await navigate(".wallet-topup-nav", "ArrowRight", 0);
        await navigate(".wallet-topup-nav", "ArrowLeft", 3);
        await navigate(".wallet-topup-nav", "Home", 0);
    } finally {
        await modal.close();
    }
});

test("wallet only navigates visible tabs when credits are disabled", async () => {
    const modal = await renderWallet("topup", undefined, false);
    try {
        await navigate(".wallet-topup-nav", "End", 1);
        await navigate(".wallet-topup-nav", "ArrowRight", 0);
        expect(modal.requests).toHaveLength(0);
    } finally {
        await modal.close();
    }
});

test("扩容页加载时不显示零容量，读取后展示使用量、基础与已购容量", async () => {
    const usage = Promise.withResolvers<AccountFileStorageUsage>();
    const modal = await renderWallet("topup", undefined, false, () => usage.promise);
    try {
        const panel = document.querySelector(".wallet-topup-storage")!;
        expect(panel.textContent).toContain("正在统计容量");
        expect(panel.querySelector('[role="progressbar"]')).toBeNull();
        await act(async () => {
            usage.resolve({ ...initialUsage, usedBytes: 2 * GB, totalBytes: 10 * GB, baseBytes: 4 * GB, purchasedBytes: 6 * GB });
            await Bun.sleep(10);
        });
        expect(panel.textContent).toContain("已用 2.0 GB / 10 GB");
        expect(panel.textContent).toContain("基础 4 GB + 已购 6 GB");
        expect(panel.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow")).toBe("20");
        expect(modal.requests).toHaveLength(0);
    } finally {
        await modal.close();
    }
});

test("容量刷新失败隐藏旧统计，重试不重载套餐或钱包，超额后仍可清理素材", async () => {
    let loads = 0;
    let productLoads = 0;
    const modal = await renderWallet(
        "topup",
        () => {
            productLoads++;
            return [{ id: "storage", name: "扩容套餐", kind: "storage", enabled: true, canPurchase: true, storageBytes: 2 * GB, storageDurationDays: 30, currency: "CNY", amountFen: 1000, saleStrategy: "unlimited" }];
        },
        true,
        () => {
            if (++loads === 1) return initialUsage;
            if (loads === 2) throw new Error("容量查询失败");
            return { ...initialUsage, usedBytes: 2 * GB, overLimit: true, readOnly: true };
        },
    );
    try {
        await act(async () => modal.requests[0]!.reply([]));
        await act(async () => Bun.sleep(10));
        const panel = document.querySelector(".wallet-topup-storage")!;
        expect(panel.textContent).toContain("已用 0 B / 1.0 GB");
        expect(panel.textContent).toContain("基础 1 GB");
        await act(async () => {
            await modal.queryClient.invalidateQueries({ queryKey: accountFileStorageUsageQueryKey });
            await Bun.sleep(10);
        });
        expect(panel.querySelector('[role="alert"]')?.textContent).toContain("容量暂不可用");
        expect(panel.querySelector('[role="progressbar"]')).toBeNull();
        expect(panel.textContent).not.toContain("已用");
        await clickButton("重试加载账号容量");
        await act(async () => Bun.sleep(10));
        expect(panel.querySelector('[role="alert"]')).toBeNull();
        expect(panel.textContent).toContain("已用 2.0 GB / 1.0 GB");
        expect(panel.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow")).toBe("100");
        expect(panel.textContent).toContain("只读状态");
        expect(panel.querySelector("button")?.textContent).toContain("清理素材");
        expect(document.querySelector('.wallet-topup-card[aria-pressed="true"]')?.textContent).toContain("扩容套餐");
        expect(loads).toBe(3);
        expect(productLoads).toBe(1);
        expect(modal.requests).toHaveLength(1);
    } finally {
        await modal.close();
    }
});

test("topup configuration failure can be retried without reloading the wallet or ordering", async () => {
    let calls = 0;
    const modal = await renderWallet("topup", () => {
        if (++calls === 1) throw new Error("套餐服务暂不可用");
        return [{ id: "basic", name: "基础积分包", kind: "credits", enabled: true, canPurchase: true, creditsMicrocredits: 100_000_000, currency: "CNY", amountFen: 1000, saleStrategy: "unlimited" }];
    });
    try {
        await act(async () => modal.requests[0]!.reply([]));
        expect(document.querySelector('[role="alert"]')?.textContent).toContain("套餐服务暂不可用");
        expect(document.querySelector(".wallet-topup-card")).toBeNull();
        await clickButton("重试");
        expect(calls).toBe(2);
        expect(modal.requests).toHaveLength(1);
        expect(document.body.textContent).not.toContain("套餐服务暂不可用");
        expect(document.querySelector('.wallet-topup-card[aria-pressed="true"]')?.textContent).toContain("基础积分包");
    } finally {
        await modal.close();
    }
});

test("wallet balance exposes general and dedicated credits, including holds and outstanding debt", async () => {
    const modal = await renderWallet();
    try {
        await act(async () =>
            modal.requests[0]!.reply([], 0, {
                availableMicrocredits: 800_000,
                reservedMicrocredits: 300_000,
                giftAvailableMicrocredits: 300_000,
                giftReservedMicrocredits: 100_000,
                topupAvailableMicrocredits: 700_000,
                topupReservedMicrocredits: 200_000,
                legacyAvailableMicrocredits: -200_000,
                legacyReservedMicrocredits: 0,
                imageAvailableMicrocredits: 0,
                imageReservedMicrocredits: 50_000,
                videoAvailableMicrocredits: 600_000,
                videoReservedMicrocredits: 0,
            }),
        );
        const button = document.querySelector<HTMLButtonElement>("button.wallet-topup-balance")!;
        expect(button.textContent).toContain("可用积分1.4");
        expect(button.textContent).toContain("冻结 0.35");
        expect(button.getAttribute("aria-expanded")).toBe("false");
        await act(async () => button.click());
        expect(button.getAttribute("aria-expanded")).toBe("true");
        const rows = [...document.querySelectorAll(".wallet-credit-details tr")].map((tr) => [...tr.children].map((cell) => cell.textContent));
        expect(rows).toEqual([
            ["积分来源", "可用积分", "冻结"],
            ["通用", "0.8", "0.3"],
            ["赠送", "0.3", "0.1"],
            ["充值", "0.7", "0.2"],
            ["历史及其他", "-0.2", "0"],
            ["仅图片", "0", "0.05"],
            ["仅视频", "0.6", "0"],
            ["合计", "1.4", "0.35"],
        ]);
        await act(async () => button.click());
        expect(button.getAttribute("aria-expanded")).toBe("false");
    } finally {
        await modal.close();
    }
});

test("wallet preserves the last reported balance and flags missing or inconsistent sources", async () => {
    const modal = await renderWallet();
    try {
        await act(async () => modal.requests[0]!.reply([]));
        const button = document.querySelector<HTMLButtonElement>("button.wallet-topup-balance")!;
        await act(async () => button.click());
        expect(document.querySelector(".wallet-credit-details")?.textContent).toContain("暂时无法查看通用积分来源");
        await clickButton("充值记录");
        await act(async () =>
            modal.requests[1]!.reply([], 0, {
                giftAvailableMicrocredits: 10,
                giftReservedMicrocredits: 0,
                topupAvailableMicrocredits: 0,
                topupReservedMicrocredits: 0,
                legacyAvailableMicrocredits: 0,
                legacyReservedMicrocredits: 0,
            }),
        );
        if (button.getAttribute("aria-expanded") === "false") await act(async () => button.click());
        expect(document.querySelector(".wallet-credit-details")?.textContent).toContain("通用积分明细与余额不符");
        await clickButton("积分消耗历史");
        await act(async () => modal.requests[2]!.fail("钱包读取失败"));
        expect(button.textContent).toContain("可用积分1");
        expect(button.textContent).toContain("显示上次余额");
    } finally {
        await modal.close();
    }
});

test("income sits before expenses, paginates separately and ignores late responses from the other tab", async () => {
    const modal = await renderWallet();
    try {
        const labels = [...document.querySelectorAll('[role="tab"]')].map((item) => item.textContent);
        expect(labels.indexOf("充值记录") + 1).toBe(labels.indexOf("积分消耗历史"));
        expect(modal.requests[0]).toMatchObject({ type: "expenses", page: 1 });
        await act(async () => modal.requests[0]!.reply([billing], 21));
        expect(document.body.textContent).toContain("实际消耗 0.003904 积分");
        await clickButton("下一页");
        expect(modal.requests[1]).toMatchObject({ type: "expenses", page: 2 });

        await clickButton("充值记录");
        expect(modal.requests[2]).toMatchObject({ type: "income", page: 1 });
        expect(document.body.textContent).not.toContain("实际消耗 0.003904 积分");
        await act(async () => modal.requests[2]!.reply([income], 21));
        expect(document.body.textContent).toContain("充值渠道：微信支付");
        expect(document.body.textContent).toContain("第 1 / 2 页");
        await act(async () => modal.requests[1]!.reply([{ ...billing, note: "过期消费响应" }], 41));
        expect(document.body.textContent).not.toContain("过期消费响应");
        expect(document.body.textContent).toContain("充值渠道：微信支付");

        await clickButton("下一页");
        expect(modal.requests[3]).toMatchObject({ type: "income", page: 2 });
        await act(async () => modal.requests[3]!.reply([{ ...income, id: "redeem", type: "redeem" }], 21));
        expect(document.body.textContent).toContain("兑换码充值");
        expect(document.body.textContent).toContain("第 2 / 2 页");

        await clickButton("积分消耗历史");
        expect(modal.requests[4]).toMatchObject({ type: "expenses", page: 1 });
        expect(document.body.textContent).not.toContain("兑换码充值");
        await act(async () => modal.requests[4]!.reply([]));
        expect(document.body.textContent).toContain("提交生成任务后，消费与结算记录会显示在这里。");
        expect(document.body.textContent).not.toContain("还没有充值记录");
    } finally {
        await modal.close();
    }
});

test("opening income directly uses its own empty state and retry filter", async () => {
    const modal = await renderWallet("income");
    try {
        expect(modal.requests[0]).toMatchObject({ type: "income", page: 1 });
        expect(document.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe("充值记录");
        await act(async () => modal.requests[0]!.fail("充值历史暂时无法读取"));
        expect(document.body.textContent).toContain("充值历史暂时无法读取");
        expect(document.body.textContent).not.toContain("还没有充值记录");
        await clickButton("重试");
        expect(modal.requests[1]).toMatchObject({ type: "income", page: 1 });
        await act(async () => modal.requests[1]!.reply([]));
        expect(document.body.textContent).toContain("还没有充值记录");
        expect(document.body.textContent).not.toContain("充值历史暂时无法读取");
        expect(document.body.textContent).not.toContain("提交生成任务后，消费与结算记录会显示在这里。");
    } finally {
        await modal.close();
    }
});
