package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/chiyum/remote-console/internal/tmux"
)

// isoTmux 只對本測試自己的 tmux server（-L <name>）下指令，並清掉 TMUX／TMUX_PANE（理由同 tmux 套件的 isoRunner）：
// 測試若在 tmux 裡跑，tmux 會優先用 $TMUX 指到使用者正在用的 server。
type isoTmux struct{ name string }

func (r isoTmux) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-L", r.name, "-f", "/dev/null"}, args...)...)
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "TMUX=") && !strings.HasPrefix(e, "TMUX_PANE=") {
			env = append(env, e)
		}
	}
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// newIsoSurviveTmux 起一個只給本測試用的 tmux server；收尾只 kill 這個 -L server 並刪它的 socket。
func newIsoSurviveTmux(t *testing.T) isoTmux {
	t.Helper()
	if testing.Short() {
		t.Skip("short 模式略過真 tmux 測試")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("沒有 tmux")
	}
	r := isoTmux{name: fmt.Sprintf("dc-survivetest-%d", os.Getpid())}
	t.Cleanup(func() {
		sock, _ := r.Run(context.Background(), "display-message", "-p", "#{socket_path}")
		_, _ = r.Run(context.Background(), "kill-server")
		if sock = strings.TrimSpace(sock); strings.HasSuffix(sock, "/"+r.name) {
			_ = os.Remove(sock)
		}
	})
	return r
}

