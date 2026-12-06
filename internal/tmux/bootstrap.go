package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const bootstrapMarker = "DC_TMUX_BOOTSTRAP_NONCE"

var (
	missingSocketMessage = regexp.MustCompile(`^error connecting to (/[^\r\n]+) \(No such file or directory\)$`)
	refusedSocketMessage = regexp.MustCompile(`^no server running on (/[^\r\n]+)$`)
)

// Bootstrap 由工作台單一輪詢迴圈呼叫。既有私人資料目錄保存自己建立的 socket 身分。
type Bootstrap struct {
	run    func(context.Context, []string, ...string) (string, error)
	owners ownerStore
}

func (r ExecRunner) Bootstrap(dataDir string) *Bootstrap {
	return &Bootstrap{run: r.run, owners: ownerStore{dir: dataDir}}
}

// Ensure 啟動缺少的 tmux，並保留現用 server 與不明 socket。
func (b *Bootstrap) Ensure(ctx context.Context) (bool, error) {
	// show-options 不會啟動 server，現用 server 沒有 session 時也能查到。
	_, err := b.run(ctx, []string{"LC_ALL=C"}, "show-options", "-sv", "exit-empty")
	if err == nil {
		return false, nil
	}
	var commandFailure *commandError
	var exited *exec.ExitError
	if !errors.As(err, &commandFailure) || !errors.As(err, &exited) ||
		exited.ExitCode() != 1 {
		return false, err
	}
	diagnostic := strings.TrimSuffix(commandFailure.stderr, "\n")
	match := missingSocketMessage.FindStringSubmatch(diagnostic)
	refused := match == nil
	if refused {
		match = refusedSocketMessage.FindStringSubmatch(diagnostic)
	}
	if match == nil {
		return false, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return false, fmt.Errorf("建立 tmux 啟動標記: %w", err)
	}
	nonce := hex.EncodeToString(random[:])
	// 若其他程式在探測後搶先建立 server，它的全域環境沒有本次標記，不能更改選項。
	condition := fmt.Sprintf("#{==:#{%s},%s}", bootstrapMarker, nonce)
	setOptions := "set-option -s exit-empty off ; show-options -sv exit-empty"
	// 用 tmux 實際開啟的路徑。若父目錄有 symlink，清理 .. 可能會改成不同的目錄項。
	path := match[1]
	info, statErr := os.Lstat(path)
	if !errors.Is(statErr, os.ErrNotExist) {
		if statErr != nil || !refused || info.Mode()&os.ModeSocket == 0 {
			return false, fmt.Errorf("保留無法確認的 tmux socket %q", path)
		}
		owner, err := b.owners.load()
		if err != nil || !owner.stale(path, info) {
			return false, fmt.Errorf("保留無法確認的 tmux socket %q", path)
		}
		// 讀取證明期間若端點變更，等下一輪重新探測。
		latest, err := os.Lstat(path)
		if err != nil || !owner.stale(path, latest) {
			return false, fmt.Errorf("保留無法確認的 tmux socket %q", path)
		}
	}
	out, err := b.run(ctx, []string{bootstrapMarker + "=" + nonce},
		"start-server", ";", "if-shell", "-F", condition, setOptions)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(out) != "off" {
		return false, nil
	}
	if err := b.recordOwner(ctx, path, condition); err != nil {
		return true, fmt.Errorf("無法保存 tmux 所有權記錄: %w", err)
	}
	return true, nil
}

func (b *Bootstrap) recordOwner(ctx context.Context, path, condition string) error {
	info, statErr := os.Lstat(path)
	// tmux 3.0a 的 display-message 需要 pane。run-shell 的直接父程序是 server。
	// 只在兩次 stat 之間收到同一啟動標記的回應時記錄，並從 server 環境清除標記。
	ack := "set-environment -gu " + bootstrapMarker + " ; run-shell '" + serverPIDJob + "'"
	out, err := b.run(ctx, nil, "if-shell", "-F", condition, ack)
	pid, parseErr := strconv.Atoi(strings.TrimSpace(out))
	if statErr != nil || err != nil || parseErr != nil {
		return fmt.Errorf("無法確認剛建立的 tmux socket 身分")
	}
	identity, ok := identifySocket(path, pid, info)
	if !ok {
		return fmt.Errorf("無法確認剛建立的 tmux socket 身分")
	}
	verified, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("剛建立的 tmux socket 已變更")
	}
	confirmed, ok := identifySocket(path, pid, verified)
	if !ok || confirmed != identity {
		return fmt.Errorf("剛建立的 tmux socket 已變更")
	}
	return b.owners.save(identity)
}
