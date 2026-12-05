package snapshot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chiyum/remote-console/internal/tmux"
)

const agyTestRun = "aaaaaaaaaaaaaaaaaaaaaaaa"
const agyTestConversation = "aaaaaaaa-0000-0000-0000-aaaaaaaaaaaa"

func writeAgyFixture(t *testing.T, root, relative string, payload any) {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgyStatusBindsPaneRunAndProfile(t *testing.T) {
	profiles := t.TempDir()
	a := filepath.Join(profiles, "agy", "fixture-a")
	now := time.Now()
	writeAgyFixture(t, a, "antigravity-cli/conversations/"+agyTestConversation+".db", nil)
	s := tmux.Session{
		ID:      "$1",
		Name:    "aiuse-agy-fixture-a-20261205T000000Z-" + agyTestRun,
		Profile: "fixture-a", Tool: "agy", Managed: "agy-direct-v1", ManagedSchema: "1",
		Ready: "1", AgyPane: "%2", AgyPID: "5432", AgyRun: agyTestRun, Created: now.Add(-time.Minute),
	}
	s.ManagedName = s.Name
	good := agyStatusRecord{
		agyOrigin: agyOrigin{Tool: "agy", Profile: "fixture-a", Host: "local", Conversation: agyTestConversation},
		Session:   s.Name, Pane: s.AgyPane, Run: s.AgyRun, State: "reviewing", Event: "StatusLine", UnixNano: now.UnixNano(),
	}
	for _, tc := range []struct {
		name   string
		change func(*agyStatusRecord)
		want   string
	}{
		{"current", func(r *agyStatusRecord) {}, "reviewing"},
		{"uncorroborated pane conversation switch", func(r *agyStatusRecord) { r.Ambiguous = true }, ""},
		{"cancel", func(r *agyStatusRecord) { r.Event, r.State = "Stop", "cancelled" }, "cancelled"},
		{"different pane", func(r *agyStatusRecord) { r.Pane = "%8" }, ""},
		{"different profile", func(r *agyStatusRecord) { r.Profile = "fixture-b" }, ""},
		{"different host", func(r *agyStatusRecord) { r.Host = "remote" }, ""},
		{"different tool", func(r *agyStatusRecord) { r.Tool = "claude" }, ""},
		{"different generation", func(r *agyStatusRecord) { r.Run = "bbbbbbbbbbbbbbbbbbbbbbbb" }, ""},
		{"stale", func(r *agyStatusRecord) { r.UnixNano = now.Add(-3 * time.Minute).UnixNano() }, ""},
		{"invalid conversation", func(r *agyStatusRecord) { r.Conversation = "expected-uuid" }, ""},
		{"stop is not a completed task", func(r *agyStatusRecord) { r.Event, r.State = "Stop", "done" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := good
			tc.change(&result)
			writeAgyFixture(t, a, "workflow/live/"+agyTestRun+".json", result)
			st := loadAgyStatus(profiles, "local", s, now)
			if tc.want == "" {
				if st != nil {
					t.Fatalf("mismatched state was accepted: %+v", st)
				}
			} else if st == nil || st.State != tc.want || st.SessionID != agyTestConversation {
				t.Fatalf("unexpected status: %+v", st)
			}
		})
	}
}

func TestAgyTasksUseProfileAndConversation(t *testing.T) {
	profiles := t.TempDir()
	a, b := filepath.Join(profiles, "agy/fixture-a"), filepath.Join(profiles, "agy/fixture-b")
	payload := map[string]string{
		"tool": "agy", "profile": "fixture-a", "host": "local", "conversation_id": agyTestConversation,
		"task": "A", "status": "running",
	}
	writeAgyFixture(t, a, "workflow/state/shared-slug.json", payload)
	writeAgyFixture(t, a, "antigravity-cli/conversations/"+agyTestConversation+".db", nil)
	writeAgyFixture(t, b, "workflow/state/copied.json", payload)
	payload["profile"] = "fixture-b"
	payload["task"] = "B"
	writeAgyFixture(t, b, "workflow/state/shared-slug.json", payload)
	got := loadAgyTasks(profiles, "local")
	if len(got) != 1 || got[0].Profile != "fixture-a" || got[0].Task != "A" {
		t.Fatalf("unowned conversation must not show under B: %+v", got)
	}
	writeAgyFixture(t, b, "antigravity-cli/conversations/"+agyTestConversation+".db", nil)
	got = loadAgyTasks(profiles, "local")
	if len(got) != 2 || got[0].File == got[1].File || got[1].Profile != "fixture-b" || got[1].Task != "B" {
		t.Fatalf("same task slug must remain distinct across profiles: %+v", got)
	}
}
