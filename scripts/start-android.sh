#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
APP_BUNDLE="${REPO_ROOT}/build/darwin-arm64/Glitched Nova.app"
NOVA_BIN="${APP_BUNDLE}/Contents/MacOS/Glitched Nova"

APP_ID_PROD="dev.glitched.nova"
APP_ID_DEV="dev.glitched.nova.dev"
DEFAULT_AVD_NAME="Nova_Pixel"
DEFAULT_NDK_PKG="ndk;27.2.12479018"

AVD_NAME=""
DEVICE_SERIAL=""
DEV_MODE=0
CUSTOM_DATA_DIR=""
REMOTE_HUB_URL=""
PAIR_CODE=""
NO_PAIR=0
WITH_GUI=0
BUILD_ONLY=0
SETUP_MODE=0

WATCHER_PID=""

info() {
  printf '[nova-android] %s\n' "$*"
}

warn() {
  printf '[nova-android] warning: %s\n' "$*" >&2
}

die() {
  printf '[nova-android] error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./scripts/start-android.sh [options]

Boot or reuse an Android emulator, start or reuse the local Glitched Nova hub
daemon, wire an adb reverse tunnel, mint a one-time pairing code, launch the
Android app, and automatically pair/connect to the hub.

Options:
  --avd <name>         Android Virtual Device name to boot/reuse
                       (default: first running emulator/device, Nova_Pixel, or first AVD)
  --device <serial>    Target a specific adb serial (emulator, USB, or Wi-Fi device)
  --dev                Use isolated hub data directory (~/.glitched-nova-dev, NOVA_DEV=1)
  --data-dir <dir>     Use a custom hub data directory
  --hub <url>          Skip starting a local hub and connect to an existing remote/VPS
                       hub URL (combine with --pair-code <CODE> or --no-pair)
  --pair-code <CODE>   Use a pre-minted NOVA-XXXX-XXXX pairing code
  --no-pair            Skip automatic pairing deep link (boot + reverse + launch only)
  --no-gui             Start only the hub daemon locally (default)
  --with-gui           Also open macOS Glitched Nova.app alongside the Android emulator
  --build-only         Build release APK (go tool mygo build -platform android/arm64),
                       install via adb install -r, pair, and exit
  --setup              Install required Android SDK packages via sdkmanager and create
                       a Nova_Pixel AVD via avdmanager if none exists
  -h, --help           Show this help message

Examples:
  # Install Android SDK packages and create a default Nova_Pixel emulator AVD
  ./scripts/start-android.sh --setup

  # Boot emulator, start local Mac hub, wire adb reverse, run mygo dev, auto-pair
  ./scripts/start-android.sh

  # Run against an isolated dev hub and also open the macOS desktop GUI
  ./scripts/start-android.sh --dev --with-gui

  # Boot a specific AVD and build/install a standalone APK instead of mygo dev
  ./scripts/start-android.sh --avd Nova_Pixel --build-only

  # Launch on a connected Android phone and pair with a remote VPS hub
  ./scripts/start-android.sh --device R5CX123456A --hub https://hub.example.com --pair-code NOVA-1234-5678
EOF
}

