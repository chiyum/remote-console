# 0011 Antigravity 多帳號與終端機身分

日期 2026-12-05 • 已採用

工作台在現有 Session 與任務頁提供 Gemini 多帳號。官方 CLI 和個人 Google OAuth 由同機 aiuse 管理，配對中的瀏覽器選 profile 或接回受管理 pane。

## 跨 repo 契約

- aiuse 建立 `aiuse-agy-<profile>-<UTC 時刻>-<隨機 24 碼 hex>`。以 `@aiuse_managed=agy-direct-v1`、`@aiuse_schema=1`、`@aiuse_tool=agy` 及原樣名稱與 profile 登記。記下原始 pane、PID 與隨機 run，最後設定 ready。
- 網頁請求由 launcher 驗證工具、profile 與工作目錄。Antigravity 認領必須帶同一次 helper 的 launch token，Codex 舊版相容只適用 Codex。連線時 Go 與 ttyd attach 均核對作用中窗格是原始 pane 與 PID。工作台按鍵與捲動再以同一 tmux 指令驗身分後送出。
- aiuse 從原生 statusLine 和 hooks 擷取狀態，在該 profile `workflow/live/<run>.json` 原子寫入離散欄位。狀態只採用本機 host、tool、profile、同一 pane／run 和現有 session。停止、取消、錯誤及背景工作依原生事件處理。切回曾出現的 UUID 時，若先收到單一狀態事件，顯示未知，等待原生呼叫與狀態共同確認對話。任務進度來自獨立的 profile workflow state。
- 狀態 spool 可由仍然執行的 CLI 自行更新，網頁重連讀取最新快照。配對、tmux 配置和工作台的 Claude hook 協定沿用既有入口。

## 代價與回退

2026-12-06 新開 Gemini 的工作台 helper 一律傳 `--yolo`。由 adapter 設定該程序的原生與 aiuse 工具權限，工作台仍以原配對、helper token、profile 和 pane 核對身分。網頁接回活程序及既有恢復指令沿用原行為。這個啟動引數要求先裝支援它的 adapter 再切換工作台，回退則先切回並重載舊工作台再還原 adapter。

採 profile-private spool，省去額外模型憑證和 hook 端點。狀態資料依既有輪詢讀到，未收到或超過兩分鐘則顯示未知。Google OAuth 與 CLI 推出新版時需再確認 profile 路徑與事件契約。

先保留原工作台 binary、aiuse 與 ttyd attach 檔案備份。需要回退時換回對應檔案，具名重載 web 服務後重連。已登入的 Antigravity profile 各自保存在原位置。

## 驗法

在 macOS 以隔離 tmux、ttyd 和本機測試站跑 fixture 與真實 OAuth session。只跑程式的命令為 `go test ./internal/server ./internal/snapshot ./internal/tmux ./internal/validate ./internal/tasks`。
