// dev-console 總覽頁：用 SSE 接收完整快照，依穩定 ID 就地更新（ADR 0010）。所有文字一律走 textContent，避免 transcript 內容造成 XSS。
// 為什麼不整包重畫：手機上每次快照（SSE＋每 15 秒）都重建節點會讓捲動位置跳動、展開中的詳情被收起、
// 正在點的列被換掉；改成同一個 session 永遠是同一個 DOM 節點，只改有變化的文字與屬性。
"use strict";

const $ = (sel) => document.querySelector(sel);

const LIGHT_TEXT = {
  waiting_permission: "等你允許",
  question: "問你問題",
  working: "工作中",
  done: "做完",
  idle: "等你輸入",
  ended: "已結束",
  reviewing: "審查中",
  authenticating: "登入中",
  initializing: "啟動中",
  error: "錯誤",
  cancelled: "已取消",
};
// 「未知」與「唯讀」不是 hook 回報的狀態，是前端依卡片種類推得的徽章，不放進 LIGHT_TEXT（那是 hook 狀態的對照表）。
const DERIVED_TEXT = { unknown: "未知", readonly: "唯讀" };
const STATUS_TEXT = { awaiting_user: "等你決定", running: "進行中", reported: "已回報", awaiting_next_batch: "等下一批", done: "完成" };
const TOOL_TEXT = { claude: "Claude", codex: "Codex", agy: "Gemini", local: "本地模型" };
const ALERT_STATES = new Set(["waiting_permission", "question"]);

/** 建立元素的小工具：el("div", {class: "x"}, child...)；字串子節點一律當純文字。 */
function el(tag, attrs, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") n.className = v;
    else n.setAttribute(k, v);
  }
  for (const c of children.flat()) {
    if (c === null || c === undefined || c === false) continue;
    n.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return n;
}

// 就地更新的小工具：值沒變就不碰 DOM，避免無謂的重排與讀屏重念。
const setText = (node, text) => {
  if (node.textContent !== text) node.textContent = text;
};
const setHidden = (node, hidden) => {
  if (node.hidden !== hidden) node.hidden = hidden;
};
const setAttr = (node, name, value) => {
  if (value === null || value === undefined) {
    if (node.hasAttribute(name)) node.removeAttribute(name);
  } else if (node.getAttribute(name) !== value) node.setAttribute(name, value);
};

function ago(ts) {
  if (!ts || ts.startsWith("0001")) return "—";
  const s = Math.max(0, Math.round((Date.now() - new Date(ts).getTime()) / 1000));
  if (s < 60) return `${s} 秒前`;
  if (s < 3600) return `${Math.floor(s / 60)} 分前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小時前`;
  return `${Math.floor(s / 86400)} 天前`;
}

const fmtTime = (ts) => (ts && !ts.startsWith("0001") ? new Date(ts).toLocaleString("zh-TW", { hour12: false }) : "—");

const SHORT_FMT = new Intl.DateTimeFormat("zh-TW", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
/** 短名用的時間「11/27 21:05」；非今年加年份。取不到時間回空字串。 */
function fmtShort(ts) {
  if (!ts || ts.startsWith("0001")) return "";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "";
  const p = Object.fromEntries(SHORT_FMT.formatToParts(d).map((x) => [x.type, x.value]));
  const md = `${p.month}/${p.day} ${p.hour}:${p.minute}`;
  return Number(p.year) === new Date().getFullYear() ? md : `${p.year}/${md}`;
}

/** 不在 tmux 的 session 怎麼接手：只能在原終端機結束後以 resume 重開（重開時 aiuse 會自動進 tmux）。
 *  指令本身由後端 resumeCommand 組（封存紀錄的接手指令同一份），前端只負責包說明文字。 */
function resumeHint(c) {
  const p = c.process;
  if (!c.resumeCommand) return `接手：在原終端機（${p.tty}）結束後，以 aiuse resume 重開，重開就會進 tmux，之後可從網頁操作。`;
  const pick = p.tool === "codex" ? " 選回這段對話" : "";
  return `接手：在原終端機（${p.tty}）結束後，執行 ${c.resumeCommand}${pick}，重開就會進 tmux，之後可從網頁操作。`;
}

/** 寫入 API 共用：JSON＋X-Dev-Console（伺服器另檢查 Origin），錯誤訊息取後端回的 error。 */
async function postJSON(url, body) {
  const res = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Dev-Console": "1" },
    body: JSON.stringify(body),
  });
  const data = res.status === 204 ? {} : await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data;
}

const NICKNAME_MAX = 40; // 與後端 sessionmeta.MaxNicknameRunes 一致

/** 改暱稱：用 prompt（文字與規則沿用既有版本，A11）。空白＝清空。 */
async function editNickname(c) {
  const input = window.prompt(`「${c.name}」的暱稱（留空＝清除，最多 ${NICKNAME_MAX} 字）`, c.nickname || "");
  if (input === null) return;
  const nick = input.trim();
  if ([...nick].length > NICKNAME_MAX) {
    window.alert(`暱稱最多 ${NICKNAME_MAX} 個字，未儲存`);
    return;
  }
  try {
    await postJSON("/api/sessions/nickname", { id: c.id, nickname: nick });
  } catch (err) {
    window.alert(`暱稱未儲存：${err.message}`);
  }
}

/** 封存前的確認文字依卡片種類而不同：唯讀卡片只隱藏；aiuse session 可用接手指令找回；普通 shell 找不回。 */
function archiveConfirmText(c) {
  const title = c.nickname || c.name;
  if (c.process) return `封存「${title}」？\n\n只隱藏、不結束程序：卡片從總覽頁消失，程序仍在原終端機執行。`;
  if (c.resumeCommand) return `封存「${title}」？\n\n會結束這個 tmux session。之後可用已封存區的接手指令找回：\n${c.resumeCommand}`;
  return `封存「${title}」？\n\n會結束這個 tmux session。這個 session 無法找回（不是 aiuse 開的 Claude／Codex）。`;
}

