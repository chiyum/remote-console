package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/chiyum/remote-console/internal/config"
	"github.com/chiyum/remote-console/internal/localcodex"
	"github.com/chiyum/remote-console/internal/tmux"
	"github.com/chiyum/remote-console/internal/validate"
)

const localModelLoadTimeout = 2 * time.Minute

var localModelHTTP = &http.Client{
	Transport: &http.Transport{
		// 故意不繼承代理設定，LM Studio 只在工作台所在主機讀取。
		DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (l *Launcher) launchLocal(ctx context.Context, req LaunchRequest) (LaunchResult, error) {
	if req.Profile != "" {
		return LaunchResult{}, fmt.Errorf("%w: 本地模型不使用 profile", validate.ErrInvalid)
	}
	dir, err := validate.Dir(l.Cfg.Home, req.Dir)
	if err != nil {
		return LaunchResult{}, err
	}
	if !l.Cfg.LocalAvailable() {
		return LaunchResult{}, fmt.Errorf("%w: 這台主機尚未設定本地模型", validate.ErrInvalid)
	}
	settings, err := l.Cfg.ReadLocalModel()
	if err != nil {
		return LaunchResult{}, &LaunchFailure{Message: err.Error()}
	}
	bin, err := l.Cfg.ToolBin("codex")
	if err != nil {
		return LaunchResult{}, &LaunchFailure{Message: err.Error()}
	}
	workbenchBin, err := os.Executable()
	if err != nil {
		return LaunchResult{}, &LaunchFailure{Message: "無法定位本地角色執行檔"}
	}
	instructions, err := localcodex.MainInstructions(settings, workbenchBin)
	if err != nil {
		return LaunchResult{}, &LaunchFailure{Message: err.Error()}
	}
	model, err := l.readyLocalModel(ctx, settings)
	if err != nil {
		return LaunchResult{}, &LaunchFailure{Message: err.Error()}
	}
	argv := append([]string{bin, "--no-daemon"}, localcodex.CodexArgs(settings, model)...)
	argv = append(argv, "-c", "developer_instructions="+strconv.Quote(instructions))
	spec := tmux.NewSessionSpec{
		Name:    tmux.LocalSessionPrefix + l.stamp() + "-" + randHex(6),
		Dir:     dir,
		Env:     append([]string{"PATH=" + l.Cfg.SessionPath, "LANG=" + l.Cfg.Lang}, localcodex.CodexEnv(l.Cfg.LocalHome(), bin, model, settings)...),
		Argv:    argv,
		Options: map[string]string{"@dc_created": "1"},
	}
	id, err := tmux.NewSession(ctx, l.Tmux, spec)
	if err != nil {
		screen := ""
		if tmux.IsSessionID(id) {
			screen = l.lastScreen(id)
			tmux.KillSession(context.Background(), l.Tmux, id)
		}
		return LaunchResult{}, &LaunchFailure{Message: "無法啟動本地 Codex 終端機", LastScreen: screen}
	}
	s := tmux.Session{ID: id, Name: spec.Name, Tool: "local"}
	if watch := l.beginSurviveWatch(ctx, s, ""); watch != nil {
		if err := watch(); err != nil {
			return LaunchResult{}, err
		}
	}
	return LaunchResult{Name: spec.Name, TermURL: "/term/?arg=" + spec.Name, Dir: dir}, nil
}

type localInstance struct {
	ID     string `json:"id"`
	Config struct {
		Context int `json:"context_length"`
	} `json:"config"`
}

type localInstalledModel struct {
	Key       string          `json:"key"`
	Type      string          `json:"type"`
	Instances []localInstance `json:"loaded_instances"`
}

func (l *Launcher) readyLocalModel(ctx context.Context, settings config.LocalModel) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, localModelLoadTimeout)
	defer cancel()
	// 空字串不可能是合法的雲端 profile。冷載期間串行查詢及載入，避免同時載兩份模型。
	unlock, err := l.codexLaunchLock(ctx, "")
	if err != nil {
		return "", fmt.Errorf("等待本地模型啟動逾時")
	}
	defer unlock()

	lookup := func() (localInstalledModel, error) {
		probe, cancelProbe := context.WithTimeout(ctx, 5*time.Second)
		defer cancelProbe()
		var result struct {
			Models []localInstalledModel `json:"models"`
		}
		if err := lmStudioJSON(probe, settings.Endpoint, "/api/v1/models", nil, &result); err != nil {
			return localInstalledModel{}, fmt.Errorf("無法連線到本機 LM Studio API，請確認服務後重試：%w", err)
		}
		for _, m := range result.Models {
			if m.Key == settings.Model && m.Type == "llm" {
				return m, nil
			}
		}
		return localInstalledModel{}, fmt.Errorf("LM Studio 找不到已安裝的指定模型 %s", settings.Model)
	}
	installed, err := lookup()
	if err != nil {
		return "", err
	}
	if len(installed.Instances) == 0 {
		body, _ := json.Marshal(map[string]any{"model": settings.Model, "context_length": settings.Context})
		if err := lmStudioJSON(ctx, settings.Endpoint, "/api/v1/models/load", body, nil); err != nil {
			return "", fmt.Errorf("LM Studio 載入指定模型失敗，請確認後重試：%w", err)
		}
		installed, err = lookup()
		if err != nil {
			return "", err
		}
	}
	for _, instance := range installed.Instances {
		if instance.ID == settings.Model && instance.Config.Context == settings.Context {
			return instance.ID, nil
		}
	}
	for _, instance := range installed.Instances {
		if config.ValidLocalModelName(instance.ID) && instance.Config.Context == settings.Context {
			return instance.ID, nil
		}
	}
	return "", fmt.Errorf("指定模型未以 %d context 載入，請在 LM Studio 確認模型設定後重試", settings.Context)
}

func lmStudioJSON(ctx context.Context, endpoint, path string, body []byte, dst any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := localModelHTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("LM Studio HTTP %d", res.StatusCode)
	}
	if dst != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(dst)
	}
	return nil
}
