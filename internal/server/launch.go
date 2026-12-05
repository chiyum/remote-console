package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/chiyum/remote-console/internal/config"
	"github.com/chiyum/remote-console/internal/tmux"
	"github.com/chiyum/remote-console/internal/validate"
)

// LaunchRequest 是網頁「新開 session」的輸入。
type LaunchRequest struct {
	Tool    string `json:"tool"`
	Profile string `json:"profile"`
	Dir     string `json:"dir"`
}

// LaunchResult 是建立結果。
type LaunchResult struct {
	Name    string `json:"name"`
	TermURL string `json:"termUrl"`
	Dir     string `json:"dir"`
}

// Launcher 負責驗證輸入並以 exec 陣列建立 tmux session。
type Launcher struct {
	Cfg  config.Config
	Tmux tmux.Runner
	Now  func() time.Time
	// Settle 是建立後確認 session 沒有立即結束的等待時間（測試可設 0）。
	Settle time.Duration
	// CodexSurvive 是 Codex session 認領後再觀察的時間（ADR 0010）：期間內結束就回 LaunchFailure（最後畫面＋結束碼）
	// 並刪掉這個 session，不讓網頁導到一個已經不在的終端機。0＝不觀察（照舊認領即回）。
	CodexSurvive time.Duration
	// codexLocks：profile（小寫）→ 容量 1 的 channel，串行化同 profile 的 Codex 新開（見 codexLaunchLock）。
	codexLocks sync.Map
}

// DefaultCodexSurvive 是正式服務使用的觀察時間；擁有者 2026-11-29 同意「4 秒內就結束」視為沒開起來。
const DefaultCodexSurvive = 4 * time.Second

// LaunchFailure 是「session 沒有開起來」的結構化錯誤：handler 回 422，前端在新開表單下方顯示最後畫面與結束碼。
//   - Message 是一句話原因（不含畫面，畫面另放 LastScreen，避免前端重複顯示）。
//   - ExitCode 是 pane 的結束碼；取不到（例如 session 被整個刪掉）時為空字串。
//   - LastScreen 是最後畫面原文，已截成最多 maxLastScreenLines 列／maxLastScreenBytes 位元組。
type LaunchFailure struct {
	Message    string
	ExitCode   string
	LastScreen string
}

func (e *LaunchFailure) Error() string { return e.Message }

const (
	maxLastScreenLines = 80
	maxLastScreenBytes = 8 << 10
)

