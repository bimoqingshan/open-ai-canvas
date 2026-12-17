export type TextEdit = { from: number; to: number; insert: string };

const MAX_DIFF_DISTANCE = 5000;

function minUnchanged(sizeA: number, sizeB: number) {
    return Math.min(15, Math.max(2, Math.floor(Math.max(sizeA, sizeB) / 10)));
}

const splitsSurrogate = (text: string, position: number) => position > 0 && position < text.length && /[\uD800-\uDBFF]/.test(text[position - 1]!) && /[\uDC00-\uDFFF]/.test(text[position]!);

function myersDiffRanges(before: string, after: string): Array<{ fromA: number; toA: number; fromB: number; toB: number }> {
    const n = before.length;
    const m = after.length;
    if (n === 0 && m === 0) return [];
    if (n === 0) return [{ fromA: 0, toA: 0, fromB: 0, toB: m }];
    if (m === 0) return [{ fromA: 0, toA: n, fromB: 0, toB: 0 }];

    let prefix = 0;
    const minLen = Math.min(n, m);
    while (prefix < minLen && before.charCodeAt(prefix) === after.charCodeAt(prefix)) prefix += 1;
    let suffix = 0;
    while (suffix < minLen - prefix && before.charCodeAt(n - 1 - suffix) === after.charCodeAt(m - 1 - suffix)) suffix += 1;

    const aLen = n - prefix - suffix;
    const bLen = m - prefix - suffix;
    if (aLen === 0 && bLen === 0) return [];
    if (aLen === 0 || bLen === 0 || (aLen === 1 && bLen === 1)) {
        return [{ fromA: prefix, toA: n - suffix, fromB: prefix, toB: m - suffix }];
    }

    const maxD = Math.min(MAX_DIFF_DISTANCE, aLen + bLen);
    const offset = maxD;
    const v = new Int32Array(2 * maxD + 1);
    const trace: Int32Array[] = [];
    let foundD = -1;

    for (let d = 0; d <= maxD; d += 1) {
        trace.push(v.slice());
        for (let k = -d; k <= d; k += 2) {
            let x: number;
            if (k === -d || (k !== d && v[offset + k - 1]! < v[offset + k + 1]!)) {
                x = v[offset + k + 1]!;
            } else {
                x = v[offset + k - 1]! + 1;
            }
            let y = x - k;
            while (x < aLen && y < bLen && before.charCodeAt(prefix + x) === after.charCodeAt(prefix + y)) {
                x += 1;
                y += 1;
            }
            v[offset + k] = x;
            if (x >= aLen && y >= bLen) {
                foundD = d;
                break;
            }
        }
        if (foundD !== -1) break;
    }

    if (foundD === -1) {
        return [{ fromA: prefix, toA: n - suffix, fromB: prefix, toB: m - suffix }];
    }

    // Merge edits separated by fewer than minSpan unchanged characters, matching ProseMirror ChangeSet
    // so coincidental single-character matches do not fragment replacements.
    const minSpan = minUnchanged(aLen, bLen);
    const raw: Array<{ fromA: number; toA: number; fromB: number; toB: number }> = [];
    let x = aLen;
    let y = bLen;
    for (let d = foundD; d > 0; d -= 1) {
        const prev = trace[d]!;
        const k = x - y;
        const prevK = k === -d || (k !== d && prev[offset + k - 1]! < prev[offset + k + 1]!) ? k + 1 : k - 1;
        const prevX = prev[offset + prevK]!;
        const prevY = prevX - prevK;

        while (x > prevX && y > prevY) {
            x -= 1;
            y -= 1;
        }
        const fromA = prefix + prevX;
        const toA = prefix + x;
        const fromB = prefix + prevY;
        const toB = prefix + y;
        const last = raw.at(-1);
        if (last && last.fromA < toA + minSpan) {
            last.fromA = fromA;
            last.fromB = fromB;
        } else {
            raw.push({ fromA, toA, fromB, toB });
        }
        x = prevX;
        y = prevY;
    }
    raw.reverse();
    return raw;
}