async function archiveCard(c) {
  if (!window.confirm(archiveConfirmText(c))) return;
  try {
    await postJSON("/api/sessions/archive", { id: c.id });
  } catch (err) {
    window.alert(`封存失敗：${err.message}`);
  }
}

const fmtNum = (n) => (n >= 1e6 ? `${(n / 1e6).toFixed(2)}M` : n >= 1e3 ? `${(n / 1e3).toFixed(1)}k` : String(n || 0));

/** 複製到剪貼簿：http://dev-console.localhost 與 https tailnet 都是安全來源，可用 Clipboard API；失敗再退回選取複製。 */
async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const ta = el("textarea", { readonly: "", class: "copy-buffer" });
    ta.value = text;
    document.body.append(ta);
    ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  }
}

// ---- 分頁（網址 hash 決定，重新整理留在原分頁；replaceState 不堆歷史紀錄）----
const TABS = ["sessions", "tasks", "system"];
let tab = "sessions";
const tabFromHash = () => {
  const h = location.hash.slice(1);
  return TABS.includes(h) ? h : "sessions";
};
function setTab(name) {
  tab = name;
  for (const t of TABS) {
    const on = t === name;
    const btn = $(`#tabbtn-${t}`);
    setAttr(btn, "aria-selected", String(on));
    btn.tabIndex = on ? 0 : -1;
    setHidden($(`#tab-${t}`), !on);
  }
  if (location.hash !== `#${name}`) history.replaceState(null, "", `#${name}`);
  updateTabBadges();
}
for (const t of TABS) $(`#tabbtn-${t}`).addEventListener("click", () => setTab(t));
// 方向鍵在分頁間移動（tablist 的標準鍵盤操作）。
$("#tabs").addEventListener("keydown", (e) => {
  if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
  const i = TABS.indexOf(tab);
  const next = TABS[(i + (e.key === "ArrowRight" ? 1 : TABS.length - 1)) % TABS.length];
  setTab(next);
  $(`#tabbtn-${next}`).focus();
  e.preventDefault();
});
addEventListener("hashchange", () => setTab(tabFromHash()));

// ---- Session 清單 ----
const wrap = $("#slist-wrap");
const slAlert = $("#sl-alert");
const slRest = $("#sl-rest");
const stool = $("#stool");
const rows = new Map(); // 卡片 id（$N／proc:<pid>）→ 列的節點與參照
const openIds = new Set(); // 詳情展開中的列；快照更新不重置
let lastVMs = [];
let firstSessionRender = true;
let query = "";
let needMe = false;

/** 列的狀態：hook 回報的 state；沒有 status 時，唯讀卡是「唯讀」、Claude／Codex 是「未知」（不能歸到閒置，A3），一般 shell 不顯示徽章。 */
function rowState(c) {
  if (c.status?.state) return c.status.state;
  if (c.process) return "readonly";
  if (TOOL_TEXT[c.tool]) return "unknown";
  return "";
}

/** 主標題（沒暱稱時的短名不含工具名：行二固定顯示工具，重複會擠掉摘要）。 */
function baseTitle(c) {
  if (c.nickname) return { text: c.nickname, short: false };
  const who = c.profile || TOOL_TEXT[c.tool] || c.tool;
  if (c.process) return { text: `${who} · ${c.process.tty}`, short: true };
  if (c.tool) {
    const t = fmtShort(c.created);
    return t ? { text: `${who} · ${t}`, short: true } : { text: c.name, short: false };
  }
  return { text: c.name, short: false };
}

/** 摘要（A8）：先用目前狀態訊息，沒有才用最後回覆的第一段（空行分段）非空文字，段內換行壓成空白；唯讀卡兩者都沒有時顯示目錄。 */
function summaryOf(c) {
  const msg = (c.status?.message || "").trim();
  if (msg) return { text: msg, from: "status" };
  const para = (c.transcript?.lastText || "")
    .split(/\n\s*\n/)
    .map((p) => p.replace(/\s+/g, " ").trim())
    .find(Boolean);
  if (para) return { text: para, from: "reply" };
  if (c.process?.cwd) return { text: c.process.cwd, from: "cwd" };
  return { text: "", from: "" };
}

function buildVMs(list) {
  const vms = list.map((c) => {
    const state = rowState(c);
    const t = baseTitle(c);
    const sum = summaryOf(c);
    const hay = [c.nickname, c.name, c.profile, c.activePane?.path, c.process?.cwd, t.text].filter(Boolean).join("\n").toLowerCase();
    return { c, id: c.id, state, group: ALERT_STATES.has(state) ? "alert" : "rest", title: t.text, short: t.short, sum, hay };
  });
  // 同一快照裡短名撞名：兩列都補完整名稱最後 4 碼，才分得出誰是誰。
  const count = new Map();
  for (const v of vms) if (v.short) count.set(v.title, (count.get(v.title) || 0) + 1);
  for (const v of vms) if (v.short && count.get(v.title) > 1) v.title = `${v.title} · ${v.c.name.slice(-4)}`;
  return vms;
}

// 排序鍵刻意不用 activity：工作中的 session 每秒都在變，用它排序列會一直換位（設計規格「排序與穩定規則」）。
const tsOf = (ts) => (ts ? new Date(ts).getTime() || 0 : 0);
function compareVM(a, b) {
  if (a.group !== b.group) return a.group === "alert" ? -1 : 1;
  if (a.group === "alert") return tsOf(a.c.status?.updatedAt) - tsOf(b.c.status?.updatedAt) || a.c.name.localeCompare(b.c.name);
  return tsOf(b.c.created) - tsOf(a.c.created) || a.c.name.localeCompare(b.c.name);
}

const detailIdOf = (id) => `d-${id.replace(/[^A-Za-z0-9_-]/g, "_")}`;

function chevron() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "16");
  svg.setAttribute("height", "16");
  svg.setAttribute("aria-hidden", "true");
  const p = document.createElementNS(ns, "path");
  p.setAttribute("d", "M4 6l4 4 4-4");
  p.setAttribute("fill", "none");
  p.setAttribute("stroke", "currentColor");
  p.setAttribute("stroke-width", "1.75");
  p.setAttribute("stroke-linecap", "round");
  p.setAttribute("stroke-linejoin", "round");
  svg.append(p);
  return svg;
}

