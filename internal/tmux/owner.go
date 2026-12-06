package tmux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	ownerFilename = "tmux-owner.json"
	serverPIDJob  = `printf "%s\n" "$PPID"`
)

type socketIdentity struct {
	Path   string `json:"path"`
	PID    int    `json:"pid"`
	UID    uint32 `json:"uid"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	Mtime  int64  `json:"mtime_ns"`
}

func identifySocket(path string, pid int, info os.FileInfo) (socketIdentity, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeSocket == 0 || stat.Uid != uint32(os.Getuid()) {
		return socketIdentity{}, false
	}
	result := socketIdentity{
		Path: path, PID: pid, UID: stat.Uid, Device: uint64(stat.Dev),
		Inode: uint64(stat.Ino), Mtime: info.ModTime().UnixNano(),
	}
	return result, result.valid()
}

func (id socketIdentity) valid() bool {
	return filepath.IsAbs(id.Path) && !strings.ContainsAny(id.Path, "\r\n\x00") &&
		id.PID > 1 && id.UID == uint32(os.Getuid()) && id.Inode > 0 && id.Mtime > 0
}

func (id socketIdentity) stale(path string, info os.FileInfo) bool {
	socket, ok := identifySocket(path, id.PID, info)
	return ok && id == socket && errors.Is(syscall.Kill(id.PID, 0), syscall.ESRCH)
}

type ownerStore struct{ dir string }

func (s ownerStore) privateDir() (os.FileInfo, error) {
	if !filepath.IsAbs(s.dir) || filepath.Clean(s.dir) != s.dir {
		return nil, fmt.Errorf("tmux 所有權資料目錄須為明確的絕對路徑")
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("tmux 所有權資料目錄不符合私人目錄權限")
	}
	return info, nil
}

func (s ownerStore) load() (socketIdentity, error) {
	var id socketIdentity
	base, err := s.privateDir()
	if err != nil {
		return id, err
	}
	path := filepath.Join(s.dir, ownerFilename)
	link, err := os.Lstat(path)
	if err != nil {
		return id, err
	}
	if !link.Mode().IsRegular() {
		return id, fmt.Errorf("tmux 所有權記錄必須是一般檔案")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return id, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return id, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !os.SameFile(link, info) || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 ||
		!info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
		return id, fmt.Errorf("tmux 所有權記錄不符合私人檔案權限")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return id, err
	}
	if len(data) > 4096 || json.Unmarshal(data, &id) != nil || !id.valid() {
		return id, fmt.Errorf("tmux 所有權記錄格式無效")
	}
	// 本程式只寫單一固定 JSON 物件。拒絕重複、缺少與額外欄位。
	canonical, err := json.Marshal(id)
	if err != nil || !bytes.Equal(bytes.TrimSpace(data), canonical) {
		return id, fmt.Errorf("tmux 所有權記錄格式無效")
	}
	current, err := s.privateDir()
	if err != nil || !os.SameFile(base, current) {
		return id, fmt.Errorf("tmux 所有權資料目錄已變更")
	}
	return id, nil
}

func (s ownerStore) save(id socketIdentity) error {
	base, err := s.privateDir()
	if err != nil {
		return err
	}
	if _, err := s.load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(s.dir, ".tmux-owner-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = file.Chmod(0600)
	if err == nil {
		err = json.NewEncoder(file).Encode(id)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	current, err := s.privateDir()
	if err != nil {
		return err
	}
	if !os.SameFile(base, current) {
		return fmt.Errorf("tmux 所有權資料目錄已變更")
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, ownerFilename))
}
