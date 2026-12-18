import type { CanvasOperation, CanvasOperationsRequest, RemoteUserDataSummary } from "@/services/api/user-data";

// ApplyUserCanvasOperations accepts at most 500 operations per transaction.
const batchLimit = 500;
export type CanvasMutationBatchState = {
    request: CanvasOperationsRequest;
    remainingOperations?: CanvasOperation[];
    createdCanvas?: boolean;
};
type MutationResponse = { project: RemoteUserDataSummary & { revision: number; cleanLinearWrite?: boolean }; mutationId: string };

/** Persist each exact request before sending; keep the last request until the caller acknowledges the full snapshot. */
export async function submitCanvasMutationBatches(
    state: CanvasMutationBatchState,
    deps: {
        persist: () => Promise<void>;
        assertSession: () => void;
        send: (request: CanvasOperationsRequest) => Promise<MutationResponse>;
        newId: () => string;
    },
) {
    deps.assertSession();
    const initialRequest = state.request;
    const initialRemaining = state.remainingOperations;
    const initialCreatedCanvas = state.createdCanvas;
    if (state.request.operations.length > batchLimit) {
        state.remainingOperations = [...state.request.operations.slice(batchLimit), ...(state.remainingOperations || [])];
        state.request = { ...state.request, operations: state.request.operations.slice(0, batchLimit) };
    }
    try {
        await deps.persist();
    } catch (error) {
        state.request = initialRequest;
        state.remainingOperations = initialRemaining;
        state.createdCanvas = initialCreatedCanvas;
        throw error;
    }
    for (;;) {
        deps.assertSession();
        const batchHadCreate = state.request.operations.some((op) => op.type === "create_canvas");
        const response = await deps.send(state.request);
        deps.assertSession();
        if (!Number.isSafeInteger(response.project.revision)) throw new Error("服务端未返回有效画布版本");
        if (!state.remainingOperations?.length) return response;
        const prevRequest = state.request;
        const prevRemaining = state.remainingOperations;
        const prevCreatedCanvas = state.createdCanvas;
        // If this checkpoint fails, restore previous in-memory state so memory matches
        // the last persisted journal and can safely replay with its receipt.
        state.request = {
            ...state.request,
            mutationId: deps.newId(),
            baseRevision: response.project.revision,
            operations: state.remainingOperations.slice(0, batchLimit),
        };
        state.remainingOperations = state.remainingOperations.slice(batchLimit);
        if (batchHadCreate) state.createdCanvas = true;
        try {
            await deps.persist();
        } catch (error) {
            state.request = prevRequest;
            state.remainingOperations = prevRemaining;
            state.createdCanvas = prevCreatedCanvas;
            throw error;
        }
    }
}
