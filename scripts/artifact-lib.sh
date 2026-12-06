#!/bin/bash
# 由安裝與成品命令共用的本機發行規則。

RELEASE_IDENTIFIER=com.chiyum.remote-console
RELEASE_POLICY_VERSION=developer-id-v1
RELEASE_CODESIGN=/usr/bin/codesign
RELEASE_LIPO=/usr/bin/lipo
RELEASE_SECURITY=/usr/bin/security
RELEASE_OTOOL=/usr/bin/otool

release_fail() { printf '錯誤：%s\n' "$*" >&2; exit 1; }
release_sha() { /usr/bin/shasum -a 256 < "$1" | cut -d ' ' -f 1; }
release_digest() { [[ "$1" =~ ^[0-9a-f]{64}$ ]]; }

release_real_home() {
  local home
  home="$(/usr/bin/dscl . -read "/Users/$(/usr/bin/id -un)" NFSHomeDirectory 2>/dev/null |
    sed -n 's/^NFSHomeDirectory: //p')" || home=""
  if [ -z "$home" ]; then
    home="$(/usr/bin/id -P | awk -F: 'NF == 10 { print $9 }')" || return 1
  fi
  [[ "$home" = /* && "$home" != *$'\n'* ]] && (cd -P -- "$home" && pwd -P)
}

release_target_home() {
  local path="$1" path_suffix="" dir
  if dir="$(cd -P -- "$path" 2>/dev/null && pwd -P)"; then
    printf '%s\n' "$dir"
    return
  fi
  # 尚未建立的目標可安裝，但不能讓 mkdir 把不可解析的 .. 路徑導向真家目錄。
  case "/$path/" in
    */../*) release_fail "尚未建立的 TARGET_HOME 不可含 .. 路徑段" ;;
  esac
  case "$path" in /*) ;; *) path="$PWD/$path" ;; esac
  while [ ! -e "$path" ] && [ ! -L "$path" ]; do
    path_suffix="/$(basename "$path")$path_suffix"
    path="$(dirname "$path")"
  done
  dir="$(cd -P -- "$path" && pwd -P)" || release_fail "無法解析目標家目錄"
  printf '%s%s\n' "${dir%/}" "$path_suffix"
}

release_same_dir() { [[ "$1" -ef "$2" ]]; }

release_load_policy() {
  local policy="$PREFIX/signing-policy" version extra
  RELEASE_TEAM=""
  RELEASE_ROLE=""
  if [ ! -e "$policy" ] && [ ! -L "$policy" ]; then
    return 0
  fi
  [ -f "$policy" ] && [ ! -L "$policy" ] &&
    [ "$(/usr/bin/stat -f '%u:%Lp' "$policy")" = "$EUID:600" ] ||
    release_fail "簽章政策須是本使用者的 0600 實體檔：$policy"
  [ "$(wc -l < "$policy" | tr -d ' ')" = 1 ] &&
    read -r version RELEASE_TEAM RELEASE_ROLE extra < "$policy" &&
    [ "$version" = "$RELEASE_POLICY_VERSION" ] && [ -z "$extra" ] &&
    [[ "$RELEASE_TEAM" =~ ^[A-Z0-9]{10}$ ]] &&
    [[ "$RELEASE_ROLE" = signer || "$RELEASE_ROLE" = verifier ]] ||
    release_fail "簽章政策格式錯誤：$policy"
}

release_lock() {
  mkdir -p -m 700 "$PREFIX"
  [ "$(/usr/bin/stat -f '%u:%Lp' "$PREFIX")" = "$EUID:700" ] ||
    release_fail "成品目錄須屬於目前使用者且為 0700：$PREFIX"
  mkdir "$PREFIX/.artifact.lock" 2>/dev/null || release_fail "已有成品作業持鎖：$PREFIX/.artifact.lock"
  LOCK="$PREFIX/.artifact.lock"
  release_load_policy
}

release_unlock() { [ -z "$LOCK" ] || rmdir "$LOCK"; }

# 同目錄暫存再 rename，執行中的程式／腳本仍可使用舊 inode。
# 0 已更新，1 內容相同，2 寫入或檢查失敗。
install_if_changed() {
  local src="$1" dst="$2" mode="$3" tmp
  shift 3
  if [ -f "$dst" ] && cmp -s "$src" "$dst"; then
    return 1
  fi
  tmp="$(mktemp "$(dirname "$dst")/.dc-install.XXXXXX")" || return 2
  if [ "$#" -gt 0 ]; then
    # 成品複製時保留 macOS 擴充屬性，包含可能存在的 quarantine。
    /usr/bin/env -u COPYFILE_DISABLE /bin/cp -p "$src" "$tmp" || { rm -f "$tmp"; return 2; }
  else
    cat "$src" > "$tmp" || { rm -f "$tmp"; return 2; }
  fi
  if ! chmod "$mode" "$tmp" ||
    { [ "$#" -gt 0 ] && ! "$@" "$tmp"; } ||
    ! mv -f "$tmp" "$dst"; then
    rm -f "$tmp"
    return 2
  fi
  echo "已更新：$dst"
}

release_file() { [ -f "$1" ] && [ ! -L "$1" ]; }

release_check_unmanaged_binary() {
  local file="$1" details
  [ -e "$file" ] || [ -L "$file" ] || return 0
  if ! details="$(LC_ALL=C "$RELEASE_CODESIGN" --display --verbose=4 -- "$file" 2>&1)"; then
    grep -Eq ': code object is not signed at all$' <<<"$details" ||
      release_fail "無法確認現用成品的簽章，保留現用檔"
    return 0
  fi
  # 政策遺失時僅用原檔身分作拒絕哨兵，絕不由此選出新的可信 Team。
  if grep -Fqx "Identifier=$RELEASE_IDENTIFIER" <<<"$details" &&
    grep -Eq '^Authority=Developer ID Application: .+' <<<"$details"; then
    release_fail "現用成品有正式簽章，請先恢復本機簽章政策"
  fi
  grep -Eq '^Identifier=.+$' <<<"$details" && grep -Eq '^(Signature=adhoc$|Authority=.+$)' <<<"$details" ||
    release_fail "無法確認現用成品的簽章，保留現用檔"
}

release_check_dirs() {
  local path
  for path in "$@"; do
    [ ! -L "$path" ] && { [ ! -e "$path" ] || [ -d "$path" ]; } ||
      release_fail "安裝目錄須為實體目錄：$path"
  done
}

release_dr() {
  LC_ALL=C "$RELEASE_CODESIGN" --display -r- -- "$1" 2>&1 |
    sed -n 's/^designated => //p'
}

release_payload_sha() {
  local file="$1" scratch="$2" details offset
  /bin/cp "$file" "$scratch" || return 1
  if ! details="$(LC_ALL=C "$RELEASE_CODESIGN" --remove-signature -- "$scratch" 2>&1)"; then
    grep -Eq ': code object is not signed at all$' <<<"$details" || return 1
  fi
  # Go build 產出本機架構的 64-bit little-endian Mach-O。移除簽章後，Go linker 與 codesign
  # 對 __LINKEDIT 的虛擬記憶體大小有不同填法。只忽略這個欄位，其他 load commands 與程式內容都比對。
  [ "$(od -An -tx1 -N4 "$scratch" | tr -d '[:space:]')" = cffaedfe ] || return 1
  offset="$(LC_ALL=C "$RELEASE_OTOOL" -l "$scratch" | awk '
    BEGIN { next_offset = 32 }
    /^Load command [0-9]+$/ { current_offset = next_offset }
    $1 == "cmd" { command = $2 }
    $1 == "cmdsize" {
      if ($2 !~ /^[0-9]+$/ || $2 < 8 || $2 % 8 != 0) { bad = 1; exit 1 }
      command_size = $2
      next_offset += command_size
    }
    $1 == "segname" && $2 == "__LINKEDIT" && command == "LC_SEGMENT_64" && command_size == 72 {
      matches++
      result = current_offset + 32
    }
    END { if (bad || matches != 1) exit 1; print result }
  ')" || return 1
  [ "$((offset + 8))" -le "$(/usr/bin/stat -f '%z' "$scratch")" ] || return 1
  /bin/dd if=/dev/zero of="$scratch" bs=1 count=8 seek="$offset" conv=notrunc 2>/dev/null || return 1
  release_sha "$scratch"
}

release_matches_requirement() {
  LC_ALL=C "$RELEASE_CODESIGN" --verify --strict --all-architectures -R="$1" -- "$2"
}

release_verify() {
  local file="$1" requirement arches arch details dr
  release_file "$file" || return 1
  # 由受信政策組成驗證條件，不能從送驗成品選擇 Team 或接受它自報的 Authority。
  requirement="anchor apple generic and identifier \"$RELEASE_IDENTIFIER\" and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = \"$RELEASE_TEAM\""
  release_matches_requirement "$requirement" "$file" || return 1
  arches="$("$RELEASE_LIPO" -archs "$file")" || return 1
  case " $arches " in
    *" $(uname -m) "*) ;;
    *) printf '成品沒有目前的 macOS 架構。\n' >&2; return 1 ;;
  esac
  for arch in $arches; do
    details="$(LC_ALL=C "$RELEASE_CODESIGN" --display --verbose=4 --arch "$arch" -- "$file" 2>&1)" || return 1
    grep -Fqx "Identifier=$RELEASE_IDENTIFIER" <<<"$details" &&
      grep -Fqx "TeamIdentifier=$RELEASE_TEAM" <<<"$details" &&
      grep -Eq '^CodeDirectory .*flags=0x[[:xdigit:]]+\(([^)]*,)?runtime(,[^)]*)?\)' <<<"$details" &&
      grep -Eq '^Timestamp=.+$' <<<"$details" || {
        printf '成品須具有固定識別碼、受信 Team、hardened runtime 與安全時間戳。\n' >&2
        return 1
      }
  done
  dr="$(release_dr "$file")" && [ -n "$dr" ] && [[ "$dr" != *$'\n'* ]] &&
    release_matches_requirement "$dr" "$file"
}

release_verify_digest() { # expected, file（也是 install_if_changed 的驗證 callback）
  release_file "$2" && [ "$(release_sha "$2")" = "$1" ] && release_verify "$2"
}

release_verify_adhoc() {
  local details
  release_file "$1" &&
    LC_ALL=C "$RELEASE_CODESIGN" --verify --strict --all-architectures -- "$1" &&
    details="$(LC_ALL=C "$RELEASE_CODESIGN" --display --verbose=4 -- "$1" 2>&1)" &&
    grep -Fxq 'Signature=adhoc' <<<"$details"
}
