#!/bin/bash
set -euo pipefail
umask 077

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd -P)"
source "$REPO_DIR/scripts/artifact-lib.sh"
TARGET_HOME="$(release_target_home "${TARGET_HOME:-$HOME}")"
REAL_HOME="$(release_real_home)" || release_fail "無法確認登入家目錄"
PREFIX="$TARGET_HOME/.local/share/dev-console"
BIN_DIR="$PREFIX/bin"
INSTALLED="$BIN_DIR/dev-console"
RELEASES="$PREFIX/releases"
CACHE="$PREFIX/artifact-cache"
WORK=""
LOCK=""
RELEASE_DONE=0
cleanup() {
  local rc=$?
  [ -z "$WORK" ] || rm -rf "${WORK:?}"
  release_unlock
  if [ "$RELEASE_DONE" != 1 ]; then
    [ "$rc" -ne 0 ] || rc=1
    exit "$rc"
  fi
}
trap cleanup EXIT

usage() {
  cat >&2 <<'EOF'
用法：
  scripts/artifact.sh configure <可信 Team ID> signer|verifier
  scripts/artifact.sh build <輸出檔> <Developer ID 憑證 SHA-1>
  scripts/artifact.sh verify <成品> <SHA-256>
  scripts/artifact.sh stage <成品> <SHA-256>
  scripts/artifact.sh check <暫存 SHA-256> <現用 SHA-256|absent> [--migrate-adhoc]
  scripts/artifact.sh apply <暫存 SHA-256> <現用 SHA-256|absent> --offline [--migrate-adhoc]
  scripts/artifact.sh restore <暫存 SHA-256> <現用 SHA-256> --offline
EOF
  exit 1
}

require_policy() {
  [ -n "$RELEASE_TEAM" ] || release_fail "先依可信 Team ID 配置本機簽章政策"
}