// Pure bounded Myers diff for plain text. Expand UTF-16 boundaries so emoji are indivisible replacements.
export function canvasTextEdits(before: string, after: string): TextEdit[] {
    if (before === after) return [];
    const result: { fromA: number; toA: number; fromB: number; toB: number }[] = [];
    for (const change of myersDiffRanges(before, after)) {
        const start = splitsSurrogate(before, change.fromA) || splitsSurrogate(after, change.fromB) ? 1 : 0;
        const end = splitsSurrogate(before, change.toA) || splitsSurrogate(after, change.toB) ? 1 : 0;
        const range = { fromA: change.fromA - start, toA: change.toA + end, fromB: change.fromB - start, toB: change.toB + end };
        const previous = result.at(-1);
        if (previous && previous.toA >= range.fromA && previous.toB >= range.fromB) {
            previous.toA = Math.max(previous.toA, range.toA);
            previous.toB = Math.max(previous.toB, range.toB);
        } else {
            result.push(range);
        }
    }
    return result.map(({ fromA, toA, fromB, toB }) => ({ from: fromA, to: toA, insert: after.slice(fromB, toB) }));
}

export function mapCanvasTextOffset(before: string, after: string, offset: number) {
    let delta = 0;
    for (const edit of canvasTextEdits(before, after)) {
        if (offset < edit.from) break;
        if (offset <= edit.to) return edit.from + delta + edit.insert.length;
        delta += edit.insert.length - (edit.to - edit.from);
    }
    return Math.min(after.length, Math.max(0, offset + delta));
}

// Delete only characters present in the common baseline. Concurrent insertions
// survive deletions/replacements, with committed text first at the same offset.
export function mergeCanvasText(before: string, remote: string, local: string): string {
    if (local === before || local === remote) return remote;
    if (remote === before) return local;
    const rawRemote = canvasTextEdits(before, remote);
    const rawLocal = canvasTextEdits(before, local);
    // Conflicting word replacements must retain each new word, including any
    // baseline letters reused by the diff ("Original" -> "Local" keeps "al").
    const completeWords = (edits: TextEdit[], others: TextEdit[]) => {
        const ranges: { from: number; to: number }[] = [];
        for (const edit of edits) {
            let { from, to } = edit;
            if (
                /^[A-Za-z0-9_]+$/.test(edit.insert) &&
                /^[A-Za-z0-9_]+$/.test(before.slice(from, to)) &&
                others.some((other) => other.insert && other.to > other.from && from < other.to && to > other.from && Math.max(to - from, edit.insert.length, other.to - other.from, other.insert.length) > 1)
            ) {
                while (from > 0 && /[A-Za-z0-9_]/.test(before[from - 1]!)) from--;
                while (to < before.length && /[A-Za-z0-9_]/.test(before[to]!)) to++;
            }
            const previous = ranges.at(-1);
            if (previous && previous.to >= from) previous.to = Math.max(previous.to, to);
            else ranges.push({ from, to });
        }
        return ranges.map(({ from, to }) => {
            let cursor = from;
            let insert = "";
            for (const edit of edits) {
                if (edit.from < from || edit.to > to) continue;
                insert += before.slice(cursor, edit.from) + edit.insert;
                cursor = edit.to;
            }
            return { from, to, insert: insert + before.slice(cursor, to) };
        });
    };
    const remoteEdits = completeWords(rawRemote, rawLocal);
    const localEdits = completeWords(rawLocal, rawRemote);
    const edits = [...remoteEdits, ...localEdits.filter((edit) => !remoteEdits.some((other) => edit.from === other.from && edit.to === other.to && edit.insert === other.insert))].sort((a, b) => a.from - b.from);
    const output: string[] = [];
    let cursor = 0;
    for (const edit of edits) {
        if (edit.from > cursor) output.push(before.slice(cursor, edit.from));
        output.push(edit.insert);
        cursor = Math.max(cursor, edit.to);
    }
    output.push(before.slice(cursor));
    return output.join("");
}