/** 詳情裡的一組 dt／dd；值為空時兩者一起隱藏。 */
function dlPair(dl, label, mono) {
  const dt = el("dt", null, label);
  const dd = el("dd", { class: mono ? "mono" : null });
  dl.append(dt, dd);
  return (text) => {
    setHidden(dt, !text);
    setHidden(dd, !text);
    setText(dd, text || "");
  };
}

function createRow(id) {
  const r = { id };
  r.li = el("li", { class: "srow", "data-id": id });
  r.light = el("span", { class: "light" });
  r.title = el("span", { class: "srow-title", "data-role": "title" });
  r.time = el("time", { class: "srow-time" });
  r.l1 = el("span", { class: "srow-l1" }, r.light, r.title, r.time);
  r.ro = el("span", { class: "srow-ro" }, "唯讀");
  r.tool = el("span", { class: "srow-tool" });
  r.prof = el("span", { class: "srow-prof" });
  r.sum = el("span", { class: "srow-sum", "data-role": "summary" });
  r.l2 = el("span", { class: "srow-l2" }, r.ro, r.tool, r.prof, r.sum);
  r.mainKind = "";
  r.more = el("button", { type: "button", class: "srow-more", "aria-expanded": "false", "aria-controls": detailIdOf(id) }, chevron());
  r.more.addEventListener("click", () => toggleDetail(r));
  r.bar = el("div", { class: "srow-bar" }, r.more);

  const dl = el("dl", { class: "sdl" });
  r.setName = dlPair(dl, "名稱", true);
  r.setCmd = dlPair(dl, "指令", true);
  r.setConn = dlPair(dl, "連線", false);
  r.setTokens = dlPair(dl, "token", false);
  r.reply = el("div", { class: "reply", "data-role": "last-reply" });
  r.note = el("p", { class: "small readonly-note", "data-role": "readonly" });
  r.hint = el("p", { class: "small muted", "data-role": "resume-hint" });
  // 動作按鈕讀 r.data（最新快照），不綁建立當下的卡片資料。
  const nick = el("button", { type: "button", "data-role": "edit-nickname" }, "改暱稱");
  nick.addEventListener("click", () => editNickname(r.data));
  r.copy = el("button", { type: "button", "data-role": "copy-resume" }, "複製接手指令");
  r.copy.addEventListener("click", async () => {
    const ok = await copyText(r.data.resumeCommand || "");
    r.copy.textContent = ok ? "已複製" : "複製失敗";
    clearTimeout(r.copyTimer);
    r.copyTimer = setTimeout(() => (r.copy.textContent = "複製接手指令"), 2000);
  });
  const arch = el("button", { type: "button", class: "sacts-archive", "data-role": "archive" }, "封存");
  arch.addEventListener("click", () => archiveCard(r.data));
  r.detail = el(
    "div",
    { class: "srow-detail", id: detailIdOf(id) },
    el("div", { class: "srow-detail-in" }, dl, r.reply, r.note, r.hint, el("div", { class: "sacts" }, nick, r.copy, arch)),
  );
  r.li.append(r.bar, r.detail);
  r.li.addEventListener("animationend", (e) => {
    if (e.animationName === "just-alert") r.li.classList.remove("just-alert");
  });
  return r;
}

/** 列本身：可開終端機時是連結（整列可點），唯讀卡或名稱不合法時是不可點的 div（絕不給可能接到別的 session 的連結）。 */
function setMain(r, kind, href) {
  if (r.mainKind !== kind) {
    const main = kind === "a" ? el("a", { class: "srow-main" }) : el("div", { class: "srow-main", "aria-disabled": "true" });
    main.append(r.l1, r.l2);
    if (r.main) r.main.replaceWith(main);
    else r.bar.prepend(main);
    r.main = main;
    r.mainKind = kind;
  }
  if (kind === "a") setAttr(r.main, "href", href);
}

function updateRow(r, vm) {
  const c = vm.c;
  r.data = c;
  r.vm = vm;
  setAttr(r.li, "data-state", vm.state || "none");
  setAttr(r.li, "data-group", vm.group);
  setMain(r, c.termUrl && !c.process ? "a" : "div", c.termUrl);

  // 唯讀卡有 status 時顯示 status 徽章，另在行二前面標「唯讀」。
  const lightText = LIGHT_TEXT[vm.state] || DERIVED_TEXT[vm.state] || vm.state;
  setHidden(r.light, !vm.state);
  setAttr(r.light, "class", `light light-${vm.state}`);
  setText(r.light, lightText || "");
  setText(r.title, vm.title);
  setAttr(r.time, "datetime", c.activity || null);
  setText(r.time, ago(c.activity));
  setHidden(r.ro, !(c.process && c.status));
  setHidden(r.tool, !c.tool);
  setText(r.tool, TOOL_TEXT[c.tool] || c.tool || "");
  setHidden(r.prof, !c.profile);
  setText(r.prof, c.profile || "");
  setHidden(r.sum, !vm.sum.text);
  setText(r.sum, vm.sum.text);
  r.sum.classList.toggle("mono-inline", vm.sum.from === "cwd");
  setAttr(r.more, "aria-label", `詳情：${vm.title}`);

  // 詳情：完整名稱、指令與路徑、連線、token（A2：這些都不出現在收合列上）。
  r.setName(c.name);
  const p = c.process;
  r.setCmd(p ? `PID ${p.pid} · ${p.tty}${p.cwd ? ` · ${p.cwd}` : ""}` : c.activePane ? `${c.activePane.command} @ ${c.activePane.path}` : "");
  r.setConn(p ? `啟動 ${fmtTime(p.started)}` : c.attached ? `${c.attached} 個畫面連線中` : "未 attach");
  const t = c.transcript;
  r.setTokens(t ? `輸入 ${fmtNum(t.input)}・輸出 ${fmtNum(t.output)}・快取寫 ${fmtNum(t.cacheCreation)}・快取讀 ${fmtNum(t.cacheRead)}・上下文 ${fmtNum(t.context)}` : "");
  // 摘要已是最後回覆時不重複；摘要是狀態訊息時才另外顯示最後回覆全文。
  const showReply = vm.sum.from === "status" && !!t?.lastText;
  setHidden(r.reply, !showReply);
  setText(r.reply, showReply ? t.lastText : "");
  const note = p ? "不在 tmux（只能看，不能從網頁操作）" : !c.termUrl ? (c.tool === "agy" ? "請在主機切回 Gemini 的原始窗格" : "名稱含特殊字元，無法從網頁開啟") : "";
  setHidden(r.note, !note);
  setText(r.note, note);
  setHidden(r.hint, !p);
  setText(r.hint, p ? resumeHint(c) : "");
  setHidden(r.copy, !c.resumeCommand);
}