expand_path() {
  local raw="$1"
  case "${raw}" in
    "~")
      printf '%s\n' "${HOME}"
      ;;
    "~/"*)
      printf '%s/%s\n' "${HOME}" "${raw#~/}"
      ;;
    /*)
      printf '%s\n' "${raw}"
      ;;
    *)
      printf '%s/%s\n' "$(pwd -P)" "${raw}"
      ;;
  esac
}

is_truthy() {
  case "${1:-}" in
    1|[Tt][Rr][Uu][Ee]|[Yy][Ee][Ss]|[Oo][Nn]) return 0 ;;
    *) return 1 ;;
  esac
}

is_loopback_url() {
  local raw="$1"
  local hostport="${raw#*://}"
  hostport="${hostport%%/*}"
  local host="${hostport%:*}"
  host="${host#[}"
  host="${host%]}"
  [[ "${host}" == "localhost" || "${host}" == "::1" || "${host}" =~ ^127(\.[0-9]{1,3}){3}$ ]]
}

extract_port() {
  local raw="$1"
  local hostport="${raw#*://}"
  hostport="${hostport%%/*}"
  local port="${hostport##*:}"
  case "${port}" in
    ""|*[!0-9]*) return 1 ;;
    *) printf '%s\n' "${port}" ;;
  esac
}

json_get_string() {
  local json="$1"
  local key="$2"
  if command -v jq >/dev/null 2>&1; then
    printf '%s\n' "${json}" | jq -r --arg k "${key}" '.[$k] // empty' 2>/dev/null || true
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
data = json.loads(sys.stdin.read())
val = data.get(sys.argv[1], "")
if isinstance(val, str):
    sys.stdout.write(val)
' "${key}" <<<"${json}" 2>/dev/null || true
    return 0
  fi
  printf '%s\n' "${json}" | sed -n "s/.*\"${key}\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n 1
}

json_get_int() {
  local json="$1"
  local key="$2"
  if command -v jq >/dev/null 2>&1; then
    printf '%s\n' "${json}" | jq -r --arg k "${key}" '.[$k] // empty' 2>/dev/null || true
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
data = json.loads(sys.stdin.read())
val = data.get(sys.argv[1], "")
if isinstance(val, int) and not isinstance(val, bool):
    sys.stdout.write(str(val))
' "${key}" <<<"${json}" 2>/dev/null || true
    return 0
  fi
  printf '%s\n' "${json}" | sed -n "s/.*\"${key}\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1
}

urlencode() {
  local raw="$1"
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys, urllib.parse; sys.stdout.write(urllib.parse.quote(sys.argv[1], safe=""))' "${raw}"
    return 0
  fi
  local LC_ALL=C
  local i len c hex out=""
  len=${#raw}
  i=0
  while [[ "${i}" -lt "${len}" ]]; do
    c="${raw:${i}:1}"
    case "${c}" in
      [a-zA-Z0-9.~_-])
        out="${out}${c}"
        ;;
      *)
        hex="$(printf '%02X' "'${c}")"
        out="${out}%${hex}"
        ;;
    esac
    i=$((i + 1))
  done
  printf '%s' "${out}"
}

prepend_path_if_dir() {
  local dir="${1%/}"
  if [[ -z "${dir}" || ! -d "${dir}" ]]; then
    return 0
  fi
  local remaining="${PATH}"
  local rest=""
  local entry=""
  while [[ -n "${remaining}" ]]; do
    if [[ "${remaining}" == *:* ]]; then
      entry="${remaining%%:*}"
      remaining="${remaining#*:}"
    else
      entry="${remaining}"
      remaining=""
    fi
    if [[ -n "${entry}" && "${entry%/}" != "${dir}" ]]; then
      if [[ -n "${rest}" ]]; then
        rest="${rest}:${entry}"
      else
        rest="${entry}"
      fi
    fi
  done
  if [[ -n "${rest}" ]]; then
    PATH="${dir}:${rest}"
  else
    PATH="${dir}"
  fi
  export PATH
  hash -r 2>/dev/null || true
}

detect_android_sdk() {
  local candidates=(
    "${ANDROID_HOME:-}"
    "${ANDROID_SDK_ROOT:-}"
    "${HOME}/Library/Android/sdk"
    "/opt/homebrew/share/android-commandlinetools"
    "/usr/local/share/android-commandlinetools"
    "${HOME}/Android/Sdk"
  )
  local cand=""
  local found=""

  # Prefer a directory that already has platforms or platform-tools.
  for cand in "${candidates[@]}"; do
    if [[ -n "${cand}" && ( -d "${cand}/platforms" || -d "${cand}/platform-tools" ) ]]; then
      found="${cand}"
      break
    fi
  done

  # Fall back to any existing SDK root candidate (e.g. fresh cmdline-tools install).
  if [[ -z "${found}" ]]; then
    for cand in "${candidates[@]}"; do
      if [[ -n "${cand}" && -d "${cand}" ]]; then
        found="${cand}"
        break
      fi
    done
  fi

  if [[ -n "${found}" ]]; then
    export ANDROID_HOME="${found}"
    export ANDROID_SDK_ROOT="${found}"
    prepend_path_if_dir "${found}/tools/bin"
    prepend_path_if_dir "${found}/cmdline-tools/bin"
    prepend_path_if_dir "${found}/cmdline-tools/latest/bin"
    prepend_path_if_dir "${found}/emulator"
    prepend_path_if_dir "${found}/platform-tools"
  fi
}

detect_android_ndk() {
  if [[ -n "${ANDROID_NDK_HOME:-}" && -d "${ANDROID_NDK_HOME}/toolchains/llvm/prebuilt" ]]; then
    printf '%s\n' "${ANDROID_NDK_HOME}"
    return 0
  fi
  if [[ -n "${ANDROID_HOME:-}" && -d "${ANDROID_HOME}/ndk" ]]; then
    local ndk_dir=""
    local newest=""
    for ndk_dir in "${ANDROID_HOME}"/ndk/*; do
      if [[ -d "${ndk_dir}/toolchains/llvm/prebuilt" ]]; then
        newest="${ndk_dir}"
      fi
    done
    if [[ -n "${newest}" ]]; then
      printf '%s\n' "${newest}"
      return 0
    fi
  fi
  return 1
}

detect_java_home() {
  if [[ -n "${JAVA_HOME:-}" && -x "${JAVA_HOME}/bin/java" ]]; then
    prepend_path_if_dir "${JAVA_HOME}/bin"
    return 0
  fi

  local candidates=(
    "/Applications/Android Studio.app/Contents/jbr/Contents/Home"
    "${HOME}/Applications/Android Studio.app/Contents/jbr/Contents/Home"
    "/opt/homebrew/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home"
    "/opt/homebrew/opt/openjdk@17/libexec/openjdk.jdk/Contents/Home"
    "/opt/homebrew/opt/openjdk/libexec/openjdk.jdk/Contents/Home"
    "/usr/local/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home"
    "/usr/local/opt/openjdk@17/libexec/openjdk.jdk/Contents/Home"
    "/usr/local/opt/openjdk/libexec/openjdk.jdk/Contents/Home"
  )
  local cand=""
  for cand in "${candidates[@]}"; do
    if [[ -x "${cand}/bin/java" ]]; then
      export JAVA_HOME="${cand}"
      prepend_path_if_dir "${JAVA_HOME}/bin"
      return 0
    fi
  done

  if [[ -x "/usr/libexec/java_home" ]]; then
    local jh=""
    jh="$(/usr/libexec/java_home -v 17+ 2>/dev/null || /usr/libexec/java_home 2>/dev/null || true)"
    if [[ -n "${jh}" && -x "${jh}/bin/java" ]]; then
      export JAVA_HOME="${jh}"
      prepend_path_if_dir "${JAVA_HOME}/bin"
      return 0
    fi
  fi

  return 1
}

has_working_java() {
  command -v java >/dev/null 2>&1 && java -version >/dev/null 2>&1
}

has_android_platform() {
  if [[ -z "${ANDROID_HOME:-}" || ! -d "${ANDROID_HOME}/platforms" ]]; then
    return 1
  fi
  local p=""
  for p in "${ANDROID_HOME}"/platforms/android-*; do
    if [[ -d "${p}" ]]; then
      return 0
    fi
  done
  return 1
}

run_setup() {
  detect_java_home || true
  detect_android_sdk

  if ! command -v sdkmanager >/dev/null 2>&1; then
    printf '[nova-android] error: sdkmanager not found.\n' >&2
    printf '\nInstall the Android command-line tools first:\n' >&2
    printf '  brew install --cask android-commandlinetools\n' >&2
    printf '  (or install Android Studio -> Settings -> Android SDK -> SDK Tools -> Android SDK Command-line Tools)\n\n' >&2
    exit 1
  fi

  if ! has_working_java; then
    printf '[nova-android] error: JDK 17+ is required to run sdkmanager, avdmanager, and Gradle.\n' >&2
    printf '\nInstall a JDK first:\n' >&2
    printf '  brew install openjdk@21\n' >&2
    printf '  (or install Android Studio, which bundles a JBR)\n\n' >&2
    exit 1
  fi

  local sdk_root="${ANDROID_HOME:-}"
  if [[ -z "${sdk_root}" ]]; then
    if [[ -d "/opt/homebrew/share/android-commandlinetools" ]]; then
      sdk_root="/opt/homebrew/share/android-commandlinetools"
    else
      sdk_root="${HOME}/Library/Android/sdk"
    fi
  fi
  mkdir -p "${sdk_root}"
  export ANDROID_HOME="${sdk_root}"
  export ANDROID_SDK_ROOT="${sdk_root}"

  local host_arch sysimg_abi
  host_arch="$(uname -m)"
  case "${host_arch}" in
    arm64|aarch64) sysimg_abi="arm64-v8a" ;;
    *)             sysimg_abi="x86_64" ;;
  esac
  local sysimg_pkg="system-images;android-35;google_apis;${sysimg_abi}"

  info "Using Android SDK root: ${sdk_root}"
  info "Accepting Android SDK licenses..."
  yes | sdkmanager --sdk_root="${sdk_root}" --licenses >/dev/null 2>&1 || true

  info "Installing Android SDK packages (platform-tools, emulator, android-35, build-tools;35.0.0, ${DEFAULT_NDK_PKG}, ${sysimg_pkg})..."
  sdkmanager --sdk_root="${sdk_root}" \
    "platform-tools" \
    "emulator" \
    "platforms;android-35" \
    "build-tools;35.0.0" \
    "${DEFAULT_NDK_PKG}" \
    "${sysimg_pkg}"

  prepend_path_if_dir "${sdk_root}/cmdline-tools/latest/bin"
  prepend_path_if_dir "${sdk_root}/emulator"
  prepend_path_if_dir "${sdk_root}/platform-tools"

  local target_avd="${AVD_NAME:-${DEFAULT_AVD_NAME}}"
  local existing_avds=""
  if command -v emulator >/dev/null 2>&1; then
    existing_avds="$(emulator -list-avds 2>/dev/null || true)"
  fi

  local need_create=0
  if [[ -z "${existing_avds}" ]] || ! printf '%s\n' "${existing_avds}" | grep -Fxq "${target_avd}"; then
    need_create=1
  fi

  if [[ "${need_create}" -eq 1 ]]; then
    if ! command -v avdmanager >/dev/null 2>&1; then
      die "avdmanager not found after sdkmanager install; create an AVD in Android Studio Device Manager"
    fi
    info "Creating Android Virtual Device '${target_avd}' (${sysimg_pkg})..."
    if ! printf 'no\n' | avdmanager create avd -n "${target_avd}" -k "${sysimg_pkg}" --device "pixel_7" --force; then
      warn "pixel_7 device profile unavailable; retrying with default device profile..."
      printf 'no\n' | avdmanager create avd -n "${target_avd}" -k "${sysimg_pkg}" --force
    fi
    info "Created AVD '${target_avd}'."
  else
    info "AVD '${target_avd}' already exists."
  fi

  info "Android setup complete! Run ./scripts/start-android.sh to boot and auto-pair."
  exit 0
}

verify_android_toolchain() {
  detect_java_home || true
  detect_android_sdk

  local missing=()
  if [[ -z "${ANDROID_HOME:-}" ]] || ! has_android_platform; then
    missing+=("Android SDK platforms (ANDROID_HOME=${ANDROID_HOME:-unset})")
  fi
  if ! command -v adb >/dev/null 2>&1; then
    missing+=("adb (Android SDK platform-tools)")
  fi
  if [[ -z "${DEVICE_SERIAL}" ]] && ! command -v emulator >/dev/null 2>&1; then
    missing+=("emulator (Android SDK emulator)")
  fi
  local ndk_path=""
  if ! ndk_path="$(detect_android_ndk)"; then
    missing+=("Android NDK (needed to compile Go shared library for Android)")
  else
    export ANDROID_NDK_HOME="${ndk_path}"
  fi
  if ! has_working_java; then
    missing+=("JDK 17+ (JAVA_HOME not set and no Java runtime found; needed by Gradle/mygo)")
  fi

  if [[ ${#missing[@]} -gt 0 ]]; then
    printf '[nova-android] error: Android toolchain is incomplete. Missing:\n' >&2
    local item=""
    for item in "${missing[@]}"; do
      printf '  - %s\n' "${item}" >&2
    done
    printf '\nHow to fix:\n' >&2
    printf '  1. Run the automated setup helper:\n' >&2
    printf '       ./scripts/start-android.sh --setup\n' >&2
    printf '  2. Or install via Android Studio:\n' >&2
    printf '       Settings -> Languages & Frameworks -> Android SDK ->\n' >&2
    printf '       install Android 15 (API 35), Platform-Tools, Android Emulator, and NDK.\n' >&2
    if ! has_working_java; then
      printf '  3. Install JDK 17+ (if not using Android Studio JBR):\n' >&2
      printf '       brew install openjdk@21\n' >&2
    fi
    printf '  4. Re-check with: go tool mygo doctor\n\n' >&2
    exit 1
  fi
}

list_online_adb_devices() {
  adb devices 2>/dev/null | awk 'NR > 1 && $2 == "device" { print $1 }'
}

list_online_emulators() {
  adb devices 2>/dev/null | awk 'NR > 1 && $2 == "device" && $1 ~ /^emulator-/ { print $1 }'
}

list_adb_emulators() {
  adb devices 2>/dev/null | awk 'NR > 1 && $1 ~ /^emulator-/ && $2 != "" { print $1 }'
}

get_adb_device_state() {
  local serial="$1"
  adb devices 2>/dev/null | awk -v s="${serial}" 'NR > 1 && $1 == s { print $2; exit }'
}

get_emulator_avd_name() {
  local serial="$1"
  adb -s "${serial}" emu avd name 2>/dev/null | head -n 1 | tr -d '\r\n' || true
}

wait_for_boot_completed() {
  local serial="$1"
  local emu_pid="${2:-}"
  local emu_log="${3:-}"
  local max_wait=180
  local elapsed=0
  local offline_sec=0
  local saw_online=0

  info "Waiting for Android device ${serial} to finish booting..."

  while [[ "${elapsed}" -lt "${max_wait}" ]]; do
    if [[ -n "${emu_pid}" ]] && ! kill -0 "${emu_pid}" 2>/dev/null; then
      printf '[nova-android] error: Android emulator process exited while booting (log: %s)\n' "${emu_log}" >&2
      if [[ -n "${emu_log}" && -f "${emu_log}" ]]; then
        printf '%s\n' '--- android-emulator.log (tail) ---' >&2
        tail -n 40 "${emu_log}" >&2 || true
        printf '%s\n' '-----------------------------------' >&2
      fi
      exit 1
    fi

    local state=""
    state="$(get_adb_device_state "${serial}" || true)"
    if [[ "${state}" == "device" ]]; then
      offline_sec=0
      if [[ "${saw_online}" -eq 0 ]]; then
        adb -s "${serial}" wait-for-device >/dev/null 2>&1 || true
        saw_online=1
      fi
      local boot_prop=""
      boot_prop="$(adb -s "${serial}" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r\n' || true)"
      if [[ "${boot_prop}" == "1" ]]; then
        info "Android device ${serial} booted."
        adb -s "${serial}" shell wm dismiss-keyguard >/dev/null 2>&1 || true
        adb -s "${serial}" shell input keyevent 82 >/dev/null 2>&1 || true
        return 0
      fi
    elif [[ "${state}" == "offline" ]]; then
      if [[ "${offline_sec}" -gt 20 && $(( (offline_sec - 1) % 20 )) -eq 0 ]]; then
        info "Device ${serial} stuck offline (${offline_sec}s); running adb reconnect offline..."
        adb reconnect offline >/dev/null 2>&1 || true
      fi
      offline_sec=$((offline_sec + 1))
    else
      offline_sec=0
    fi

    if [[ "${elapsed}" -gt 0 && $((elapsed % 15)) -eq 0 ]]; then
      info "Still waiting for Android device ${serial} to finish booting (${elapsed}s, state=${state:-unknown})..."
    fi

    sleep 1
    elapsed=$((elapsed + 1))
  done

  printf '[nova-android] error: timed out waiting for %s to complete boot after %ss\n' "${serial}" "${max_wait}" >&2
  if [[ -n "${emu_log}" && -f "${emu_log}" ]]; then
    printf '%s\n' '--- android-emulator.log (tail) ---' >&2
    tail -n 40 "${emu_log}" >&2 || true
    printf '%s\n' '-----------------------------------' >&2
  fi
  exit 1
}

ensure_android_device() {
  adb start-server >/dev/null 2>&1 || true

  if [[ -n "${DEVICE_SERIAL}" ]]; then
    local online=""
    online="$(list_online_adb_devices || true)"
    if ! printf '%s\n' "${online}" | grep -Fxq "${DEVICE_SERIAL}"; then
      warn "Device ${DEVICE_SERIAL} not immediately online; waiting up to 15s..."
      local w=0
      while [[ "${w}" -lt 15 ]]; do
        online="$(list_online_adb_devices || true)"
        if printf '%s\n' "${online}" | grep -Fxq "${DEVICE_SERIAL}"; then
          break
        fi
        sleep 1
        w=$((w + 1))
      done
    fi
    if ! printf '%s\n' "${online}" | grep -Fxq "${DEVICE_SERIAL}"; then
      printf '[nova-android] error: adb device %q not found or not online.\n' "${DEVICE_SERIAL}" >&2
      printf 'Connected adb devices:\n' >&2
      adb devices >&2 || true
      exit 1
    fi
    SELECTED_SERIAL="${DEVICE_SERIAL}"
    info "Using target Android device: ${SELECTED_SERIAL}"
    return 0
  fi

  # Reuse a running emulator matching --avd if provided.
  if [[ -n "${AVD_NAME}" ]]; then
    local serial=""
    for serial in $(list_online_emulators || true); do
      local running_avd=""
      running_avd="$(get_emulator_avd_name "${serial}")"
      if [[ "${running_avd}" == "${AVD_NAME}" ]]; then
        SELECTED_SERIAL="${serial}"
        info "Reusing running emulator ${SELECTED_SERIAL} (AVD: ${AVD_NAME})"
        wait_for_boot_completed "${SELECTED_SERIAL}"
        return 0
      fi
    done
  else
    # Reuse the first running emulator, or fall back to any online adb device.
    local running_emu=""
    running_emu="$(list_online_emulators | head -n 1 || true)"
    if [[ -n "${running_emu}" ]]; then
      SELECTED_SERIAL="${running_emu}"
      local detected_avd=""
      detected_avd="$(get_emulator_avd_name "${SELECTED_SERIAL}")"
      info "Reusing running emulator ${SELECTED_SERIAL}${detected_avd:+ (AVD: ${detected_avd})}"
      wait_for_boot_completed "${SELECTED_SERIAL}"
      return 0
    fi
    local any_dev=""
    any_dev="$(list_online_adb_devices | head -n 1 || true)"
    if [[ -n "${any_dev}" ]]; then
      SELECTED_SERIAL="${any_dev}"
      info "Reusing connected Android device ${SELECTED_SERIAL}"
      return 0
    fi
  fi

  # No matching running device/emulator: boot an AVD.
  if ! command -v emulator >/dev/null 2>&1; then
    die "Android emulator binary not found; run ./scripts/start-android.sh --setup or pass --device <serial>"
  fi

  local avds=""
  avds="$(emulator -list-avds 2>/dev/null || true)"
  if [[ -z "${avds}" ]]; then
    printf '[nova-android] error: no Android Virtual Devices (AVDs) found.\n' >&2
    printf '\nCreate one with:\n' >&2
    printf '  ./scripts/start-android.sh --setup\n' >&2
    printf '  (or in Android Studio -> Device Manager -> Create Virtual Device)\n\n' >&2
    exit 1
  fi

  local target_avd="${AVD_NAME}"
  if [[ -n "${target_avd}" ]]; then
    if ! printf '%s\n' "${avds}" | grep -Fxq "${target_avd}"; then
      printf '[nova-android] error: AVD %q not found.\n' "${target_avd}" >&2
      printf 'Available AVDs:\n' >&2
      printf '%s\n' "${avds}" | sed 's/^/  - /' >&2
      exit 1
    fi
  elif printf '%s\n' "${avds}" | grep -Fxq "${DEFAULT_AVD_NAME}"; then
    target_avd="${DEFAULT_AVD_NAME}"
  else
    target_avd="$(printf '%s\n' "${avds}" | head -n 1)"
  fi

  mkdir -p "${EFFECTIVE_DATA_DIR}"
  local emu_log="${EFFECTIVE_DATA_DIR}/android-emulator.log"
  local before_emus=""
  before_emus="$(list_adb_emulators || true)"

  info "Booting Android emulator AVD '${target_avd}' (log: ${emu_log})..."
  nohup emulator -avd "${target_avd}" -netdelay none -netspeed full >>"${emu_log}" 2>&1 </dev/null &
  local emu_pid=$!
  disown "${emu_pid}" 2>/dev/null || true

  local wait_sec=0
  local max_detect=120
  local new_serial=""
  while [[ "${wait_sec}" -lt "${max_detect}" ]]; do
    if ! kill -0 "${emu_pid}" 2>/dev/null; then
      printf '[nova-android] error: emulator exited before registering with adb (log: %s)\n' "${emu_log}" >&2
      if [[ -f "${emu_log}" ]]; then
        printf '%s\n' '--- android-emulator.log (tail) ---' >&2
        tail -n 40 "${emu_log}" >&2 || true
        printf '%s\n' '-----------------------------------' >&2
      fi
      exit 1
    fi

    local cand=""
    for cand in $(list_adb_emulators || true); do
      if [[ -z "${before_emus}" ]] || ! printf '%s\n' "${before_emus}" | grep -Fxq "${cand}"; then
        new_serial="${cand}"
        break
      fi
    done
    if [[ -n "${new_serial}" ]]; then
      break
    fi

    if [[ "${wait_sec}" -gt 0 && $((wait_sec % 15)) -eq 0 ]]; then
      info "Waiting for emulator to appear in adb devices (${wait_sec}s)..."
    fi
    if [[ "${wait_sec}" -eq 15 || "${wait_sec}" -eq 40 ]]; then
      info "Restarting adb server to detect running emulator..."
      adb kill-server >/dev/null 2>&1 || true
      adb start-server >/dev/null 2>&1 || true
    fi

    sleep 1
    wait_sec=$((wait_sec + 1))
  done

  if [[ -z "${new_serial}" ]]; then
    printf '[nova-android] error: timed out waiting for emulator %q to appear in adb devices (log: %s)\n' "${target_avd}" "${emu_log}" >&2
    if [[ -f "${emu_log}" ]]; then
      printf '%s\n' '--- android-emulator.log (tail) ---' >&2
      tail -n 40 "${emu_log}" >&2 || true
      printf '%s\n' '-----------------------------------' >&2
    fi
    exit 1
  fi

  SELECTED_SERIAL="${new_serial}"
  AVD_NAME="${target_avd}"
  wait_for_boot_completed "${SELECTED_SERIAL}" "${emu_pid}" "${emu_log}"
}

send_pair_intent() {
  local serial="$1"
  local pkg="$2"
  local deep_link="$3"
  local hub_port="${4:-}"

  if [[ -n "${hub_port}" ]]; then
    adb -s "${serial}" reverse "tcp:${hub_port}" "tcp:${hub_port}" >/dev/null 2>&1 || true
  fi

  # Single-quote the deep link for Android's remote /system/bin/sh so '&' query
  # separators are never interpreted as background operators.
  local escaped_link="${deep_link//\'/\'\\\'\'}"
  adb -s "${serial}" shell "am start -a android.intent.action.VIEW -d '${escaped_link}' '${pkg}'" >/dev/null || return 1
  tap_connect "${serial}" "${pkg}"
}

# A link never pairs by itself: it fills in the form, and Connect is to be
# tapped. This taps it on an emulator, for a hub on this computer, once the form
# has its address and its code, and says that Connect leads there. Should another link change the form after that, Connect
# takes no tap for a moment.
tap_connect() {
  local serial="$1"
  local pkg="$2"
  if [[ "${serial}" != emulator-* ]] || ! is_loopback_url "${TARGET_HUB_URL}"; then
    info "Check the hub's address on the device, and tap Connect."
    return 0
  fi
  local try screen offers button host="${TARGET_HUB_URL#*://}"
  host="${host%%/*}"
  for try in 1 2 3 4 5 6 7 8; do
    sleep 1.5 # Connect takes no tap right after a link.
    screen="$(adb -s "${serial}" exec-out uiautomator dump /dev/tty 2>/dev/null | tr '>' '\n' || true)"
    screen="$(grep -F "package=\"${pkg}\"" <<<"${screen}" || true)"
    # The only such line: a hub's name could read like one too.
    offers="$(grep -F "A link filled this in." <<<"${screen}" || true)"
    if [[ "${offers}" == *$'\n'* || "${offers}" != *"\"A link filled this in. Tap Connect only if you know the hub at ${host}.\""* ]]; then
      continue
    fi
    # Another app doesn't know the code of this hub.
    if [[ "${screen}" != *" text=\"${TARGET_HUB_URL}\""* || "${screen}" != *" text=\"${PAIR_CODE}\""* ]]; then
      continue
    fi
    button="$(grep -E '(text|content-desc)="Connect"' <<<"${screen}" | grep -F 'enabled="true"' \
      | sed -nE 's/.*bounds="\[([0-9]+),([0-9]+)\]\[([0-9]+),([0-9]+)\]".*/\1 \2 \3 \4/p' || true)"
    if [[ "${button}" =~ ^[0-9]+\ [0-9]+\ [0-9]+\ [0-9]+$ ]]; then
      local x1 y1 x2 y2
      read -r x1 y1 x2 y2 <<<"${button}"
      adb -s "${serial}" shell input tap "$(((x1 + x2) / 2))" "$(((y1 + y2) / 2))"
      info "Tapped Connect."
      return 0
    fi
  done
  warn "Couldn't find Connect on the device; tap it there to pair."
}

