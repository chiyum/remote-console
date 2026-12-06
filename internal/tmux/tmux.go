// Package tmux 用 exec 陣列呼叫 tmux（不經 shell），列 session / pane 與建立新 session。
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Runner 抽象 tmux 執行，測試可注入假實作。
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// ExecRunner 直接 exec tmux binary。
type ExecRunner struct{ Path string }

// Run 執行 tmux 並回傳 stdout；失敗時把 stderr 併入錯誤訊息。
func (r ExecRunner) Run(ctx context.Context, args ...string) (string, error) {
	return r.run(ctx, nil, args...)
}

func (r ExecRunner) run(ctx context.Context, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Path, args...)
	if len(env) != 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), &commandError{command: args[0], err: err, stderr: errb.String()}
	}
	return out.String(), nil
}

type commandError struct {
	command string
	err     error
	stderr  string
}

func (e *commandError) Error() string {
	return fmt.Sprintf("tmux %s: %s: %s", e.command, e.err, strings.TrimSpace(e.stderr))
}

func (e *commandError) Unwrap() error { return e.err }

// Session 是 tmux session 摘要；@aiuse_* 是 aiuse 與 dev-console 寫入的標記。
type Session struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	Activity time.Time `json:"activity"`
	Attached int       `json:"attached"`
	Managed  string    `json:"managed,omitempty"`
	Profile  string    `json:"profile,omitempty"`
	Tool     string    `json:"tool,omitempty"`
	Windows  int       `json:"windows"`
	// Ready 是 aiuse 寫完所有標記後最後設定的 @aiuse_ready；dev-console 認領新 session 的條件之一。
	Ready string `json:"-"`
	// LaunchToken 是 aiuse 替遠端工作台代建時寫的 @aiuse_launch_token（＝helper dc-launch-<token> 的 token）；
	// 同時開兩個 Codex session 時靠它認領自己那個，不送前端。
	LaunchToken   string `json:"-"`
	AgyPane       string `json:"-"`
	AgyRun        string `json:"-"`
	AgyPID        string `json:"-"`
	ManagedName   string `json:"-"`
	ManagedSchema string `json:"-"`
	// DCNickname／DCTitle 是 dev-console 為了 iTerm2 tab 標題寫的副本（@dc_nickname／@dc_title），
	// 權威資料在 sessionmeta；只用來判斷 tmux 端要不要補設，不送前端。
	DCNickname string `json:"-"`
	DCTitle    string `json:"-"`
	// DCCreated 是 dev-console 建立 session 時寫的 @dc_created（"1"）；用來確認 dc-launch-* 是本服務自己的臨時 helper，不送前端。
	DCCreated  string `json:"-"`
	ActivePane *Pane  `json:"activePane,omitempty"`
}

// Pane 是 pane 摘要。
type Pane struct {
	Session string `json:"-"`
	ID      string `json:"id"`
	Active  bool   `json:"-"`
	Command string `json:"command"`
	Path    string `json:"path"`
	Dead    bool   `json:"dead"`
	// TTY 是 pane 的終端機（/dev/ttysNNN）；用來排除「其實在 tmux 裡」的程序，不送前端。
	TTY string `json:"-"`
	PID string `json:"-"`
}

const sessionFmt = "#{session_id}\t#{session_name}\t#{session_created}\t#{session_activity}\t#{session_attached}\t#{@aiuse_managed}\t#{@aiuse_profile}\t#{@aiuse_tool}\t#{session_windows}\t#{@aiuse_ready}\t#{@aiuse_launch_token}\t#{@dc_nickname}\t#{@dc_title}\t#{@dc_created}\t#{@aiuse_agy_pane}\t#{@aiuse_agy_run}\t#{@aiuse_name}\t#{@aiuse_schema}\t#{@aiuse_agy_pid}"

