import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router";

import { useMembershipBoundary } from "@/components/payment/membership";
import { openWorkspaceWallet, WORKSPACE_WALLET_OPEN_EVENT, type WorkspaceWalletOpenDetail } from "@/lib/workspace-wallet";
import { useUserStore } from "@/stores/use-user-store";

const WorkspaceWalletModal = lazy(() => import("@/components/layout/workspace-wallet-modal").then((module) => ({ default: module.WorkspaceWalletModal })));

export function WorkspaceWalletHost() {
    useMembershipBoundary();
    const creditsEnabled = useUserStore((state) => state.features.creditsEnabled);
    const userId = useUserStore((state) => state.user?.id || "");
    const loggedIn = Boolean(userId);
    const { pathname, search } = useLocation();
    const navigate = useNavigate();
    const [open, setOpen] = useState(false);
    const [openSeq, setOpenSeq] = useState(0);
    const [mountedUserId, setMountedUserId] = useState("");
    const [openDetail, setOpenDetail] = useState<WorkspaceWalletOpenDetail>({});
    const userIdRef = useRef(userId);
    userIdRef.current = userId;

    // 积分关闭时仍要能打开充值页购买存储空间，只是隐藏积分余额、兑换和积分记录。
    const applyOpen = (detail: WorkspaceWalletOpenDetail = {}) => {
        setOpenDetail(detail);
        setOpenSeq((seq) => seq + 1);
        if (userIdRef.current) setMountedUserId(userIdRef.current);
        setOpen(true);
    };

    useEffect(() => {
        const handleOpen = (raw: Event) => {
            applyOpen((raw as CustomEvent<WorkspaceWalletOpenDetail>).detail || {});
        };
        window.addEventListener(WORKSPACE_WALLET_OPEN_EVENT, handleOpen);
        return () => window.removeEventListener(WORKSPACE_WALLET_OPEN_EVENT, handleOpen);
    }, []);

    useEffect(() => {
        if (pathname !== "/wallet") return;
        const params = new URLSearchParams(search);
        openWorkspaceWallet({
            paymentOrderId: params.get("paymentOrder") || undefined,
            paymentInvalid: params.get("payment") === "invalid",
        });
        navigate("/", { replace: true });
    }, [navigate, pathname, search]);

    useEffect(() => {
        if (!loggedIn) {
            setOpen(false);
            setMountedUserId("");
            setOpenDetail({});
            return;
        }
        if (open && mountedUserId !== userId) {
            setMountedUserId(userId);
            return;
        }
        if (!open && mountedUserId && mountedUserId !== userId) {
            setMountedUserId("");
            setOpenDetail({});
        }
    }, [loggedIn, mountedUserId, open, userId]);

    if (!loggedIn || (!open && mountedUserId !== userId)) return null;
    return (
        <Suspense fallback={null}>
            <WorkspaceWalletModal
                key={userId}
                open={open}
                openSeq={openSeq}
                creditsEnabled={creditsEnabled}
                initialTab={openDetail.tab}
                initialCategory={openDetail.category}
                pendingPaymentOrderId={openDetail.paymentOrderId}
                paymentInvalid={openDetail.paymentInvalid}
                onClose={() => {
                    setOpen(false);
                    setOpenDetail({});
                }}
            />
        </Suspense>
    );
}