func isoSession(t *testing.T, r isoTmux, name string, argv ...string) tmux.Session {
	t.Helper()
	ctx := context.Background()
	if _, err := tmux.NewSession(ctx, r, tmux.NewSessionSpec{Name: name, Dir: t.TempDir(), Argv: argv,
		// 與 aiuse 一樣先設 off：驗證觀察期確實把它改成 on 才保得住死掉的 pane。
		Options: map[string]string{"remain-on-exit": "off"}}); err != nil {
		t.Fatal(err)
	}
	ss, _ := tmux.ListSessions(ctx, r)
	for _, s := range ss {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("找不到剛建立的 %s", name)
	return tmux.Session{}
}

// 真 tmux：程式在觀察期間印字後以 3 結束 → 取到畫面與結束碼，session 被刪掉；隔離 server 裡另一個 session 不受影響。
func TestSurviveWatchRealTmuxEarlyExit(t *testing.T) {
	r := newIsoSurviveTmux(t)
	other := isoSession(t, r, "bystander", "sleep", "30")
	s := isoSession(t, r, "codexlike", "sh", "-c", "sleep 0.5; echo 'boom: 登入失效'; exit 3")
	l := &Launcher{Tmux: r, CodexSurvive: 3 * time.Second}
	watch := l.beginSurviveWatch(context.Background(), s, other.ID)
	err := watch()
	var lf *LaunchFailure
	if !errors.As(err, &lf) || lf.ExitCode != "3" || !strings.Contains(lf.LastScreen, "boom: 登入失效") || strings.Contains(lf.LastScreen, "Pane is dead") {
		t.Fatalf("應取到畫面與結束碼：%#v %v", lf, err)
	}
	if tmux.HasSession(context.Background(), r, "codexlike") {
		t.Fatal("提早結束的 session 應被刪除")
	}
	if !tmux.HasSession(context.Background(), r, "bystander") {
		t.Fatal("不得影響其他 session")
	}
}

// 真 tmux：撐過觀察期 → 不回錯，remain-on-exit 還原成 off（之後結束就照常消失）。
func TestSurviveWatchRealTmuxSurvives(t *testing.T) {
	r := newIsoSurviveTmux(t)
	s := isoSession(t, r, "alive", "sleep", "30")
	l := &Launcher{Tmux: r, CodexSurvive: 500 * time.Millisecond}
	if err := l.beginSurviveWatch(context.Background(), s, s.ID)(); err != nil {
		t.Fatal(err)
	}
	out, err := r.Run(context.Background(), "show-options", "-w", "-v", "-t", s.ID, "remain-on-exit")
	if err != nil || strings.TrimSpace(out) != "off" {
		t.Fatalf("remain-on-exit 應還原成 off：%q %v", out, err)
	}
}

// 真 tmux：remain-on-exit 的 pane 結束後，只抓可見畫面會只剩「Pane is dead」橫幅（tmux 3.7c 實測），
// 程式印的訊息在捲回區；lastScreen 要抓得到訊息、且去掉橫幅。helper（aiuse）失敗時的錯誤畫面也靠它。
func TestLastScreenRealTmuxIncludesHistoryWithoutBanner(t *testing.T) {
	r := newIsoSurviveTmux(t)
	ctx := context.Background()
	id, err := tmux.NewSession(ctx, r, tmux.NewSessionSpec{Name: "helperlike", Dir: t.TempDir(),
		Argv: []string{"sh", "-c", "sleep 0.3; echo '錯誤：驗證失敗'; exit 1"}, Options: map[string]string{"remain-on-exit": "on"}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if out, _ := r.Run(ctx, "display-message", "-p", "-t", id, "#{pane_dead}"); strings.TrimSpace(out) == "1" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	got := (&Launcher{Tmux: r}).lastScreen(id)
	if got != "錯誤：驗證失敗" {
		t.Fatalf("應只剩程式輸出：%q（可見畫面：%q）", got, tmux.CapturePane(ctx, r, id))
	}
}

// 真 tmux：pane 在觀察期間死掉之後才取消（瀏覽器斷線或服務關閉）：session 必須被刪掉。
// remain-on-exit 設回 off 不會回收已死的 pane（tmux 3.7c 實測），只還原會留下殭屍 session。
func TestSurviveWatchRealTmuxCancelledAfterDeathKills(t *testing.T) {
	r := newIsoSurviveTmux(t)
	other := isoSession(t, r, "bystander2", "sleep", "30")
	s := isoSession(t, r, "diesthencancel", "sh", "-c", "sleep 0.3; echo bye; exit 4")
	l := &Launcher{Tmux: r, CodexSurvive: 10 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	// beginSurviveWatch 只設 remain-on-exit on，還沒開始輪詢；等 pane 確實死掉再取消，才呼叫 watch，
	// 讓第一步就走取消路徑（不靠輪詢與取消的先後順序）。
	watch := l.beginSurviveWatch(ctx, s, other.ID)
	for i := 0; i < 40; i++ {
		if out, _ := r.Run(context.Background(), "display-message", "-p", "-t", s.ID, "#{pane_dead}"); strings.TrimSpace(out) == "1" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	err := watch()
	var lf *LaunchFailure
	if !errors.As(err, &lf) || lf.ExitCode != "4" {
		t.Fatalf("已死的 pane 應回 LaunchFailure（exit 4）：%#v %v", lf, err)
	}
	if tmux.HasSession(context.Background(), r, "diesthencancel") {
		t.Fatal("已死的 session 應被刪除，不能留下殭屍")
	}
	if !tmux.HasSession(context.Background(), r, "bystander2") {
		t.Fatal("不得影響其他 session")
	}
}

// 真 tmux：還活著時取消 → 回 ctx 錯誤、session 留著、remain-on-exit 還原成 off。
func TestSurviveWatchRealTmuxCancelledWhileAliveRestores(t *testing.T) {
	r := newIsoSurviveTmux(t)
	s := isoSession(t, r, "alivecancel", "sleep", "30")
	l := &Launcher{Tmux: r, CodexSurvive: 10 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := l.beginSurviveWatch(ctx, s, s.ID)(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("應回 ctx 錯誤：%v", err)
	}
	out, err := r.Run(context.Background(), "show-options", "-w", "-v", "-t", s.ID, "remain-on-exit")
	if err != nil || strings.TrimSpace(out) != "off" || !tmux.HasSession(context.Background(), r, "alivecancel") {
		t.Fatalf("活著的 session 應保留且 remain-on-exit 還原 off：%q %v", out, err)
	}
}
