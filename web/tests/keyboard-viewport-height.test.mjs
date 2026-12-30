import assert from "node:assert/strict";
import { afterEach, test, vi } from "vitest";
import { keyboardAdjustedViewportHeight, syncViewportHeight } from "../src/app/nativeShellUtils.ts";

// 键盘上浮时视口高度的换算。三种情形必须都对，错一种就是「输入框被顶高一整个键盘」
// 或者「输入框藏在键盘后面」。
test("keyboardAdjustedViewportHeight", () => {
  // ① 键盘盖住内容：视口没缩，按键盘高度整体抬。
  assert.equal(
    keyboardAdjustedViewportHeight({ rawViewportHeight: 800, largestViewportHeight: 800, imeBottom: 300 }),
    500
  );

  // ② 视口已经被键盘挤小（壳自己缩了 WebView）：缩掉的那 300 不能再扣一次。
  assert.equal(
    keyboardAdjustedViewportHeight({ rawViewportHeight: 500, largestViewportHeight: 800, imeBottom: 300 }),
    500
  );

  // ③ 没有键盘：原样返回。
  assert.equal(
    keyboardAdjustedViewportHeight({ rawViewportHeight: 800, largestViewportHeight: 800, imeBottom: 0 }),
    800
  );

  // ④ 键盘比视口还高（横屏小窗）：兜底 320，不返回负数。
  assert.equal(
    keyboardAdjustedViewportHeight({ rawViewportHeight: 300, largestViewportHeight: 300, imeBottom: 500 }),
    320
  );
});

afterEach(() => vi.unstubAllGlobals());

// 按实际事件顺序调用同步入口，检查页面真正使用的两项 CSS 变量。
function viewport(platform = "android") {
  const styles = new Map();
  const style = { setProperty: (key, value) => styles.set(key, value) };
  class Editor { isContentEditable = true; }
  const doc = { documentElement: { style }, activeElement: null };
  vi.stubGlobal("HTMLElement", Editor);
  vi.stubGlobal("document", doc);
  vi.stubGlobal("window", { __MIND_FS_NATIVE_PLATFORM__: platform, location: { protocol: "https:" } });
  const sync = ({ height = 791, width = 360, visible = height, top = 0, ime = 0 } = {}) => {
    Object.assign(window, { innerHeight: height, innerWidth: width,
      visualViewport: { height: visible, offsetTop: top } });
    vi.stubGlobal("getComputedStyle", () => ({ getPropertyValue: name =>
      name === "--mindfs-ime-bottom" ? `${ime}px` : "" }));
    syncViewportHeight();
    return [styles.get("--mindfs-viewport-height"), styles.get("--mindfs-viewport-offset-top")];
  };
  sync();
  doc.activeElement = new Editor();
  return sync;
}

test("安卓键盘弹起后拖动可视视口，根容器跟随偏移，收起键盘时复位", () => {
  const sync = viewport();
  for (const top of [0, 39, 111, 305.96, 90, 0]) {
    assert.deepEqual(sync({ ime: 306, visible: 485, top }), ["485px", `${top}px`]);
  }
  assert.deepEqual(sync({ ime: 306, visible: 485, top: 306 }), ["485px", "306px"]);
  assert.deepEqual(sync({ top: 306 }), ["791px", "0px"]);
});

test("安卓窗口先缩小或键盘先上报，最终都只减一次键盘高度", () => {
  const sync = viewport();
  assert.deepEqual(sync({ height: 485 }), ["485px", "0px"]);
  assert.deepEqual(sync({ height: 485, ime: 306 }), ["485px", "0px"]);
  sync();
  assert.deepEqual(sync({ ime: 306 }), ["485px", "0px"]);
  assert.deepEqual(sync({ height: 485, ime: 306 }), ["485px", "0px"]);
  assert.deepEqual(sync({ height: 485 }), ["485px", "0px"]);
  assert.deepEqual(sync(), ["791px", "0px"]);
});

test("安卓窗口部分缩小时仅补剩余遮挡，换宽度后重新测量", () => {
  const sync = viewport();
  sync({ height: 700 });
  assert.deepEqual(sync({ height: 700, ime: 306, visible: 485, top: 215 }), ["485px", "215px"]);
  sync({ height: 600, width: 480 });
  assert.deepEqual(sync({ height: 600, width: 480, ime: 200 }), ["400px", "0px"]);
});

test("保留双指缩放的平移空间和非安卓端定位", () => {
  const sync = viewport();
  assert.deepEqual(sync({ visible: 300, ime: 306, top: 125 }), ["485px", "0px"]);
  assert.deepEqual(sync({ visible: 300, top: 125 }), ["791px", "0px"]);
  assert.deepEqual(viewport("ios")({ visible: 485, ime: 306, top: 90 }), ["485px", "0px"]);
  assert.deepEqual(viewport("web")({ visible: 485, top: 90 }), ["485px", "90px"]);
});
