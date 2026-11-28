package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/chiyum/remote-console/internal/tmux"
)

// surviveTmux 模擬「helper（$7）裡的 aiuse 建出 Codex session（$9）後就結束」，再模擬 $9 在觀察期間的命運：
//   - deadAfter > 0：第 deadAfter 次查 $9 的 pane 狀態時回報已結束（exit deadStatus），畫面為 screen。
//   - vanish：$9 一被查就不在（display-message 報錯），模擬 session 被整個刪掉。
//   - 兩者皆否：一直活著。
//
// helper pane 第一次被問就回報 exit 0，所以舊版（無 token）的相容路徑也走得到。
type surviveTmux struct {
	mu         sync.Mutex
	calls      [][]string
	token      string
	withToken  bool
	deadAfter  int
	deadStatus string
	vanish     bool
	screen     string
	helperOut  string
	// flakyAt：第 flakyAt 次查 $9 時 display-message 暫時失敗（session 其實還活著）。
	flakyAt int
	polls   int
	killed  bool
}

const surviveSessionName = "aiuse-codex-team-20261129T000000Z-abcdef"

func (f *surviveTmux) Run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, args)
	target := ""
	for i, a := range args {
		if a == "-t" && i+1 < len(args) {
			target = args[i+1]
		}
	}
	switch args[0] {
	case "new-session":
		for i, a := range args {
			if a == "-s" && i+1 < len(args) {
				f.token = strings.TrimPrefix(args[i+1], "dc-launch-")
			}
		}
		return "$7\n", nil
	case "list-sessions":
		if f.token == "" {
			return "", nil
		}
		tok := ""
		if f.withToken {
			tok = f.token
		}
		now := time.Now().Unix()
		return fmt.Sprintf("$9\t%s\t%d\t%d\t0\tcodex-direct-v1\tteam\tcodex\t1\t1\t%s\n", surviveSessionName, now, now, tok), nil
	case "has-session":
		if target == "$9" && (f.vanish || f.killed) {
			return "", fmt.Errorf("can't find session: %s", target)
		}
		return "", nil
	case "display-message":
		if target == "$7" {
			return "1:0\n", nil
		}
		if target != "$9" || f.vanish || f.killed {
			return "", fmt.Errorf("can't find session: %s", target)
		}
		f.polls++
		if f.polls == f.flakyAt {
			return "", fmt.Errorf("tmux display-message: signal: killed")
		}
		if f.deadAfter > 0 && f.polls >= f.deadAfter {
			return "$9:1:" + f.deadStatus + "\n", nil
		}
		return "$9:0:\n", nil
	case "capture-pane":
		if target == "$9" {
			return f.screen, nil
		}
		return f.helperOut, nil
	case "kill-session":
		if target == "$9" {
			f.killed = true
		}
	}
	return "", nil
}

// remainOnExit 依序回傳對 $9 設過的 remain-on-exit 值。
func (f *surviveTmux) remainOnExit() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var vals []string
	for _, c := range f.calls {
		if c[0] == "set-option" && len(c) == 6 && c[3] == "$9" && c[4] == "remain-on-exit" {
			vals = append(vals, c[5])
		}
	}
	return vals
}

func (f *surviveTmux) killedTargets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ts []string
	for _, c := range f.calls {
		if c[0] == "kill-session" {
			ts = append(ts, c[len(c)-1])
		}
	}
	return ts
}

func newSurviveLauncher(t *testing.T, ft *surviveTmux, wait time.Duration) *Launcher {
	t.Helper()
	l := newLaunchTestLauncher(t, &claimTmux{}, "team")
	l.Tmux = ft
	l.CodexSurvive = wait
	return l
}

// 觀察期間 Codex 就結束：回 LaunchFailure（最後畫面＋結束碼），只刪本次認領的 $9，不還原成 off（session 已刪）。
// 新版（帶 token）與舊版（無 token、靠 helper exit 0）兩條認領路徑都要做到。
func TestLaunchCodexEarlyExitReturnsScreenAndExitCode(t *testing.T) {
	for _, withToken := range []bool{true, false} {
		t.Run(fmt.Sprintf("token=%v", withToken), func(t *testing.T) {
			ft := &surviveTmux{withToken: withToken, deadAfter: 2, deadStatus: "1", screen: "Error: 登入已失效\n請重新登入   \n\n\nPane is dead (status 1, Sun Nov 29 01:02:13 2026)\n"}
			l := newSurviveLauncher(t, ft, 3*time.Second)
			res, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
			var lf *LaunchFailure
			if !errors.As(err, &lf) {
				t.Fatalf("應回 LaunchFailure，實際 %+v %v", res, err)
			}
			if lf.ExitCode != "1" || lf.LastScreen != "Error: 登入已失效\n請重新登入" {
				t.Fatalf("結束碼或畫面不符：%+v", lf)
			}
			if got := ft.remainOnExit(); len(got) != 1 || got[0] != "on" {
				t.Fatalf("應只在認領時設 remain-on-exit on：%v", got)
			}
			kills := ft.killedTargets()
			if !contains(kills, "$9") || !contains(kills, "$7") {
				t.Fatalf("應刪掉本次認領的 session 與 helper：%v", kills)
			}
			for _, k := range kills {
				if k != "$9" && k != "$7" {
					t.Fatalf("不應刪除其他目標：%v", kills)
				}
			}
		})
	}
}

