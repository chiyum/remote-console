# 0013 固定簽章身分與受控成品更新

日期 2026-12-06 • 已採用

macOS 的 ad-hoc designated requirement（DR）會隨檔案內容變動。工作台更新因此可能讓曾以舊 hash 核准的 TCC 權限失效。固定識別碼和 Developer ID Application 可以讓新舊版本使用相容的簽章身分。

## 成品信任與快取

- 簽署主機使用固定識別碼 `com.chiyum.remote-console`、Developer ID Application、hardened runtime、安全時間戳與 codesign 預設 DR。維持 CLI。簽署端用憑證指紋選擇鑰匙圈的正確身分，驗證端用同一份發布成品。
- 本機政策先從可信來源核對 Team ID，再配置 signer 或 verifier。驗簽使用 Apple anchor、兩個 Developer ID OID、憑證 OU 及識別碼，並檢查 CD metadata。候選與現用正式檔各自通過這份政策後，再用彼此的 DR 雙向測試。
- 快取以簽署前的 Go 產物摘要、Go 工具鏈、政策及選定憑證與簽章參數為 key。重用時核對發布 SHA-256、真實驗簽與本次建置內容。內容比對以私有的 Mach-O 複本移除簽章，僅將 `__LINKEDIT.vmsize` 正規化。Go linker 與 macOS 簽署工具對這個欄位的配置不同。其餘 bytes 全數比對。損壞、未支援的格式或有效但內容不同的成品會停止作業。

## 切換與回復

先暫存候選成品，再檢查候選與現用基準。套用以同目錄私有暫存檔驗證將被安裝的內容，保留 macOS quarantine 等擴充屬性，重核現用摘要及離線條件後原子換檔。既有正式成品按摘要保存供回復，第一次從 ad-hoc 遷移需明示原檔摘要，並獨立驗證新成品。遷移的 ad-hoc 備份保留供另行處理，正式回復只接收通過政策的成品。

真家目錄的受控路徑使用窄成品更新。開發與測試階段只在隔離家目錄驗證與套用。一般安裝從讀取政策到可能的重載完成，和政策配置、簽署及換檔共用同一安裝目錄的鎖。部署操作者明示切換後，可按需要停止受影響的工作台舊程序。舊工作階段無須保留或續接。專案資料、未提交修改及無關服務須保留。

換檔條件包含 launchd web 未載入、UI 與 hook port 無連線及成品驗簽通過。重新啟用後，在原工作台入口以新簽章身分開新工作階段，驗證初次授權、不同內容 A→B→A 的真實操作與負責的程序。作業系統授權以實際操作為準。Apple Events 目標若需額外簽署配置，應依最小需要及實測決定。

## tmux 伺服器啟動順序

tmux 子程序的 TCC 歸責也受 server 啟動來源影響。工作台的背景初始化與既有輪詢會檢查原本的 socket，確認缺少 socket 時啟動 server。只有以本次標記啟動的 server 會保持運作等待工作階段。已運行或搶先建立的 server 保留其原有設定與歸責。

工作台把自建 server 的身分原子存入既有私人資料目錄的 `tmux-owner.json`。記錄包含 socket 實際路徑、UID、server PID、裝置、inode 與 mtime。只有確認舊 PID 已不存在、socket 拒絕連線且身分逐欄符合時才恢復，因而可跨 web 更新。缺少、損壞或權限不符的記錄與來源不明的 socket 保留給維運查核。

原本選配的 Remote Control 常駐器等 server 可連後才建 session。可用 `tmux -N` 時以非啟動模式送出命令，舊版由已連上的 server 執行建 session 命令。工作台網址、launchd 服務及 tmux socket 沿用原設定。

[Apple TN3127](https://developer.apple.com/documentation/technotes/tn3127-inside-code-signing-requirements/) · [Apple CLI 簽署說明](https://developer.apple.com/documentation/xcode/creating-distribution-signed-code-for-the-mac)
