import { useEffect, useRef, type Dispatch, type SetStateAction } from "react";

import { belongsToCanvas, hasVisibleCanvasOverlay, isCanvasControlTarget, isCanvasEditorTarget } from "@/lib/canvas/canvas-keyboard-boundary";
import type { CanvasNodeData, ContextMenuState } from "@/types/canvas";

type UseCanvasKeyboardOptions = {
    enabled?: boolean;
    containerRef: { current: HTMLDivElement | null };
    openCreateMenu: () => void;
    autoArrangeCanvasNodes: () => void;
    onFinishAutoArrange?: (restore: boolean) => void;
    cancelActiveGesture: () => boolean;
    isNodeInteractionActive: () => boolean;
    nodesRef: { current: CanvasNodeData[] };
    selectedNodeIdsRef: { current: Set<string> };
    selectedConnectionIds: Set<string>;
    setSelectedNodeIds: Dispatch<SetStateAction<Set<string>>>;
    setSelectedConnectionId: Dispatch<SetStateAction<string | null>>;
    setContextMenu: Dispatch<SetStateAction<ContextMenuState | null>>;
    setShortcutRequestNonce: Dispatch<SetStateAction<number>>;
    setInfoNodeId: Dispatch<SetStateAction<string | null>>;
    setCropNodeId: Dispatch<SetStateAction<string | null>>;
    setRegionEditNodeId: Dispatch<SetStateAction<string | null>>;
    setAnnotationNodeId: Dispatch<SetStateAction<string | null>>;
    saveCanvasProject: (options?: { requireRemote?: boolean }) => unknown;
    zoomToActualSize: () => void;
    fitCanvasContent: () => void;
    fitCanvasSelection: () => void;
    undoCanvas: () => void;
    redoCanvas: () => void;
    cancelSelectionBox: () => void;
    copySelectedNodes: () => void;
    pasteCopiedNodes: () => boolean;
    restoreCopiedNodesFromText: (value: string) => boolean;
    shouldPreferCopiedNodes: () => boolean;
    pasteSystemClipboard: (position?: undefined, clipboardEvent?: ClipboardEvent | null) => Promise<boolean> | boolean;
    deleteNodes: (ids: Set<string>) => void;
    deleteConnections: (ids: Set<string>) => void;
    deselectCanvas: () => void;
    onExitReferencePick?: () => void;
    zoomCanvasIn: () => void;
    zoomCanvasOut: () => void;
    focusMode: boolean;
    exitFocusMode: () => void;
    toggleFocusMode: () => void;
    onOpenSearch: () => void;
    beginBatchConnection: () => void;
};

type TextSelectionLike = {
    isCollapsed: boolean;
    rangeCount: number;
    toString(): string;
};

export function hasCanvasTextSelection(selection: TextSelectionLike | null | undefined) {
    return Boolean(selection && !selection.isCollapsed && selection.rangeCount > 0 && selection.toString());
}