var agyRunRe = regexp.MustCompile(`^[0-9a-f]{24}$`)
var agyProfileRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,47}$`)
var agySuffixRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{24}$`)
var agyPanePID = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
var agyPaneRe = regexp.MustCompile(`^%[0-9]{1,9}$`)

func (s Session) IsManagedAgy() bool {
	suffix, ok := strings.CutPrefix(s.Name, "aiuse-agy-"+s.Profile+"-")
	return ok && IsSessionID(s.ID) && s.Managed == "agy-direct-v1" && s.Tool == "agy" && s.Ready == "1" &&
		s.ManagedSchema == "1" && s.ManagedName == s.Name && agyProfileRe.MatchString(s.Profile) &&
		agyPaneRe.MatchString(s.AgyPane) && agyRunRe.MatchString(s.AgyRun) && agyPanePID.MatchString(s.AgyPID) &&
		agySuffixRe.MatchString(suffix) && strings.HasSuffix(suffix, "-"+s.AgyRun)
}

func (s Session) AgyPaneIsActive() bool {
	return s.ActivePane != nil && s.ActivePane.ID == s.AgyPane && s.ActivePane.PID == s.AgyPID && !s.ActivePane.Dead
}

func (s Session) CheckAgyPane(ctx context.Context, r Runner) bool {
	out, err := r.Run(ctx, "display-message", "-p", "-t", s.ID+":", "#{session_id}:#{pane_id}:#{pane_dead}:#{pane_pid}")
	return err == nil && strings.TrimSpace(out) == s.ID+":"+s.AgyPane+":0:"+s.AgyPID
}

const paneFmt = "#{session_name}\t#{pane_id}\t#{&&:#{pane_active},#{window_active}}\t#{pane_current_command}\t#{pane_current_path}\t#{pane_dead}\t#{pane_tty}\t#{pane_pid}"

// noServer 判斷「tmux server 沒在跑」，這不是錯誤，只是沒有 session。
func noServer(err error) bool {
	s := err.Error()
	return strings.Contains(s, "no server running") || strings.Contains(s, "error connecting to") || strings.Contains(s, "No such file or directory")
}

// ListSessions 列出所有 session，並把每個 session 的 active pane 掛上去。
func ListSessions(ctx context.Context, r Runner) ([]Session, error) {
	out, err := r.Run(ctx, "list-sessions", "-F", sessionFmt)
	if err != nil {
		if noServer(err) {
			return nil, nil
		}
		return nil, err
	}
	sessions := ParseSessions(out)
	pout, err := r.Run(ctx, "list-panes", "-a", "-F", paneFmt)
	if err == nil {
		panes := ParsePanes(pout)
		for i := range sessions {
			for j := range panes {
				if panes[j].Session == sessions[i].Name && panes[j].Active {
					p := panes[j]
					sessions[i].ActivePane = &p
				}
			}
		}
	}
	return sessions, nil
}

// ListPanes 列出所有 pane。
func ListPanes(ctx context.Context, r Runner) ([]Pane, error) {
	out, err := r.Run(ctx, "list-panes", "-a", "-F", paneFmt)
	if err != nil {
		if noServer(err) {
			return nil, nil
		}
		return nil, err
	}
	return ParsePanes(out), nil
}

// ParseSessions 解析 list-sessions 輸出。
func ParseSessions(out string) []Session {
	var res []Session
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 9 {
			continue
		}
		s := Session{ID: f[0], Name: f[1], Created: unix(f[2]), Activity: unix(f[3]), Managed: f[5], Profile: f[6], Tool: f[7]}
		s.Attached, _ = strconv.Atoi(f[4])
		s.Windows, _ = strconv.Atoi(f[8])
		if len(f) >= 10 {
			s.Ready = f[9]
		}
		if len(f) >= 11 {
			s.LaunchToken = f[10]
		}
		if len(f) >= 13 {
			s.DCNickname, s.DCTitle = f[11], f[12]
		}
		if len(f) >= 14 {
			s.DCCreated = f[13]
		}
		if len(f) >= 19 {
			s.AgyPane, s.AgyRun, s.ManagedName, s.ManagedSchema, s.AgyPID = f[14], f[15], f[16], f[17], f[18]
		}
		res = append(res, s)
	}
	return res
}