function setOpen(r, open) {
  r.li.classList.toggle("is-open", open);
  setAttr(r.detail, "data-open", open ? "" : null);
  setAttr(r.more, "aria-expanded", String(open));
}

function toggleDetail(r) {
  const open = !openIds.has(r.id);
  if (open) openIds.add(r.id);
  else openIds.delete(r.id);
  setOpen(r, open);
  if (!open) bumpLock();
}

// ---- 互動鎖：使用者正在操作清單時不移動既有列，避免點到別的列（只就地更新內容；新列照插入）----
let pointerDown = false;
let lockedUntil = 0;
let reorderPending = false;
let reorderTimer = 0;
const isLocked = () => pointerDown || Date.now() < lockedUntil || openIds.size > 0 || wrap.contains(document.activeElement);
function bumpLock() {
  lockedUntil = Date.now() + 1500;
  clearTimeout(reorderTimer);
  reorderTimer = setTimeout(tryReorder, 1600);
}
wrap.addEventListener("pointerdown", () => {
  pointerDown = true;
});
addEventListener("pointerup", () => {
  if (!pointerDown) return;
  pointerDown = false;
  bumpLock();
});
addEventListener("pointercancel", () => {
  if (!pointerDown) return;
  pointerDown = false;
  bumpLock();
});
wrap.addEventListener("focusout", bumpLock);

/** 位移補償用的錨點：工具列下緣以下第一個看得到的列與它的位置。iOS Safari 不支援 overflow-anchor，只能自己補。 */
function captureAnchor() {
  if (scrollY <= 0 || tab !== "sessions") return null;
  const line = stool.getBoundingClientRect().bottom;
  for (const ul of [slAlert, slRest]) {
    for (const li of ul.children) {
      if (li.hidden) continue;
      const rect = li.getBoundingClientRect();
      if (rect.height && rect.bottom > line) return { li, top: rect.top };
    }
  }
  return null;
}
function restoreAnchor(a) {
  if (!a || !a.li.isConnected || a.li.hidden) return;
  const d = a.li.getBoundingClientRect().top - a.top;
  if (Math.abs(d) >= 1) scrollBy(0, d);
}

function flashAlert(r) {
  r.li.classList.remove("just-alert");
  void r.li.offsetWidth; // 重新觸發動畫
  r.li.classList.add("just-alert");
}

/** 依排序把列放進正確的組；locked 時只插入新列，既有列留在原位，等鎖解除再一次移動。回傳是否有插入或移動。 */
function placeRows(vms, locked) {
  let changed = false;
  const lists = { alert: slAlert, rest: slRest };
  if (locked) {
    for (const vm of vms) {
      const r = rows.get(vm.id);
      if (r.li.parentNode) continue;
      const ul = lists[vm.group];
      let ref = null;
      for (const li of ul.children) {
        const other = rows.get(li.dataset.id);
        if (other && compareVM(vm, other.vm) < 0) {
          ref = li;
          break;
        }
      }
      ul.insertBefore(r.li, ref);
      changed = true;
      if (vm.group === "alert" && !firstSessionRender) flashAlert(r);
    }
    reorderPending = true;
    return changed;
  }
  for (const g of ["alert", "rest"]) {
    const ul = lists[g];
    let ref = ul.firstElementChild;
    for (const vm of vms) {
      if (vm.group !== g) continue;
      const r = rows.get(vm.id);
      if (r.li === ref) {
        ref = ref.nextElementSibling;
        continue;
      }
      const from = r.li.parentNode;
      ul.insertBefore(r.li, ref);
      changed = true;
      if (g === "alert" && from !== slAlert && !firstSessionRender) flashAlert(r);
    }
  }
  reorderPending = false;
  return changed;
}

function tryReorder() {
  if (!reorderPending || isLocked()) return;
  const anchor = captureAnchor();
  if (placeRows(lastVMs, false)) {
    applyFilter();
    restoreAnchor(anchor);
  }
}

let emptyKey = "";
function showEmpty(key, text, btnText, onClick, primary) {
  const box = $("#sempty");
  if (!key) {
    setHidden(box, true);
    emptyKey = "";
    return;
  }
  setHidden(box, false);
  if (emptyKey === key) return;
  emptyKey = key;
  const btn = el("button", { type: "button", class: primary ? "primary" : null }, btnText);
  btn.addEventListener("click", onClick);
  box.replaceChildren(el("div", null, text), btn);
}

