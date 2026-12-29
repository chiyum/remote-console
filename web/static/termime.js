// ttyd 1.7.7 內建的 xterm 在未組字的 229 鍵遇到等長改選時，會把 textarea 全文送到終端機。
// 在公開鍵盤掛點接手這條路徑，讓 xterm 繼續處理組字、快捷鍵與貼上。
"use strict";
(() => {
  const MAX_TAIL = 16;
  const segmenter = typeof Intl.Segmenter === "function" && new Intl.Segmenter(undefined, { granularity: "grapheme" });
  function split(value) {
    if (!segmenter) return Array.from(value);
    return Array.from(segmenter.segment(value), (part) => part.segment);
  }

  function install(term) {
    const ta = term.textarea;
    let composing = false;
    let ending;
    let draining = false;
    let pending = null;
    let timer;
    let knownTail = 0;

    // 隱藏輸入框不是終端機的編輯區。只保留可緊接改選的短尾，避開組字與選取期間。
    function trim() {
      if (composing || ending || pending || ta.selectionStart !== ta.value.length || ta.value.length <= MAX_TAIL) return;
      const tail = split(ta.value).slice(-MAX_TAIL).join("");
      if (tail.length < ta.value.length) ta.value = tail;
    }

    function flush() {
      if (pending === null) return;
      clearTimeout(timer);
      const { before, fromTail } = pending;
      pending = null;
      const after = ta.value;
      if (before === after) return;

      const oldChars = split(before);
      const newChars = split(after);
      let start = 0;
      while (start < oldChars.length && oldChars[start] === newChars[start]) start++;
      let oldEnd = oldChars.length;
      let newEnd = newChars.length;
      // 「號」改「電話號」也包含原字，只有中段改選才應該排除相同後綴。
      const canEdit = fromTail && ta.selectionStart === after.length && oldEnd - start <= knownTail;
      while (!canEdit && oldEnd > start && newEnd > start && oldChars[oldEnd - 1] === newChars[newEnd - 1]) {
        oldEnd--;
        newEnd--;
      }

      // 游標移過、改到中間或超過本輪已送的尾字時，只取新增片段，避免倒刪其他指令。
      const removed = oldEnd - start;
      const added = newChars.slice(start, newEnd).join("");
      const nextTail = canEdit ? Math.min(MAX_TAIL, knownTail - removed + (newEnd - start)) : 0;
      if (canEdit && removed) term.input("\x7f".repeat(removed));
      if (added) term.input(added);
      knownTail = nextTail;
      trim();
    }

    // xterm 在 compositionend 的下一輪才讀取最終值。確認實際送出的尾字後才能清暫存。
    let compositionStart = 0;
    ta.addEventListener("compositionstart", () => {
      flush();
      clearTimeout(ending);
      ending = undefined;
      composing = true;
      compositionStart = ta.value.length;
    }, true);
    ta.addEventListener("compositionend", () => {
      composing = false;
      clearTimeout(ending);
      ending = setTimeout(() => {
        ending = undefined;
        trim();
      }, 0);
    });
    term.onData((data) => {
      if (ending && !composing && ta.value.slice(compositionStart) === data) {
        knownTail = Math.min(MAX_TAIL, knownTail + split(data).length);
        clearTimeout(ending);
        ending = undefined;
        queueMicrotask(trim);
      } else {
        knownTail = 0;
      }
    });

    // 普通鍵搶在 xterm 的定時器前，會讓它用上一輪的組字終點立刻結算。
    // 只送已結束組字的新增段，同步清空已處理值，避免 xterm 再從過期位置送一次。
    function finishComposition() {
      if (ending === undefined) return;
      clearTimeout(ending);
      ending = undefined;
      const text = ta.value.slice(compositionStart);
      ta.value = "";
      if (text) term.input(text);
    }

    term.attachCustomKeyEventHandler((event) => {
      // 組字中瀏覽器可能送出非 229 的確認鍵（如空白鍵、Enter，且帶 isComposing=true）。
      // 攔截 keydown／keypress，避免 xterm 提早 _finalizeComposition(false) 或誤送確認鍵，統一等 compositionend 結算。
      if (event.type !== "keyup" && event.isComposing && event.keyCode !== 229) return false;
      if (event.type !== "keydown" || composing) return true;
      if (event.keyCode !== 229) {
        flush();
        // xterm 讓 Shift、Ctrl、Alt 單鍵通過，這些鍵無需提早結束組字。
        if (![16, 17, 18].includes(event.keyCode)) finishComposition();
        knownTail = 0;
        return true;
      }
      // xterm 尚在結算選字時會自行併送，這時不可再建第二個傳送來源。
      if (ending) return true;
      if (pending === null) {
        pending = { before: ta.value, fromTail: ta.selectionEnd === ta.value.length };
        timer = setTimeout(flush, 0);
      }
      return false;
    });
    // 攔截與組字或 229 差異結算重疊的 input，避免 xterm 的 _inputEvent(insertText) 搶送造成重複。
    term.element.addEventListener("input", (event) => {
      if (event.target !== ta) return;
      if ((composing || ending !== undefined) && event.inputType === "insertText") {
        event.stopPropagation();
        return;
      }
      if (pending === null) return;
      if (event.isComposing && event.inputType !== "insertText") return;
      event.stopPropagation();
      if (draining) {
        flush();
        ta.value = "";
      }
    }, true);
    function reset() {
      flush();
      // 貼上、失焦會清輸入框，卻不會像普通鍵一樣取消 xterm 的回呼。
      // 若立刻再打字，同步取出這次新增，讓舊回呼只能讀到空值。
      if (ending !== undefined) {
        finishComposition();
        draining = true;
        setTimeout(() => { draining = false; }, 0);
      }
      knownTail = 0;
    }
    ta.addEventListener("blur", reset, true);
    term.element.addEventListener("paste", reset, true);
  }

  // ttyd 在連上 WebSocket 才會聚焦 textarea，defer 執行時終端機可能還沒建立。
  function attach() {
    const term = window.term;
    if (!term?.textarea || !term.element || !term.attachCustomKeyEventHandler || !term.input) return;
    install(term);
    document.removeEventListener("focus", attach, true);
  }
  document.addEventListener("focus", attach, true);
  attach();
})();