cleanup_watcher() {
  if [[ -n "${WATCHER_PID}" ]] && kill -0 "${WATCHER_PID}" 2>/dev/null; then
    kill "${WATCHER_PID}" 2>/dev/null || true
    wait "${WATCHER_PID}" 2>/dev/null || true
  fi
  WATCHER_PID=""
}

start_pairing_watcher() {
  local serial="$1"
  local pkg="$2"
  local deep_link="$3"
  local hub_port="${4:-}"

  local initial_pid=""
  initial_pid="$(adb -s "${serial}" shell pidof "${pkg}" 2>/dev/null | tr -d '\r\n' || true)"

  (
    local saw_restart=0
    if [[ -z "${initial_pid}" ]]; then
      saw_restart=1
    fi
    local attempt=0
    local max_attempts=600 # 5 minutes to allow cold Gradle + NDK compile
    while [[ "${attempt}" -lt "${max_attempts}" ]]; do
      local cur_pid=""
      cur_pid="$(adb -s "${serial}" shell pidof "${pkg}" 2>/dev/null | tr -d '\r\n' || true)"
      if [[ "${saw_restart}" -eq 0 ]]; then
        if [[ -z "${cur_pid}" || "${cur_pid}" != "${initial_pid}" ]]; then
          saw_restart=1
        fi
      fi
      if [[ "${saw_restart}" -eq 1 && -n "${cur_pid}" ]]; then
        sleep 1.5
        if send_pair_intent "${serial}" "${pkg}" "${deep_link}" "${hub_port}"; then
          info "Pairing link delivered to ${pkg} (pid=${cur_pid})."
        else
          warn "Failed to deliver auto-pair deep link to ${pkg}; you can enter the pairing code manually."
        fi
        exit 0
      fi
      sleep 0.5
      attempt=$((attempt + 1))
    done
    warn "Timed out waiting for ${pkg} to start on ${serial}; auto-pair skipped."
  ) &
  WATCHER_PID=$!
}