/** 篩選（搜尋＋需要我）只切 hidden，不移除節點；也負責分組小標、空狀態與「需要我」計數。 */
function applyFilter() {
  const q = query.trim().toLowerCase();
  const visible = { alert: 0, rest: 0 };
  for (const ul of [slAlert, slRest]) {
    let first = true;
    for (const li of ul.children) {
      const r = rows.get(li.dataset.id);
      if (!r) continue;
      let show = !q || r.vm.hay.includes(q);
      if (needMe) show = show && (r.vm.group === "alert" || r.vm.state === "unknown");
      setHidden(li, !show);
      li.classList.toggle("first-vis", show && first);
      if (show) {
        first = false;
        visible[ul === slAlert ? "alert" : "rest"]++;
      }
    }
  }
  setHidden(slAlert, visible.alert === 0);
  setHidden(slRest, visible.rest === 0);
  setHidden($("#sg-alert"), !needMe || visible.alert === 0);
  setHidden($("#sg-unknown"), !needMe || visible.rest === 0);
  setText($("#sg-alert-n"), String(visible.alert));
  setText($("#sg-unknown-n"), String(visible.rest));
  wrap.classList.toggle("joined", !needMe && visible.alert > 0 && visible.rest > 0);

  if (firstSessionRender) return showEmpty("");
  const total = visible.alert + visible.rest;
  if (rows.size === 0) showEmpty("none", "目前沒有 session", "＋ 新開 session", () => setLaunchOpen(true), true);
  else if (total > 0) showEmpty("");
  else if (q && needMe) showEmpty("both", "找不到符合的 session", "清除篩選", () => clearFilters(true, true));
  else if (q) {
    const shown = [...query.trim()].length > 20 ? `${[...query.trim()].slice(0, 20).join("")}…` : query.trim();
    showEmpty(`q:${shown}`, `找不到「${shown}」`, "清除搜尋", () => clearFilters(true, false));
  } else showEmpty("needme", "沒有在等你的 session", "顯示全部", () => clearFilters(false, true));
}

function clearFilters(clearQuery, clearNeedMe) {
  if (clearQuery) {
    $("#q").value = "";
    query = "";
    setHidden($("#q-clear"), true);
  }
  if (clearNeedMe) {
    needMe = false;
    setAttr($("#need-me"), "aria-pressed", "false");
  }
  applyFilter();
}

let alertCount = 0;
function updateNeedMe(vms) {
  const n = vms.filter((v) => v.group === "alert").length;
  const m = vms.filter((v) => v.state === "unknown").length;
  alertCount = n;
  const btn = $("#need-me");
  setText(btn.querySelector(".nm-n"), `${n} 等你`);
  setText(btn.querySelector(".nm-m"), `${m} 未知`);
  btn.classList.toggle("has-n", n > 0);
  setAttr(btn, "aria-label", `只看需要我的（${n} 個等你、${m} 個未知）`);
}

function renderSessions(list) {
  const vms = buildVMs(list).sort(compareVM);
  const anchor = firstSessionRender ? null : captureAnchor();
  if (firstSessionRender) slRest.replaceChildren(); // 拿掉載入骨架
  let structural = false;
  const seen = new Set();
  for (const vm of vms) {
    let r = rows.get(vm.id);
    if (!r) {
      r = createRow(vm.id);
      rows.set(vm.id, r);
      if (openIds.has(vm.id)) setOpen(r, true);
    }
    updateRow(r, vm);
    seen.add(vm.id);
  }
  for (const [id, r] of rows) {
    if (seen.has(id)) continue;
    r.li.remove();
    rows.delete(id);
    openIds.delete(id);
    structural = true;
  }
  lastVMs = vms;
  if (placeRows(vms, !firstSessionRender && isLocked())) structural = true;
  updateNeedMe(vms);
  firstSessionRender = false;
  applyFilter();
  if (structural) restoreAnchor(anchor);
}

function skeleton() {
  const rowsSk = [0, 1, 2].map(() => el("li", { class: "srow srow-skel", "aria-hidden": "true" }, el("span", { class: "sk sk-1" }), el("span", { class: "sk sk-2" })));
  slRest.replaceChildren(...rowsSk);
}

// 搜尋與「需要我」
// 手機窄寬放不下完整提示（會被截到看不見「路徑」）：窄寬改用短文案，兩者都點出可以搜路徑。
{
  const q = $("#q");
  const full = q.placeholder;
  const narrow = matchMedia("(max-width: 480px)");
  const applyPh = () => (q.placeholder = narrow.matches ? q.dataset.phShort : full);
  applyPh();
  narrow.addEventListener("change", applyPh);
}
$("#q").addEventListener("input", (e) => {
  query = e.target.value;
  setHidden($("#q-clear"), !query);
  applyFilter();
});
$("#q-clear").addEventListener("click", () => {
  clearFilters(true, false);
  $("#q").focus();
});
$("#need-me").addEventListener("click", () => {
  needMe = !needMe;
  setAttr($("#need-me"), "aria-pressed", String(needMe));
  applyFilter();
});
addEventListener(
  "scroll",
  () => {
    stool.classList.toggle("is-stuck", scrollY > 0);
  },
  { passive: true },
);

// ---- 進終端機前記住位置，回來時還原（A7）----
const HOME_KEY = "dc-home";
const HOME_TTL_MS = 30 * 60 * 1000;
wrap.addEventListener("click", (e) => {
  const a = e.target.closest && e.target.closest("a.srow-main");
  if (!a) return;
  const li = a.closest(".srow");
  try {
    sessionStorage.setItem(HOME_KEY, JSON.stringify({ tab, y: scrollY, id: li.dataset.id, rowTop: li.getBoundingClientRect().top, t: Date.now() }));
  } catch (_) {
    // 隱私模式寫不進去只是回來時不還原位置，不影響開終端機。
  }
});
let pendingHome = null;
try {
  const v = JSON.parse(sessionStorage.getItem(HOME_KEY) || "null");
  if (v && Date.now() - v.t < HOME_TTL_MS && TABS.includes(v.tab)) pendingHome = v;
  else sessionStorage.removeItem(HOME_KEY);
} catch (_) {
  pendingHome = null;
}
if (pendingHome && "scrollRestoration" in history) history.scrollRestoration = "manual";
// 從 bfcache 回來時頁面狀態原封不動，不必（也不該）再套一次。
addEventListener("pageshow", (e) => {
  if (e.persisted) {
    try {
      sessionStorage.removeItem(HOME_KEY);
    } catch (_) {
      // 同上
    }
  }
});
/** 第一份快照畫好後還原一次：該列還在就讓它回到原本相對視窗的位置（中間有列增減也準），否則退回原 scrollY。 */
function restoreHome() {
  const h = pendingHome;
  pendingHome = null;
  try {
    sessionStorage.removeItem(HOME_KEY);
  } catch (_) {
    // 同上
  }
  requestAnimationFrame(() => {
    const r = rows.get(h.id);
    if (r && !r.li.hidden && r.li.isConnected && typeof h.rowTop === "number") {
      scrollTo(0, r.li.getBoundingClientRect().top + scrollY - h.rowTop);
    } else scrollTo(0, h.y || 0);
  });
}

