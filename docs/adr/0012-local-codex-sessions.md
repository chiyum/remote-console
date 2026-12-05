# 0012 本地 Codex 與獨立角色

- 日期：2026-12-05
- 狀態：已採用
- 決策來源：產品擁有者確認本地入口免 profile、沿用 live 工作制度，並讓本地角色使用同一模型與各自的 session。角色採獨立 Codex CLI 程序為凍結後的工具接法，由主代理與原 PM 收斂。

## 背景

工作台已有透過 aiuse 管理多帳號與直接啟動終端機的模式。本地 Codex 需要自己的資料目錄，避免工作台讀入雲端帳號、篡改帳號設定或要求本地使用者新增 profile。LM Studio 主機上的模型載入設定須在正常重載後持續適用。

## 決定

- 本地工具沿用已驗證的工作目錄、tmux argv 與 ttyd。獨立的私有 `CODEX_HOME` 保存 Codex session，入口引用 live `AGENTS.md`、共用工作流及命中的角色指南。服務從 LM Studio loopback REST API 確認模型安裝和實例狀態；開始對話前確定是指定模型，CLI 每次明示 model 並選用內建 LM Studio provider。
- `local-role` 經 Codex 自帶的 shell 工具派遣獨立 `codex exec`，使用同一模型、live 指南與角色各自的 sandbox。角色結果附真實 thread ID、JSONL、退出碼與報告。範圍 PM、工程、reviewer、QA、裁決 PM 可依共用 M 流程各自派遣；必要角色失敗時保留受影響 gate。瀏覽器登入與專案信任採原本流程。
- 中斷先向該次 CLI 送 SIGINT，讓 Codex 處理當前 turn 與它追蹤的工具。等待有界，逾時只回收該次 CLI。macOS 的工具可能脫離程序群組，已啟動的 architect 若未正常收尾，保留私有 runtime 裡該工作目錄的寫入標記與證據位置，待人工核對。以檔案系統 device／inode 辨識同一目錄的不同路徑。共用制度的 writer lease 照原流程。
- 啟用只需在現有工作台資料目錄準備本地設定。網路維持 LM Studio、工作台與 ttyd 既有接口。回退本地入口可先移出 `local-codex/settings.json`，保留對話資料及已開 tmux，再換回原工作台程式。

## 替代方案與代價

- 共用雲端 Codex 資料目錄會把認證、設定與本地 session 綁在一起，無法對應這次獨立本地路徑。
- Codex 0.173.0 的原生代理工具以 Responses API namespace 傳遞。目前驗證的 LM Studio 0.4.29 未把這些工具提供給本地模型，因此使用同一 CLI 的獨立程序保留角色責任、隔離與證據。每位角色有自己的啟動與工具成本，需要依序交棒。
- 本地適配涵蓋基本對話、檔案／shell 工具與核心開發角色。其他 MCP、付費工具及 L 級專項的能力須依實際任務另行驗證。