// 撐過觀察期：照常回 termUrl，remain-on-exit 先 on 後還原 off，不刪 session。
func TestLaunchCodexSurvivesRestoresRemainOnExit(t *testing.T) {
	for _, withToken := range []bool{true, false} {
		t.Run(fmt.Sprintf("token=%v", withToken), func(t *testing.T) {
			ft := &surviveTmux{withToken: withToken}
			l := newSurviveLauncher(t, ft, 300*time.Millisecond)
			start := time.Now()
			res, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
			if err != nil || res.Name != surviveSessionName || res.TermURL != "/term/?arg="+surviveSessionName {
				t.Fatalf("存活應照常認領：%+v %v", res, err)
			}
			if time.Since(start) < 300*time.Millisecond {
				t.Fatalf("應觀察滿 CodexSurvive 才回，只等了 %s", time.Since(start))
			}
			if got := ft.remainOnExit(); fmt.Sprint(got) != "[on off]" {
				t.Fatalf("remain-on-exit 應先 on 後還原 off：%v", got)
			}
			if contains(ft.killedTargets(), "$9") {
				t.Fatal("存活的 session 不應被刪")
			}
		})
	}
}

// session 在觀察期間整個不見：沒有 pane 可擷取，改帶 helper 畫面（aiuse 的錯誤訊息），結束碼不明。
func TestLaunchCodexVanishedDuringWatch(t *testing.T) {
	ft := &surviveTmux{withToken: true, vanish: true, helperOut: "錯誤：驗證失敗；已清理本次新 session。\n"}
	l := newSurviveLauncher(t, ft, time.Second)
	_, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
	var lf *LaunchFailure
	if !errors.As(err, &lf) || lf.ExitCode != "" || lf.LastScreen != "錯誤：驗證失敗；已清理本次新 session。" {
		t.Fatalf("應回結束碼不明＋helper 畫面：%#v %v", lf, err)
	}
	if contains(ft.killedTargets(), "$9") {
		t.Fatal("已不存在的 session 不應再下 kill")
	}
}

// 觀察期間某次查詢暫時失敗、session 其實還活著：不能回「被關閉」，期滿照常認領並還原 remain-on-exit。
func TestLaunchCodexTransientProbeErrorStillClaims(t *testing.T) {
	ft := &surviveTmux{withToken: true, flakyAt: 1}
	l := newSurviveLauncher(t, ft, 500*time.Millisecond)
	res, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
	if err != nil || res.Name != surviveSessionName {
		t.Fatalf("查詢暫時失敗不應判成被關閉：%+v %v", res, err)
	}
	if got := ft.remainOnExit(); fmt.Sprint(got) != "[on off]" {
		t.Fatalf("remain-on-exit 應還原 off：%v", got)
	}
	if contains(ft.killedTargets(), "$9") {
		t.Fatal("活著的 session 不應被刪")
	}
}