# Parse command-line options.
while [[ $# -gt 0 ]]; do
  case "$1" in
    --avd)
      [[ $# -ge 2 ]] || die "--avd requires an AVD name"
      AVD_NAME="$2"
      shift 2
      ;;
    --avd=*)
      AVD_NAME="${1#--avd=}"
      [[ -n "${AVD_NAME}" ]] || die "--avd requires a non-empty AVD name"
      shift
      ;;
    --device)
      [[ $# -ge 2 ]] || die "--device requires an adb device serial"
      DEVICE_SERIAL="$2"
      shift 2
      ;;
    --device=*)
      DEVICE_SERIAL="${1#--device=}"
      [[ -n "${DEVICE_SERIAL}" ]] || die "--device requires a non-empty adb serial"
      shift
      ;;
    --dev)
      DEV_MODE=1
      shift
      ;;
    --data-dir)
      [[ $# -ge 2 ]] || die "--data-dir requires a directory argument"
      CUSTOM_DATA_DIR="$2"
      shift 2
      ;;
    --data-dir=*)
      CUSTOM_DATA_DIR="${1#--data-dir=}"
      [[ -n "${CUSTOM_DATA_DIR}" ]] || die "--data-dir requires a non-empty directory"
      shift
      ;;
    --hub)
      [[ $# -ge 2 ]] || die "--hub requires a hub URL (e.g. https://hub.example.com)"
      REMOTE_HUB_URL="$2"
      shift 2
      ;;
    --hub=*)
      REMOTE_HUB_URL="${1#--hub=}"
      [[ -n "${REMOTE_HUB_URL}" ]] || die "--hub requires a non-empty URL"
      shift
      ;;
    --pair-code)
      [[ $# -ge 2 ]] || die "--pair-code requires a NOVA-XXXX-XXXX pairing code"
      PAIR_CODE="$2"
      shift 2
      ;;
    --pair-code=*)
      PAIR_CODE="${1#--pair-code=}"
      [[ -n "${PAIR_CODE}" ]] || die "--pair-code requires a non-empty pairing code"
      shift
      ;;
    --no-pair)
      NO_PAIR=1
      shift
      ;;
    --no-gui)
      WITH_GUI=0
      shift
      ;;
    --with-gui)
      WITH_GUI=1
      shift
      ;;
    --build-only)
      BUILD_ONLY=1
      shift
      ;;
    --setup)
      SETUP_MODE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf '[nova-android] error: unknown option: %s\n' "$1" >&2
      printf 'Run "%s --help" for usage.\n' "$0" >&2
      exit 2
      ;;
  esac
