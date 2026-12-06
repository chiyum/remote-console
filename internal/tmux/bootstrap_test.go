package tmux

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type bootstrapFixture struct {
	dir, socket, wrapper, bin string
	runner                    ExecRunner
}

func newBootstrapFixture(t *testing.T, bin string) bootstrapFixture {
	t.Helper()
	if bin == "" {
		var err error
		bin, err = exec.LookPath("tmux")
		if err != nil {
			t.Skip("tmux unavailable")
		}
	}
	// UNIX domain paths are short on macOS. Always supply the fixture's own -S.
	dir, err := os.MkdirTemp("/tmp", "dc-tmux-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	fixture := bootstrapFixture{dir: dir, socket: filepath.Join(dir, "socket"), wrapper: filepath.Join(dir, "tmux"), bin: bin}
	fixture.writeWrapper(t, bin, fixture.socket, "")
	t.Cleanup(func() {
		_ = exec.Command(bin, "-S", fixture.socket, "-f", "/dev/null", "kill-server").Run()
	})
	return fixture
}

func (f *bootstrapFixture) writeWrapper(t *testing.T, bin, socket, prelude string) {
	t.Helper()
	code := fmt.Sprintf("#!/bin/bash\nunset TMUX TMUX_PANE\n%s\nexec %q -S %q -f /dev/null \"$@\"\n", prelude, bin, socket)
	if err := os.WriteFile(f.wrapper, []byte(code), 0700); err != nil {
		t.Fatal(err)
	}
	f.runner = ExecRunner{Path: f.wrapper}
	if socket != f.socket {
		t.Cleanup(func() {
			_ = exec.Command(bin, "-S", socket, "-f", "/dev/null", "kill-server").Run()
		})
	}
}

func (f bootstrapFixture) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := f.runner.Run(context.Background(), args...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func requireBootstrap(t *testing.T, b *Bootstrap, want bool) {
	t.Helper()
	got, err := b.Ensure(context.Background())
	if err != nil || got != want {
		t.Fatalf("Ensure = %v, %v; want %v and no error", got, err, want)
	}
}

func TestBootstrapColdAndExistingWithoutSessions(t *testing.T) {
	f := newBootstrapFixture(t, "")
	b := f.runner.Bootstrap(f.dir)
	requireBootstrap(t, b, true)
	if got := f.run(t, "show-options", "-sv", "exit-empty"); got != "off" {
		t.Fatalf("created server exit-empty = %q", got)
	}
	if got := f.run(t, "list-sessions"); got != "" {
		t.Fatalf("bootstrap created sessions: %q", got)
	}
	if got := f.run(t, "show-environment", "-g"); strings.Contains(got, bootstrapMarker) {
		t.Fatal("startup marker remains in the server environment")
	}
	before, err := os.Stat(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	requireBootstrap(t, b, false)
	after, err := os.Stat(f.socket)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("empty existing server changed: %v", err)
	}
}

func TestBootstrapRecoversAfterOwnServerExitsNaturally(t *testing.T) {
	t.Run("system", func(t *testing.T) { testOwnServerRecovery(t, "") })
	t.Run("native-3.0a", func(t *testing.T) { testOwnServerRecovery(t, legacyTmux(t)) })
}

func testOwnServerRecovery(t *testing.T, bin string) {
	t.Helper()
	f := newBootstrapFixture(t, bin)
	b := f.runner.Bootstrap(f.dir)
	requireBootstrap(t, b, true)
	old, err := b.owners.load()
	if err != nil {
		t.Fatalf("created server ownership was not recorded: %v", err)
	}
	ready := filepath.Join(f.dir, "exit")
	f.run(t, "new-session", "-ds", "existing", "--", "/bin/sh", "-c",
		fmt.Sprintf("while [ ! -f %q ]; do sleep 0.1; done", ready))
	pid := f.run(t, "display-message", "-p", "#{pid}")
	if pid != strconv.Itoa(old.PID) {
		t.Fatalf("ownership PID = %d, want %s", old.PID, pid)
	}
	// tmux toggles the socket mode as clients attach and detach.
	if err := os.Chmod(f.socket, 0700); err != nil {
		t.Fatal(err)
	}
	f.run(t, "set-option", "-s", "exit-empty", "on")
	// The next workbench process should preserve the live server and recover it
	// when it exits, using the record left by the prior process.
	b = f.runner.Bootstrap(f.dir)
	requireBootstrap(t, b, false)
	if err := os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "original server exit", func() bool { return syscall.Kill(old.PID, 0) == syscall.ESRCH })
	requireBootstrap(t, b, true)
	if got := f.run(t, "show-options", "-sv", "exit-empty"); got != "off" {
		t.Fatalf("recreated server exit-empty = %q", got)
	}
	current, err := b.owners.load()
	if err != nil || current.PID == old.PID {
		t.Fatalf("created server ownership was not refreshed: %+v, %v", current, err)
	}
}

func TestBootstrapPreservesCompetingCreator(t *testing.T) {
	f := newBootstrapFixture(t, "")
	b := f.runner.Bootstrap(f.dir)
	run := b.run
	b.run = func(ctx context.Context, env []string, args ...string) (string, error) {
		if args[0] == "start-server" {
			f.run(t, "new-session", "-ds", "external", "/bin/cat")
		}
		return run(ctx, env, args...)
	}
	requireBootstrap(t, b, false)
	if _, err := b.owners.load(); !os.IsNotExist(err) {
		t.Fatalf("competing server acquired an ownership record: %v", err)
	}
	if got := f.run(t, "show-options", "-sv", "exit-empty"); got != "on" {
		t.Fatalf("competing server exit-empty = %q", got)
	}
	if got := f.run(t, "list-sessions", "-F", "#{session_name}"); got != "external" {
		t.Fatalf("competing server sessions = %q", got)
	}
}

func TestBootstrapPreservesUnknownSocket(t *testing.T) {
	for _, kind := range []string{"dangling", "symlink-parent-dotdot", "foreign-socket", "file"} {
		t.Run(kind, func(t *testing.T) {
			f := newBootstrapFixture(t, "")
			path := f.socket
			switch kind {
			case "dangling":
				if err := os.Symlink(filepath.Join(f.dir, "missing"), path); err != nil {
					t.Fatal(err)
				}
			case "symlink-parent-dotdot":
				root := filepath.Join(f.dir, "real")
				if err := os.MkdirAll(filepath.Join(root, "child"), 0700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(f.dir, "link")
				if err := os.Symlink(filepath.Join(root, "child"), link); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(root, "socket")
				if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
					t.Fatal(err)
				}
				f.writeWrapper(t, f.bin, link+"/../socket", "")
			case "foreign-socket":
				path += " "
				f.writeWrapper(t, f.bin, path, "")
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				listener.SetUnlinkOnClose(false)
				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
			case "file":
				if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if started, err := f.runner.Bootstrap(f.dir).Ensure(context.Background()); started || err == nil {
				t.Fatalf("Ensure = %v, %v; want an unknown endpoint error", started, err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("unknown endpoint changed: %v", err)
			}
		})
	}
}

func TestBootstrapDoesNotBindOwnershipToReplacementSocket(t *testing.T) {
	f := newBootstrapFixture(t, "")
	b := f.runner.Bootstrap(f.dir)
	run := b.run
	b.run = func(ctx context.Context, env []string, args ...string) (string, error) {
		if args[0] == "if-shell" {
			// Replace the original daemon after its successful startup reply.
			f.run(t, "kill-server")
			_ = os.Remove(f.socket)
			f.run(t, "new-session", "-ds", "replacement", "/bin/cat")
		}
		return run(ctx, env, args...)
	}
	if started, err := b.Ensure(context.Background()); !started || err == nil {
		t.Fatalf("replaced after startup: Ensure = %v, %v", started, err)
	}
	if _, err := b.owners.load(); !os.IsNotExist(err) {
		t.Fatalf("replacement was bound to startup ownership: %v", err)
	}
	if got := f.run(t, "show-options", "-sv", "exit-empty"); got != "on" {
		t.Fatalf("replacement server exit-empty = %q", got)
	}
}

func TestBootstrapPreservesSocketWithMismatchedProof(t *testing.T) {
	for _, kind := range []string{"path", "mtime", "replacement-inode", "corrupt-record"} {
		t.Run(kind, func(t *testing.T) {
			f := newBootstrapFixture(t, "")
			b := f.runner.Bootstrap(f.dir)
			requireBootstrap(t, b, true)
			owner, err := b.owners.load()
			if err != nil {
				t.Fatal(err)
			}
			f.run(t, "kill-server")
			waitFor(t, "isolated server exit", func() bool { return syscall.Kill(owner.PID, 0) == syscall.ESRCH })
			if _, err := os.Lstat(f.socket); os.IsNotExist(err) {
				t.Skip("native tmux removed the socket on exit")
			} else if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "path":
				owner.Path += ".different"
				err = b.owners.save(owner)
			case "mtime":
				mtime := time.Unix(0, owner.Mtime).Add(-time.Second)
				err = os.Chtimes(f.socket, mtime, mtime)
			case "replacement-inode":
				if err := os.Rename(f.socket, f.socket+".retained"); err != nil {
					t.Fatal(err)
				}
				listener, listenErr := net.ListenUnix("unix", &net.UnixAddr{Name: f.socket, Net: "unix"})
				if listenErr != nil {
					t.Fatal(listenErr)
				}
				listener.SetUnlinkOnClose(false)
				err = listener.Close()
			case "corrupt-record":
				err = os.WriteFile(filepath.Join(f.dir, ownerFilename), []byte("{}"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(f.socket)
			if err != nil {
				t.Fatal(err)
			}
			b = f.runner.Bootstrap(f.dir)
			if started, err := b.Ensure(context.Background()); started || err == nil {
				t.Fatalf("ownership mismatch: Ensure = %v, %v", started, err)
			}
			after, err := os.Lstat(f.socket)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("socket changed despite ownership mismatch: %v", err)
			}
		})
	}
}

func TestKeeperWaitsForWorkbenchServer(t *testing.T) {
	for _, version := range []string{"system", "native-3.0a"} {
		t.Run(version, func(t *testing.T) {
			var bin string
			if version == "native-3.0a" {
				bin = legacyTmux(t)
			}
			f := newBootstrapFixture(t, bin)
			home := filepath.Join(f.dir, "space and '$HOME")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			aiuse := filepath.Join(home, "fake aiuse's")
			receipt := filepath.Join(home, "receipt")
			script := "#!/bin/bash\nprintf '%s\\n' \"$PWD\" \"$PATH\" \"$LANG\" \"$@\" > \"${0%/*}/receipt\"\nexec /bin/sleep 30\n"
			if err := os.WriteFile(aiuse, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			k := exec.Command("/bin/bash", "../../scripts/rc-keeper.sh")
			k.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LANG=C", "DC_TMUX_PATH=" + f.wrapper,
				"DC_AIUSE_PATH=" + aiuse, "DC_RC_PROFILE=test", "DC_RC_SESSION=rc-fixture",
				"DC_RC_AUTO_TRUST=0", "DC_RC_INTERVAL=0.1", "DC_RC_RESTART_COOLDOWN=0.1"}
			log, err := os.Create(filepath.Join(f.dir, "keeper.log"))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			k.Stdout, k.Stderr = log, log
			if err := k.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = k.Process.Kill()
				_ = k.Wait()
				if t.Failed() {
					out, _ := os.ReadFile(log.Name())
					t.Logf("keeper output:\n%s", out)
				}
			}()
			time.Sleep(350 * time.Millisecond)
			if _, err := os.Lstat(f.socket); !os.IsNotExist(err) {
				t.Fatalf("keeper created a server before web: %v", err)
			}
			b := f.runner.Bootstrap(f.dir)
			requireBootstrap(t, b, true)
			if _, err := b.owners.load(); err != nil {
				t.Fatalf("empty server ownership was not recorded: %v", err)
			}
			waitFor(t, "keeper pane receipt", func() bool { _, err := os.Stat(receipt); return err == nil })
			out, err := os.ReadFile(receipt)
			pwd, envAndArgs, _ := strings.Cut(string(out), "\n")
			pwdInfo, pwdErr := os.Stat(pwd)
			homeInfo, homeErr := os.Stat(home)
			expected := []string{"/usr/bin:/bin", "C", "claude", "test", "remote-control", "--spawn", "same-dir", "--name", "rc-fixture"}
			if err != nil || pwdErr != nil || homeErr != nil || !os.SameFile(pwdInfo, homeInfo) ||
				envAndArgs != strings.Join(expected, "\n")+"\n" {
				t.Fatalf("keeper env/argv = %q, %v; want %q", out, err, expected)
			}
			if got := f.run(t, "show-options", "-qv", "-t", "rc-fixture", "@aiuse_profile"); got != "test" {
				t.Fatalf("keeper profile tag = %q", got)
			}
			testKeeperDisconnectRace(t, f, k.Env)
		})
	}
}

func legacyTmux(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("DC_TEST_LEGACY_TMUX")
	if bin == "" {
		t.Skip("set DC_TEST_LEGACY_TMUX to exercise native tmux 3.0a")
	}
	out, err := exec.Command(bin, "-V").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "tmux 3.0a" {
		t.Fatalf("unexpected legacy binary: %s (%v)", out, err)
	}
	return bin
}

func testKeeperDisconnectRace(t *testing.T, f bootstrapFixture, env []string) {
	t.Helper()
	pid, err := strconv.Atoi(f.run(t, "display-message", "-p", "#{pid}"))
	if err != nil || pid < 2 {
		t.Fatalf("cannot identify isolated tmux server: pid=%d, err=%v", pid, err)
	}
	// Let the second keeper see the running server, then stop the fixture server
	// when the keeper sends the create command. This wrapper always uses -S.
	disconnected := filepath.Join(f.dir, "disconnected")
	prelude := fmt.Sprintf(`if [[ "$1" == if-shell || "$1 $2" == "-N new-session" ]]; then
  %q -S %q -f /dev/null kill-server || exit 1
  for ((i=0; i<50; i++)); do
    /bin/kill -0 %d 2>/dev/null || break
    /bin/sleep 0.05
  done
  /bin/kill -0 %d 2>/dev/null && exit 1
  /bin/rm -f %q
  : > %q
fi`, f.bin, f.socket, pid, pid, f.socket, disconnected)
	// The first keeper stays attached to its independent command path.
	f.wrapper = filepath.Join(f.dir, "race-tmux")
	f.writeWrapper(t, f.bin, f.socket, prelude)
	race := exec.Command("/bin/bash", "../../scripts/rc-keeper.sh")
	race.Env = append(append([]string(nil), env...),
		"DC_TMUX_PATH="+f.wrapper, "DC_RC_SESSION=rc-race")
	if err := race.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = race.Process.Kill(); _ = race.Wait() }()
	waitFor(t, "keeper create command reaches the disconnected server", func() bool {
		_, err := os.Stat(disconnected)
		return err == nil
	})
	time.Sleep(250 * time.Millisecond)
	if _, err := os.Lstat(f.socket); !os.IsNotExist(err) {
		t.Fatalf("keeper replaced the disconnected server: %v", err)
	}
}
