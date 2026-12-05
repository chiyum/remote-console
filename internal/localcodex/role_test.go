package localcodex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chiyum/remote-console/internal/config"
)

func TestRoleProcessBindsLocalRouteAndReportsFailure(t *testing.T) {
	dir := t.TempDir()
	const script = `#!/bin/sh
[ "$CODEX_OSS_BASE_URL" = "http://127.0.0.1:1234/v1" ] && [ -z "$DC_LOCAL_ROLE_MODEL" ] && [ -x "$CODEX_HOME/codex" ] || exit 11
case "$*" in
  *'-a never exec --strict-config -m fixture-local -c model_provider="lmstudio"'*'-s read-only'*) ;;
  *) exit 12 ;;
esac
printf '%s\n' '{"type":"thread.started","thread_id":"01234567-89ab-4def-8000-0123456789ab"}' '{"type":"turn.completed"}'
while [ "$#" -gt 1 ]; do
  if [ "$1" = "-o" ]; then
    cat > "$2.prompt"
    cat "$PWD/fixture-reply.md" > "$2"
    exit 0
  fi
  shift
done
exit 13
`
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := config.LocalModel{Endpoint: "http://127.0.0.1:1234", Context: 8192, WorkflowRoot: dir}
	for _, test := range []struct {
		text string
		want string
	}{
		{"PASS", "completed"},
		{"BLOCKED\n上游角色的回報為 AGENT_UNAVAILABLE", "completed"},
		{"AGENT_UNAVAILABLE_EXAMPLE: fixture label", "completed"},
		{"_AGENT_UNAVAILABLE_EXAMPLE_", "completed"},
		{"**AGENT_UNAVAILABLE**\n角色工具無法執行", "AGENT_UNAVAILABLE"},
		{"\n- **AGENT_UNAVAILABLE**", "AGENT_UNAVAILABLE"},
		{"> AGENT_UNAVAILABLE：該角色不可用", "AGENT_UNAVAILABLE"},
		{"1. `AGENT_UNAVAILABLE`", "AGENT_UNAVAILABLE"},
		{"_AGENT_UNAVAILABLE_", "AGENT_UNAVAILABLE"},
		{"- __AGENT_UNAVAILABLE__：無法執行", "AGENT_UNAVAILABLE"},
	} {
		recordDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "fixture-reply.md"), []byte(test.text), 0o600); err != nil {
			t.Fatal(err)
		}
		result := roleReceipt{Role: "pm-verdict", Model: "fixture-local", Status: "AGENT_UNAVAILABLE"}
		brief := []byte("原始需求及 QA 證據")
		err := runRoleProcess(t.Context(), bin, dir, recordDir, dir, settings, "live-pm-guide", roles["pm-verdict"], brief, &result)
		if result.Status != test.want || (err == nil) != (test.want == "completed") || result.ExitCode == nil || *result.ExitCode != 0 ||
			result.ThreadID != "01234567-89ab-4def-8000-0123456789ab" {
			t.Fatalf("角色執行結果不符：%+v %v", result, err)
		}
		final, err := os.ReadFile(filepath.Join(recordDir, "final.md"))
		if err != nil || string(final) != test.text {
			t.Fatalf("角色原始報告應可供查核：%q %v", final, err)
		}
		prompt, err := os.ReadFile(filepath.Join(recordDir, "final.md.prompt"))
		if err != nil || string(prompt) != roleUserPrompt(result.Role, roles[result.Role], brief) {
			t.Fatalf("角色程序應收到具階段邊界的交棒：%q %v", prompt, err)
		}
	}
}

func TestRolePromptKeepsPMScopeReadOnly(t *testing.T) {
	const brief = "需求：修改 label.py 與 test_label.py\n範圍：寫入 fixture 並跑 unittest"
	role := roles["pm-scope"]
	prompt := roleUserPrompt("pm-scope", role, []byte(brief))
	start, background, ok := strings.Cut(prompt, "<上游材料>\n")
	if !ok || !strings.Contains(start, "目前角色階段：pm-scope") ||
		!strings.Contains(start, "不得實作、寫入任何檔案、執行寫入探測或跑測試") {
		t.Fatalf("pm-scope 的限制應先於全案材料：%q", prompt)
	}
	materials, end, ok := strings.Cut(background, "\n</上游材料>")
	if !ok || materials != brief || !strings.Contains(end, "建議驗收清單") {
		t.Fatalf("上游需求應完整留在材料區，結尾重申清單交付：%q", prompt)
	}
}