validate_digest() { release_digest "$1" || release_fail "SHA-256 格式錯誤（需小寫 64 位十六進位）"; }
absolute_path() { case "$1" in /*) printf '%s' "$1";; *) printf '%s/%s' "$PWD" "$1";; esac; }

replace_verified() { # src dst sha
  local rc=0
  [ ! -L "$2" ] && { [ ! -e "$2" ] || [ -f "$2" ]; } ||
    release_fail "目的地須為實體檔：$2"
  install_if_changed "$1" "$2" 755 release_verify_digest "$3" || rc=$?
  [ "$rc" -lt 2 ] || release_fail "成品未能安全驗證並替換：$2"
}

configure_policy() {
  local team="$1" role="$2"
  [[ "$team" =~ ^[A-Z0-9]{10}$ ]] && [[ "$role" = signer || "$role" = verifier ]] || usage
  if [ -n "$RELEASE_TEAM" ]; then
    [ "$RELEASE_TEAM" = "$team" ] && [ "$RELEASE_ROLE" = "$role" ] ||
      release_fail "本機已有不同的簽章政策，請先核對簽章身分與授權遷移"
    return 0
  fi
  WORK="$(mktemp -d "$PREFIX/.policy.XXXXXX")"
  printf '%s %s %s\n' "$RELEASE_POLICY_VERSION" "$team" "$role" > "$WORK/policy"
  mv "$WORK/policy" "$PREFIX/signing-policy"
  printf '本機簽章政策已配置。\n'
}

build_artifact() {
  local output="$1" identity="$2" unsigned toolchain key entry artifact digest identity_list output_dir payload
  [ "$RELEASE_ROLE" = signer ] || release_fail "本主機是驗證端，請使用簽署端提供的成品"
  [[ "$identity" =~ ^[A-Fa-f0-9]{40}$ ]] || release_fail "簽署者須指定 Developer ID 憑證的 SHA-1 指紋"
  output_dir="$(cd "$(dirname "$output")" && pwd -P)" || release_fail "請指定已存在的輸出目錄"
  ! release_same_dir "$output_dir" "$BIN_DIR" &&
    ! release_same_dir "$output_dir" "$REAL_HOME/.local/share/dev-console/bin" ||
    release_fail "build 只匯出成品。現用目錄須走 apply"
  output="$output_dir/$(basename "$output")"
  [ ! -L "$output" ] && { [ ! -e "$output" ] || [ -f "$output" ]; } || release_fail "輸出須為實體檔"
  identity="$(printf '%s' "$identity" | tr '[:lower:]' '[:upper:]')"
  mkdir -p "$CACHE"
  WORK="$(mktemp -d "$CACHE/.build.XXXXXX")"
  (cd "$REPO_DIR" && go build -trimpath -buildvcs=false -o "$WORK/dev-console" ./cmd/dev-console)
  unsigned="$(release_sha "$WORK/dev-console")"
  payload="$(release_payload_sha "$WORK/dev-console" "$WORK/.payload")" ||
    release_fail "無法建立簽署前程式內容摘要"
  toolchain="$(cd "$REPO_DIR" && go version)"
  key="$(printf '%s\n' "$unsigned" "$toolchain" "$RELEASE_POLICY_VERSION" "$RELEASE_IDENTIFIER" \
    "$RELEASE_TEAM" "$identity" 'runtime timestamp default-dr no-extra-entitlements' |
    /usr/bin/shasum -a 256 | cut -d ' ' -f 1)"
  entry="$CACHE/$key"
  release_check_dirs "$entry"
  artifact="$entry/dev-console"
  if [ -d "$entry" ]; then
    release_file "$entry/sha256" && read -r digest < "$entry/sha256" && release_digest "$digest" &&
      release_verify_digest "$digest" "$artifact" ||
      release_fail "快取成品未通過完整驗證：$entry"
    [ "$(release_payload_sha "$artifact" "$WORK/.payload")" = "$payload" ] ||
      release_fail "快取成品與目前建置內容不符：$entry"
    printf '重用已驗簽成品。\n'
  else
    identity_list="$(LC_ALL=C "$RELEASE_SECURITY" find-identity -v -p codesigning)" ||
      release_fail "無法查詢本機簽章身分"
    grep -Eq "^[[:space:]]*[0-9]+\\)[[:space:]]+$identity[[:space:]]+\"Developer ID Application: .*\\($RELEASE_TEAM\\)\"$" <<<"$identity_list" ||
      release_fail "簽章鑰匙圈沒有指定 Team 的有效 Developer ID Application 身分"
    LC_ALL=C "$RELEASE_CODESIGN" --force --sign "$identity" --identifier "$RELEASE_IDENTIFIER" \
      --options runtime --timestamp -- "$WORK/dev-console"
    release_verify "$WORK/dev-console" || release_fail "新成品未通過正式簽章驗證"
    [ "$(release_payload_sha "$WORK/dev-console" "$WORK/.payload")" = "$payload" ] ||
      release_fail "簽章成品與目前建置內容不符"
    rm "$WORK/.payload"
    digest="$(release_sha "$WORK/dev-console")"
    printf '%s\n' "$digest" > "$WORK/sha256"
    mv "$WORK" "$entry"
    WORK=""
  fi
  if [ -e "$output" ]; then
    release_verify_digest "$digest" "$output" || release_fail "輸出檔已存在且內容不同，請指定新檔名"
  else
    replace_verified "$artifact" "$output" "$digest"
  fi
  printf 'SHA-256 %s\n' "$digest"
}

stage_artifact() { # input sha
  local src="$1" digest="$2" dir="$RELEASES/$2"
  validate_digest "$digest"
  release_check_dirs "$dir"
  release_verify_digest "$digest" "$src" || release_fail "成品摘要或簽章不符：$src"
  mkdir -p "$dir"
  replace_verified "$src" "$dir/dev-console" "$digest"
}

check_transition() {
  local candidate="$1" expected="$2" migrate="$3" old_dr new_dr
  validate_digest "$candidate"
  [ "$expected" = absent ] || validate_digest "$expected"
  release_check_dirs "$RELEASES/$candidate"
  CANDIDATE="$RELEASES/$candidate/dev-console"
  release_verify_digest "$candidate" "$CANDIDATE" || release_fail "暫存成品摘要或簽章不符"
  CURRENT="$(installed_digest)"
  [ "$CURRENT" = "$expected" ] || release_fail "現用成品 SHA-256 與指定基準不符"
  if [ "$CURRENT" = absent ]; then
    [ "$migrate" = 0 ] || release_fail "沒有可遷移的現用 ad-hoc 成品"
  elif [ "$migrate" = 1 ]; then
    release_verify_adhoc "$INSTALLED" || release_fail "首次遷移須從指定且原簽章有效的 ad-hoc 成品開始"
  else
    release_verify_digest "$CURRENT" "$INSTALLED" || release_fail "現用成品未通過正式政策，初次 ad-hoc 遷移須明示"
    old_dr="$(release_dr "$INSTALLED")"
    new_dr="$(release_dr "$CANDIDATE")"
    release_matches_requirement "$old_dr" "$CANDIDATE" &&
      release_matches_requirement "$new_dr" "$INSTALLED" ||
      release_fail "現用與候選成品的 designated requirement 未能雙向通過"
  fi
}

installed_digest() {
  if [ ! -e "$INSTALLED" ] && [ ! -L "$INSTALLED" ]; then
    printf 'absent\n'
  else
    release_file "$INSTALLED" || release_fail "現用成品須為實體檔"
    release_sha "$INSTALLED"
  fi
}

require_offline_web() {
  local label plist program domain probe address port rc
  release_same_dir "$TARGET_HOME" "$REAL_HOME" || return 0
  release_file "$PREFIX/install.env" || release_fail "找不到既有安裝紀錄，無法核對 web 服務"
  label="$(sed -n 's/^DC_LABEL_PREFIX=//p' "$PREFIX/install.env")"
  [[ "$label" =~ ^[A-Za-z0-9][A-Za-z0-9-]*(\.[A-Za-z0-9][A-Za-z0-9-]*)+$ ]] ||
    release_fail "無法確認既有 web 服務 label"
  label="$label.dev-console.web"
  plist="$TARGET_HOME/Library/LaunchAgents/$label.plist"
  release_file "$plist" || release_fail "無法確認既有 web 服務 plist"
  domain="gui/$EUID"
  release_check_dirs "$TARGET_HOME/Library" "$TARGET_HOME/Library/LaunchAgents"
  program="$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist" 2>/dev/null)" ||
    release_fail "無法確認既有 web 服務執行路徑"
  [ "$(basename "$program")" = dev-console ] &&
    release_same_dir "$(dirname "$program")" "$BIN_DIR" ||
    release_fail "既有 web 服務執行路徑與目標不同"
  LC_ALL=C /bin/launchctl print "$domain" >/dev/null 2>&1 || release_fail "無法確認 launchd GUI domain"
  if probe="$(LC_ALL=C /bin/launchctl print "$domain/$label" 2>&1)"; then
    release_fail "web 服務仍載入，保留現用成品"
  fi
  grep -Fxq "Could not find service \"$label\" in domain for user gui: $EUID" <<<"$probe" ||
    release_fail "無法確認 web 服務已卸載"
  # 檢查實際 plist 的 UI 和 hook 端口，避免只檢查預設或呼叫者傳入的無關 port。
  for address in DC_LISTEN_ADDR DC_HOOK_ADDR; do
    port="$(/usr/libexec/PlistBuddy -c "Print :EnvironmentVariables:$address" "$plist" 2>/dev/null)" ||
      release_fail "無法確認現用 $address"
    [[ "$port" =~ ^127\.0\.0\.1:([1-9][0-9]{0,4})$ ]] && [ "${BASH_REMATCH[1]}" -le 65535 ] ||
      release_fail "無法確認現用 $address 的 loopback port"
    port="${BASH_REMATCH[1]}"
    rc=0
    probe="$(LC_ALL=C /usr/sbin/lsof -nP -iTCP:"$port" -Fp 2>&1)" || rc=$?
    [ "$rc" -eq 1 ] && [ -z "$probe" ] || release_fail "現用 port $port 仍有連線、listener 或狀態未知"
  done
}

backup_installed() {
  local migrate="$1" legacy="$RELEASES/adhoc-$CURRENT" rc=0
  [ "$CURRENT" != absent ] || return 0
  if [ "$migrate" = 0 ]; then
    stage_artifact "$INSTALLED" "$CURRENT"
  else
    release_check_dirs "$legacy"
    mkdir -p "$legacy"
    install_if_changed "$INSTALLED" "$legacy/dev-console" 755 verify_legacy_backup || rc=$?
    [ "$rc" -lt 2 ] &&
      verify_legacy_backup "$legacy/dev-console" || release_fail "無法保存可追溯的 ad-hoc 遷移備份"
  fi
}

verify_legacy_backup() {
  release_file "$1" && [ "$(release_sha "$1")" = "$CURRENT" ] && release_verify_adhoc "$1"
}

verify_pending_swap() {
  release_verify_digest "$candidate" "$1" || return 1
  [ "$(installed_digest)" = "$CURRENT" ] || {
    printf '現用成品在檢查後已變動。\n' >&2
    return 1
  }
  # 備份/驗簽需要時間，緊接 rename 再檢查一次服務與 socket。
  (require_offline_web)
}

release_check_dirs "$TARGET_HOME/.local" "$TARGET_HOME/.local/share" "$PREFIX" "$BIN_DIR" "$RELEASES" "$CACHE"
release_load_policy
action="${1:-}"
[ "$#" -gt 0 ] || usage
shift
case "$action" in
  configure)
    [ "$#" -eq 2 ] || usage
    release_lock
    configure_policy "$@"
    ;;
  build)
    [ "$#" -eq 2 ] || usage
    release_lock
    require_policy
    build_artifact "$(absolute_path "$1")" "$2"
    ;;
  verify|stage)
    [ "$#" -eq 2 ] || usage
    case "$action" in
      verify)
        require_policy
        validate_digest "$2"
        file="$(absolute_path "$1")"
        release_verify_digest "$2" "$file" || release_fail "成品摘要或簽章不符"
        printf 'SHA-256 %s\n' "$2"
        LC_ALL=C "$RELEASE_CODESIGN" --display --verbose=4 -- "$file" 2>&1 |
          grep -E '^(Identifier|TeamIdentifier|CDHash|Timestamp)=|^CodeDirectory '
        release_dr "$file"
        ;;
      stage)
        release_lock
        require_policy
        stage_artifact "$(absolute_path "$1")" "$2"
        ;;
    esac
    ;;
  check|apply|restore)
    [ "$#" -ge 2 ] || usage
    candidate="$1"
    expected="$2"
    shift 2
    if [ "$action" != check ]; then
      [ "${1:-}" = --offline ] || usage
      shift
      release_lock
    fi
    migrate=0
    if [ "$#" -eq 1 ] && [ "$1" = --migrate-adhoc ] && [ "$action" != restore ]; then
      migrate=1
      shift
    fi
    [ "$#" -eq 0 ] || usage
    [ "$action" != restore ] || [ "$expected" != absent ] || usage
    require_policy
    check_transition "$candidate" "$expected" "$migrate"
    if [ "$action" = check ]; then
      printf '簽章與更換基準檢查通過。\n'
    elif [ "$candidate" = "$CURRENT" ]; then
      printf '同一成品，現用檔案無須替換。\n'
    else
      require_offline_web
      backup_installed "$migrate"
      mkdir -p "$BIN_DIR"
      install_if_changed "$CANDIDATE" "$INSTALLED" 755 verify_pending_swap ||
        release_fail "未能安全驗證並替換現用成品"
      printf '成品已換檔，啟用與健康檢查須在已安排的維護時段完成。\n'
    fi
    ;;
  *) usage ;;
esac
RELEASE_DONE=1