done

if [[ "${SETUP_MODE}" -eq 1 ]]; then
  run_setup
fi

if [[ "${DEV_MODE}" -eq 1 ]]; then
  export NOVA_DEV=1
elif is_truthy "${NOVA_DEV:-}"; then
  DEV_MODE=1
fi

if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
  CUSTOM_DATA_DIR="$(expand_path "${CUSTOM_DATA_DIR}")"
  EFFECTIVE_DATA_DIR="${CUSTOM_DATA_DIR}"
elif [[ -n "${NOVA_DATA_DIR:-}" ]]; then
  EFFECTIVE_DATA_DIR="$(expand_path "${NOVA_DATA_DIR}")"
elif [[ "${DEV_MODE}" -eq 1 ]]; then
  EFFECTIVE_DATA_DIR="${HOME}/.glitched-nova-dev"
else
  EFFECTIVE_DATA_DIR="${HOME}/.glitched-nova"
fi

CLI_ARGS=()
if [[ "${DEV_MODE}" -eq 1 ]]; then
  CLI_ARGS+=("--dev")
fi
if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
  CLI_ARGS+=("--data-dir" "${CUSTOM_DATA_DIR}")
fi

if [[ -n "${REMOTE_HUB_URL}" && "${NO_PAIR}" -eq 0 && -z "${PAIR_CODE}" ]]; then
  die "--hub requires either --pair-code <NOVA-XXXX-XXXX> or --no-pair"