func TestWriterHoldIdentifiesDirectoryAcrossAliases(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "WriterWork")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireWriterHold(home, work, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, "link-to-work")
	if err := os.Symlink(work, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireWriterHold(home, alias, t.TempDir()); err == nil {
		t.Fatal("同一工作目錄的符號連結應共用寫入保留")
	}
	t.Run("case-insensitive alias", func(t *testing.T) {
		alternateCase := filepath.Join(home, "writerwork")
		if _, err := os.Stat(alternateCase); os.IsNotExist(err) {
			t.Skip("測試卷區分大小寫")
		} else if err != nil {
			t.Fatal(err)
		}
		if _, err := acquireWriterHold(home, alternateCase, t.TempDir()); err == nil {
			t.Fatal("同一工作目錄的大小寫別名應共用寫入保留")
		}
	})
	if _, err := acquireWriterHold(home, t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("不同工作目錄應獨立取得寫入保留：%v", err)
	}
}

func TestInterruptedWriterWaitsForItsChildAndRetainsHold(t *testing.T) {
	dir := t.TempDir()
	record := t.TempDir()
	bin := filepath.Join(dir, "codex")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const fake = `#!/bin/sh
trap 'touch drained; exit 42' INT
touch ready
while :; do sleep .05; done
`
	if err := os.WriteFile(bin, []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	hold, err := acquireWriterHold(dir, dir, record)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.LocalModel{Endpoint: "http://127.0.0.1:1234", Context: 8192, WorkflowRoot: dir}
	result := roleReceipt{Role: "architect", Model: "fixture-local", Status: "AGENT_UNAVAILABLE", WriterHold: hold}
	done := make(chan error, 1)
	go func() {
		done <- runRoleProcess(ctx, bin, dir, record, dir, settings, "guide.md", roles["architect"], []byte("fixture"), &result)
	}()
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("未觀察到 fixture 角色程序啟動")
		case err := <-done:
			t.Fatalf("fixture 角色程序提前退出：%v", err)
		case <-tick.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil || result.ExitCode == nil || *result.ExitCode != 42 || result.ProcessID == 0 || result.WriterHold != hold {
			t.Fatalf("角色取消後狀態不符：%+v %v", result, err)
		}
	case <-time.After(roleStopGrace + time.Second):
		t.Fatal("角色未在有界等待內退出")
	}
	if _, err := os.Stat(filepath.Join(dir, "drained")); err != nil {
		t.Fatalf("退出前應實際收到 SIGINT 並收尾：%v", err)
	}
	if _, err := acquireWriterHold(dir, dir, t.TempDir()); err == nil {
		t.Fatal("無法證明寫入角色收尾時，下一次應拒派")
	}
}

func TestWriterHoldReleasesAfterCompleteTurn(t *testing.T) {
	dir := t.TempDir()
	record := t.TempDir()
	bin := filepath.Join(dir, "codex")
	const fake = `#!/bin/sh
printf '%s\n' '{"type":"thread.started","thread_id":"01234567-89ab-4def-8000-0123456789ab"}' '{"type":"turn.completed"}'
while [ "$#" -gt 1 ]; do
  if [ "$1" = "-o" ]; then
    printf '%s\n' PASS > "$2"
    exit 0
  fi
  shift
done
exit 13
`
	if err := os.WriteFile(bin, []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	hold, err := acquireWriterHold(dir, dir, record)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.LocalModel{Endpoint: "http://127.0.0.1:1234", Context: 8192, WorkflowRoot: dir}
	result := roleReceipt{Role: "architect", Model: "fixture-local", Status: "AGENT_UNAVAILABLE", WriterHold: hold}
	if err := runRoleProcess(t.Context(), bin, dir, record, dir, settings, "guide.md", roles["architect"], []byte("fixture"), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" || result.WriterHold != "" {
		t.Fatalf("完整角色應釋放保留：%+v", result)
	}
	if _, err := acquireWriterHold(dir, dir, t.TempDir()); err != nil {
		t.Fatalf("正常完成後應可派發下一個寫入角色：%v", err)
	}
}

func TestRoleEventsNeedCompleteThread(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.jsonl")
	start := `{"type":"thread.started","thread_id":"01234567-89ab-4def-8000-0123456789ab"}`
	for _, body := range []string{start, start + "\n" + start, `{"type":"turn.completed"}`} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readRoleEvents(file); err == nil {
			t.Errorf("不完整的角色證據應失敗：%s", body)
		}
	}
}

func TestLocalRuntimeRejectsNonLoopback(t *testing.T) {
	settings := config.LocalModel{Model: "fixture-model", Context: 8192, WorkflowRoot: t.TempDir()}
	for _, endpoint := range []string{"http://example.org:1234", "http://0.0.0.0:1234", "http://127.0.0.1:1234/v1"} {
		settings.Endpoint = endpoint
		if err := settings.Validate(); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("應拒絕 %s，got %v", endpoint, err)
		}
	}
}