// ---- 任務（依 data-task 就地更新；舊任務摺疊區的開合狀態保留）----
const ACTIVE_STATUS = new Set(["running", "awaiting_user", "awaiting_next_batch"]);
const RECENT_MS = 14 * 86400 * 1000;
const isPrimaryTask = (t) => ACTIVE_STATUS.has(t.status) || Date.now() - new Date(t.updatedAt).getTime() < RECENT_MS;
const taskNodes = new Map();
// 任務檔路徑才是唯一鍵；沒有路徑時退回任務名。
const taskKey = (t) => t.file || t.task;
let awaitingTasks = 0;

function createTask() {
  const n = {};
  n.badge = el("span", { class: "badge" });
  n.name = el("strong");
  n.progress = el("span", { class: "progress", "data-role": "progress" });
  n.time = el("span", { class: "muted small" });
  n.next = el("div", { class: "small" });
  n.node = el("div", { class: "task" }, el("div", { class: "task-head" }, n.badge, n.name, n.progress, n.time), n.next);
  return n;
}

function updateTask(n, t) {
  n.data = t;
  setAttr(n.node, "data-task", t.task);
  n.node.classList.toggle("awaiting", t.status === "awaiting_user");
  setAttr(n.node, "data-status", t.status || "");
  setAttr(n.badge, "class", `badge status-${t.status}`);
  setText(n.badge, STATUS_TEXT[t.status] ? `${STATUS_TEXT[t.status]}（${t.status}）` : t.status || "?");
  setText(n.name, t.tool === "agy" ? `${t.task} · Gemini / ${t.profile}` : t.task);
  setHidden(n.progress, !t.progress);
  setText(n.progress, t.progress ? `驗收 ${t.progress.verified}/${t.progress.items}` : "");
  setText(n.time, ago(t.updatedAt));
  setHidden(n.next, !t.nextAction);
  setText(n.next, t.nextAction || "");
}

function syncTaskList(box, list, emptyText) {
  let empty = box.querySelector(":scope > .empty");
  if (!list.length && emptyText) {
    if (!empty) empty = el("div", { class: "empty" }, emptyText);
    box.prepend(empty);
  } else if (empty) empty.remove();
  let ref = box.firstElementChild === empty ? empty?.nextElementSibling || null : box.firstElementChild;
  for (const t of list) {
    const n = taskNodes.get(taskKey(t));
    if (n.node === ref) {
      ref = ref.nextElementSibling;
      continue;
    }
    box.insertBefore(n.node, ref);
  }
}

function renderTasks(tasks) {
  const seen = new Set();
  for (const t of tasks) {
    const key = taskKey(t);
    let n = taskNodes.get(key);
    if (!n) {
      n = createTask();
      taskNodes.set(key, n);
    }
    updateTask(n, t);
    seen.add(key);
  }
  for (const [k, n] of taskNodes) {
    if (!seen.has(k)) {
      n.node.remove();
      taskNodes.delete(k);
    }
  }
  const primary = tasks.filter(isPrimaryTask);
  const older = tasks.filter((t) => !isPrimaryTask(t));
  syncTaskList($("#tasks"), primary, "沒有進行中或近期的任務");
  syncTaskList($("#tasks-old"), older, "");
  setText($("#tasks-old-summary"), `較舊／已完成（${older.length}）`);
  setHidden($("#tasks-old-wrap"), older.length === 0);
  awaitingTasks = tasks.filter((t) => t.status === "awaiting_user").length;
}

// ---- 系統分頁 ----
let lastArchivedJSON = "";
function renderArchived(list) {
  setText($("#archived-summary"), `已封存（${list.length}）`);
  // 封存清單很少變；內容相同就不重建，避免「已複製」等按鈕狀態被洗掉。
  const json = JSON.stringify(list);
  if (json === lastArchivedJSON) return;
  lastArchivedJSON = json;
  const box = $("#archived");
  if (!list.length) {
    box.replaceChildren(el("div", { class: "empty" }, "沒有已封存的 session"));
    return;
  }
  box.replaceChildren(
    ...list.map((a) => {
      const actions = el("div", { class: "card-actions" });
      if (a.resumeCommand) {
        const copy = el("button", { type: "button", class: "btn", "data-role": "copy-resume" }, "複製");
        copy.addEventListener("click", async () => {
          copy.textContent = (await copyText(a.resumeCommand)) ? "已複製" : "複製失敗";
        });
        actions.append(copy);
      }
      const un = el("button", { type: "button", class: "btn", "data-role": "unarchive" }, "取消封存");
      un.addEventListener("click", async () => {
        try {
          await postJSON("/api/sessions/unarchive", { key: a.key });
        } catch (err) {
          window.alert(`取消封存失敗：${err.message}`);
        }
      });
      actions.append(un);
      return el(
        "div",
        { class: "task archived-item", "data-archived": a.key },
        el(
          "div",
          { class: "task-head" },
          el("strong", { "data-role": "title" }, a.nickname || a.label),
          a.nickname ? el("span", { class: "muted small mono" }, a.label) : null,
        ),
        el(
          "div",
          { class: "meta" },
          a.tool ? el("span", { class: "badge" }, TOOL_TEXT[a.tool] || a.tool) : null,
          a.profile ? el("span", { class: "badge" }, a.profile) : null,
          el("span", null, `封存 ${fmtTime(a.archivedAt)}`),
          a.kind === "proc" ? el("span", { "data-role": "proc-state" }, a.alive ? "只隱藏（程序仍在執行）" : "程序已結束") : null,
        ),
        a.dir ? el("div", { class: "muted small mono", "data-role": "dir" }, a.dir) : null,
        a.resumeCommand ? el("code", { class: "mono resume-cmd", "data-role": "resume-command" }, a.resumeCommand) : el("div", { class: "muted small" }, "這個 session 無法找回"),
        actions,
      );
    }),
  );
}