export function useCanvasKeyboard({
    enabled = true,
    containerRef,
    openCreateMenu,
    autoArrangeCanvasNodes,
    onFinishAutoArrange,
    cancelActiveGesture,
    isNodeInteractionActive,
    nodesRef,
    selectedNodeIdsRef,
    selectedConnectionIds,
    setSelectedNodeIds,
    setSelectedConnectionId,
    setContextMenu,
    setShortcutRequestNonce,
    setInfoNodeId,
    setCropNodeId,
    setRegionEditNodeId,
    setAnnotationNodeId,
    saveCanvasProject,
    zoomToActualSize,
    fitCanvasContent,
    fitCanvasSelection,
    undoCanvas,
    redoCanvas,
    cancelSelectionBox,
    copySelectedNodes,
    pasteCopiedNodes,
    restoreCopiedNodesFromText,
    shouldPreferCopiedNodes,
    pasteSystemClipboard,
    deleteNodes,
    deleteConnections,
    deselectCanvas,
    onExitReferencePick,
    zoomCanvasIn,
    zoomCanvasOut,
    focusMode,
    exitFocusMode,
    toggleFocusMode,
    onOpenSearch,
    beginBatchConnection,
}: UseCanvasKeyboardOptions) {
    const pasteHandledRef = useRef(false);
    useEffect(() => {
        const resetPaste = () => {
            pasteHandledRef.current = false;
        };
        if (!enabled) return resetPaste();
        const canHandle = (target: Element | null) => belongsToCanvas(target, containerRef.current) && !isCanvasEditorTarget(target) && !hasVisibleCanvasOverlay(document);
        const handleKeyDown = (event: KeyboardEvent) => {
            resetPaste();
            if (event.defaultPrevented || event.isComposing || event.keyCode === 229) return;
            const target = event.target instanceof Element ? event.target : null;
            if (!canHandle(target) || target?.closest(".canvas-node-toolbar, .canvas-node-toolbar-menu")) return;
            const key = event.key.toLowerCase();
            const isModifierShortcut = event.metaKey || event.ctrlKey;
            if (key === "escape") {
                if (event.repeat || isModifierShortcut || event.shiftKey || event.altKey) return;
                const cancelled = cancelActiveGesture();
                if (cancelled || onFinishAutoArrange) {
                    event.preventDefault();
                    event.stopPropagation();
                    if (!cancelled) onFinishAutoArrange?.(false);
                    return;
                }
            }
            const control = isCanvasControlTarget(target);
            if (event.key === "Tab") {
                if (event.repeat || event.shiftKey || event.altKey || isModifierShortcut || onExitReferencePick || control || target?.closest("[data-node-id], [data-connection-id]") || selectedNodeIdsRef.current.size || selectedConnectionIds.size) return;
                event.preventDefault();
                openCreateMenu();
                return;
            }
            // macOS 上 Option 组合可能改变 event.key，按物理键位识别 F。
            if (event.altKey && event.shiftKey && !isModifierShortcut && (event.code === "KeyF" || key === "f")) {
                if (control || onExitReferencePick || onFinishAutoArrange || isNodeInteractionActive()) return;
                event.preventDefault();
                if (!event.repeat) autoArrangeCanvasNodes();
                return;
            }
            if (isModifierShortcut && !event.altKey && (key === "+" || key === "=" || event.code === "NumpadAdd")) {
                event.preventDefault();
                zoomCanvasIn();
                return;
            }
            if (isModifierShortcut && !event.altKey && (key === "-" || key === "_" || event.code === "NumpadSubtract")) {
                event.preventDefault();
                zoomCanvasOut();
                return;
            }
            if (isModifierShortcut && !event.altKey && (key === "0" || event.code === "Numpad0")) {
                event.preventDefault();
                zoomToActualSize();
                return;
            }

            if (isModifierShortcut && !event.altKey && key === "s") {
                event.preventDefault();
                event.stopPropagation();
                if (!event.repeat) void saveCanvasProject({ requireRemote: false });
                return;
            }
            // Ctrl/Cmd+F is the normal shortcut; Ctrl/Cmd+F5 is also accepted
            // for canvas users whose browser or desktop maps search to F5.
            if (isModifierShortcut && !event.altKey && (key === "f" || event.code === "F5")) {
                event.preventDefault();
                event.stopPropagation();
                if (!event.repeat) {
                    if (event.shiftKey) toggleFocusMode();
                    else onOpenSearch();
                }
                return;
            }
            const isReferencePickEscape = event.key === "Escape" && Boolean(onExitReferencePick);
            if (control && !isReferencePickEscape && !(isModifierShortcut && !event.altKey && (key === "c" || key === "v"))) return;
            if (event.altKey && !isModifierShortcut && key === "l") {
                event.preventDefault();
                if (!event.repeat && selectedNodeIdsRef.current.size > 0) beginBatchConnection();
                return;
            }
            if (event.key === "?" && !isModifierShortcut && !event.altKey) {
                event.preventDefault();
                setShortcutRequestNonce((value) => value + 1);
                return;
            }
            if (isModifierShortcut && !event.altKey && (key === "1" || key === "2" || key === "3")) {
                event.preventDefault();
                if (key === "1") zoomToActualSize();
                else if (key === "2") fitCanvasContent();
                else fitCanvasSelection();
                return;
            }
            if (isModifierShortcut && !event.altKey && key === "z") {
                event.preventDefault();
                if (event.repeat) return;
                if (event.shiftKey) redoCanvas();
                else undoCanvas();
                return;
            }
            if (isModifierShortcut && !event.altKey && key === "y") {
                event.preventDefault();
                if (!event.repeat) redoCanvas();
                return;
            }
            if (isModifierShortcut && !event.altKey && key === "a") {
                event.preventDefault();
                setSelectedNodeIds(new Set(nodesRef.current.map((node) => node.id)));
                setSelectedConnectionId(null);
                setContextMenu(null);
                cancelSelectionBox();
                return;
            }
            if (isModifierShortcut && !event.altKey && key === "c") {
                if (hasCanvasTextSelection(window.getSelection())) return;
                event.preventDefault();
                copySelectedNodes();
                return;
            }
            if (isModifierShortcut && !event.altKey && key === "v") {
                // 系统粘贴交给 paste 事件。已由按键处理的节点粘贴和长按重复键不能再走一次 paste。
                if (!event.repeat && !shouldPreferCopiedNodes()) return;
                event.preventDefault();
                pasteHandledRef.current = true;
                if (event.repeat || pasteCopiedNodes()) return;
                void navigator.clipboard
                    ?.readText?.()
                    .then((text) => {
                        if (restoreCopiedNodesFromText(text)) pasteCopiedNodes();
                    })
                    .catch(() => undefined);
                return;
            }
            if (event.key === "Delete" || event.key === "Backspace") {
                if (isModifierShortcut || event.altKey || event.shiftKey || event.repeat || isNodeInteractionActive()) return;
                if (!selectedNodeIdsRef.current.size && !selectedConnectionIds.size) return;
                event.preventDefault();
                if (selectedNodeIdsRef.current.size) deleteNodes(new Set(selectedNodeIdsRef.current));
                else deleteConnections(selectedConnectionIds);
                return;
            }
            if (event.key === "Escape") {
                if (onExitReferencePick) {
                    event.preventDefault();
                    event.stopPropagation();
                    onExitReferencePick();
                    return;
                }
                if (focusMode && !selectedNodeIdsRef.current.size && !selectedConnectionIds.size) {
                    event.stopPropagation();
                    exitFocusMode();
                    return;
                }
                deselectCanvas();
                setInfoNodeId(null);
                setCropNodeId(null);
                setRegionEditNodeId(null);
                setAnnotationNodeId(null);
            }
        };

        const handlePaste = (event: ClipboardEvent) => {
            const target = event.target instanceof Element ? event.target : null;
            if (event.defaultPrevented || !canHandle(target)) return;
            // 节点标记写入失败或仍在写入时避开旧系统图片，其余情况保持系统内容优先。
            event.preventDefault();
            if (pasteHandledRef.current) return;
            if (shouldPreferCopiedNodes() && pasteCopiedNodes()) return;
            void (async () => {
                const handled = await pasteSystemClipboard(undefined, event);
                if (!handled) pasteCopiedNodes();
            })();
        };

        window.addEventListener("keydown", handleKeyDown, true);
        window.addEventListener("keyup", resetPaste, true);
        window.addEventListener("pointerdown", resetPaste, true);
        window.addEventListener("blur", resetPaste);
        window.addEventListener("paste", handlePaste, true);
        return () => {
            window.removeEventListener("keydown", handleKeyDown, true);
            window.removeEventListener("keyup", resetPaste, true);
            window.removeEventListener("pointerdown", resetPaste, true);
            window.removeEventListener("blur", resetPaste);
            window.removeEventListener("paste", handlePaste, true);
        };
    }, [
        enabled,
        containerRef,
        openCreateMenu,
        autoArrangeCanvasNodes,
        onFinishAutoArrange,
        cancelActiveGesture,
        isNodeInteractionActive,
        beginBatchConnection,
        cancelSelectionBox,
        copySelectedNodes,
        deleteConnections,
        deleteNodes,
        deselectCanvas,
        exitFocusMode,
        fitCanvasContent,
        fitCanvasSelection,
        focusMode,
        nodesRef,
        onExitReferencePick,
        onOpenSearch,
        pasteCopiedNodes,
        pasteSystemClipboard,
        redoCanvas,
        restoreCopiedNodesFromText,
        saveCanvasProject,
        selectedConnectionIds,
        selectedNodeIdsRef,
        setAnnotationNodeId,
        setContextMenu,
        setCropNodeId,
        setInfoNodeId,
        setRegionEditNodeId,
        setSelectedConnectionId,
        setSelectedNodeIds,
        setShortcutRequestNonce,
        shouldPreferCopiedNodes,
        toggleFocusMode,
        undoCanvas,
        zoomCanvasIn,
        zoomCanvasOut,
        zoomToActualSize,
    ]);
}
