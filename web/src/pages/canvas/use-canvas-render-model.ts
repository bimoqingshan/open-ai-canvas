import { useEffect, useMemo, useRef } from "react";

import { buildNodeGenerationInputs, type NodeGenerationInput } from "@/components/canvas/canvas-node-generation";
import { isFrameNode } from "@/lib/canvas/canvas-frame";
import { sameNodeSemanticData } from "@/lib/canvas/canvas-project-domain";
import { canvasNodeRenderBudget, canvasNodeRenderPadding, CANVAS_MAX_RENDERED_CONNECTIONS } from "@/lib/canvas/canvas-render-budget";
import {
    buildCanvasGlobalResourceLabelMap,
    buildCanvasNodeMentionReferenceMap,
    buildCanvasResourceInputResolver,
    buildCanvasResourceReferences,
    buildToolMentionReference,
    parseToolMentionTokens,
    type CanvasResourceReference,
} from "@/lib/canvas/canvas-resource-references";
import { deriveStoryboardPipelineProgress, type CanvasStoryboardPipelineProgress } from "@/lib/canvas/canvas-storyboard-progress";
import { reuseCanvasReferenceListMap, reuseCanvasReferenceMap } from "@/lib/canvas/canvas-reference-stability";
import { buildSkillMentionReferences } from "@/lib/canvas/canvas-skill-mentions";
import { buildCanvasConnectionIndex, type CanvasIndexedConnection } from "@/lib/canvas/canvas-connection-index";
import { retainCanvasLayoutNodes } from "@/lib/canvas/canvas-layout-snapshot";
import { buildCanvasSpatialIndex, canvasNodeBounds, type CanvasSpatialBounds } from "@/lib/canvas/canvas-spatial-index";
import { canvasMediaDensity, canvasOverviewMode, compactCanvasImage, resolveCanvasNodeLOD, type CanvasMediaDensity, type CanvasNodeRenderLOD } from "@/lib/canvas/canvas-node-lod";
import { nodeGenerationPrompt } from "@/lib/canvas/generation-contract";
import { intersectsCanvasBounds, selectCanvasVisibleNodes } from "@/lib/canvas/canvas-node-visibility";
import type { Skill } from "@/services/api/skills";
import type { PrevisScene } from "@/types/previs";
import { CanvasNodeType, type CanvasConnection, type CanvasNodeData, type ContextMenuState, type ViewportTransform } from "@/types/canvas";

type DragPreview = { x: number; y: number; nodeIds: Set<string> } | null;

const EMPTY_CONFIG_INPUTS_MAP = new Map<string, NodeGenerationInput[]>();
const EMPTY_STORYBOARD_PIPELINE_MAP = new Map<string, CanvasStoryboardPipelineProgress>();

type UseCanvasRenderModelOptions = {
    nodes: CanvasNodeData[];
    connections: CanvasConnection[];
    viewport: ViewportTransform;
    viewportSize: { width: number; height: number };
    selectedNodeIds: Set<string>;
    dragPreview: DragPreview;
    collapsingBatchIds: Set<string>;
    addedSkills: Skill[];
    previsScenes?: PrevisScene[];
    infoNodeId: string | null;
    cropNodeId: string | null;
    regionEditNodeId: string | null;
    imageEditNodeId: string | null;
    annotationNodeId: string | null;
    splitNodeId: string | null;
    upscaleNodeId: string | null;
    superResolveNodeId: string | null;
    angleNodeId: string | null;
    lightingNodeId: string | null;
    emotionNodeId: string | null;
    previewNodeId: string | null;
    contextMenu: ContextMenuState | null;
    previsNodeId: string | null;
    scriptEditorNodeId: string | null;
    dialogNodeId: string | null;
};

const EMPTY_RESOURCE_REFERENCES: CanvasResourceReference[] = [];
const EMPTY_CONNECTIONS: CanvasConnection[] = [];

