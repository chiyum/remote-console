package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func agyClaimRow(profile, run, token, ready string, now time.Time) string {
	name := "aiuse-agy-" + profile + "-20261205T000000Z-" + run
	return fmt.Sprintf("$1\t%s\t%d\t%d\t0\tagy-direct-v1\t%s\tagy\t1\t%s\t%s\t\t\t\t%%2\t%s\t%s\t1\t5432", name, now.Unix(), now.Unix(), profile, ready, token, run, name)
}

func TestLaunchAgyClaimsOnlyMatchingNewTokenAndProfile(t *testing.T) {
	now := time.Now()
	const acceptedRun = "111111111111111111111111"
	ft := &claimTmux{extra: []string{
		tokenRow("aiuse-codex-work-x", "codex-direct-v1", "work", now, "1", thisToken),
		agyClaimRow("other", "aaaaaaaaaaaaaaaaaaaaaaaa", thisToken, "1", now),
		agyClaimRow("work", "bbbbbbbbbbbbbbbbbbbbbbbb", "other-token", "1", now),
		agyClaimRow("work", "cccccccccccccccccccccccc", "", "1", now),
		agyClaimRow("work", "dddddddddddddddddddddddd", thisToken, "", now),
		agyClaimRow("work", acceptedRun, thisToken, "1", now),
	}}
	l := newLaunchTestLauncher(t, ft)
	adir := filepath.Join(l.Cfg.ProfilesRoot, "agy/work/antigravity-cli")
	if err := os.MkdirAll(adir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adir, "antigravity-oauth-token"), []byte("test-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := l.Launch(context.Background(), LaunchRequest{Tool: "agy", Profile: "work"})
	if err != nil || !strings.HasSuffix(res.Name, acceptedRun) {
		t.Fatalf("wrong launch claim: %+v %v", res, err)
	}
	expected := []string{l.Cfg.AiusePath, "agy", "work", "--yolo"}
	foundHelper := false
	for _, call := range ft.calls {
		if call[0] == "new-session" {
			foundHelper = true
			if len(call) < len(expected) || !slices.Equal(call[len(call)-len(expected):], expected) {
				t.Fatalf("wrong Gemini helper argv: %v", call)
			}
		}
	}
	if !foundHelper {
		t.Fatal("Gemini launch did not create an aiuse helper")
	}
	if prof := profilesResponse(l.Cfg); len(prof.Agy) != 1 || len(prof.AgyNeedsLogin) != 0 {
		t.Fatalf("unexpected profile status: %+v", prof)
	}
}

func TestLaunchAgyEmptyProfileDoesNotStartOrBorrowDefault(t *testing.T) {
	ft := &claimTmux{}
	l := newLaunchTestLauncher(t, ft, "work")
	if err := os.MkdirAll(filepath.Join(l.Cfg.ProfilesRoot, "agy", "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := l.Launch(context.Background(), LaunchRequest{Tool: "agy", Profile: "work"})
	if err == nil || !strings.Contains(err.Error(), "aiuse agy work login") || len(ft.calls) > 0 {
		t.Fatalf("must require selected profile login before tmux: %v", err)
	}
	l.Cfg.AiusePath = ""
	_, err = l.Launch(context.Background(), LaunchRequest{Tool: "agy"})
	if err == nil || len(ft.calls) > 0 {
		t.Fatalf("agy must not enter direct mode: %v", err)
	}
}

func TestLaunchAgyRejectsChangedActivePaneAndAlternateProfileRoot(t *testing.T) {
	ft := &claimTmux{
		extra:        []string{agyClaimRow("work", "aaaaaaaaaaaaaaaaaaaaaaaa", thisToken, "1", time.Now())},
		agyPaneProof: "$1:%3:0:9123",
	}
	l := newLaunchTestLauncher(t, ft)
	path := filepath.Join(l.Cfg.ProfilesRoot, "agy/work/antigravity-cli")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "antigravity-oauth-token"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := LaunchRequest{Tool: "agy", Profile: "work"}
	res, err := l.Launch(context.Background(), req)
	if err == nil || res.TermURL != "" || !strings.Contains(err.Error(), "原始窗格") {
		t.Fatalf("a changed pane must not be opened: %+v %v", res, err)
	}
	l.Cfg.ProfilesRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(l.Cfg.ProfilesRoot, "agy/work"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := len(ft.calls)
	_, err = l.Launch(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "DC_PROFILES_ROOT") || len(ft.calls) != before {
		t.Fatalf("a different root must not reach the launcher: %v", err)
	}
}