function renderWatchdog(w) {
  $("#watchdog").replaceChildren(
    el("div", null, `最後一行（${ago(w.lastLineAt)}）：`, w.lastLine || "—"),
    el("div", null, `.last-sweep：${w.lastSweepAt ? new Date(w.lastSweepAt).toLocaleString() : "—"}（${ago(w.lastSweepAt)}）`),
  );
}

let snapErrors = [];
let ttydBad = false;
function updateTabBadges() {
  const sn = $("#tabn-sessions");
  setHidden(sn, tab === "sessions" || alertCount === 0);
  setText(sn, String(alertCount));
  const tn = $("#tabn-tasks");
  setHidden(tn, awaitingTasks === 0);
  setText(tn, String(awaitingTasks));
  const bad = snapErrors.length > 0 || ttydBad;
  setHidden($("#tabn-system"), !bad);
  setAttr($("#tabbtn-system"), "aria-label", bad ? "系統（有異常）" : null);
}

let lastSnap = null;
function render(snap) {
  const firstSnap = !lastSnap;
  lastSnap = snap;
  renderSessions(snap.sessions || []);
  renderTasks(snap.tasks || []);
  renderWatchdog(snap.watchdog || {});
  renderArchived(snap.archived || []);
  snapErrors = snap.errors || [];
  setHidden($("#errors-wrap"), snapErrors.length === 0);
  setText($("#errors"), snapErrors.join("\n"));
  setText($("#generated"), new Date(snap.generatedAt).toLocaleTimeString());
  updateTabBadges();
  if (firstSnap && pendingHome) restoreHome();
}

/** 每 15 秒只重算相對時間文字，不動任何節點結構（A6）。 */
function tick() {
  for (const r of rows.values()) setText(r.time, ago(r.data.activity));
  for (const n of taskNodes.values()) setText(n.time, ago(n.data.updatedAt));
  if (lastSnap) renderWatchdog(lastSnap.watchdog || {});
}

/** 連線狀態：正常時頂列只留一個綠點；重連中／未配對恢復膠囊與原文字。系統分頁同步顯示文字。 */
function setConn(ok, text) {
  const c = $("#conn");
  if (ok) {
    c.className = "conn-dot";
    c.textContent = "";
    c.setAttribute("aria-label", "即時連線");
    c.setAttribute("role", "img");
  } else {
    c.className = "conn conn-wait";
    c.textContent = text;
    c.removeAttribute("aria-label");
    c.removeAttribute("role");
  }
  const s = $("#sys-conn");
  s.className = `conn ${ok ? "conn-ok" : "conn-wait"}`;
  s.textContent = text;
}

// SSE：瀏覽器會自動重連；另設 60 秒看門狗，太久沒收到（含 20 秒保活）就主動重建連線。
let es = null;
let lastBeat = Date.now();
function connect() {
  if (es) es.close();
  es = new EventSource("/api/events");
  es.addEventListener("snapshot", (e) => {
    lastBeat = Date.now();
    setConn(true, "即時");
    try {
      render(JSON.parse(e.data));
    } catch (err) {
      console.error(err);
    }
  });
  es.onopen = () => {
    lastBeat = Date.now();
    setConn(true, "即時");
  };
  // 斷線時清單保留最後資料，不清空（避免誤以為 session 都沒了）。
  es.onerror = () => setConn(false, "重連中…");
}
setInterval(() => {
  if (Date.now() - lastBeat > 60000) connect();
  tick();
}, 15000);

// ---- 終端機服務（ttyd）狀態（ADR 0006）----
// 每 30 秒查一次；頂列只在異常時出現短膠囊（點了到系統分頁），完整原因、fd、pid 在系統分頁。
async function refreshTtyd() {
  const top = $("#ttyd");
  const sys = $("#sys-ttyd");
  const dl = $("#sys-ttyd-dl");
  try {
    const r = await fetch("/api/term/health", { cache: "no-store" });
    if (!r.ok) throw new Error(String(r.status));
    const st = await r.json();
    const fd = st.pid ? `fd ${st.fds}／${st.limit}` : "";
    const full = !st.ok ? `終端機服務異常：${st.reason}${fd ? `（${fd}）` : ""}` : `終端機 OK（${fd}）${st.warning ? `：${st.warning}` : ""}`;
    // warning＝fd 超過自動重啟門檻但仍可用（等沒人連線時自動重啟），標橘不標紅。
    sys.className = !st.ok ? "err" : st.warning ? "warn" : "";
    sys.textContent = full;
    dl.replaceChildren(
      el("dt", null, "pid"),
      el("dd", null, String(st.pid || "—")),
      el("dt", null, "自動重啟門檻"),
      el("dd", null, `fd ${st.threshold}`),
      el("dt", null, "連線數"),
      el("dd", null, String(st.activeConns ?? "—")),
    );
    ttydBad = !st.ok;
    top.hidden = st.ok && !st.warning;
    top.className = `conn ${!st.ok ? "conn-bad" : "conn-wait"}`;
    top.textContent = !st.ok ? "終端機服務異常" : "終端機 fd 偏高";
  } catch (_) {
    ttydBad = false;
    top.hidden = false;
    top.className = "conn conn-wait";
    top.textContent = "終端機狀態未知";
    sys.className = "warn";
    sys.textContent = "終端機狀態未知";
    dl.replaceChildren();
  }
  updateTabBadges();
}
$("#ttyd").addEventListener("click", () => setTab("system"));

// ---- 新開 session ----
// mode：aiuse＝多 profile（顯示 profile 選單）；direct＝這台沒有 aiuse，直接開 claude／codex，不顯示 profile 選單。
let profiles = { mode: "aiuse", claude: [], codex: [], agy: [], agyNeedsLogin: [], local: false };
const form = $("#launch-form");
const isDirect = () => profiles.mode === "direct";
const usesProfile = () => !isDirect() && form.tool.value !== "local";