export function useCanvasRenderModel({
    nodes,
    connections,
    viewport,
    viewportSize,
    selectedNodeIds,
    dragPreview,
    collapsingBatchIds,
    addedSkills,
    previsScenes,
    infoNodeId,
    cropNodeId,
    regionEditNodeId,
    imageEditNodeId,
    annotationNodeId,
    splitNodeId,
    upscaleNodeId,
    superResolveNodeId,
    angleNodeId,
    lightingNodeId,
    emotionNodeId,
    previewNodeId,
    contextMenu,
    previsNodeId,
    scriptEditorNodeId,
    dialogNodeId,
}: UseCanvasRenderModelOptions) {
    const nodeById = useMemo(() => new Map(nodes.map((node) => [node.id, node])), [nodes]);
    const batchMotionCacheRef = useRef(new Map<string, { x: number; y: number; index: number }>());
    const frameChildrenCacheRef = useRef(new Map<string, CanvasNodeData[]>());
    // These maps are consumed by both virtualization and node chrome. Building
    // them together keeps a metadata update from walking a 50k-node array six
    // separate times before React can paint the next frame.
    const nodeDerivedData = useMemo(() => {
        const collapsedBatchChildIds = new Set<string>();
        const renderHiddenNodeIds = new Set<string>();
        const frameChildrenById = new Map<string, CanvasNodeData[]>();
        const canvasImageNodes: CanvasNodeData[] = [];
        const batchChildNodes: CanvasNodeData[] = [];
        const batchMotionById = new Map<string, { x: number; y: number; index: number }>();
        const batchChildIndexByRootId = new Map<string, Map<string, number>>();
        const batchChildCountById = new Map<string, number>();

        for (const node of nodes) {
            const rootId = node.metadata?.batchRootId;
            const root = rootId ? nodeById.get(rootId) : undefined;
            if (root && !root.metadata?.imageBatchExpanded) {
                collapsedBatchChildIds.add(node.id);
                if (!collapsingBatchIds.has(root.id)) renderHiddenNodeIds.add(node.id);
            }

            if (rootId && collapsingBatchIds.has(rootId)) renderHiddenNodeIds.delete(node.id);
            if (rootId) batchChildNodes.push(node);
            const childIndex = root?.metadata?.isBatchRoot ? batchChildIndexByRootId.get(root.id) || new Map((root.metadata.batchChildIds || []).map((childId, index) => [childId, index])) : undefined;
            if (root?.metadata?.isBatchRoot && childIndex && !batchChildIndexByRootId.has(root.id)) batchChildIndexByRootId.set(root.id, childIndex);
            if (root && childIndex?.has(node.id)) batchChildCountById.set(root.id, (batchChildCountById.get(root.id) || 0) + 1);
            const parent = node.parentId ? nodeById.get(node.parentId) : undefined;
            if (parent && isFrameNode(parent)) {
                const children = frameChildrenById.get(parent.id);
                if (children) children.push(node);
                else frameChildrenById.set(parent.id, [node]);
                if (parent.metadata?.frame?.collapsed) renderHiddenNodeIds.add(node.id);
            }

            if (node.metadata?.isBatchRoot) {
                if (!batchChildIndexByRootId.has(node.id)) batchChildIndexByRootId.set(node.id, new Map((node.metadata.batchChildIds || []).map((childId, index) => [childId, index])));
                if (!batchChildCountById.has(node.id)) batchChildCountById.set(node.id, 0);
            }
            if (node.type === CanvasNodeType.Image && node.metadata?.content && !collapsedBatchChildIds.has(node.id) && !(parent && isFrameNode(parent) && parent.metadata?.frame?.collapsed)) {
                canvasImageNodes.push(node);
            }
        }

        const previousFrameChildren = frameChildrenCacheRef.current;
        const nextFrameChildrenCache = new Map<string, CanvasNodeData[]>();
        for (const [frameId, children] of frameChildrenById) {
            const cached = previousFrameChildren.get(frameId);
            const stable = cached && cached.length === children.length && children.every((child, index) => child === cached[index]) ? cached : children;
            frameChildrenById.set(frameId, stable);
            nextFrameChildrenCache.set(frameId, stable);
        }
        frameChildrenCacheRef.current = nextFrameChildrenCache;

        const nextMotionCache = new Map<string, { x: number; y: number; index: number }>();
        for (const node of batchChildNodes) {
            const rootId = node.metadata?.batchRootId;
            if (!rootId) continue;
            const root = nodeById.get(rootId);
            const index = batchChildIndexByRootId.get(rootId)?.get(node.id) ?? 0;
            const stackX = root ? root.position.x + 34 + index * 14 : node.position.x;
            const stackY = root ? root.position.y + 14 + index * 8 : node.position.y;
            const dx = stackX - node.position.x;
            const dy = stackY - node.position.y;
            const normalizedIndex = Math.max(index, 0);
            const cached = batchMotionCacheRef.current.get(node.id);
            const entry = cached && cached.x === dx && cached.y === dy && cached.index === normalizedIndex ? cached : { x: dx, y: dy, index: normalizedIndex };
            nextMotionCache.set(node.id, entry);
            batchMotionById.set(node.id, entry);
        }
        batchMotionCacheRef.current = nextMotionCache;

        return { batchChildCountById, batchMotionById, canvasImageNodes, collapsedBatchChildIds, frameChildrenById, renderHiddenNodeIds };
    }, [collapsingBatchIds, nodeById, nodes]);
    const { batchChildCountById, batchMotionById, canvasImageNodes, collapsedBatchChildIds, frameChildrenById, renderHiddenNodeIds } = nodeDerivedData;
    const connectionLayerBounds = useMemo(() => {
        const padding = 144 / Math.max(viewport.k, 0.05);
        const left = -viewport.x / viewport.k - padding;
        const top = -viewport.y / viewport.k - padding;
        const width = viewportSize.width / viewport.k + padding * 2;
        const height = viewportSize.height / viewport.k + padding * 2;
        return { left, top, width: Math.max(2, width), height: Math.max(2, height) };
    }, [viewport.k, viewport.x, viewport.y, viewportSize.height, viewportSize.width]);
    const renderBounds = useMemo(() => {
        const enterPadding = canvasNodeRenderPadding(false) / viewport.k;
        const retainPadding = canvasNodeRenderPadding(true) / viewport.k;
        const viewLeft = -viewport.x / viewport.k;
        const viewTop = -viewport.y / viewport.k;
        const viewWidth = viewportSize.width / viewport.k;
        const viewHeight = viewportSize.height / viewport.k;
        return {
            view: { left: viewLeft, top: viewTop, right: viewLeft + viewWidth, bottom: viewTop + viewHeight },
            enter: { left: viewLeft - enterPadding, top: viewTop - enterPadding, right: viewLeft + viewWidth + enterPadding, bottom: viewTop + viewHeight + enterPadding },
            retain: { left: viewLeft - retainPadding, top: viewTop - retainPadding, right: viewLeft + viewWidth + retainPadding, bottom: viewTop + viewHeight + retainPadding },
        };
    }, [viewport.k, viewport.x, viewport.y, viewportSize.height, viewportSize.width]);
    const layoutNodesRef = useRef<CanvasNodeData[]>(nodes);
    const layoutNodes = useMemo(() => {
        const retained = retainCanvasLayoutNodes(layoutNodesRef.current, nodes);
        layoutNodesRef.current = retained;
        return retained;
    }, [nodes]);
    const { nodeSpatialIndex, nodeRank } = useMemo(() => {
        const nodeRank = new Map<string, number>();
        const nodeSpatialIndex = buildCanvasSpatialIndex(
            layoutNodes.map((node, index) => {
                nodeRank.set(node.id, index);
                return { id: node.id, bounds: canvasNodeBounds(node), value: node.id };
            }),
        );
        return { nodeSpatialIndex, nodeRank };
    }, [layoutNodes]);
    const renderedNodeIdsRef = useRef<Set<string>>(new Set());
    const forcedRenderNodeIds = useMemo(() => new Set([...selectedNodeIds, ...(dragPreview?.nodeIds || [])]), [dragPreview, selectedNodeIds]);
    const candidateNodesRef = useRef<CanvasNodeData[]>([]);
    const candidateNodes = useMemo(() => {
        const frames: CanvasNodeData[] = [];
        const regular: CanvasNodeData[] = [];
        selectCanvasVisibleNodes({
            index: nodeSpatialIndex,
            nodeById,
            ...renderBounds,
            hiddenIds: renderHiddenNodeIds,
            retainedIds: renderedNodeIdsRef.current,
            forcedIds: forcedRenderNodeIds,
            budget: canvasNodeRenderBudget(viewport.k),
        }).forEach((node) => {
            (isFrameNode(node) ? frames : regular).push(node);
        });
        const next = [...frames, ...regular];
        const prev = candidateNodesRef.current;
        if (prev.length === next.length && next.every((node, index) => node === prev[index])) {
            return prev;
        }
        candidateNodesRef.current = next;
        return next;
    }, [forcedRenderNodeIds, nodeById, nodeSpatialIndex, renderBounds, renderHiddenNodeIds, viewport.k]);
    const immediateRenderNodeIdsRef = useRef<Set<string>>(new Set());
    const immediateRenderNodeIds = useMemo(() => {
        const ids = new Set(forcedRenderNodeIds);
        candidateNodes.forEach((node) => {
            if (ids.has(node.id) || intersectsCanvasBounds(canvasNodeBounds(node), renderBounds.view)) ids.add(node.id);
        });
        const prev = immediateRenderNodeIdsRef.current;
        if (prev.size === ids.size && [...ids].every((id) => prev.has(id))) {
            return prev;
        }
        immediateRenderNodeIdsRef.current = ids;
        return ids;
    }, [candidateNodes, forcedRenderNodeIds, renderBounds.view]);
    // 屏外缓冲节点的分帧挂载放在世界层内部（useCanvasProgressiveNodeMount）。
    // 这里的派生数据按候选集一次算好，挂载进度不再逐帧重渲染整页并重建引用映射。
    const overviewRef = useRef(false);
    const overview = canvasOverviewMode(viewport.k, overviewRef.current);
    useEffect(() => {
        overviewRef.current = overview;
    }, [overview]);
    const previousDensity = useRef<CanvasMediaDensity>({ dense: false, small: new Set() });
    const density = useMemo(() => canvasMediaDensity(candidateNodes, renderBounds.view, viewport.k, previousDensity.current), [candidateNodes, renderBounds.view, viewport.k]);
    useEffect(() => {
        previousDensity.current = density;
    }, [density]);
    // 多选只保证节点可见，不能因此同时挂载所有编辑控件。
    const activeNodeId = selectedNodeIds.size === 1 ? [...selectedNodeIds][0] : null;
    const menuNodeId = contextMenu?.type === "node" ? contextMenu.nodeId : null;
    const priorityIds = useMemo(() => {
        const ids = new Set<string>();
        for (const id of [
            activeNodeId,
            menuNodeId,
            infoNodeId,
            cropNodeId,
            regionEditNodeId,
            imageEditNodeId,
            annotationNodeId,
            splitNodeId,
            upscaleNodeId,
            superResolveNodeId,
            angleNodeId,
            lightingNodeId,
            emotionNodeId,
            previewNodeId,
            previsNodeId,
            scriptEditorNodeId,
            dialogNodeId,
        ]) {
            if (id) ids.add(id);
        }
        return ids;
    }, [
        activeNodeId,
        menuNodeId,
        infoNodeId,
        cropNodeId,
        regionEditNodeId,
        imageEditNodeId,
        annotationNodeId,
        splitNodeId,
        upscaleNodeId,
        superResolveNodeId,
        angleNodeId,
        lightingNodeId,
        emotionNodeId,
        previewNodeId,
        previsNodeId,
        scriptEditorNodeId,
        dialogNodeId,
    ]);
    const nodeRenderLODById = useMemo(() => {
        const result = new Map<string, CanvasNodeRenderLOD>();
        for (const node of candidateNodes) {
            const editing = priorityIds.has(node.id);
            const inView = intersectsCanvasBounds(canvasNodeBounds(node), renderBounds.view);
            const inEntry = intersectsCanvasBounds(canvasNodeBounds(node), renderBounds.enter);
            const lightweight = overview || (density.dense && density.small.has(node.id)) || compactCanvasImage(node, viewport.k);
            result.set(node.id, resolveCanvasNodeLOD(lightweight, inView, inEntry, editing));
        }
        return result;
    }, [overview, density, viewport.k, priorityIds, renderBounds.enter, renderBounds.view, candidateNodes]);
    useEffect(() => {
        renderedNodeIdsRef.current = new Set(candidateNodes.map((node) => node.id));
    }, [candidateNodes]);

    const semanticNodesRef = useRef(nodes);
    const semanticNodes = useMemo(() => {
        const previous = semanticNodesRef.current;
        const positionOnlyChange = previous.length === nodes.length && nodes.every((node, index) => sameNodeSemanticData(node, previous[index]));
        if (!positionOnlyChange) semanticNodesRef.current = nodes;
        return semanticNodesRef.current;
    }, [nodes]);

    const toolbarCandidate = activeNodeId ? nodeById.get(activeNodeId) || null : null;
    const toolbarNode = isFrameNode(toolbarCandidate) ? null : toolbarCandidate;
    const infoNode = infoNodeId ? nodeById.get(infoNodeId) || null : null;
    const cropNode = cropNodeId ? nodeById.get(cropNodeId) || null : null;
    const regionEditNode = regionEditNodeId ? nodeById.get(regionEditNodeId) || null : null;
    const imageEditNode = imageEditNodeId ? nodeById.get(imageEditNodeId) || null : null;
    const annotationNode = annotationNodeId ? nodeById.get(annotationNodeId) || null : null;
    const splitNode = splitNodeId ? nodeById.get(splitNodeId) || null : null;
    const upscaleNode = upscaleNodeId ? nodeById.get(upscaleNodeId) || null : null;
    const superResolveNode = superResolveNodeId ? nodeById.get(superResolveNodeId) || null : null;
    const angleNode = angleNodeId ? nodeById.get(angleNodeId) || null : null;
    const lightingNode = lightingNodeId ? nodeById.get(lightingNodeId) || null : null;
    const emotionNode = emotionNodeId ? nodeById.get(emotionNodeId) || null : null;
    const previewNode = previewNodeId ? nodeById.get(previewNodeId) || null : null;
    const contextMenuNode = contextMenu?.type === "node" ? nodeById.get(contextMenu.nodeId) || null : null;

    const selectedNodeBounds = useMemo(() => {
        if (selectedNodeIds.size < 2) return null;
        const selectedNodes = [...selectedNodeIds].map((nodeId) => nodeById.get(nodeId)).filter((node): node is CanvasNodeData => Boolean(node && !renderHiddenNodeIds.has(node.id)));
        if (selectedNodes.length < 2) return null;
        const left = Math.min(...selectedNodes.map((node) => node.position.x));
        const top = Math.min(...selectedNodes.map((node) => node.position.y));
        const right = Math.max(...selectedNodes.map((node) => node.position.x + node.width));
        const bottom = Math.max(...selectedNodes.map((node) => node.position.y + node.height));
        return { left, top, width: right - left, height: bottom - top, count: selectedNodes.length };
    }, [nodeById, renderHiddenNodeIds, selectedNodeIds]);
    const selectedVideoNodes = useMemo(
        () =>
            [...selectedNodeIds]
                .map((nodeId) => nodeById.get(nodeId))
                .filter((node): node is CanvasNodeData => Boolean(node && node.type === CanvasNodeType.Video && node.metadata?.content && !renderHiddenNodeIds.has(node.id)))
                .sort((a, b) => {
                    const shotA = a.metadata?.shotIndex ?? Number.MAX_SAFE_INTEGER;
                    const shotB = b.metadata?.shotIndex ?? Number.MAX_SAFE_INTEGER;
                    return shotA - shotB || a.position.y - b.position.y || a.position.x - b.position.x;
                }),
        [nodeById, renderHiddenNodeIds, selectedNodeIds],
    );
    const relatedHighlight = useMemo(() => {
        const nodeIds = new Set<string>();
        const connectionIds = new Set<string>();
        if (!activeNodeId) return { nodeIds, connectionIds };
        nodeIds.add(activeNodeId);
        connections.forEach((connection) => {
            if (connection.fromNodeId !== activeNodeId && connection.toNodeId !== activeNodeId) return;
            connectionIds.add(connection.id);
            nodeIds.add(connection.fromNodeId);
            nodeIds.add(connection.toNodeId);
        });
        return { nodeIds, connectionIds };
    }, [activeNodeId, connections]);
    const connectionSpatialIndex = useMemo(() => buildCanvasConnectionIndex(layoutNodes, connections), [connections, layoutNodes]);
    const displayConnections = useMemo(() => {
        const candidateById = new Map<string, CanvasIndexedConnection>();
        connectionSpatialIndex.index.query(renderBounds.retain, CANVAS_MAX_RENDERED_CONNECTIONS).forEach((display) => candidateById.set(display.connection.id, display));
        dragPreview?.nodeIds.forEach((nodeId) => {
            connectionSpatialIndex.connectionIdsByNodeId.get(nodeId)?.forEach((connectionId) => {
                const display = connectionSpatialIndex.entriesById.get(connectionId);
                if (display) candidateById.set(connectionId, display);
            });
        });
        return [...candidateById.values()].flatMap(({ connection, fromId, toId }) => {
            const sourceFrom = nodeById.get(fromId);
            const sourceTo = nodeById.get(toId);
            if (!sourceFrom || !sourceTo) return [];
            const from = dragPreview?.nodeIds.has(fromId) ? { ...sourceFrom, position: { x: sourceFrom.position.x + dragPreview.x, y: sourceFrom.position.y + dragPreview.y } } : sourceFrom;
            const to = dragPreview?.nodeIds.has(toId) ? { ...sourceTo, position: { x: sourceTo.position.x + dragPreview.x, y: sourceTo.position.y + dragPreview.y } } : sourceTo;
            const connectionLeft = Math.min(from.position.x, to.position.x);
            const connectionTop = Math.min(from.position.y, to.position.y);
            const connectionRight = Math.max(from.position.x + from.width, to.position.x + to.width);
            const connectionBottom = Math.max(from.position.y + from.height, to.position.y + to.height);
            if (connectionRight <= renderBounds.retain.left || connectionLeft >= renderBounds.retain.right || connectionBottom <= renderBounds.retain.top || connectionTop >= renderBounds.retain.bottom) return [];
            return [{ connection, from, to }];
        });
    }, [connectionSpatialIndex, dragPreview, nodeById, renderBounds]);

    const queryGesturePreview = useMemo(() => {
        const mountedEdges = new Set(displayConnections.map(({ connection }) => connection.id));
        const coveredIds = new Set(renderHiddenNodeIds);
        for (const id of immediateRenderNodeIds) coveredIds.add(id);
        const gestureNodeBudget = Math.max(0, canvasNodeRenderBudget(viewport.k) - immediateRenderNodeIds.size);
        return (bounds: CanvasSpatialBounds) => {
            const previewNodes: CanvasNodeData[] = [];
            if (gestureNodeBudget > 0) {
                const candidateIds = nodeSpatialIndex.query(bounds);
                for (const id of candidateIds) {
                    if (previewNodes.length >= gestureNodeBudget) break;
                    if (coveredIds.has(id)) continue;
                    const node = nodeById.get(id);
                    if (node) previewNodes.push(node);
                }
            }
            const extraConnections = connectionSpatialIndex.index.query(bounds, CANVAS_MAX_RENDERED_CONNECTIONS).flatMap(({ connection, fromId, toId }) => {
                if (mountedEdges.has(connection.id)) return [];
                const from = nodeById.get(fromId);
                const to = nodeById.get(toId);
                return from && to ? [{ connection, from, to }] : [];
            });
            return { nodes: previewNodes, connections: extraConnections };
        };
    }, [displayConnections, connectionSpatialIndex, nodeSpatialIndex, nodeById, immediateRenderNodeIds, renderHiddenNodeIds, viewport.k]);

    const semanticNodeById = useMemo(() => new Map(semanticNodes.map((node) => [node.id, node])), [semanticNodes]);
    const resourceInputResolver = useMemo(() => buildCanvasResourceInputResolver(semanticNodes, connections), [connections, semanticNodes]);
    const configInputsById = useMemo(() => {
        let map: Map<string, NodeGenerationInput[]> | null = null;
        for (const node of semanticNodes) {
            if (node.type === CanvasNodeType.Config) {
                map ??= new Map();
                map.set(node.id, buildNodeGenerationInputs(node.id, semanticNodes, connections, resourceInputResolver));
            }
        }
        return map || EMPTY_CONFIG_INPUTS_MAP;
    }, [connections, resourceInputResolver, semanticNodes]);
    const storyboardPipelineByNodeId = useMemo(() => {
        let map: Map<string, CanvasStoryboardPipelineProgress> | null = null;
        let incomingConnectionsByNodeId: Map<string, typeof connections> | undefined;
        let finalVideoNodes: CanvasNodeData[] | undefined;
        for (const node of semanticNodes) {
            if (node.type === CanvasNodeType.Script) {
                map ??= new Map();
                if (!incomingConnectionsByNodeId) {
                    incomingConnectionsByNodeId = new Map();
                    for (const connection of connections) {
                        const list = incomingConnectionsByNodeId.get(connection.toNodeId);
                        if (list) list.push(connection);
                        else incomingConnectionsByNodeId.set(connection.toNodeId, [connection]);
                    }
                    finalVideoNodes = semanticNodes.filter((item) => item.type === CanvasNodeType.Video && item.metadata?.workflowKind === "final");
                }
                map.set(node.id, deriveStoryboardPipelineProgress(node, semanticNodes, connections, { nodeById: semanticNodeById, incomingConnectionsByNodeId, finalVideoNodes }));
            }
        }
        return map || EMPTY_STORYBOARD_PIPELINE_MAP;
    }, [connections, semanticNodeById, semanticNodes]);
    const activePrevisNode = useMemo(() => (previsNodeId ? semanticNodeById.get(previsNodeId) || null : null), [previsNodeId, semanticNodeById]);
    const activeStylePresetId = useMemo(() => semanticNodes.find((node) => node.metadata?.workflowKind === "styleboard")?.metadata?.stylePresetId, [semanticNodes]);
    const activeScriptNode = useMemo(() => {
        if (!scriptEditorNodeId) return null;
        const candidate = semanticNodeById.get(scriptEditorNodeId);
        return candidate && candidate.type === CanvasNodeType.Script ? candidate : null;
    }, [scriptEditorNodeId, semanticNodeById]);
    const activePrevisScene = useMemo(() => previsScenes?.find((scene) => scene.id === activePrevisNode?.metadata?.previsSceneId) || null, [activePrevisNode?.metadata?.previsSceneId, previsScenes]);
    const globalResourceLabelByNodeId = useMemo(() => buildCanvasGlobalResourceLabelMap(semanticNodes), [semanticNodes]);
    const resourceReferenceTargetNodes = useMemo(() => {
        const targetNodes = [...candidateNodes];
        const activeId = dialogNodeId || activeNodeId;
        if (activeId) {
            const activeNode = semanticNodeById.get(activeId);
            if (activeNode) targetNodes.push(activeNode);
        }
        return targetNodes;
    }, [activeNodeId, candidateNodes, dialogNodeId, semanticNodeById]);
    const canvasResourceReferences = useMemo(
        () => buildCanvasResourceReferences(semanticNodes, connections, dialogNodeId || activeNodeId, resourceReferenceTargetNodes, resourceInputResolver, globalResourceLabelByNodeId),
        [activeNodeId, connections, dialogNodeId, globalResourceLabelByNodeId, resourceInputResolver, resourceReferenceTargetNodes, semanticNodes],
    );
    const allCanvasResourceReferences = useMemo(
        () => (dialogNodeId ? buildCanvasResourceReferences(semanticNodes, EMPTY_CONNECTIONS, undefined, undefined, undefined, globalResourceLabelByNodeId) : EMPTY_RESOURCE_REFERENCES),
        [dialogNodeId, globalResourceLabelByNodeId, semanticNodes],
    );
    const resourceReferenceByNodeIdRef = useRef<ReadonlyMap<string, CanvasResourceReference>>(new Map());
    const resourceReferenceByNodeId = useMemo(() => {
        const map = reuseCanvasReferenceMap(resourceReferenceByNodeIdRef.current, new Map(canvasResourceReferences.map((reference) => [reference.nodeId, reference])));
        resourceReferenceByNodeIdRef.current = map;
        return map;
    }, [canvasResourceReferences]);
    const skillMentionReferences = useMemo(() => buildSkillMentionReferences(addedSkills), [addedSkills]);
    const toolMentionRefsCacheRef = useRef<WeakMap<CanvasNodeData, ReturnType<typeof buildToolMentionReference>[]>>(new WeakMap());
    const toolMentionReferencesByNodeId = useMemo(() => {
        const cache = toolMentionRefsCacheRef.current;
        const map = new Map<string, ReturnType<typeof buildToolMentionReference>[]>();
        for (const node of semanticNodes) {
            let refs = cache.get(node);
            if (!refs) {
                const text = nodeGenerationPrompt(node);
                const tokens = parseToolMentionTokens(text);
                refs = [];
                if (tokens.length) {
                    const seen = new Set<string>();
                    for (const { type, toolId, label, icon } of tokens) {
                        const identity = `${type}:${toolId}`;
                        if (seen.has(identity)) continue;
                        seen.add(identity);
                        refs.push(buildToolMentionReference(toolId, label, type, icon));
                    }
                }
                cache.set(node, refs);
            }
            if (refs.length) map.set(node.id, refs);
        }
        return map;
    }, [semanticNodes]);
    const mentionReferencesByNodeIdRef = useRef<ReadonlyMap<string, CanvasResourceReference[]>>(new Map());
    const mentionReferencesByNodeId = useMemo(() => {
        const map = buildCanvasNodeMentionReferenceMap(semanticNodes, connections, candidateNodes, resourceInputResolver);
        if (skillMentionReferences.length || toolMentionReferencesByNodeId.size) {
            map.forEach((references, nodeId) => {
                const extras = [...skillMentionReferences, ...(toolMentionReferencesByNodeId.get(nodeId) ?? [])];
                if (extras.length) map.set(nodeId, [...references, ...extras]);
            });
        }
        const stable = reuseCanvasReferenceListMap(mentionReferencesByNodeIdRef.current, map);
        mentionReferencesByNodeIdRef.current = stable;
        return stable;
    }, [candidateNodes, connections, resourceInputResolver, semanticNodes, skillMentionReferences, toolMentionReferencesByNodeId]);

    return {
        activePrevisNode,
        activePrevisScene,
        activeNodeId,
        activeScriptNode,
        activeStylePresetId,
        angleNode,
        lightingNode,
        emotionNode,
        annotationNode,
        batchChildCountById,
        batchMotionById,
        canvasImageNodes,
        configInputsById,
        connectionLayerBounds,
        contextMenuNode,
        cropNode,
        displayConnections,
        connectionIndex: connectionSpatialIndex.index,
        queryGesturePreview,
        frameChildrenById,
        layoutNodes,
        infoNode,
        regionEditNode,
        imageEditNode,
        allCanvasResourceReferences,
        mentionReferencesByNodeId,
        nodeById,
        nodeRank,
        priorityIds,
        nodeRenderLODById,
        nodeSpatialIndex,
        previewNode,
        relatedHighlight,
        renderHiddenNodeIds,
        resourceReferenceByNodeId,
        selectedNodeBounds,
        selectedVideoNodes,
        semanticNodes,
        skillMentionReferences,
        splitNode,
        storyboardPipelineByNodeId,
        superResolveNode,
        toolbarNode,
        upscaleNode,
        candidateNodes,
        immediateRenderNodeIds,
        renderViewBounds: renderBounds.view,
    };
}