// 觀察期間 Codex 已死、瀏覽器剛好斷線：仍要照提早結束處理（刪掉），不能只把 remain-on-exit 設回 off 留下殭屍。
func TestLaunchCodexCancelledAfterDeathKills(t *testing.T) {
	ft := &surviveTmux{withToken: true, deadAfter: 1, deadStatus: "5", screen: "boom\n"}
	l := newSurviveLauncher(t, ft, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 認領前就已斷線：觀察的第一步就走取消路徑
	watch := l.beginSurviveWatch(ctx, mustSession(t, ft), "$7")
	err := watch()
	var lf *LaunchFailure
	if !errors.As(err, &lf) || lf.ExitCode != "5" || !contains(ft.killedTargets(), "$9") {
		t.Fatalf("已死的 session 應被刪除並回 LaunchFailure：%#v %v %v", lf, err, ft.killedTargets())
	}
}

func mustSession(t *testing.T, ft *surviveTmux) tmux.Session {
	t.Helper()
	ft.token = "abc"
	ss, _ := tmux.ListSessions(context.Background(), ft)
	if len(ss) != 1 {
		t.Fatalf("假 tmux 應列出一個 session：%v", ss)
	}
	return ss[0]
}

// CodexSurvive=0（測試與舊行為）：完全不碰 remain-on-exit，認領即回。
func TestLaunchCodexNoWatchWhenDisabled(t *testing.T) {
	ft := &surviveTmux{withToken: true, deadAfter: 1, deadStatus: "1"}
	l := newSurviveLauncher(t, ft, 0)
	res, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
	if err != nil || res.Name != surviveSessionName {
		t.Fatalf("不觀察時應照常認領：%+v %v", res, err)
	}
	if got := ft.remainOnExit(); len(got) != 0 {
		t.Fatalf("不觀察時不應設 remain-on-exit：%v", got)
	}
}

// 瀏覽器在觀察期間斷線（ctx 取消）：回 ctx 錯誤，且仍把 remain-on-exit 還原成 off。
func TestLaunchCodexWatchCancelledRestores(t *testing.T) {
	ft := &surviveTmux{withToken: true}
	l := newSurviveLauncher(t, ft, 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err := l.Launch(ctx, LaunchRequest{Tool: "codex", Profile: "team"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("應回 ctx 錯誤：%v", err)
	}
	if got := ft.remainOnExit(); fmt.Sprint(got) != "[on off]" {
		t.Fatalf("取消後仍應還原 off：%v", got)
	}
}

// aiuse 自己失敗（helper 結束但沒有 ready session）也是 LaunchFailure：畫面是 helper 輸出、結束碼是 helper 的。
func TestLaunchCodexHelperFailureIsStructured(t *testing.T) {
	ft := &claimTmux{deadAfter: 0, deadStatus: "3"}
	l := newLaunchTestLauncher(t, ft, "team")
	_, err := l.Launch(context.Background(), LaunchRequest{Tool: "codex", Profile: "team"})
	var lf *LaunchFailure
	if !errors.As(err, &lf) || lf.ExitCode != "3" || !strings.Contains(lf.Message, "exit 3") {
		t.Fatalf("aiuse 失敗應回結構化錯誤：%#v %v", lf, err)
	}
}

// 422 回應格式：exitCode 是數字或 null，lastScreen 原文（JSON 字串，前端以 textContent 呈現）。
func TestLaunchErrorResponseFormat(t *testing.T) {
	decode := func(body any) map[string]any {
		raw, _ := json.Marshal(body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	code, body := launchErrorResponse(&LaunchFailure{Message: "沒開起來", ExitCode: "1", LastScreen: "<b>x</b>"})
	m := decode(body)
	if code != http.StatusUnprocessableEntity || m["error"] != "沒開起來" || m["exitCode"] != float64(1) || m["lastScreen"] != "<b>x</b>" || len(m) != 3 {
		t.Fatalf("格式不符：%d %v", code, m)
	}
	code, body = launchErrorResponse(&LaunchFailure{Message: "不見了"})
	m = decode(body)
	if v, ok := m["exitCode"]; code != http.StatusUnprocessableEntity || !ok || v != nil || m["lastScreen"] != "" {
		t.Fatalf("結束碼不明應為 null：%d %v", code, m)
	}
	if code, _ := launchErrorResponse(errors.New("x")); code != http.StatusInternalServerError {
		t.Fatalf("一般錯誤應為 500：%d", code)
	}
}

// 最後畫面只留尾端 80 列、8KB，切在 UTF-8 字元邊界，去掉尾端空白。
func TestTailScreenLimits(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "第%03d列  \n", i)
	}
	got := tailScreen(b.String() + "\n\n")
	lines := strings.Split(got, "\n")
	if len(lines) != maxLastScreenLines || lines[len(lines)-1] != "第199列" || lines[0] != "第120列" {
		t.Fatalf("列數或內容不符：%d 列，首 %q 末 %q", len(lines), lines[0], lines[len(lines)-1])
	}
	if got := stripDeadBanner("err\n\n\nPane is dead (status 2, Sun Nov 29 01:02:13 2026)\n"); got != "err\n\n" {
		t.Fatalf("應去掉 tmux 橫幅：%q", got)
	}
	if got := stripDeadBanner("Pane is dead is my output\n"); got != "Pane is dead is my output" {
		t.Fatalf("不是 tmux 橫幅格式就不該刪：%q", got)
	}
	long := tailScreen(strings.Repeat("中", 5000))
	if len(long) > maxLastScreenBytes || !utf8.ValidString(long) {
		t.Fatalf("超過 8KB 或切壞字元：%d", len(long))
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
