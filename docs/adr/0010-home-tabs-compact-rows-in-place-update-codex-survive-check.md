# ADR 0010：主頁改成分頁＋精簡列＋依 ID 就地更新；新開 Codex 後觀察 4 秒確認存活

- 狀態：已採用（2026-11-29）
- 決策者：擁有者（三分頁、精簡列、「需要我」含未知且分兩組、沿用既有外觀只重排、提早結束門檻 4 秒、提早結束顯示在新開表單下方且不留在清單）、architect（就地更新的做法、排序鍵、互動鎖、提早結束的 API 形狀）
- 延伸：ADR 0003（唯讀卡片）、ADR 0004（暱稱與封存）、ADR 0005（按鍵列）、ADR 0008（Codex 認領）

## 背景

- 手機上主頁是一整條長頁：Session 卡片一張 250–420px，二十張就七千多 px，任務區更長；要找「哪個在等我」得一直往下捲。
- 每次 SSE 快照與每 15 秒的相對時間更新都用 `replaceChildren` 整包重畫：捲動位置會跳、正在看的列被換成新節點、焦點掉失。
- Codex 沒有 hooks，卡片沒有燈號，看起來像閒置。
- 終端機頁沒有回主頁的入口。
- 網頁新開的 Codex 若一開就結束（例如帳號登入失效、設定錯誤），伺服器已經回了 `termUrl`，網頁導到終端機只看到連線關閉，看不到任何原因。原因有兩層：認領只確認 aiuse 標了 ready，沒看 Codex 本身之後有沒有活著；aiuse 把 session 設成 `remain-on-exit off`，程式一結束 session 就消失，畫面也跟著不見。

## 決策

### 主頁

- **三分頁**：`Session`｜`任務`｜`系統`，分頁記在網址 hash（`replaceState`，不堆歷史）。三個 tabpanel 一直在 DOM 裡，只切 `hidden`，隱藏中的分頁照常更新。看門狗、已封存、終端機服務細節、此裝置移到系統分頁。
- **精簡列**：每個 session 一列（手機約 64px，等你處理的列摘要最多兩行約 82px），細節收進詳情。暱稱當主標題；沒有暱稱時用「profile · 月/日 時:分」短名（不含工具名，工具固定顯示在第二行），撞名時補完整名稱最後 4 碼。
- **未知**：沒有 status 的可操作 Claude／Codex（Codex 一律如此、Claude hook 還沒到也算）標虛線「未知」並計入「N 等你・M 未知」的 M；不能用灰色實心（那是閒置／已結束）。唯讀列不算未知（不能從網頁操作）。
- **就地更新（keyed reconcile）**：以卡片 id（`$N`／`proc:<pid>`）為穩定鍵，`Map<id, 列>` 保存節點與子節點參照；每份快照只改有變化的文字與屬性（值相同就不碰 DOM），新 id 建節點、消失的 id 移除，篩選只切 `hidden`。15 秒計時只更新相對時間文字。任務列以任務檔路徑為鍵做同樣處理；已封存清單內容沒變就不重建。
- **排序鍵與互動鎖**：不用 `activity` 排序（工作中的 session 每秒都在變，列會一直換位）。等你處理組依 `status.updatedAt` 由舊到新，其餘依建立時間由新到舊。手指按著清單、放開後 1.5 秒內、焦點在清單內、或有詳情展開時，既有列不移動（只就地更新，新列照插入），鎖解除時一次套用。插入／移除／移動後以「工具列下第一個看得到的列」為錨點補償捲動（iOS Safari 不支援 `overflow-anchor`）；在頁面最上方（`scrollY=0`）時不補償，新出現的等你列要讓人看見。
- **返回清單**：主頁點列前把分頁、`scrollY`、該列 id 與它在視窗中的位置寫進 sessionStorage；回到主頁時（30 分鐘內）等第一份快照畫好後，讓該列回到原本的相對位置，該列不在就回原 `scrollY`。終端機頁的「← 清單」由 keybar 注入：展開時是按鍵列第一顆，收起時與「⌨ 按鍵」並排在右下角；是 `<a href="/#sessions">`，不呼叫 `history.back()`（從新開表單直接進來的終端機沒有可退的主頁）。
- **不列臨時 helper**：新開 Codex 時讓 aiuse 在裡面跑的 `dc-launch-<token>` 會在觀察期間存在 4～7 秒，列出來會被算進「未知」。快照只略過「名稱完全符合 `^dc-launch-[0-9a-f]{12}$` 且帶 `@dc_created=1`」的 session（`tmux.IsLaunchHelper`），使用者自己取相近名稱的 session 照常顯示；helper 的 pane tty 仍計入「在 tmux 裡」，裡面的 aiuse 不會被誤判成唯讀卡。
- **零建置**：維持原生 HTML／CSS／JS、Go embed，不引入框架、套件或外部資源；新增的 CSS 變數都由既有變數推導。

### 新開 Codex 的存活確認

- 認領到 aiuse 建出的 session 後，**立刻**對它（以 `$N` 為目標，不用名稱）設 `remain-on-exit on`，再等臨時 helper 結束，然後每 200ms 以 `display-message '#{session_id}:#{pane_dead}:#{pane_dead_status}'` 查到「認領後 `CodexSurvive`」為止（正式 4 秒，`Launcher.CodexSurvive`；0＝不觀察，測試用）。
  - aiuse 標 ready 之後不再驗 `remain-on-exit`（2026-11-29 讀 aiuse 原始碼確認），所以這時改設不會讓它的 no-attach 驗證失敗。