fi

# 1. Verify Android SDK, adb, emulator, NDK, and JDK.
verify_android_toolchain

preflight_android_target() {
  if [[ -n "${DEVICE_SERIAL}" ]]; then
    return 0
  fi

  local online_emus="" online_devs=""
  online_emus="$(list_online_emulators || true)"
  online_devs="$(list_online_adb_devices || true)"

  if [[ -n "${AVD_NAME}" ]]; then
    local serial=""
    for serial in ${online_emus}; do
      if [[ "$(get_emulator_avd_name "${serial}")" == "${AVD_NAME}" ]]; then
        return 0
      fi
    done
    local avds=""
    avds="$(emulator -list-avds 2>/dev/null || true)"
    if [[ -z "${avds}" ]]; then
      printf '[nova-android] error: no Android Virtual Devices (AVDs) found.\n' >&2
      printf '\nCreate one with:\n' >&2
      printf '  ./scripts/start-android.sh --setup\n' >&2
      printf '  (or in Android Studio -> Device Manager -> Create Virtual Device)\n\n' >&2
      exit 1
    fi
    if ! printf '%s\n' "${avds}" | grep -Fxq "${AVD_NAME}"; then
      printf '[nova-android] error: AVD %q not found.\n' "${AVD_NAME}" >&2
      printf 'Available AVDs:\n' >&2
      printf '%s\n' "${avds}" | sed 's/^/  - /' >&2
      exit 1
    fi
    return 0
  fi

  if [[ -n "${online_emus}" || -n "${online_devs}" ]]; then
    return 0
  fi

  local avds=""
  avds="$(emulator -list-avds 2>/dev/null || true)"
  if [[ -z "${avds}" ]]; then
    printf '[nova-android] error: no running Android device/emulator and no AVDs found.\n' >&2
    printf '\nCreate a default Nova_Pixel AVD and install required SDK packages with:\n' >&2
    printf '  ./scripts/start-android.sh --setup\n' >&2
    printf '  (or connect a phone over USB with Debugging enabled and re-run)\n\n' >&2
    exit 1
  fi
}

