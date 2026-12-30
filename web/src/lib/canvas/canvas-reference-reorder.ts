export function referenceReorderTargetIndex(sourceIndex: number, deltaX: number, step: number, count: number) {
    if (step <= 0 || count <= 0) return sourceIndex;
    return Math.min(count - 1, Math.max(0, sourceIndex + Math.sign(deltaX) * Math.round(Math.abs(deltaX) / step)));
}

export function referenceReorderPreviewIds(ids: string[], sourceIndex: number, targetIndex: number) {
    const ordered = [...ids];
    const [moved] = ordered.splice(sourceIndex, 1);
    ordered.splice(targetIndex, 0, moved);
    return ordered;
}

/** 拖拽中非拖拽项的让位方向，-1 左移一格，1 右移一格，0 不动。 */
export function referenceReorderShift(index: number, sourceIndex: number, targetIndex: number) {
    if (index === sourceIndex) return 0;
    if (sourceIndex < targetIndex && index > sourceIndex && index <= targetIndex) return -1;
    if (targetIndex < sourceIndex && index >= targetIndex && index < sourceIndex) return 1;
    return 0;
}

export function referenceReorderScrollSpeed(clientX: number, left: number, right: number) {
    const edge = Math.min(36, (right - left) / 2);
    const distance = Math.min(clientX - left, right - clientX);
    if (distance >= edge) return 0;
    const speed = Math.min(12, Math.ceil((edge - distance) / 3));
    return clientX - left < right - clientX ? -speed : speed;
}
