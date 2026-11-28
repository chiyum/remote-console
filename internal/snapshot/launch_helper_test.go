package snapshot

import (
	"context"
	"strings"
	"testing"

	"github.com/chiyum/remote-console/internal/config"
	"github.com/chiyum/remote-console/internal/hookstore"
)

// listTmux 回固定的 list-sessions／list-panes 輸出（只給「哪些 session 會變成卡片」的測試用）。
type listTmux struct{ sessions, panes string }

func (f listTmux) Run(_ context.Context, args ...string) (string, error) {
	switch args[0] {
	case "list-sessions":
		return f.sessions, nil
	case "list-panes":
		return f.panes, nil
	}
	return "", nil
}

// 新開 Codex 的臨時 helper（dc-launch-<12 hex>＋@dc_created=1）不列成卡片，也就不會被算進「未知」；
// 名稱樣式相同但不是本服務建的（沒有 @dc_created）、名稱不完全符合的、一般 session 都照常列出。
func TestBuildHidesOnlyOwnLaunchHelper(t *testing.T) {
	row := func(id, name, created string) string {
		// 欄位順序同 tmux.sessionFmt：id name created activity attached managed profile tool windows ready token nick title dc_created
		return id + "\t" + name + "\t1700000000\t1700000000\t0\t\t\t\t1\t\t\t\t\t" + created
	}
	sessions := strings.Join([]string{
		row("$1", "dc-launch-0123456789ab", "1"), // 本服務的 helper：隱藏
		row("$2", "dc-launch-0123456789ab", ""),  // 同名樣式但沒有 @dc_created：不隱藏
		row("$3", "dc-launch-mine", "1"),         // 有標記但名稱不是 12 位 hex：不隱藏
		row("$4", "dc-launch-0123456789AB", "1"), // 大寫 hex（本服務只產生小寫）：不隱藏
		row("$5", "work", ""),                    // 一般 session
	}, "\n") + "\n"
	panes := "dc-launch-0123456789ab\t%1\t1\taiuse\t/tmp\t0\t/dev/ttys901\n" +
		"work\t%5\t1\tzsh\t/tmp\t0\t/dev/ttys905\n"
	c := New(config.Config{}, listTmux{sessions: sessions, panes: panes}, hookstore.New(""), nil)
	snap := c.Build(context.Background())
	var ids []string
	for _, card := range snap.Sessions {
		ids = append(ids, card.ID)
	}
	if strings.Join(ids, ",") != "$2,$3,$4,$5" {
		t.Fatalf("只應隱藏本服務的 helper（$1），實際卡片：%v", ids)
	}
}