preflight_android_target

# 2. Start or reuse the local Mac hub daemon (unless --hub was supplied).
HUB_PORT=""
TARGET_HUB_URL=""
HUB_DISPLAY_NAME="Mac Hub"
if [[ "${DEV_MODE}" -eq 1 ]]; then
  HUB_DISPLAY_NAME="Mac Dev Hub"
fi

if [[ -z "${REMOTE_HUB_URL}" ]]; then
  START_ARGS=()
  if [[ "${WITH_GUI}" -eq 0 ]]; then
    START_ARGS+=("--hub-only")
  fi
  if [[ "${DEV_MODE}" -eq 1 ]]; then
    START_ARGS+=("--dev")
  fi
  if [[ -n "${CUSTOM_DATA_DIR}" ]]; then
    START_ARGS+=("--data-dir" "${CUSTOM_DATA_DIR}")
  fi

  info "Ensuring local Glitched Nova hub daemon is running..."
  "${SCRIPT_DIR}/start.sh" ${START_ARGS[@]+"${START_ARGS[@]}"}

  DAEMON_INFO_FILE="${EFFECTIVE_DATA_DIR}/daemon.json"
  if [[ -f "${DAEMON_INFO_FILE}" ]]; then
    daemon_json="$(cat "${DAEMON_INFO_FILE}")"
    HUB_PORT="$(json_get_int "${daemon_json}" "port")"
    if [[ -z "${HUB_PORT}" ]]; then
      daemon_url="$(json_get_string "${daemon_json}" "httpUrl")"
      HUB_PORT="$(extract_port "${daemon_url}" || true)"
    fi
  fi
  if [[ -z "${HUB_PORT}" && -x "${NOVA_BIN}" ]]; then
    status_json="$("${NOVA_BIN}" status ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json 2>/dev/null || true)"
    if [[ -n "${status_json}" ]]; then
      HUB_PORT="$(json_get_int "${status_json}" "port")"
      if [[ -z "${HUB_PORT}" ]]; then
        daemon_url="$(json_get_string "${status_json}" "httpUrl")"
        HUB_PORT="$(extract_port "${daemon_url}" || true)"
      fi
    fi
  fi
  [[ -n "${HUB_PORT}" ]] || die "could not determine live hub port from ${DAEMON_INFO_FILE}"

  TARGET_HUB_URL="http://127.0.0.1:${HUB_PORT}"
