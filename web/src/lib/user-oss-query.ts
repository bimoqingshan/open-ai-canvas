import { queryOptions } from "@tanstack/react-query";
import { getUserOSSSetting } from "@/services/api/resources";

export function userOSSSettingQuery(userId: string | undefined) {
    return queryOptions({
        queryKey: ["user-oss-setting", userId] as const,
        queryFn: async ({ signal }) => (await getUserOSSSetting(signal)).setting,
        staleTime: 0,
        gcTime: 0,
        refetchOnWindowFocus: true,
        refetchInterval: 30_000,
    });
}