- **期間結束**：以 `capture-pane -p -J -S -80` 取最後畫面（含捲回區），去掉 tmux 的「Pane is dead (status N, …)」橫幅，只留最後 80 列、8KB（切在 UTF-8 字元邊界）；`kill-session -t $N` 只刪這一個；回 `LaunchFailure`。
- **session 整個不見**（`display-message` 失敗或回來的 id 不符，且 `has-session -t $N` 也確認不在）：沒有 pane 可擷取，改用臨時 helper pane 的輸出，結束碼不明。
- **撐過觀察期**：`remain-on-exit` 設回 `off`（aiuse 原本的值），之後結束即消失的既有行為不變。
- **查詢暫時失敗**：`display-message` 失敗或 id 不符時，以背景 context `has-session -t $N` 區分；還在就當成暫時性錯誤繼續觀察（期滿照常認領），真的不在才走上面「整個不見」。避免一次查詢失敗就誤報「被關閉」、又把活著的 session 留在 `remain-on-exit on`。
- **ctx 取消**（瀏覽器斷線、服務關閉）：以背景 context（2 秒上限）再查一次。已死 → 照提早結束處理（擷取、刪掉、回 `LaunchFailure` 讓 handler 觸發快照）；不在 → 同「整個不見」；還活著 → 還原 `off`。只還原不夠：tmux 3.7c 實測 `remain-on-exit` 從 on 改回 off 不會回收已經死掉的 pane，session 會一直留著。
- **服務關閉**：UI server 的 `BaseContext` 由 main 持有，關閉時先取消所有進行中請求再 `Shutdown`（3 秒），觀察中的新開立刻走上面的取消路徑收尾。沒有選擇把 `Shutdown` 等待拉長到涵蓋觀察期：最壞情況的新開（15 秒等 aiuse＋10 秒等 helper＋4 秒觀察）會超過 launchd 停服務的 SIGKILL 期限。
- aiuse 自己失敗（臨時 pane 結束但沒有 ready 的 session、15 秒逾時）也改回同一個 `LaunchFailure`，畫面是 aiuse 印在臨時 pane 的錯誤。
- **HTTP**：`LaunchFailure` → 422 `{"error","exitCode","lastScreen"}`，`exitCode` 是數字或 `null`；同時觸發快照重算，清單立刻拿掉被刪的 session。輸入不合法仍是 400、其他 500。前端看到 422 帶 `lastScreen` 就留在主頁，在新開表單下方顯示「<工具> · <profile> 沒有開起來」、結束碼與畫面原文（`textContent`、`white-space: pre`、可捲、不自動消失），不導到終端機。
- Claude 的新開流程（`startAndSettle`，0.7 秒後確認沒立即結束）不變。

## 實測（tmux 3.7c，隔離的 `-L` server）

- `remain-on-exit on` 的 pane 結束後，只抓可見畫面（`capture-pane -p`）**只剩「Pane is dead」那一行**，程式印的錯誤訊息在捲回區；要加 `-S -<n>` 才抓得到。舊版錯誤訊息（「aiuse 結束（exit N）但沒有建立可認領的 codex session：<畫面>」）因此一直帶不出 aiuse 的輸出。
- `set-option -t $N remain-on-exit on|off` 作用在該 session 目前的視窗，`show-options -w -v -t $N remain-on-exit` 讀得回來。

## 考慮過的其他做法

- **前端整包重畫後再還原捲動與焦點**：還原不了正在按的列、展開的動畫與讀屏位置，且每 15 秒仍有一次閃動。
- **前端框架（虛擬 DOM）**：違反零建置原則，為一頁清單引入建置鏈不划算。
- **依 activity 排序但加節流**：列仍會在使用者眼前移動，只是比較慢。
- **提早結束改由前端輪詢 session 是否還在**：網頁已導到終端機，畫面早就不見；而且 session 一結束就消失，前端拿不到最後畫面。
- **全域 `remain-on-exit on`**：會改變所有 session 與桌機使用習慣，且死掉的 pane 會一直留著。
- **擷取畫面靠定時 `capture-pane`（不設 remain-on-exit）**：抓不到結束前最後一刻的輸出，也拿不到結束碼。

## 取捨

- 新開 Codex 的回應比以前慢約 4 秒（擁有者同意門檻 4 秒）；同 profile 的下一次新開也要等這段（鎖涵蓋到 helper 刪除）。
- 4 秒後才結束的 Codex 仍會導到終端機後看到連線關閉，這時 session 已照 aiuse 的設定消失；門檻是擁有者定的取捨。
- 服務關閉時，還沒認領到的新開（仍在等 aiuse 建立）會被取消：aiuse 之後若仍建出 session，它是一個普通的 Codex session（照 aiuse 的設定，結束即消失），不受觀察期影響。
- 認領到設 `remain-on-exit on` 之間仍有極短空窗（一次 tmux 呼叫），Codex 恰好在這之間結束時 session 會整個消失，只能顯示臨時 pane 的輸出、結束碼不明。
- 觀察期間 session 會短暫出現在清單（可能是已結束的 pane），失敗時立刻觸發快照把它拿掉。
- 回滾：revert 即可，無資料殘留；`remain-on-exit` 只在觀察期內改動，期滿或失敗都已還原或刪除。