else
  TARGET_HUB_URL="${REMOTE_HUB_URL}"
  HUB_DISPLAY_NAME="Remote Hub"
  if is_loopback_url "${TARGET_HUB_URL}"; then
    HUB_PORT="$(extract_port "${TARGET_HUB_URL}" || true)"
  fi
  info "Using external hub URL: ${TARGET_HUB_URL}"
fi

# 3. Boot or reuse Android emulator / target device.
SELECTED_SERIAL=""
ensure_android_device

# 4. Wire adb reverse tunnel so emulator 127.0.0.1:<port> reaches the Mac hub.
if [[ -n "${HUB_PORT}" ]]; then
  adb -s "${SELECTED_SERIAL}" reverse "tcp:${HUB_PORT}" "tcp:${HUB_PORT}" >/dev/null
  info "ADB reverse active: http://127.0.0.1:${HUB_PORT} (emulator) -> Mac hub port ${HUB_PORT}"
fi

# 5. Mint a one-time pairing code and construct the auto-pair deep link.
APP_PKG="${APP_ID_DEV}"
if [[ "${BUILD_ONLY}" -eq 1 ]]; then
  APP_PKG="${APP_ID_PROD}"
fi

DEEP_LINK=""
if [[ "${NO_PAIR}" -eq 0 ]]; then
  if [[ -z "${PAIR_CODE}" ]]; then
    [[ -x "${NOVA_BIN}" ]] || die "Glitched Nova binary not found at ${NOVA_BIN}"
    pair_json="$("${NOVA_BIN}" pair ${CLI_ARGS[@]+"${CLI_ARGS[@]}"} --json)" \
      || die "failed to mint one-time pairing code from local hub"
    PAIR_CODE="$(json_get_string "${pair_json}" "code")"
    [[ -n "${PAIR_CODE}" ]] || die "hub returned an empty pairing code"
  fi

  ENC_URL="$(urlencode "${TARGET_HUB_URL}")"
  ENC_CODE="$(urlencode "${PAIR_CODE}")"
  ENC_NAME="$(urlencode "${HUB_DISPLAY_NAME}")"
  DEEP_LINK="nova://pair?url=${ENC_URL}&code=${ENC_CODE}&name=${ENC_NAME}"

  printf '\n'
  printf '=== Glitched Nova Android Session ===\n'
  printf '  Device:       %s%s\n' "${SELECTED_SERIAL}" "${AVD_NAME:+ (${AVD_NAME})}"
  printf '  Package:      %s\n' "${APP_PKG}"
  printf '  Hub URL:      %s\n' "${TARGET_HUB_URL}"
  printf '  Pairing code: %s\n' "${PAIR_CODE}"
  printf '  Deep link:    %s\n' "${DEEP_LINK}"
  printf '=====================================\n\n'
else
  printf '\n'
  printf '=== Glitched Nova Android Session ===\n'
  printf '  Device:   %s%s\n' "${SELECTED_SERIAL}" "${AVD_NAME:+ (${AVD_NAME})}"
  printf '  Package:  %s\n' "${APP_PKG}"
  printf '  Hub URL:  %s\n' "${TARGET_HUB_URL}"
  printf '  Pairing:  skipped (--no-pair)\n'
  printf '=====================================\n\n'
fi

# 6. Build, install/launch, and trigger auto-pair.
if [[ "${BUILD_ONLY}" -eq 1 ]]; then
  info "Building Android APK (go tool mygo build -platform android/arm64)..."
  (
    cd "${REPO_ROOT}"
    go tool mygo build -platform android/arm64
  )

  APK_PATH=""
  if [[ -d "${REPO_ROOT}/build/android" ]]; then
    APK_PATH="$(ls -t "${REPO_ROOT}"/build/android/*.apk 2>/dev/null | head -n 1 || true)"
  fi
  [[ -n "${APK_PATH}" && -f "${APK_PATH}" ]] || die "built APK not found under ${REPO_ROOT}/build/android"

  info "Installing ${APK_PATH} onto ${SELECTED_SERIAL}..."
  adb -s "${SELECTED_SERIAL}" install -r "${APK_PATH}"

  if [[ "${NO_PAIR}" -eq 0 ]]; then
    info "Launching ${APP_PKG} with the pairing link..."
    send_pair_intent "${SELECTED_SERIAL}" "${APP_PKG}" "${DEEP_LINK}" "${HUB_PORT}"
  else
    info "Launching ${APP_PKG}..."
    adb -s "${SELECTED_SERIAL}" shell "am start -W -n '${APP_PKG}/dev.mygo.MyGoActivity'" >/dev/null
  fi
  info "Done."
  exit 0
fi

trap cleanup_watcher EXIT INT TERM

if [[ "${NO_PAIR}" -eq 0 ]]; then
  start_pairing_watcher "${SELECTED_SERIAL}" "${APP_PKG}" "${DEEP_LINK}" "${HUB_PORT}"
fi

info "Starting live-reload Android dev session (go tool mygo dev -platform android -device ${SELECTED_SERIAL})..."
(
  cd "${REPO_ROOT}"
  go tool mygo dev -platform android -device "${SELECTED_SERIAL}"
)
