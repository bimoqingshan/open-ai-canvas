import { afterAll, afterEach, beforeEach, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    Element: dom.Element,
    Node: dom.Node,
    Event: dom.Event,
    PointerEvent: dom.PointerEvent,
    AbortController: dom.AbortController,
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });

const { act, useImperativeHandle } = await import("react");
const { createRoot } = await import("react-dom/client");
let root: ReturnType<typeof createRoot>;
let host: HTMLDivElement;
let player: ReturnType<typeof makePlayer>;
let onPlay: () => void;
let playCount = 0;

// happy-dom 不解码媒体。保留真实 VideoPlayer、控件事件及窗口监听，独立控制 play 事件和异步结果到达的先后。
function makePlayer() {
    const pending = Promise.withResolvers<void>();
    return {
        state: { ended: true },
        duration: 100,
        currentTime: 100,
        play: mock(() => pending.promise),
        pause: mock(async () => {}),
        pending,
    };
}

mock.module("@vidstack/react", () => ({
    MediaProvider: () => null,
    isVideoProvider: () => false,
    MediaPlayer: (props: React.PropsWithChildren<React.HTMLAttributes<HTMLDivElement>> & { ref: React.Ref<typeof player> }) => {
        useImperativeHandle(props.ref, () => player);
        onPlay = () => {
            player.state.ended = false;
            player.currentTime = 0;
            props.onPlay?.(new Event("play") as unknown as React.SyntheticEvent<HTMLDivElement>);
        };
        return (
            <div onPointerDownCapture={props.onPointerDownCapture} onPointerDown={props.onPointerDown}>
                {props.children}
            </div>
        );
    },
}));
mock.module("@vidstack/react/player/layouts/default", () => ({
    defaultLayoutIcons: {},
    DefaultVideoLayout: () => (
        <div className="vds-controls">
            <div className="vds-time-slider">
                <span />
            </div>
            <button />
        </div>
    ),
}));
const { VideoPlayer } = await import("@/components/video-player");

async function render(src: string) {
    await act(async () =>
        root.render(
            <VideoPlayer
                src={src}
                dataCanvasNoZoom
                onPlay={() => {
                    playCount++;
                }}
            />,
        ),
    );
    host.querySelector<HTMLElement>(".vds-time-slider")!.getBoundingClientRect = () => new dom.DOMRect(10, 0, 200, 30);
}

beforeEach(async () => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    player = makePlayer();
    playCount = 0;
    await render("one.mp4");
});
afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
});
afterAll(async () => {
    await dom.happyDOM.abort();
});

async function pointer(type: string, clientX: number, pointerId = 1, button = 0, target: EventTarget = type === "pointerdown" ? host.querySelector("span")! : window) {
    const event = new PointerEvent(type, { bubbles: true, cancelable: true, pointerId, button, clientX });
    await act(async () => {
        target.dispatchEvent(event);
    });
    expect(event.defaultPrevented).toBe(false);
}

test("结束后回拖保留进度条事件，play 事件先到即暂停，抬起按最终坐标停帧", async () => {
    let sliderPresses = 0;
    host.querySelector(".vds-time-slider")!.addEventListener("pointerdown", () => sliderPresses++);
    await pointer("pointerdown", 170);
    expect(sliderPresses).toBe(1);
    expect(player.play).toHaveBeenCalledTimes(1);
    await pointer("pointermove", 110);
    await pointer("pointerup", 180, 2);
    await act(async () => onPlay());
    expect(playCount).toBe(1);
    expect(player.pause).toHaveBeenCalledTimes(1);
    expect(player.currentTime).toBeCloseTo(50);
    await pointer("pointermove", 70);
    expect(player.currentTime).toBeCloseTo(30);
    await pointer("pointerup", 60);
    await pointer("pointermove", 130);
    await act(async () => player.pending.reject(new DOMException("pause", "AbortError")));
    expect(player.currentTime).toBeCloseTo(25);
    expect(host.querySelector('[role="alert"]')).toBeNull();
});

test("快速点击先抬起，异步播放就绪仍按点击位置暂停，继续播放不再被旧回调暂停", async () => {
    await pointer("pointerdown", 70);
    await pointer("pointerup", 70);
    await act(async () => onPlay());
    expect(player.currentTime).toBeCloseTo(30);
    expect(player.pause).toHaveBeenCalledTimes(1);
    await act(async () => onPlay());
    player.currentTime = 45;
    player.pending.resolve();
    await Bun.sleep(300);
    expect(player.currentTime).toBe(45);
    expect(player.pause).toHaveBeenCalledTimes(1);
});

test("播放重置和拖动同一刻发生时，节流窗口过去后校正滞后的时间显示", async () => {
    await pointer("pointerdown", 170);
    await act(async () => onPlay());
    await pointer("pointerup", 110);
    player.currentTime = 0;
    await Bun.sleep(300);
    expect(player.currentTime).toBeCloseTo(50);
    expect(player.pause).toHaveBeenCalledTimes(1);
});

test("进度条外、非主键和未播完的正常拖动均由播放器原生处理", async () => {
    await pointer("pointerdown", 50, 1, 0, host.querySelector("button")!);
    await pointer("pointerdown", 50, 1, 2);
    player.state.ended = false;
    await pointer("pointerdown", 50);
    expect(player.play).not.toHaveBeenCalled();
    expect(player.pause).not.toHaveBeenCalled();
});

test("取消只保留本指针的有效位置，切换视频后旧播放结果和监听都失效", async () => {
    await pointer("pointerdown", 100);
    await pointer("pointermove", -10);
    await pointer("pointercancel", 170);
    await pointer("pointermove", 200);
    await act(async () => player.pending.resolve());
    expect(player.currentTime).toBeCloseTo(0);
    expect(player.pause).toHaveBeenCalledTimes(1);
    player = makePlayer();
    await render("two.mp4");
    await pointer("pointerdown", 50);
    await render("three.mp4");
    player.currentTime = 42;
    await act(async () => player.pending.resolve());
    await pointer("pointerup", 150);
    expect(player.pause).not.toHaveBeenCalled();
    expect(player.currentTime).toBe(42);
});

test("播放请求被拒绝时显示错误，清理拖动监听", async () => {
    await pointer("pointerdown", 50);
    await act(async () => player.pending.reject(new Error("media unavailable")));
    await pointer("pointerup", 150);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("media unavailable");
    expect(player.pause).not.toHaveBeenCalled();
    expect(player.currentTime).toBe(100);
});
