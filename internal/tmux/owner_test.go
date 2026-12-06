package tmux

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnerStoreRejectsUntrustedRecords(t *testing.T) {
	for _, kind := range []string{"content", "duplicate", "oversized", "symlink", "hardlink", "public-file", "public-dir", "symlink-dir"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			store := ownerStore{dir: dir}
			path := filepath.Join(dir, ownerFilename)
			socket := socketIdentity{
				Path: filepath.Join(dir, "socket"), PID: os.Getpid(), UID: uint32(os.Getuid()),
				Device: 1, Inode: 2, Mtime: time.Now().UnixNano(),
			}
			if err := store.save(socket); err != nil {
				t.Fatal(err)
			}
			if record, err := store.load(); err != nil || record != socket {
				t.Fatalf("saved owner = %+v, %v", record, err)
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "content":
				err = os.WriteFile(path, []byte("{}\n"), 0600)
			case "duplicate":
				duplicate := bytes.Replace(original, []byte(`"pid":`), []byte(`"pid":1,"pid":`), 1)
				err = os.WriteFile(path, duplicate, 0600)
			case "oversized":
				err = os.WriteFile(path, append(original, bytes.Repeat([]byte(" "), 4096)...), 0600)
			case "symlink":
				target := filepath.Join(dir, "original")
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(target, path)
			case "hardlink":
				err = os.Link(path, filepath.Join(dir, "other-record"))
			case "public-file":
				err = os.Chmod(path, 0660)
			case "public-dir":
				err = os.Chmod(dir, 0770)
			case "symlink-dir":
				store.dir = filepath.Join(t.TempDir(), "redirected")
				err = os.Symlink(dir, store.dir)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.load(); err == nil {
				t.Fatal("untrusted ownership record was accepted")
			}
			if err := store.save(socket); err == nil {
				t.Fatal("untrusted ownership record was overwritten")
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("ownership record changed: %v", err)
			}
		})
	}
}