function fillProfiles() {
  const tool = form.tool.value;
  const sel = $("#profile-select");
  // 不使用 profile 的入口要取消必填，否則空的 select 會擋住送出。
  const needsProfile = usesProfile();
  $("#profile-row").hidden = !needsProfile;
  sel.required = needsProfile;
  const selected = sel.value;
  if (needsProfile) {
    sel.replaceChildren(...(profiles[tool] || []).map((p) => el("option", { value: p }, p)));
  }
  if (Array.from(sel.options).some((p) => p.value === selected)) sel.value = selected;
  updateAgyLogin();
}

function updateAgyLogin() {
  const isAgy = form.tool.value === "agy";
  const profile = form.profile.value;
  const hint = $("#agy-login");
  const message = !isAgy ? "" : !profile
    ? "請在主機用 aiuse agy <profile> init 新增帳號，再執行 login。"
    : profiles.agyNeedsLogin.includes(profile)
      ? `請在主機執行 aiuse agy ${profile} login 完成 Google 登入。`
      : "";
  setText(hint, message);
  setHidden(hint, !message);
}

/** 開關新開表單：展開時切換鈕改成次要樣式（此時表單內的「開始」才是主要動作）。 */
function setLaunchOpen(open) {
  const btn = $("#launch-toggle");
  $("#launch-panel").hidden = !open;
  btn.setAttribute("aria-expanded", String(open));
  btn.classList.toggle("primary", !open);
  btn.setAttribute("aria-label", open ? "取消新開" : "新開 session");
  btn.querySelector(".lt-short").textContent = open ? "×" : "＋";
  btn.querySelector(".lt-long").textContent = open ? "取消" : "＋ 新開 session";
  if (open && tab !== "sessions") setTab("sessions");
}
$("#launch-toggle").addEventListener("click", () => setLaunchOpen($("#launch-panel").hidden));
form.addEventListener("change", (e) => {
  if (e.target.name === "tool") fillProfiles();
  if (e.target.name === "profile") updateAgyLogin();
});

/** 提早結束結果（A9）：最後畫面一律 textContent、保留原始換行與空白、不自動消失。 */
function showLaunchFailure(body, data) {
  const title = `${TOOL_TEXT[body.tool] || body.tool}${body.profile ? ` · ${body.profile}` : ""} 沒有開起來`;
  $("#exit-title").textContent = title;
  $("#exit-code").textContent = Number.isInteger(data.exitCode) ? `結束碼 ${data.exitCode}` : "結束碼不明";
  const screen = $("#exit-screen");
  const text = String(data.lastScreen || "").replace(/\s+$/, "");
  screen.textContent = text || (body.tool === "agy" || body.tool === "local" ? data.error : "（沒有輸出）");
  screen.classList.toggle("muted", !text);
  $("#launch-result").hidden = false;
  $("#exit-title").focus();
}
$("#exit-close").addEventListener("click", () => {
  $("#launch-result").hidden = true;
});

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#launch-submit");
  const msg = $("#launch-msg");
  msg.textContent = "";
  $("#launch-result").hidden = true;
  btn.disabled = true;
  btn.textContent = "建立中…";
  const body = { tool: form.tool.value, dir: $("#dir-details").open ? form.dir.value.trim() : "" };
  if (usesProfile()) body.profile = form.profile.value;
  try {
    const res = await fetch("/api/sessions", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Dev-Console": "1" },
      body: JSON.stringify(body),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      // 422 帶 lastScreen：session 一開就結束（ADR 0010），留在主頁顯示原因，不導到已經不在的終端機。
      if (res.status === 422 && "lastScreen" in data) {
        showLaunchFailure(body, data);
        btn.disabled = false;
        btn.textContent = "開始";
        return;
      }
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    location.href = data.termUrl;
  } catch (err) {
    msg.textContent = err.message;
    btn.disabled = false;
    btn.textContent = "開始";
  }
});

// 配對：POST 表單（伺服器檢查 Origin），成功後伺服器設 HttpOnly cookie，前端重新載入。
async function pair(code) {
  const res = await fetch("/auth/pair", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ code }),
  });
  if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
}

$("#pair-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  $("#pair-msg").textContent = "";
  $("#pair-submit").disabled = true;
  try {
    await pair($("#pair-code").value);
    location.replace("/");
  } catch (err) {
    $("#pair-msg").textContent = err.message;
    $("#pair-submit").disabled = false;
  }
});

async function init() {
  setTab(pendingHome ? pendingHome.tab : tabFromHash());
  skeleton();
  // `dev-console pair` 印出的網址是 /?pair=<碼>：自動 POST 兌換，並立刻把碼從網址列移除。
  const params = new URLSearchParams(location.search);
  const urlCode = params.get("pair");
  if (urlCode) {
    history.replaceState(null, "", "/");
    try {
      await pair(urlCode);
    } catch (err) {
      $("#pair-msg").textContent = `網址中的配對碼無效：${err.message}`;
    }
  }
  try {
    const who = await fetch("/api/whoami").then((r) => (r.ok ? r.json() : null));
    if (!who) {
      // 未配對：只顯示配對表單與「未配對」膠囊，分頁隱藏，不連 SSE（伺服器也會拒絕）。
      $("#who").textContent = "未配對";
      $("#pair-panel").hidden = false;
      $("#app-body").hidden = true;
      $("#tabs").hidden = true;
      setConn(false, "未配對");
      return;
    }
    $("#who").textContent = `${who.login}（${who.via}）`;
    const p = await fetch("/api/profiles").then((r) => (r.ok ? r.json() : null));
    if (p) profiles = { ...profiles, ...p };
    $("#agy-tool").hidden = isDirect() || !p || !Array.isArray(p.agy);
    $("#local-tool").hidden = profiles.local !== true;
    fillProfiles();
    refreshTtyd();
    setInterval(refreshTtyd, 30000);
  } catch (err) {
    console.error(err);
  }
  connect();
}
init();
