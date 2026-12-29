// 在 repo 根目錄執行 node scripts/test-termime.cjs [ttyd.sock]，需能載入 Playwright 與 Chromium。
// 僅讀 ttyd 首頁，所有連線皆由測試攔截，避免接觸任何工作階段。
const assert = require("node:assert/strict");
const fs = require("node:fs");
const { execFileSync } = require("node:child_process");
const { chromium } = require("playwright");

const socket = process.argv[2] || process.env.HOME + "/.local/share/dev-console/run/ttyd.sock";
const html = execFileSync("curl", [
  "-fsS", "--compressed", "--unix-socket", socket, "http://localhost/term/",
], { encoding: "utf8", maxBuffer: 8 << 20 });
const snippet = fs.readFileSync("internal/server/termkeys.go", "utf8")
  .match(/const keybarSnippet = termGuardSnippet \+ `([^`]+)`/)[1];

async function createTerminalPage(browser) {
  const page = await browser.newPage();
  const sent = [];
  const errors = [];
  page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(`console.error: ${msg.text()}`);
  });
  await page.routeWebSocket("**", (socket) => {
    socket.onMessage((frame) => {
      if (frame[0] === 48) sent.push(frame.subarray(1).toString());
    });
  });
  await page.route("**/*", (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/term/") {
      return route.fulfill({
        contentType: "text/html",
        body: html.replace("</head>", '<script src="/termguard.js"></script>' + snippet + "</head>"),
      });
    }
    if (path === "/term/token") return route.fulfill({ json: { token: "" } });
    if (/^\/(keybar\.css|keybar\.js|termguard\.js|termime\.js)$/.test(path)) {
      return route.fulfill({ path: "web/static" + path });
    }
    return route.abort();
  });
  await page.goto("http://localhost/term/?arg=ime-test");
  await page.waitForFunction(() => window.term?.textarea === document.activeElement, null, { timeout: 5000 });
  const cdp = await page.context().newCDPSession(page);
  const compose = (text) => cdp.send("Input.imeSetComposition", {
    text, selectionStart: text.length, selectionEnd: text.length,
  });
  const commit = (text) => cdp.send("Input.insertText", { text });
  const check = async (expected, label) => {
    await page.waitForTimeout(40);
    assert.deepEqual(errors, [], `前端不可有 pageerror 或 console.error${label ? `（${label}）` : ""}`);
    assert.equal(sent.splice(0).join(""), expected, label);
  };
  return { page, sent, errors, compose, commit, check };
}

async function run(browser, nextKey) {
  const { page, errors, compose, commit, check } = await createTerminalPage(browser);
  await page.evaluate(() => {
    const ta = window.term.textarea;
    const key = (type) => ta.dispatchEvent(new KeyboardEvent(type, {
      key: "Process", keyCode: 229, bubbles: true, cancelable: true,
    }));
    window.edit = (count, text, offset = 0) => {
      const end = ta.value.length - offset;
      ta.setSelectionRange(end - count, end);
      key("keydown");
      document.execCommand(text ? "insertText" : "delete", false, text);
      key("keyup");
    };
    // 同輪交錯需在瀏覽器內同步觸發，跨 CDP 呼叫時定時器可能已結算。
    window.finish = (text) => {
      const compose = (type, data) => ta.dispatchEvent(new CompositionEvent(type, { data, bubbles: true }));
      compose("compositionstart", "");
      compose("compositionupdate", text);
      ta.value += text;
      compose("compositionend", text);
    };
    window.paste = (text) => {
      const clipboardData = new DataTransfer();
      clipboardData.setData("text/plain", text);
      ta.dispatchEvent(new ClipboardEvent("paste", { clipboardData, bubbles: true }));
    };
  });
  const edit = (...edits) => page.evaluate((edits) => edits.forEach((args) => window.edit(...args)), edits);
  for (const sentence of ["第一句。", "第二句。", "第三句。"]) {
    await compose("ㄐ");
    await compose(sentence);
    await commit(sentence);
    await check(sentence);
  }
  // 每個競態從新頁面的三句開始，避免其他案例改變 xterm 上一次選字的結束位置。
  if (nextKey) {
    await page.evaluate(({ key, keyCode }) => {
      window.finish("尾");
      window.term.textarea.dispatchEvent(new KeyboardEvent("keydown", { key, keyCode }));
      window.edit(1, "換");
    }, nextKey);
    await check("尾" + nextKey.expected + "換");
    await page.close();
    return;
  }
  await edit([0, "好"]);
  await check("好");
  await edit([1, "號"]);
  await check("\x7f號");
  await edit([1, "電話號"]);
  await check("\x7f電話號");
  await edit([3, "號"]);
  await check("\x7f\x7f\x7f號");
  await edit([1, "電話"]);
  await check("\x7f電話");
  await edit([2, "電"]);
  await check("\x7f");
  await edit([1, ""]);
  await check("\x7f");
  await edit([0, "好"], [1, "號"], [0, "碼"]);
  await check("號碼");
  await compose("ㄨ");
  await compose("完成");
  await check("");
  await commit("完成");
  await check("完成");
  await compose("ㄓ");
  await compose("");
  await check("");
  await page.keyboard.type("ab");
  await page.keyboard.press("Backspace");
  await check("ab\x7f");
  await page.evaluate(() => window.paste("貼一次"));
  await check("貼一次");
  await edit([0, "好"], [0, "好"]);
  await check("好好");
  await page.keyboard.press("Enter");
  await check("\r");

  await edit([0, "👌"]);
  await check("👌");
  await edit([2, "讚"]);
  await check("\x7f讚");
  await edit([0, "甲乙丙"]);
  await check("甲乙丙");
  await edit([1, "代", 1]);
  await check("代");
  await page.evaluate(() => {
    window.edit(0, "補");
    window.term.textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", keyCode: 13 }));
  });
  await check("補\r");
  await page.evaluate(() => {
    window.edit(0, "新");
    window.term.blur();
    window.term.focus();
  });
  await check("新");
  await edit([0, "甲"]);
  await check("甲");
  await page.keyboard.press("ArrowLeft");
  await edit([1, "乙"]);
  await check("\x1b[D乙");
  const long = "舊句。".repeat(24);
  await compose("ㄐ");
  await commit(long);
  await check(long);
  assert.equal(await page.evaluate(() => window.term.textarea.value.length), 16);
  await edit([1, "！"]);
  await check("\x7f！");
  await compose("ㄐ");
  await commit("繼續");
  await check("繼續");
  await page.evaluate(() => {
    window.finish("甲");
    window.edit(0, "乙");
  });
  await check("甲乙");
  await page.evaluate(() => {
    window.edit(0, "字");
    window.finish("詞");
  });
  await check("字詞");
  await page.evaluate(() => {
    window.edit(0, "貼前");
    window.paste("貼後");
  });
  await check("貼前貼後");
  await page.evaluate(() => {
    window.finish("甲");
    window.paste("貼");
    window.edit(0, "乙");
  });
  await check("甲貼乙");
  await page.evaluate(() => {
    window.finish("丙");
    window.term.blur();
    window.term.focus();
    window.edit(0, "丁");
  });
  await check("丙丁");
  // A4：Ctrl+C 快捷鍵回歸
  await page.keyboard.press("Control+c");
  await check("\x03", "A4 Ctrl+C");
  assert.deepEqual(errors, []);
  await page.close();
}

async function runImeDuplicateCases(browser) {
  const { page, errors, compose, commit, check } = await createTerminalPage(browser);

  // A1 情境 1：組字中按空白鍵定稿（keyCode=32, isComposing=true）不可重複送出
  await compose("ㄋ");
  await compose("你好午安");
  await page.waitForTimeout(20);
  await page.evaluate(() => {
    window.term.textarea.dispatchEvent(new KeyboardEvent("keydown", {
      key: " ", code: "Space", keyCode: 32, isComposing: true, bubbles: true, cancelable: true,
    }));
  });
  await commit("你好午安");
  await check("你好午安", "A1 情境 1：組字中空白鍵定稿");

  // A1 情境 2：組字中按 Enter 定稿（keyCode=13, isComposing=true）不可重複送出且不可多送 \r
  await compose("ㄋ");
  await compose("你好午安");
  await page.waitForTimeout(20);
  await page.evaluate(() => {
    window.term.textarea.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Enter", code: "Enter", keyCode: 13, isComposing: true, bubbles: true, cancelable: true,
    }));
  });
  await commit("你好午安");
  await check("你好午安", "A1 情境 2：組字中 Enter 定稿");

  // A1 反例 1：定稿結算完成後按普通 Enter（isComposing=false）必須送出 \r
  await page.keyboard.press("Enter");
  await check("\r", "A1 反例 1：結算後按普通 Enter");

  // A1 反例 2：compositionend 後同 tick 立刻按普通 Enter 與普通字元鍵
  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "", bubbles: true }));
    ta.dispatchEvent(new CompositionEvent("compositionupdate", { data: "你好午安", bubbles: true }));
    ta.value += "你好午安";
    ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好午安", bubbles: true }));
    ta.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Enter", code: "Enter", keyCode: 13, isComposing: false, bubbles: true, cancelable: true,
    }));
  });
  await check("你好午安\r", "A1 反例 2a：compositionend 同 tick 搶按 Enter");

  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "", bubbles: true }));
    ta.dispatchEvent(new CompositionEvent("compositionupdate", { data: "你好午安", bubbles: true }));
    ta.value += "你好午安";
    ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好午安", bubbles: true }));
    ta.dispatchEvent(new KeyboardEvent("keydown", {
      key: "a", code: "KeyA", keyCode: 65, isComposing: false, bubbles: true, cancelable: true,
    }));
  });
  await check("你好午安a", "A1 反例 2b：compositionend 同 tick 搶按普通字元鍵");

  // A2 情境 1：keyup 後 input(insertText) 先於 compositionend 到達，只送一次
  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "", bubbles: true }));
    ta.dispatchEvent(new KeyboardEvent("keyup", { key: "Process", keyCode: 229, bubbles: true }));
    ta.value += "你好午安";
    ta.dispatchEvent(new InputEvent("input", { inputType: "insertText", data: "你好午安", bubbles: true }));
    ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好午安", bubbles: true }));
  });
  await check("你好午安", "A2 情境 1：input(insertText) 先於 compositionend");

  // A2 情境 2：keyup 後 compositionend 先於 input(insertText) 到達，只送一次
  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "", bubbles: true }));
    ta.dispatchEvent(new KeyboardEvent("keyup", { key: "Process", keyCode: 229, bubbles: true }));
    ta.value += "你好午安";
    ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好午安", bubbles: true }));
    ta.dispatchEvent(new InputEvent("input", { inputType: "insertText", data: "你好午安", bubbles: true }));
  });
  await check("你好午安", "A2 情境 2：compositionend 先於 input(insertText)");

  // A2 反例 1：兩輪獨立組字刻意連打兩次「你好午安」必須送出兩次
  await compose("ㄋ");
  await compose("你好午安");
  await commit("你好午安");
  await page.waitForTimeout(40);
  await compose("ㄋ");
  await compose("你好午安");
  await commit("你好午安");
  await check("你好午安你好午安", "A2 反例 1：兩輪獨立組字刻意連打");

  // A2 反例 2：非組字狀態下直接觸發 input(insertText)（如語音聽寫／Emoji）不可誤吞
  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new KeyboardEvent("keyup", { key: "Unidentified", keyCode: 0, bubbles: true }));
    ta.value += "語音";
    ta.dispatchEvent(new InputEvent("input", { inputType: "insertText", data: "語音", bubbles: true }));
  });
  await check("語音", "A2 反例 2：非組字直接插字");

  // A3 情境 1 & 2：隱藏輸入框留有前段文字時，未組字收到 keydown(229, isComposing=true) 不重送舊段落
  await compose("ㄋ");
  await compose("你好午安");
  await commit("你好午安");
  await check("你好午安", "A3 前置：定稿你好午安");

  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Process", keyCode: 229, isComposing: true, bubbles: true, cancelable: true,
    }));
  });
  await check("", "A3 情境 1：未組字 keydown(229, isComposing=true) 無變動");

  await page.evaluate(() => {
    const ta = window.term.textarea;
    ta.setSelectionRange(ta.value.length, ta.value.length);
    ta.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Process", keyCode: 229, isComposing: true, bubbles: true, cancelable: true,
    }));
    ta.value += "喔";
    ta.dispatchEvent(new InputEvent("input", {
      inputType: "insertText", data: "喔", isComposing: true, bubbles: true,
    }));
    ta.dispatchEvent(new KeyboardEvent("keyup", {
      key: "Process", keyCode: 229, isComposing: true, bubbles: true,
    }));
  });
  await check("喔", "A3 情境 2：未組字 keydown(229, isComposing=true) 尾端追加喔");

  assert.deepEqual(errors, []);
  await page.close();
}

(async () => {
  const browser = await chromium.launch();
  try {
    await run(browser);
    for (const key of [
      { key: "ArrowLeft", keyCode: 37, expected: "\x1b[D" },
      { key: "ArrowRight", keyCode: 39, expected: "\x1b[C" },
      { key: "Enter", keyCode: 13, expected: "\r" },
      { key: "Backspace", keyCode: 8, expected: "\x7f" },
      { key: "Escape", keyCode: 27, expected: "\x1b" },
    ]) {
      await run(browser, key);
    }
    await runImeDuplicateCases(browser);
    console.log("終端機輸入回歸通過");
  } finally {
    await browser.close();
  }
})();
