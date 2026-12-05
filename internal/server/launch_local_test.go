package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chiyum/remote-console/internal/config"
	"github.com/chiyum/remote-console/internal/localcodex"
)

func setLocalRuntime(t *testing.T, s *Server, endpoint string) {
	t.Helper()
	s.Cfg.CodexBin = fakeExecutable(t, t.TempDir(), "codex")
	s.Cfg.LocalCodexHome = filepath.Join(t.TempDir(), "local-codex")
	workflow := filepath.Join(t.TempDir(), "workflows")
	if err := os.Mkdir(workflow, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(filepath.Dir(workflow), "AGENTS.md"), filepath.Join(workflow, "README.md"), filepath.Join(workflow, "LANE_PROTOCOL.md")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := localcodex.Init(s.Cfg.LocalCodexHome, config.LocalModel{
		Endpoint: endpoint, Model: "fixture-model", Context: 8192, WorkflowRoot: filepath.Dir(workflow),
	}); err != nil {
		t.Fatal(err)
	}
	s.Launcher.Cfg = s.Cfg
}

func TestLocalLaunchOnlyLoadsInstalledModelAndRetries(t *testing.T) {
	var available atomic.Bool
	var loads atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !available.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/models":
			instances := `[]`
			if loads.Load() != 0 {
				instances = `[{"id":"fixture-model","config":{"context_length":8192}}]`
			}
			_, _ = w.Write([]byte(`{"models":[{"key":"fixture-model","type":"llm","loaded_instances":` + instances + `}]}`))
		case "POST /api/v1/models/load":
			var load struct {
				Model   string `json:"model"`
				Context int    `json:"context_length"`
			}
			if err := json.NewDecoder(r.Body).Decode(&load); err != nil || load.Model != "fixture-model" || load.Context != 8192 {
				t.Errorf("載入參數不符：%+v %v", load, err)
			}
			loads.Add(1)
		default:
			t.Errorf("非預期的 LM Studio 路徑 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	s, tm := newTestServer(t)
	setLocalRuntime(t, s, api.URL)
	if p := getProfiles(t, s); !p.Local || p.Mode != "aiuse" || len(p.Codex) == 0 {
		t.Fatalf("aiuse 主機應同時顯示本地入口與雲端 profiles：%+v", p)
	}
	handler := s.UIHandler()
	const local = `{"tool":"local","dir":"~/proj"}`
	for _, body := range []string{`{"tool":"local","profile":"lab"}`, `{"tool":"local","dir":"/tmp"}`} {
		if w := post(handler, body, nil); w.Code != http.StatusBadRequest {
			t.Fatalf("應拒絕非法輸入 %s：%d %s", body, w.Code, w.Body)
		}
	}
	if w := post(handler, local, nil); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "LM Studio HTTP 503") {
		t.Fatalf("故障應顯示服務錯誤：%d %s", w.Code, w.Body)
	}
	if tm.count("new-session") != 0 {
		t.Fatal("服務故障時不應建 session")
	}
	available.Store(true)
	if w := post(handler, local, nil); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"termUrl":"/term/?arg=dc-local-`) {
		t.Fatalf("重試應開本地 session：%d %s", w.Code, w.Body)
	}
	got := strings.Join(newSessionCall(t, tm), " ")
	for _, arg := range []string{"CODEX_HOME=" + s.Cfg.LocalHome(), "CODEX_OSS_BASE_URL=" + api.URL + "/v1",
		"-- " + s.Cfg.CodexBin + " --no-daemon --strict-config -m fixture-model", `model_provider="lmstudio"`} {
		if !strings.Contains(got, arg) {
			t.Errorf("本地 session 缺 argv/env %q", arg)
		}
	}
	if _, err := s.Launcher.readyLocalModel(t.Context(), config.LocalModel{Endpoint: api.URL, Model: "fixture-model", Context: 8192}); err != nil {
		t.Fatal(err)
	}
	if n := loads.Load(); n != 1 {
		t.Fatalf("第二次應重用已載入實例，實際載入 %d 次", n)
	}
}

func TestLocalLaunchWithoutProfileLauncher(t *testing.T) {
	s, tm, _ := newDirectTestServer(t, "codex")
	setLocalRuntime(t, s, "http://127.0.0.1:1234")
	if p := getProfiles(t, s); !p.Local || p.Mode != "direct" {
		t.Fatalf("direct 主機也應可啟用本地入口：%+v", p)
	}
	r := httptest.NewRequest("POST", "/api/sessions", strings.NewReader(`{"tool":"local"}`))
	r.RemoteAddr, r.Host = "127.0.0.1:1", "dev-console.localhost:7690"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Dev-Console", "1")
	r.Header.Set("Origin", "http://dev-console.localhost:7690")
	w := httptest.NewRecorder()
	s.UIHandler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || tm.count("new-session") != 0 {
		t.Fatalf("未配對不得開本地 session：%d %s", w.Code, w.Body)
	}
}