// ParsePanes 解析 list-panes 輸出。
func ParsePanes(out string) []Pane {
	var res []Pane
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 6 {
			continue
		}
		p := Pane{Session: f[0], ID: f[1], Active: f[2] == "1", Command: f[3], Path: f[4], Dead: f[5] == "1"}
		if len(f) >= 7 {
			p.TTY = f[6]
		}
		if len(f) >= 8 {
			p.PID = f[7]
		}
		res = append(res, p)
	}
	return res
}

func unix(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// NewSessionSpec 描述要建立的 session；Argv 直接交給 tmux exec，不經 shell。
type NewSessionSpec struct {
	Name    string
	Dir     string
	Env     []string // KEY=VALUE
	Argv    []string
	Options map[string]string // 建立後 set-option 的 session 選項
}

// LocalSessionPrefix 讓清單在重啟後仍能辨識本地 Codex 開的終端機。
const LocalSessionPrefix = "dc-local-"

// NewSession 建立 detached session 並回傳 session id（$N）。
func NewSession(ctx context.Context, r Runner, spec NewSessionSpec) (string, error) {
	args := []string{"new-session", "-d", "-P", "-F", "#{session_id}", "-s", spec.Name, "-c", spec.Dir}
	for _, e := range spec.Env {
		args = append(args, "-e", e)
	}
	// tmux 3.x：-- 之後的多個參數會被直接 execvp，不經 /bin/sh。
	args = append(args, "--")
	args = append(args, spec.Argv...)
	out, err := r.Run(ctx, args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if !strings.HasPrefix(id, "$") {
		return "", fmt.Errorf("tmux 未回傳 session id：%q", id)
	}
	for k, v := range spec.Options {
		if _, err := r.Run(ctx, "set-option", "-q", "-t", id, k, v); err != nil {
			return id, err
		}
	}
	return id, nil
}

// HasSession 以精確名稱（=name）檢查 session 是否存在。
func HasSession(ctx context.Context, r Runner, name string) bool {
	_, err := r.Run(ctx, "has-session", "-t", "="+name)
	return err == nil
}

// CapturePane 取 pane 目前畫面文字（錯誤回報用）。
func CapturePane(ctx context.Context, r Runner, target string) string {
	out, _ := r.Run(ctx, "capture-pane", "-p", "-t", target)
	return strings.TrimSpace(out)
}

// CaptureVisible 取 pane 目前可見畫面並回傳錯誤；用來判定燈號時不能把「抓不到」當成「畫面是空的」。
// target 用 pane id（%N），在同一 tmux server 內唯一，不會有 session 名稱前綴比對的問題。
func CaptureVisible(ctx context.Context, r Runner, target string) (string, error) {
	return r.Run(ctx, "capture-pane", "-p", "-t", target)
}

// KillSession 以 id 刪除 session（清理用，失敗不回報）。
func KillSession(ctx context.Context, r Runner, id string) {
	_, _ = r.Run(ctx, "kill-session", "-t", id)
}

// KillSessionChecked 以 id（$N）刪除 session 並回報錯誤；封存要知道有沒有真的結束，才能決定要不要留紀錄。
// 只接受 $N 形式：名稱會有前綴比對問題，呼叫端也必須先從 ListSessions 結果驗證過這個 id。
func KillSessionChecked(ctx context.Context, r Runner, id string) error {
	if !sessionIDRe.MatchString(id) {
		return fmt.Errorf("tmux session id 格式不合法：%q", id)
	}
	_, err := r.Run(ctx, "kill-session", "-t", id)
	return err
}

var sessionIDRe = regexp.MustCompile(`^\$[0-9]{1,9}$`)

// LaunchHelperPrefix 是網頁新開 Codex 時，dev-console 讓 aiuse 在裡面跑的臨時 helper session 名稱前綴（dc-launch-<12 位 hex token>）。
const LaunchHelperPrefix = "dc-launch-"

var launchHelperRe = regexp.MustCompile(`^dc-launch-[0-9a-f]{12}$`)

// IsLaunchHelper 判斷 session 是否為 dev-console 自己建的臨時 helper：名稱完全符合 dc-launch-<12 位小寫 hex>
// 且帶 @dc_created=1，兩者都要成立。總覽不列它（它只活到認領＋觀察期結束，列出來會被算進「未知」）；
// 使用者自己取了相近名稱、但不是本服務建的 session（沒有 @dc_created）照常顯示。
func IsLaunchHelper(s Session) bool {
	return s.DCCreated == "1" && launchHelperRe.MatchString(s.Name)
}

// IsSessionID 判斷字串是否為 tmux session id（$N）；要對 session 下指令的呼叫端用它擋掉名稱形式的目標。
func IsSessionID(id string) bool { return sessionIDRe.MatchString(id) }

// TitleOn 是 @dc_title 的「dev-console 正在管 tab 標題」值；清空中的值為 "clearing:<unix 秒>"。
const TitleOn = "on"

// titleClearingPrefix 標記「已推送空標題、等下一輪再 unset」。
const titleClearingPrefix = "clearing:"

// titleClearDelay 是推送空標題後多久才 unset：太早 unset，tmux 還沒把空標題送到 iTerm2，tab 會停在舊暱稱
// （2026-10-26 iTerm2 實測：直接 unset 後 tab 維持舊標題；先送空標題，iTerm2 會回到預設名稱）。
const titleClearDelay = 2 * time.Second

// SyncTitle 讓 session 層的 iTerm2 tab 標題跟暱稱一致；只對 dev-console 設過暱稱的 session 動手。
//
//	有暱稱：set-titles on、set-titles-string '#{@dc_nickname}'、@dc_nickname=暱稱。標題字串只引用 option，
//	        暱稱裡的 #(...)／#{...} 不會被 tmux 展開（實測 3.7c）。
//	清空：先把 @dc_nickname 設成空字串（tmux 送空標題，iTerm2 回到預設名稱），titleClearDelay 後再 unset 三個
//	      option 回到全域預設。沒設過暱稱的 session（@dc_title 為空）完全不動。
//
// 以 session id（$N）為目標，不用 =名稱：tmux 的 =名稱 精確比對只在 session 目標指令有效，
// set-option／display-message 這類以 pane 為目標的指令要寫成 =名稱: 才找得到，寫錯時 -q 會默默失敗。
func SyncTitle(ctx context.Context, r Runner, s Session, nickname string, now time.Time) error {
	if !sessionIDRe.MatchString(s.ID) {
		return nil
	}
	set := func(args ...string) error {
		_, err := r.Run(ctx, append([]string{"set-option", "-t", s.ID}, args...)...)
		return err
	}
	if nickname != "" {
		if s.DCTitle == TitleOn && s.DCNickname == nickname {
			return nil
		}
		for _, kv := range [][]string{{"@dc_nickname", nickname}, {"set-titles-string", "#{@dc_nickname}"}, {"set-titles", "on"}, {"@dc_title", TitleOn}} {
			if err := set(kv...); err != nil {
				return err
			}
		}
		return nil
	}
	switch {
	case s.DCTitle == TitleOn:
		if err := set("@dc_nickname", ""); err != nil {
			return err
		}
		return set("@dc_title", titleClearingPrefix+strconv.FormatInt(now.Unix(), 10))
	case strings.HasPrefix(s.DCTitle, titleClearingPrefix):
		since, err := strconv.ParseInt(strings.TrimPrefix(s.DCTitle, titleClearingPrefix), 10, 64)
		if err == nil && now.Sub(time.Unix(since, 0)) < titleClearDelay {
			return nil
		}
		for _, k := range []string{"set-titles", "set-titles-string", "@dc_nickname", "@dc_title"} {
			if err := set("-u", k); err != nil {
				return err
			}
		}
	}
	return nil
}

// webKeys 是終端機頁按鍵列可送的鍵：API 鍵名 → tmux send-keys 鍵名。只有這 13 個，
// 不接受任意字串、不用 -l 送文字（按鍵列只解決「手機鍵盤沒有方向鍵／Esc」，不是遠端輸入通道）。
// 鍵名都不以 ";" 結尾（tmux 以 argv 執行時，結尾是分號的參數會被當成指令分隔）。
var webKeys = map[string]string{
	"esc":    "Escape",
	"tab":    "Tab",
	"btab":   "BTab",
	"up":     "Up",
	"down":   "Down",
	"left":   "Left",
	"right":  "Right",
	"enter":  "Enter",
	"1":      "1",
	"2":      "2",
	"3":      "3",
	"4":      "4",
	"ctrl-c": "C-c",
}

// WebKey 把 API 鍵名換成 tmux 鍵名；不在白名單回 false。
func WebKey(name string) (string, bool) {
	k, ok := webKeys[name]
	return k, ok
}

// SendWebKey 對 session id（$N）的作用中 pane 送一個白名單鍵。
// 目標只收 $N：名稱會有前綴比對問題，且 send-keys 的 -t 是 pane 目標，=名稱 會找不到；
// 呼叫端必須先從當下的 ListSessions 以精確名稱解出 id。
func SendWebKey(ctx context.Context, r Runner, sessionID, webKey string) error {
	if !sessionIDRe.MatchString(sessionID) {
		return fmt.Errorf("tmux session id 格式不合法：%q", sessionID)
	}
	key, ok := webKeys[webKey]
	if !ok {
		return fmt.Errorf("不在白名單的鍵：%q", webKey)
	}
	_, err := r.Run(ctx, "send-keys", "-t", sessionID, key)
	return err
}

// Agy 判斷與操作由同一次 tmux 伺服器指令完成，無法送入被切換或重建的 pane。
func agyPaneCondition(s Session) string {
	return "#{==:#{session_id}:#{pane_id}:#{pane_dead}:#{pane_pid}," + s.ID + ":" + s.AgyPane + ":0:" + s.AgyPID + "}"
}

func SendAgyWebKey(ctx context.Context, r Runner, s Session, webKey string) error {
	key, ok := WebKey(webKey)
	if !ok || !s.IsManagedAgy() || !IsSessionID(s.ID) {
		return ErrScrollStateChanged
	}
	plan := &ScrollPlan{Cond: agyPaneCondition(s), Cmds: "send-keys -t " + s.AgyPane + " " + key}
	out, err := r.Run(ctx, AtomicScrollArgs(s.ID, plan)...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != scrollOKMark {
		return ErrScrollStateChanged
	}
	return nil
}

// 捲動動作（ADR 0009）：按鍵列的 ▲／▼ 用翻頁，手機手指滑動用逐列。只有這 4 個，不接受任意字串。
const (
	ScrollPageUp   = "page-up"
	ScrollPageDown = "page-down"
	ScrollLineUp   = "line-up"
	ScrollLineDown = "line-down"
)

// MaxScrollLines 是逐列捲動一次請求的上限；前端滑動距離超過就分多次送。
// 上限讓一個請求最多產生 30 個滾輪事件，避免一次送出大量序列卡住程式或 tmux。
const MaxScrollLines = 30

// ErrScrollUnsupported 表示目前畫面沒有安全的捲動方式（例如全螢幕程式沒開滑鼠回報、或 pane 停在其他 tmux 模式）。
// 這時寧可不捲，也不把滾輪跳脫序列當文字塞進去。
var ErrScrollUnsupported = errors.New("目前畫面不支援這種捲動")

// sgrWheelCommands 是「沒開滑鼠回報也會解析 SGR 滾輪序列」且已實測的全螢幕程式（pane_current_command）。
// Codex 0.170.0 的 mouse_any_flag=0，但收到 ESC[<64;x;yM 會捲一列、輸入框無殘字（2026-11 實測）；
// 其他沒開滑鼠回報的程式（vim、less…）收到同樣位元組可能當成按鍵或文字，所以不在名單就不送。
var sgrWheelCommands = map[string]bool{"codex": true}

// ErrScrollStateChanged 表示讀完 pane 旗標到送出之間畫面變了（程式結束、切了視窗、進出 copy-mode），
// tmux 端的條件不再成立，所以什麼都沒送。
var ErrScrollStateChanged = errors.New("畫面剛改變，這次捲動沒有送出")

// PaneScrollState 是決定捲動方式所需的 pane 旗標（display-message 取得）。
type PaneScrollState struct {
	Alternate bool   // alternate_on：全螢幕程式（Claude／Codex）自己管捲動，tmux 沒有 scrollback 可捲
	MouseAny  bool   // mouse_any_flag：程式要求了滑鼠回報
	MouseSGR  bool   // mouse_sgr_flag：滑鼠回報用 SGR 編碼
	InMode    bool   // pane_in_mode：pane 正在 tmux 模式（copy-mode 等）
	Mode      string // pane_mode
	History   int    // history_size：tmux scrollback 列數
	Width     int
	Height    int
	PaneID    string // pane_id（%N）：送出時鎖定這個 pane，並在 tmux 端確認它仍是作用中的 pane
	Command   string // pane_current_command
}

const scrollStateFmt = "#{alternate_on}\t#{mouse_any_flag}\t#{mouse_sgr_flag}\t#{pane_in_mode}\t#{pane_mode}\t#{history_size}\t#{pane_width}\t#{pane_height}\t#{pane_id}\t#{pane_current_command}"

var paneIDRe = regexp.MustCompile(`^%[0-9]{1,9}$`)

// ParseScrollState 解析 scrollStateFmt 的輸出。
func ParseScrollState(out string) (PaneScrollState, error) {
	f := strings.SplitN(strings.TrimRight(out, "\n"), "\t", 10)
	if len(f) != 10 || !paneIDRe.MatchString(f[8]) {
		return PaneScrollState{}, fmt.Errorf("pane 狀態格式不對：%q", out)
	}
	st := PaneScrollState{Alternate: f[0] == "1", MouseAny: f[1] == "1", MouseSGR: f[2] == "1", InMode: f[3] == "1", Mode: f[4], PaneID: f[8], Command: f[9]}
	st.History, _ = strconv.Atoi(f[5])
	st.Width, _ = strconv.Atoi(f[6])
	st.Height, _ = strconv.Atoi(f[7])
	return st, nil
}

// ValidScroll 檢查動作與次數：翻頁只能 1 次（count 0 視為 1），逐列 1～MaxScrollLines。回傳正規化後的次數。
func ValidScroll(action string, count int) (int, bool) {
	switch action {
	case ScrollPageUp, ScrollPageDown:
		if count == 0 || count == 1 {
			return 1, true
		}
	case ScrollLineUp, ScrollLineDown:
		if count >= 1 && count <= MaxScrollLines {
			return count, true
		}
	}
	return 0, false
}

// ScrollPlan 是一次捲動要在 tmux 端原子執行的內容：Cond 是 tmux format 條件（對 session 的作用中 pane 求值），
// Cmds 是條件成立時執行的 tmux 指令串。兩者都只由常數、pane id（已驗證 %N）與整數組成，不含使用者字串。
type ScrollPlan struct {
	Cond   string
	Cmds   string
	Method string
}

// sgrWheelCond 是「程式會解析 SGR 滾輪」的 tmux format：開了 SGR 滑鼠回報，或是已實測名單內的程式。
func sgrWheelCond() string {
	c := "#{&&:#{mouse_any_flag},#{mouse_sgr_flag}}"
	for _, name := range sortedKeys(sgrWheelCommands) {
		c = "#{||:" + c + ",#{==:#{pane_current_command}," + name + "}}"
	}
	return c
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// allOf 把多個 format 條件以 && 串起來。
func allOf(conds ...string) string {
	c := conds[len(conds)-1]
	for i := len(conds) - 2; i >= 0; i-- {
		c = "#{&&:" + conds[i] + "," + c + "}"
	}
	return c
}

// hexBytes 把位元組寫成 send-keys -H 的參數：避開 tmux 指令字串裡 ESC 與引號的跳脫問題。
func hexBytes(b string) string {
	parts := make([]string, len(b))
	for i := 0; i < len(b); i++ {
		parts[i] = fmt.Sprintf("%02x", b[i])
	}
	return strings.Join(parts, " ")
}

// PlanScroll 依讀到的 pane 旗標決定送法，純函式方便測試。回傳 nil 表示不需要動作（例如已在底部）。
//
//	tmux copy-mode 中：用 copy-mode 自己的捲動指令（send-keys -X），不送任何位元組給程式；其他 tmux 模式不支援。
//	全螢幕程式：翻頁送 PPage／NPage（Claude、Codex 實測都有效）；逐列送 SGR 滾輪序列，
//	            只在程式開了 SGR 滑鼠回報、或在已實測的 sgrWheelCommands 名單時才送。
//	一般 shell（非全螢幕）：往上捲進入 copy-mode -e（捲回底部自動離開），往下捲且不在 copy-mode＝已在底部，不動作。
//
// 每個計畫的 Cond 都把「這次選這種送法的理由」再寫成 tmux 條件（含 pane id 仍是作用中 pane），
// 送出前由 tmux server 在同一個指令內重新判斷，讀旗標之後畫面變了就不送。
func PlanScroll(st PaneScrollState, action string, count int) (*ScrollPlan, error) {
	if !paneIDRe.MatchString(st.PaneID) {
		return nil, fmt.Errorf("pane id 格式不合法：%q", st.PaneID)
	}
	up := action == ScrollPageUp || action == ScrollLineUp
	page := action == ScrollPageUp || action == ScrollPageDown
	p := st.PaneID
	samePane := "#{==:#{pane_id}," + p + "}"
	copyCmd := func() string {
		switch {
		case page && up:
			return "send-keys -t " + p + " -X page-up"
		case page:
			return "send-keys -t " + p + " -X page-down"
		case up:
			return "send-keys -t " + p + " -X -N " + strconv.Itoa(count) + " scroll-up"
		default:
			return "send-keys -t " + p + " -X -N " + strconv.Itoa(count) + " scroll-down"
		}
	}
	if st.InMode {
		if st.Mode != "copy-mode" {
			return nil, ErrScrollUnsupported
		}
		return &ScrollPlan{Cond: allOf(samePane, "#{==:#{pane_mode},copy-mode}"), Cmds: copyCmd(), Method: "copy-mode"}, nil
	}
	notInMode := "#{?pane_in_mode,0,1}"
	if st.Alternate {
		if page {
			key := "NPage"
			if up {
				key = "PPage"
			}
			return &ScrollPlan{Cond: allOf(samePane, notInMode, "#{alternate_on}"), Cmds: "send-keys -t " + p + " " + key, Method: "page-key"}, nil
		}
		if !(st.MouseAny && st.MouseSGR) && !sgrWheelCommands[st.Command] {
			return nil, ErrScrollUnsupported
		}
		// 滾輪事件座標取 pane 中央（1 起算）；64＝滾輪上、65＝滾輪下。
		btn := 65
		if up {
			btn = 64
		}
		ev := fmt.Sprintf("\x1b[<%d;%d;%dM", btn, max(1, st.Width/2+1), max(1, st.Height/2+1))
		return &ScrollPlan{
			Cond:   allOf(samePane, notInMode, "#{alternate_on}", sgrWheelCond()),
			Cmds:   "send-keys -t " + p + " -H " + hexBytes(strings.Repeat(ev, count)),
			Method: "sgr-wheel",
		}, nil
	}
	if !up || st.History == 0 {
		return nil, nil
	}
	return &ScrollPlan{
		Cond:   allOf(samePane, notInMode, "#{?alternate_on,0,1}", "#{?history_size,1,0}"),
		Cmds:   "copy-mode -e -t " + p + " ; " + copyCmd(),
		Method: "copy-mode",
	}, nil
}

// 原子送出時 tmux 回傳的標記：條件成立並執行完回 ok，不成立回 skip。
const (
	scrollOKMark   = "dc-scroll-ok"
	scrollSkipMark = "dc-scroll-skip"
)

// AtomicScrollArgs 組出單一次 tmux 呼叫：if-shell -F 在 server 內對 session 的作用中 pane 求值條件並執行，
// 中間不會插入其他指令，避免「讀到全螢幕＋滑鼠回報 → 程式剛結束 → 滾輪序列變成 shell 殘字」或送到別的 pane。
func AtomicScrollArgs(sessionID string, plan *ScrollPlan) []string {
	return []string{"if-shell", "-F", "-t", sessionID, plan.Cond, plan.Cmds + " ; display-message -p " + scrollOKMark, "display-message -p " + scrollSkipMark}
}

// SendScroll 對 session id（$N）的作用中 pane 捲動；目標規則同 SendWebKey。回傳實際用的方式（寫 log 用）。
// 先讀 pane 旗標選送法，再以 AtomicScrollArgs 一次呼叫「重新判斷＋送出」；tmux 回 skip 時回 ErrScrollStateChanged。
func SendScroll(ctx context.Context, r Runner, sessionID, action string, count int) (string, error) {
	return sendScroll(ctx, r, sessionID, action, count, nil)
}

func SendAgyScroll(ctx context.Context, r Runner, s Session, action string, count int) (string, error) {
	if !s.IsManagedAgy() || !IsSessionID(s.ID) {
		return "", ErrScrollStateChanged
	}
	return sendScroll(ctx, r, s.ID, action, count, &s)
}

func sendScroll(ctx context.Context, r Runner, sessionID, action string, count int, agy *Session) (string, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return "", fmt.Errorf("tmux session id 格式不合法：%q", sessionID)
	}
	n, ok := ValidScroll(action, count)
	if !ok {
		return "", fmt.Errorf("不支援的捲動：%q×%d", action, count)
	}
	out, err := r.Run(ctx, "display-message", "-p", "-t", sessionID, scrollStateFmt)
	if err != nil {
		return "", err
	}
	st, err := ParseScrollState(out)
	if err != nil {
		return "", err
	}
	if agy != nil && st.PaneID != agy.AgyPane {
		return "", ErrScrollStateChanged
	}
	plan, err := PlanScroll(st, action, n)
	if err != nil {
		return "", err
	}
	if plan == nil {
		return "noop", nil
	}
	if agy != nil {
		plan.Cond = allOf(plan.Cond, agyPaneCondition(*agy))
	}
	res, err := r.Run(ctx, AtomicScrollArgs(sessionID, plan)...)
	if err != nil {
		return plan.Method, err
	}
	switch strings.TrimSpace(res) {
	case scrollOKMark:
		return plan.Method, nil
	case scrollSkipMark:
		return plan.Method, ErrScrollStateChanged
	default:
		return plan.Method, fmt.Errorf("tmux 回應不符預期：%q", res)
	}
}
