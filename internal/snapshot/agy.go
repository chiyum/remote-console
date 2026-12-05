package snapshot

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chiyum/remote-console/internal/hookstore"
	"github.com/chiyum/remote-console/internal/tasks"
	"github.com/chiyum/remote-console/internal/tmux"
	"github.com/chiyum/remote-console/internal/validate"
)

const agyStatusMaxAge = 2 * time.Minute

var agyTaskFile = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,119}\.json$`)

func readAgyJSON(root *os.Root, path string, limit int64, target any) (time.Time, bool) {
	fi, err := root.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return time.Time{}, false
	}
	file, err := root.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer file.Close()
	fi, err = file.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit || fi.Mode().Perm()&0o077 != 0 {
		return time.Time{}, false
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, target) != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

type agyOrigin struct {
	Tool         string `json:"tool"`
	Profile      string `json:"profile"`
	Host         string `json:"host"`
	Conversation string `json:"conversation_id"`
}

func (origin agyOrigin) matches(profile, host string) bool {
	return origin.Tool == "agy" && origin.Profile == profile && host != "" && origin.Host == host
}

type agyStatusRecord struct {
	agyOrigin
	Session   string `json:"session"`
	Pane      string `json:"pane"`
	Run       string `json:"run"`
	State     string `json:"state"`
	Event     string `json:"event"`
	UnixNano  int64  `json:"timestamp_ns"`
	Ambiguous bool   `json:"ambiguous"`
}

func loadAgyStatus(profiles, host string, session tmux.Session, now time.Time) *hookstore.Status {
	if !session.IsManagedAgy() || validate.Profile(profiles, "agy", session.Profile) != nil {
		return nil
	}
	root, err := os.OpenRoot(filepath.Join(profiles, "agy", session.Profile))
	if err != nil {
		return nil
	}
	defer root.Close()
	var record agyStatusRecord
	_, ok := readAgyJSON(root, "workflow/live/"+session.AgyRun+".json", 4<<10, &record)
	if !ok || record.Ambiguous || !record.matches(session.Profile, host) || record.Session != session.Name ||
		record.Pane != session.AgyPane || record.Run != session.AgyRun ||
		(record.Conversation != "" && !agyConversationExists(root, record.Conversation)) {
		return nil
	}
	at := time.Unix(0, record.UnixNano)
	if now.Sub(at) > agyStatusMaxAge || at.After(now.Add(time.Second)) || at.Before(session.Created) {
		return nil
	}
	switch record.Event {
	case "StatusLine", "PreInvocation", "Stop":
	default:
		return nil
	}
	switch record.State {
	case "working", "idle", "waiting_permission", "reviewing", "authenticating", "initializing", "error", "cancelled", "unknown":
		return &hookstore.Status{State: record.State, Event: record.Event, SessionID: record.Conversation, Profile: session.Profile, UpdatedAt: at}
	}
	return nil
}

func agyConversationExists(root *os.Root, conversation string) bool {
	if hookstore.SessionKey(conversation) == "" {
		return false
	}
	fi, err := root.Lstat("antigravity-cli/conversations/" + conversation + ".db")
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 == 0
}

func loadAgyTasks(profiles, host string) []tasks.Task {
	var out []tasks.Task
	for _, profile := range validate.ListProfiles(profiles, "agy") {
		root, err := os.OpenRoot(filepath.Join(profiles, "agy", profile))
		if err != nil {
			continue
		}
		out = append(out, loadAgyProfileTasks(root, profile, host)...)
		root.Close()
	}
	return out
}

func loadAgyProfileTasks(root *os.Root, profile, host string) []tasks.Task {
	dir, err := root.Open("workflow/state")
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil
	}
	var out []tasks.Task
	for _, entry := range entries {
		name := entry.Name()
		if !agyTaskFile.MatchString(name) {
			continue
		}
		var data struct {
			agyOrigin
			Task       string `json:"task"`
			Status     string `json:"status"`
			NextAction string `json:"next_action"`
		}
		at, ok := readAgyJSON(root, "workflow/state/"+name, 64<<10, &data)
		if !ok || !data.matches(profile, host) || !agyConversationExists(root, data.Conversation) {
			continue
		}
		switch data.Status {
		case "running", "awaiting_user", "awaiting_next_batch", "reported", "done":
		default:
			continue
		}
		title := data.Task
		if title == "" {
			title = strings.TrimSuffix(name, ".json")
		}
		out = append(out, tasks.Task{
			File: "agy:" + profile + ":" + data.Conversation + ":" + name, Tool: "agy",
			Profile: profile, Host: host, Conversation: data.Conversation, Task: truncate(title, 160),
			Status: data.Status, NextAction: truncate(data.NextAction, 240), UpdatedAt: at,
		})
	}
	return out
}