// tailScreen 去掉尾端空白行後只留最後 maxLastScreenLines 列、最多 maxLastScreenBytes 位元組（從尾端算，切在 UTF-8 字元邊界）。
// 結束前的錯誤訊息通常在最下面，所以保留尾端；限制長度是因為畫面會原樣進 JSON 與網頁。
func tailScreen(s string) string {
	lines := strings.Split(strings.TrimRight(s, " \t\r\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	if len(lines) > maxLastScreenLines {
		lines = lines[len(lines)-maxLastScreenLines:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxLastScreenBytes {
		cut := len(out) - maxLastScreenBytes
		for cut < len(out) && !utf8.RuneStart(out[cut]) {
			cut++
		}
		out = out[cut:]
	}
	return out
}

// 有 aiuse 時，所有 Codex profile 一律交給 aiuse 建 session 再認領（見 launchViaAiuse），
// 命名、標記與 provenance 只由 aiuse 一處決定，新增 profile 不必改 dev-console。

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Launch 驗證後建立 session。所有錯誤若包 validate.ErrInvalid，handler 回 400。
// 設定的 aiuse 不存在或不可執行時走「直接模式」（launchDirect），否則照 aiuse 的多 profile 流程。
func (l *Launcher) Launch(ctx context.Context, req LaunchRequest) (LaunchResult, error) {
	if err := validate.Tool(req.Tool); err != nil {
		return LaunchResult{}, err
	}
	if req.Tool == "local" {
		return l.launchLocal(ctx, req)
	}
	if !l.Cfg.AiuseAvailable() {
		if req.Tool == "agy" {
			return LaunchResult{}, fmt.Errorf("%w: Antigravity 需要支援多帳號的 aiuse", validate.ErrInvalid)
		}
		return l.launchDirect(ctx, req)
	}
	if err := validate.Profile(l.Cfg.ProfilesRoot, req.Tool, req.Profile); err != nil {
		return LaunchResult{}, err
	}
	dir, err := validate.Dir(l.Cfg.Home, req.Dir)
	if err != nil {
		return LaunchResult{}, err
	}
	stamp := l.stamp()
	env := []string{"PATH=" + l.Cfg.SessionPath, "LANG=" + l.Cfg.Lang}
	argv := []string{l.Cfg.AiusePath, req.Tool, req.Profile}

	if req.Tool == "agy" {
		root, err := l.Cfg.AgyProfilesRoot()
		if err != nil {
			return LaunchResult{}, fmt.Errorf("%w: %s", validate.ErrInvalid, err.Error())
		}
		if !validate.AgyCredentialPresent(root, req.Profile) {
			return LaunchResult{}, fmt.Errorf("%w: 請在主機執行 aiuse agy %s login 完成 Google 登入", validate.ErrInvalid, req.Profile)
		}
		env = append(env, "AIUSE_AGY_EXPECT_ROOT="+root)
		argv = append(argv, "--yolo")
	}
	if req.Tool == "codex" || req.Tool == "agy" {
		return l.launchViaAiuse(ctx, req, dir, env, argv)
	}

	// Claude：名稱與標記和 aiuse claude 自己開的 session 一致，`aiuse sessions list` 也認得。
	// pane 內 TMUX 已設定，aiuse claude 會直接跑 claude，不會再包一層 tmux。
	spec := tmux.NewSessionSpec{Dir: dir, Env: env, Argv: argv}
	spec.Name = fmt.Sprintf("aiuse-claude-%s-%s-%s", req.Profile, stamp, randHex(6))
	spec.Options = map[string]string{
		"@aiuse_managed": "claude-v1", "@aiuse_schema": "1", "@aiuse_name": spec.Name,
		"@aiuse_profile": req.Profile, "@aiuse_tool": "claude", "@dc_created": "1",
	}
	return l.startAndSettle(ctx, spec, dir, fmt.Sprintf("aiuse %s %s", req.Tool, req.Profile))
}

func (l *Launcher) stamp() string {
	now := l.Now
	if now == nil {
		now = time.Now
	}
	return now().UTC().Format("20060102T150405Z")
}

// startAndSettle 建 session、等 Settle 後確認它沒有立即結束。manual 是錯誤訊息裡建議使用者在本機手動跑的指令。
func (l *Launcher) startAndSettle(ctx context.Context, spec tmux.NewSessionSpec, dir, manual string) (LaunchResult, error) {
	id, err := tmux.NewSession(ctx, l.Tmux, spec)
	if err != nil {
		if id != "" {
			tmux.KillSession(ctx, l.Tmux, id)
		}
		return LaunchResult{}, fmt.Errorf("建立 tmux session 失敗：%w", err)
	}
	time.Sleep(l.Settle)
	if !tmux.HasSession(ctx, l.Tmux, spec.Name) {
		return LaunchResult{}, fmt.Errorf("session 啟動後立即結束（請到本機手動執行 %s 查看錯誤）", manual)
	}
	return LaunchResult{Name: spec.Name, TermURL: "/term/?arg=" + spec.Name, Dir: dir}, nil
}

// DirectSessionPrefix 是直接模式建立的 session 名稱前綴（dc-claude-*／dc-codex-*），總覽頁據此判斷工具。
const DirectSessionPrefix = "dc-"

// launchDirect 是「直接模式」（機器上沒有 aiuse）：不使用 profile，直接以 exec 陣列執行 claude／codex。
//   - profile 必須是空字串：直接模式沒有多帳號，帶值多半是前端與伺服器模式不一致，拒絕比默默忽略安全。
//   - 執行檔先解析成絕對路徑再建 session：找不到時在建立任何 tmux session 之前就回錯，不留殘餘 session。
//   - 名稱 dc-<tool>-<時間>-<隨機>，標 @dc_created=1；不寫任何 @aiuse_* 標記，避免冒充 aiuse 管理的 session。
func (l *Launcher) launchDirect(ctx context.Context, req LaunchRequest) (LaunchResult, error) {
	if req.Profile != "" {
		return LaunchResult{}, fmt.Errorf("%w: 這台沒有 aiuse（直接模式），不使用 profile", validate.ErrInvalid)
	}
	dir, err := validate.Dir(l.Cfg.Home, req.Dir)
	if err != nil {
		return LaunchResult{}, err
	}
	bin, err := l.Cfg.ToolBin(req.Tool)
	if err != nil {
		return LaunchResult{}, err
	}
	spec := tmux.NewSessionSpec{
		Name: fmt.Sprintf("%s%s-%s-%s", DirectSessionPrefix, req.Tool, l.stamp(), randHex(6)),
		Dir:  dir,
		Env:  []string{"PATH=" + l.Cfg.SessionPath, "LANG=" + l.Cfg.Lang},
		Argv: []string{bin},
		// 選項在 session 建好後才設；dc_created 讓解除與排查時分得出是本服務開的。
		Options: map[string]string{"@dc_created": "1"},
	}
	return l.startAndSettle(ctx, spec, dir, bin)
}

// aiuse 開的 Codex session 有兩種協定標記（@aiuse_managed），dev-console 兩種都認，不靠 profile 名單判斷：
//   - codex-direct-v1：一般 profile。新版 aiuse 另在 @aiuse_launch_token 寫入本次 helper 的 token；舊版不寫。
//   - codex-v1：standalone profile 的嚴格 provenance 路徑（舊版 aiuse）；aiuse 會把 @aiuse_profile 正規化成小寫。
//
// 哪個 profile 走哪種協定由 aiuse 決定，這裡只看 session 上實際寫的標記。
const (
	codexDirectMarker = "codex-direct-v1"
	codexStrictMarker = "codex-v1"
)

// codexProfileMatches：codex-direct-v1 寫的是目錄原樣名稱（validate.Profile 已確保 req.Profile 就是原樣），要完全相同；
// codex-v1 會被 aiuse 正規化成小寫，比對時不分大小寫。其他標記一律不認。
func codexProfileMatches(s tmux.Session, profile string) bool {
	switch s.Managed {
	case codexDirectMarker:
		return s.Profile == profile
	case codexStrictMarker:
		return strings.EqualFold(s.Profile, profile)
	}
	return false
}

func launchProfileMatches(s tmux.Session, req LaunchRequest) bool {
	switch req.Tool {
	case "agy":
		return s.IsManagedAgy() && s.Profile == req.Profile
	case "codex":
		return codexProfileMatches(s, req.Profile)
	}
	return false
}

// helperExitWait 是認領後等 helper pane 裡的 aiuse 自然結束的上限。
var helperExitWait = 10 * time.Second

// codexLaunchLock 取得「同一個 profile 的 Codex 新開」互斥鎖（不分大小寫，因 codex-v1 會把名稱轉小寫）；ctx 取消時放棄等待。
// 為什麼要鎖：舊版 aiuse 不寫 @aiuse_launch_token，同 profile 同時開兩個時，兩個 helper 建出的 session 都是「新出現且 ready」，
// 只靠 profile／ready 會互相認領錯。串行化之後，後一次的「建立前 session 集合」一定已含前一次的 session，
// 新出現的就只會是自己 helper 建的那一個；新版 aiuse 有 token 時鎖是多餘但無害的保險。
func (l *Launcher) codexLaunchLock(ctx context.Context, profile string) (func(), error) {
	v, _ := l.codexLocks.LoadOrStore(strings.ToLower(profile), make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// launchViaAiuse 讓 aiuse 自己建 codex tmux session（保留它的 provenance 驗證），再認領新出現的那個。
//   - helper 名稱 dc-launch-<token>、環境 AIUSE_TMUX_NO_ATTACH=<token>：aiuse 只在名稱與 token 對得上時才「建了不 attach」，
//     使用者 shell 裡 export 的同名變數不會誤觸；建出的是 new-session -d 的兄弟 session，不是巢狀 tmux。
//   - 只認領帶 @aiuse_ready=1 的 session：aiuse 寫完所有標記與 proof 後最後才標 ready，未 ready 前標記可能只寫一半。
//   - token：session 帶 @aiuse_launch_token 時必須等於本次 token（不符＝別次新開的，絕不認領）；
//     沒帶 token（舊版 aiuse）時，靠同 profile 串行化＋建立前後 session 集合差異判定，只在 helper 的 aiuse 以 exit 0 結束後才接受，
//     且候選超過一個就拒絕認領（無法判定歸屬）。
//   - 認領後先等 helper pane 結束（remain-on-exit 保留 pane_dead）再刪 helper：helper pane 是 aiuse 的終端機，
//     太早刪會 SIGHUP 還沒退出的 aiuse。ready 之後 aiuse 還有一次 no-attach 驗證（tmux display-message 重讀 token），
//     驗證失敗會刪掉本次剛標 ready 的 session，其餘只剩輸出與結束；等 aiuse 結束才刪 helper，這段驗證與刪除才不會被 SIGHUP 截斷，
//     也不讓 dev-console 依賴「ready 後沒有其他步驟」這個隱含假設。aiuse 標 ready 後幾乎立即結束，這個等待通常很短。
func (l *Launcher) launchViaAiuse(ctx context.Context, req LaunchRequest, dir string, env, argv []string) (LaunchResult, error) {
	if req.Tool == "codex" {
		unlock, err := l.codexLaunchLock(ctx, req.Profile)
		if err != nil {
			return LaunchResult{}, err
		}
		defer unlock()
	}
	before := map[string]bool{}
	existing, _ := tmux.ListSessions(ctx, l.Tmux)
	for _, s := range existing {
		before[s.Name] = true
	}
	start := time.Now().Add(-2 * time.Second)
	token := randHex(6)
	helper := tmux.LaunchHelperPrefix + token
	spec := tmux.NewSessionSpec{
		Name: helper, Dir: dir,
		Env:  append(env, "AIUSE_TMUX_NO_ATTACH="+token),
		Argv: argv,
		// 失敗時保留畫面供擷取錯誤訊息；成功時用來判斷 aiuse 已正常結束。
		Options: map[string]string{"remain-on-exit": "on", "@dc_created": "1"},
	}
	id, err := tmux.NewSession(ctx, l.Tmux, spec)
	if err != nil {
		if id != "" {
			tmux.KillSession(ctx, l.Tmux, id)
		}
		return LaunchResult{}, fmt.Errorf("建立 tmux session 失敗：%w", err)
	}
	defer tmux.KillSession(context.Background(), l.Tmux, id)
	// findReady 找本次新出現、標記與 profile 相符、aiuse 已標 ready 的 session。帶別的 token 的一律略過。
	//   - 帶本次 token 的（新版 aiuse）隨時可認領。
	//   - 不帶 token 的（舊版 aiuse）只在 allowLegacy 時考慮，且必須唯一：呼叫端只在 helper 裡的 aiuse 已以 exit 0 結束後才允許。
	//     新版 aiuse 一定在結束前寫好 token 並標 ready，所以它成功時看到的必定是帶 token 的那個；
	//     它失敗（非 0）時不會退而認領別人手動開的無 token session。B 版「只認 token」的保證因此不被相容路徑削弱。
	findReady := func(allowLegacy bool) (tmux.Session, bool, error) {
		sessions, _ := tmux.ListSessions(ctx, l.Tmux)
		var legacy []tmux.Session
		for _, s := range sessions {
			if before[s.Name] || s.Ready != "1" || s.Created.Before(start) || !validate.SessionName(s.Name) ||
				!launchProfileMatches(s, req) {
				continue
			}
			switch s.LaunchToken {
			case token:
				return s, true, nil
			case "":
				if req.Tool == "codex" {
					legacy = append(legacy, s)
				}
			}
		}
		if !allowLegacy || len(legacy) == 0 {
			return tmux.Session{}, false, nil
		}
		if len(legacy) == 1 {
			return legacy[0], true, nil
		}
		names := make([]string, len(legacy))
		for i, s := range legacy {
			names[i] = s.Name
		}
		return tmux.Session{}, false, fmt.Errorf("同時出現多個新的 %s Codex session（%s），無法判定哪個是這次開的；請在總覽頁直接點選", req.Profile, strings.Join(names, "、"))
	}
	claim := func(s tmux.Session) (LaunchResult, error) {
		// 認領當下就開始保留死掉的 pane（先於等 helper 結束），縮小「Codex 一開就結束、畫面跟著消失」的空窗。
		// aiuse 標 ready 之後不再驗 remain-on-exit，在這之後改設不會讓它的 no-attach 驗證失敗。
		watch := l.beginSurviveWatch(ctx, s, id)
		l.waitHelperExit(ctx, id)
		if watch != nil {
			if err := watch(); err != nil {
				return LaunchResult{}, err
			}
		}
		if req.Tool == "agy" && !s.CheckAgyPane(ctx, l.Tmux) {
			return LaunchResult{}, &LaunchFailure{Message: "Antigravity 原始窗格已切換或結束，請返回清單"}
		}
		return LaunchResult{Name: s.Name, TermURL: "/term/?arg=" + s.Name, Dir: dir}, nil
	}
	// helperFailure 把 aiuse 自己失敗的情況也轉成結構化錯誤：helper pane 的輸出就是 aiuse 印的錯誤訊息。
	helperFailure := func(msg, status string) error {
		if req.Tool == "agy" {
			return &LaunchFailure{Message: msg + "。請在主機執行 aiuse " + strings.Join(argv[1:], " ") + " 查看原因", ExitCode: status}
		}
		return &LaunchFailure{Message: msg, ExitCode: status, LastScreen: l.lastScreen(id)}
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok, _ := findReady(false); ok {
			return claim(s)
		}
		// helper 裡的 aiuse 已結束：立刻判定，不必等滿 15 秒。aiuse 可能剛好在上面列 session 之後才寫 ready 並結束，
		// 所以看到 dead 之後要再列一次——有 ready 就照常認領，仍沒有才是失敗（驗證失敗、找不到 tmux…）。
		// 舊版 aiuse 不寫 token：只有 exit 0（aiuse 自認成功）時才接受唯一的無 token session。
		if dead, status := l.helperDead(ctx, id); dead {
			s, ok, err := findReady(status == "0")
			if err != nil {
				return LaunchResult{}, err
			}
			if ok {
				return claim(s)
			}
			return LaunchResult{}, helperFailure(fmt.Sprintf("aiuse 結束（exit %s）但沒有建立可認領的 %s session", status, req.Tool), status)
		}
		select {
		case <-ctx.Done():
			return LaunchResult{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return LaunchResult{}, helperFailure(fmt.Sprintf("aiuse 未在 15 秒內建立 %s session", req.Tool), "")
}

// surviveWatchPoll 是觀察期間查 pane 狀態的間隔；surviveProbeTimeout 是 ctx 已取消後收尾查詢的上限。
const (
	surviveWatchPoll    = 200 * time.Millisecond
	surviveProbeTimeout = 2 * time.Second
)

// paneState 是觀察期間一次查詢的結果。
type paneState int

const (
	paneAlive   paneState = iota // pane 還在跑
	paneDead                     // pane 已結束（remain-on-exit 保留著）
	paneGone                     // session 已不存在
	paneUnknown                  // 這次查詢失敗，但 session 還在（暫時性錯誤，不能當成「被關閉」）
)

// beginSurviveWatch 對剛認領的 Codex session 設 remain-on-exit on，回傳「等到觀察期滿」的函式；CodexSurvive 為 0 時回 nil（不觀察）。
//   - 目標一律用 session id（$N），不用名稱：名稱有前綴比對問題，id 在同一 tmux server 內唯一。
//   - 觀察期從認領當下起算，所以實際上是「建立後至少 CodexSurvive」。
//   - 期間 pane 結束：擷取最後畫面與結束碼，只刪這個 id，回 LaunchFailure。
//   - session 整個不見（例如被 aiuse 清掉）：沒有畫面可擷取，退回 helper pane 的輸出，結束碼不明。
//   - 查詢暫時失敗但 session 還在：不當成被關閉，繼續觀察（期滿照常認領）。
//   - 撐過觀察期：把 remain-on-exit 設回 off（aiuse 原本的設定），之後結束即消失的既有行為不變。
//   - ctx 取消（瀏覽器斷線、服務關閉）：以背景 context 再查一次——已經死了就照提早結束處理（刪掉，否則
//     remain-on-exit 設回 off 也不會回收已死的 pane，會留下殭屍 session；tmux 3.7c 實測），還活著才還原 off。
func (l *Launcher) beginSurviveWatch(ctx context.Context, s tmux.Session, helperID string) func() error {
	if l.CodexSurvive <= 0 || !tmux.IsSessionID(s.ID) {
		return nil
	}
	if _, err := l.Tmux.Run(ctx, "set-option", "-q", "-t", s.ID, "remain-on-exit", "on"); err != nil {
		// 設不上仍照常觀察：至少看得出 session 是否整個消失。
		log.Printf("[launch] %s（%s）設 remain-on-exit 失敗：%v", s.Name, s.ID, err)
	}
	deadline := time.Now().Add(l.CodexSurvive)
	restore := func() {
		rc, cancel := context.WithTimeout(context.Background(), surviveProbeTimeout)
		defer cancel()
		if _, err := l.Tmux.Run(rc, "set-option", "-q", "-t", s.ID, "remain-on-exit", "off"); err != nil {
			log.Printf("[launch] %s（%s）還原 remain-on-exit 失敗：%v", s.Name, s.ID, err)
		}
	}
	probe := func(c context.Context) (paneState, string) {
		target := s.ID
		if s.Tool == "agy" {
			target = s.AgyPane
		}
		out, err := l.Tmux.Run(c, "display-message", "-p", "-t", target, "#{session_id}:#{pane_dead}:#{pane_dead_status}")
		gotID, rest, _ := strings.Cut(strings.TrimSpace(out), ":")
		if err == nil && gotID == s.ID {
			if dead, status, _ := strings.Cut(rest, ":"); dead == "1" {
				return paneDead, status
			}
			return paneAlive, ""
		}
		// 查詢失敗或 id 對不上：用背景 context 再以 has-session 區分「真的不在」與「這次查詢暫時失敗」。
		hc, cancel := context.WithTimeout(context.Background(), surviveProbeTimeout)
		defer cancel()
		if _, herr := l.Tmux.Run(hc, "has-session", "-t", s.ID); herr != nil {
			return paneGone, ""
		}
		return paneUnknown, ""
	}
	earlyExit := func(status string) error {
		screen := ""
		tool := "Codex"
		if s.Tool == "agy" {
			tool = "Antigravity"
		} else {
			screen = l.lastScreen(s.ID)
			if s.Tool == "local" {
				tool = "本地模型"
			}
		}
		if err := tmux.KillSessionChecked(context.Background(), l.Tmux, s.ID); err != nil {
			log.Printf("[launch] 刪除提早結束的 %s（%s）失敗：%v", s.Name, s.ID, err)
		}
		log.Printf("[launch] %s 建立後 %s 內結束（exit %s），已刪除", s.Name, l.CodexSurvive, status)
		return &LaunchFailure{Message: fmt.Sprintf("%s session 建立後 %s 內就結束了", tool, l.CodexSurvive), ExitCode: status, LastScreen: screen}
	}
	gone := func() error {
		restore() // session 不在時是空操作；保險起見一律還原
		if s.Tool == "agy" {
			return &LaunchFailure{Message: "Antigravity session 建立後立刻被關閉"}
		}
		if s.Tool == "local" {
			return &LaunchFailure{Message: "本地模型 session 建立後立刻被關閉"}
		}
		return &LaunchFailure{Message: "Codex session 建立後立刻被關閉", LastScreen: l.lastScreen(helperID)}
	}
	cancelled := func() error {
		pc, cancel := context.WithTimeout(context.Background(), surviveProbeTimeout)
		defer cancel()
		switch st, status := probe(pc); st {
		case paneDead:
			// 回 LaunchFailure 讓 handler 照常觸發快照，清單立刻拿掉它（回應本身已沒人收）。
			return earlyExit(status)
		case paneGone:
			return gone()
		}
		restore()
		return ctx.Err()
	}
	return func() error {
		for {
			if ctx.Err() != nil {
				return cancelled()
			}
			st, status := probe(ctx)
			if ctx.Err() != nil {
				return cancelled()
			}
			switch st {
			case paneDead:
				return earlyExit(status)
			case paneGone:
				return gone()
			case paneUnknown:
				log.Printf("[launch] 觀察 %s（%s）時查詢暫時失敗，session 仍在，繼續觀察", s.Name, s.ID)
			}
			if !time.Now().Before(deadline) {
				restore()
				return nil
			}
			select {
			case <-ctx.Done():
				return cancelled()
			case <-time.After(min(surviveWatchPoll, time.Until(deadline))):
			}
		}
	}
}

// lastScreen 取 pane 的最後畫面（含捲回區最後 maxLastScreenLines 列；-J 把被折行的長行接回），並去掉 tmux 的「Pane is dead」橫幅。
// 一定要含捲回區：tmux 3.7c 實測 remain-on-exit 的 pane 結束後，只抓可見畫面會只剩橫幅，程式印的錯誤訊息在捲回區裡。
// 用背景 context：瀏覽器剛好斷線時仍要擷取並刪掉這個 session。
func (l *Launcher) lastScreen(id string) string {
	out, _ := l.Tmux.Run(context.Background(), "capture-pane", "-p", "-J", "-S", fmt.Sprintf("-%d", maxLastScreenLines), "-t", id)
	return tailScreen(stripDeadBanner(out))
}

// paneDeadBannerRe 是 tmux remain-on-exit 在死掉的 pane 最底下加的一行（例：Pane is dead (status 2, Sun Nov 29 01:02:13 2026)）。
var paneDeadBannerRe = regexp.MustCompile(`^Pane is dead( \(.*\))?$`)

// stripDeadBanner 去掉最後一個非空行的 tmux 橫幅：結束碼另外顯示，橫幅只會擠掉真正的錯誤訊息。
func stripDeadBanner(s string) string {
	lines := strings.Split(strings.TrimRight(s, " \t\r\n"), "\n")
	if n := len(lines); n > 0 && paneDeadBannerRe.MatchString(strings.TrimSpace(lines[n-1])) {
		lines = lines[:n-1]
	}
	return strings.Join(lines, "\n")
}

// helperDead 回報 helper pane 是否已結束與其 exit status；查不到 pane 視為未結束（交給逾時處理）。
func (l *Launcher) helperDead(ctx context.Context, id string) (bool, string) {
	out, err := l.Tmux.Run(ctx, "display-message", "-p", "-t", id, "#{pane_dead}:#{pane_dead_status}")
	if err != nil {
		return false, ""
	}
	dead, status, _ := strings.Cut(strings.TrimSpace(out), ":")
	return dead == "1", status
}

// waitHelperExit 等 helper pane 的 aiuse 結束（pane_dead=1）；逾時或非 0 結束只記 log，認領結果不變
// （session 已 ready，代表 aiuse 的關鍵步驟都已完成）。
func (l *Launcher) waitHelperExit(ctx context.Context, id string) {
	deadline := time.Now().Add(helperExitWait)
	for time.Now().Before(deadline) {
		if _, err := l.Tmux.Run(ctx, "has-session", "-t", id); err != nil {
			return // helper 已不在（例如被手動關掉），不必再等
		}
		if dead, status := l.helperDead(ctx, id); dead {
			if status != "0" {
				log.Printf("[launch] helper %s 的 aiuse 以 %s 結束（session 已 ready，仍認領）", id, status)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	log.Printf("[launch] helper %s 的 aiuse %s 內未結束，照常刪除", id, helperExitWait)
}
