import { Popover } from "antd";
import { ChevronDown } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { formatCredits } from "@/constant/credits";
import { resolveGeneralCreditSources, totalAvailableMicrocredits, totalReservedMicrocredits, type CreditAccount } from "@/services/api/wallet";

export function WalletBalance({ account, loading, error, onRetry }: { account?: CreditAccount; loading: boolean; error: string; onRetry: () => void }) {
    const { t } = useTranslation();
    const [open, setOpen] = useState(false);
    if (!account) {
        if (error)
            return (
                <button className="wallet-topup-balance" type="button" title={error} onClick={onRetry}>
                    {t("account.wallet.loadFailed")} · {t("common.retry")}
                </button>
            );
        return (
            <span className="wallet-topup-balance" role="status">
                {t("shell.account.availableCredits")} {loading ? t("nav.sidebar.loading") : "--"}
            </span>
        );
    }
    const available = totalAvailableMicrocredits(account);
    const reserved = totalReservedMicrocredits(account);
    const sources = resolveGeneralCreditSources(account);
    const row = (label: string, amount: number, frozen: number, nested = false) => (
        <tr className={nested ? "is-source" : undefined}>
            <th scope="row">{label}</th>
            <td>{formatCredits(amount)}</td>
            <td>{formatCredits(frozen)}</td>
        </tr>
    );
    const details = (
        <div className="wallet-credit-details">
            {error ? (
                <p role="status">
                    {t("account.wallet.sources.stale")} · {error}
                </p>
            ) : null}
            <table>
                <thead>
                    <tr>
                        <th scope="col">{t("account.wallet.sources.summary")}</th>
                        <th scope="col">{t("shell.account.availableCredits")}</th>
                        <th scope="col">{t("account.wallet.sources.frozen")}</th>
                    </tr>
                </thead>
                <tbody>
                    {row(t("account.wallet.sources.general"), account.availableMicrocredits, account.reservedMicrocredits)}
                    {sources.status === "ready" ? (
                        <>
                            {row(t("account.wallet.sources.gift"), sources.giftAvailableMicrocredits, sources.giftReservedMicrocredits, true)}
                            {row(t("account.wallet.sources.topup"), sources.topupAvailableMicrocredits, sources.topupReservedMicrocredits, true)}
                            {row(t("account.wallet.sources.legacy"), sources.legacyAvailableMicrocredits, sources.legacyReservedMicrocredits, true)}
                        </>
                    ) : (
                        <tr className="is-source">
                            <td colSpan={3}>{sources.reason === "mismatch" ? t("account.wallet.sources.mismatch") : t("account.wallet.sources.unavailable")}</td>
                        </tr>
                    )}
                    {account.imageAvailableMicrocredits || account.imageReservedMicrocredits ? row(t("account.wallet.sources.imageOnly"), account.imageAvailableMicrocredits ?? 0, account.imageReservedMicrocredits ?? 0) : null}
                    {account.videoAvailableMicrocredits || account.videoReservedMicrocredits ? row(t("account.wallet.sources.videoOnly"), account.videoAvailableMicrocredits ?? 0, account.videoReservedMicrocredits ?? 0) : null}
                </tbody>
                <tfoot>{row(t("account.wallet.sources.total"), available, reserved)}</tfoot>
            </table>
        </div>
    );
    return (
        <Popover placement="bottom" trigger="click" open={open} onOpenChange={setOpen} content={details} destroyOnHidden>
            <button type="button" className="wallet-topup-balance" aria-expanded={open} title={t("account.wallet.sources.summary")}>
                <span>{t("shell.account.availableCredits")}</span>
                <b>{formatCredits(available)}</b>
                <small>{error ? t("account.wallet.sources.stale") : t("account.wallet.reserved", { amount: formatCredits(reserved) })}</small>
                <ChevronDown aria-hidden="true" size={14} />
            </button>
        </Popover>
    );
}
