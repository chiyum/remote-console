// Package localcodex 提供單一本地工作台的 Codex runtime 與角色程序。
package localcodex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/chiyum/remote-console/internal/config"
)

const (
	provider   = "lmstudio"
	roleEnv    = "DC_LOCAL_ROLE_MODEL"
	roleBinEnv = "DC_LOCAL_ROLE_CODEX"
	roleAPIEnv = "DC_LOCAL_ROLE_ENDPOINT"
)

func CodexArgs(settings config.LocalModel, model string) []string {
	return []string{"--strict-config", "-m", model, "-c", "model_provider=" + strconv.Quote(provider),
		"-c", "model_context_window=" + strconv.Itoa(settings.Context),
	}
}

func CodexEnv(home, bin, model string, settings config.LocalModel) []string {
	// 用內建 LM Studio provider 的端點覆蓋，不進 --oss 的安裝／預設模型流程。
	return []string{
		"CODEX_HOME=" + home,
		"CODEX_OSS_BASE_URL=" + settings.Endpoint + "/v1",
		"NO_PROXY=127.0.0.0/8,::1,localhost", "no_proxy=127.0.0.0/8,::1,localhost",
		"DC_LOCAL_CODEX_HOME=" + home, roleEnv + "=" + model, roleBinEnv + "=" + bin,
		roleAPIEnv + "=" + settings.Endpoint,
	}
}

func MainInstructions(settings config.LocalModel, workbenchBin string) (string, error) {
	for _, file := range []string{"AGENTS.md", "workflows/README.md", "workflows/LANE_PROTOCOL.md"} {
		if _, err := os.Stat(filepath.Join(settings.WorkflowRoot, file)); err != nil {
			return "", fmt.Errorf("無法讀取共用工作流：%s", file)
		}
	}
	return fmt.Sprintf(`你是本地工作台的主 Codex。~/.codex 的實際共用來源在 %q。
依該目錄 live AGENTS.md、workflows/README.md 與實際命中的其他規則工作；用檔案工具讀取並遵守。只有本地工具接法與模型路由採此說明，角色順序、個別職責、人工停點與必要證據仍以共用制度為準。
本入口的模型固定為同一個本機 LM Studio 實例，所有角色皆使用此模型。共用文件指向雲端 model / effort / provider 時，以這條本地路由為準。
派遣必要角色時，用本機 shell 工具以 stdin 說明這一次角色的具體責任與交付，再附完成它所需的原始要求、基準、凍結來源、授權及證據。只交當前角色的任務，其餘階段的操作以背景說明。pm-scope 只唯讀擬清單，實作、寫檔與跑測試留給後續角色。使用目前工作目錄，並選定一個已存在的任務證據目錄：
%q local-role <pm-scope|architect|reviewer|qa|pm-verdict> <證據目錄>
每次呼叫建立獨立 Codex session。先取得 pm-scope 並依級別完成凍結與確認，才交 architect；必要預檢後依序交 reviewer、qa、pm-verdict。將前一責任的實際產物及證據位置交棒。按適用級別派遣，只有已授權且符合當前級別的寫入才進 architect。兩個 PM 階段必須有不同 thread ID。派遣會連到本機模型，為這條 local-role 命令使用 shell 工具的單次 sandbox 核准（若工具提供 sandbox_permissions，填 require_escalated 並說明角色與本機端點）。角色內部仍使用自己的 sandbox。
保留每次派遣的 receipt.json、events.jsonl 與 final.md。角色回傳狀態與驗收裁決分別判定。若必要角色無法執行、退出失敗、缺真實會話紀錄，或明示 AGENT_UNAVAILABLE，列為 AGENT_UNAVAILABLE，保留受影響 gate 未過。若 receipt 有 writerHold，寫入角色尚未確認結束，先核對原工作單元與工具程序，勿重派同一工作。主 session 不代簽，不改用雲端角色。`, settings.WorkflowRoot, workbenchBin), nil
}

// Init 建立本地專用目錄。設定可先部署至 staging，再搬至工作台資料目錄。
func Init(home string, settings config.LocalModel) error {
	if !filepath.IsAbs(home) {
		return fmt.Errorf("本地 Codex 目錄須為絕對路徑")
	}
	if err := settings.Validate(); err != nil {
		return err
	}
	if _, err := MainInstructions(settings, ""); err != nil {
		return err
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		return fmt.Errorf("本地 Codex 目的目錄必須是新目錄")
	}
	stage, err := os.MkdirTemp(filepath.Dir(home), ".local-codex-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	settingsJSON, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "settings.json"), append(settingsJSON, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Symlink(filepath.Join(settings.WorkflowRoot, "AGENTS.md"), filepath.Join(stage, "AGENTS.md")); err != nil {
		return err
	}
	// 工作規則保持 live；專用目錄只放本機配置與 Codex 的 session 資料。
	const codexConfig = `model_provider = "lmstudio"
sandbox_mode = "workspace-write"
approval_policy = "on-request"
cli_auth_credentials_store = "file"
check_for_update_on_startup = false
web_search = "disabled"

[features]
multi_agent_v2 = false
apps = false
plugins = false

[agents]
enabled = false

[analytics]
enabled = false

[feedback]
enabled = false
`
	if err := os.WriteFile(filepath.Join(stage, "config.toml"), []byte(codexConfig), 0o600); err != nil {
		return err
	}
	return os.Rename(stage, home)
}

func replaceEnv(old, values []string) []string {
	keys := make(map[string]bool, len(values))
	for _, pair := range values {
		key, _, _ := strings.Cut(pair, "=")
		keys[key] = true
	}
	env := make([]string, 0, len(old)+len(values))
	for _, pair := range old {
		key, _, _ := strings.Cut(pair, "=")
		if !keys[key] {
			env = append(env, pair)
		}
	}
	return append(env, values...)
}
