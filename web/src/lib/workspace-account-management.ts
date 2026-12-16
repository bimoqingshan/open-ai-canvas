export const WORKSPACE_ACCOUNT_MANAGEMENT_OPEN_EVENT = "account-management:open";

export type WorkspaceAccountManagementOpenDetail = {
    section?: string;
};

/** 从工作台任意入口打开「账户管理」弹窗，并直接定位到指定分类（如 "cli"）。 */
export function openWorkspaceAccountManagement(section?: string) {
    window.dispatchEvent(
        new CustomEvent<WorkspaceAccountManagementOpenDetail>(WORKSPACE_ACCOUNT_MANAGEMENT_OPEN_EVENT, {
            detail: { section },
        }),
    );
}
