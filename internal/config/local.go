package config

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

const localSettingsName = "settings.json"

type LocalModel struct {
	Endpoint     string `json:"endpoint"`
	Model        string `json:"model"`
	Context      int    `json:"contextLength"`
	WorkflowRoot string `json:"workflowRoot"`
}

func (c Config) LocalHome() string {
	if c.LocalCodexHome != "" {
		return c.LocalCodexHome
	}
	if c.DataDir == "" {
		return ""
	}
	return filepath.Join(c.DataDir, "local-codex")
}

// LocalAvailable 只判斷是否由主機啟用；暫時無法連線時保留入口供重試。
func (c Config) LocalAvailable() bool {
	return filepath.IsAbs(c.LocalHome()) && fileExists(filepath.Join(c.LocalHome(), localSettingsName))
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

var localModelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,199}$`)

func ValidLocalModelName(name string) bool { return localModelName.MatchString(name) }

func (c Config) ReadLocalModel() (LocalModel, error) {
	var settings LocalModel
	home := c.LocalHome()
	if fi, err := os.Lstat(home); err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return settings, fmt.Errorf("本地模型需要獨立的 0700 Codex 目錄")
	}
	for _, name := range []string{localSettingsName, "config.toml"} {
		if fi, err := os.Lstat(filepath.Join(home, name)); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
			return settings, fmt.Errorf("本地模型的 %s 必須是私有檔案", name)
		}
	}
	file, err := os.Open(filepath.Join(home, localSettingsName))
	if err != nil {
		return settings, err
	}
	defer file.Close()
	dec := json.NewDecoder(io.LimitReader(file, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&settings); err != nil {
		return settings, fmt.Errorf("無法讀取本地模型設定：%w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return settings, fmt.Errorf("本地模型設定必須只有一個 JSON 物件")
	}
	err = settings.Validate()
	return settings, err
}

func (settings *LocalModel) Validate() error {
	endpoint, err := url.Parse(settings.Endpoint)
	if err != nil || endpoint.Scheme != "http" || endpoint.User != nil || endpoint.Path != "" ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return fmt.Errorf("LM Studio 位址須為 http loopback，並指定埠號")
	}
	ip := net.ParseIP(endpoint.Hostname())
	port, err := strconv.ParseUint(endpoint.Port(), 10, 16)
	if ip == nil || !ip.IsLoopback() || err != nil || port == 0 {
		return fmt.Errorf("LM Studio 位址須為 http loopback，並指定埠號")
	}
	settings.Endpoint = "http://" + net.JoinHostPort(ip.String(), strconv.FormatUint(port, 10))
	if !ValidLocalModelName(settings.Model) || settings.Context <= 0 {
		return fmt.Errorf("本地模型設定需要已安裝的模型名稱與 contextLength")
	}
	if !filepath.IsAbs(settings.WorkflowRoot) {
		return fmt.Errorf("共用工作流目錄須為絕對路徑")
	}
	return nil
}
