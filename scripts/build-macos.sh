#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
APP_BUNDLE="${REPO_ROOT}/build/darwin-arm64/Glitched Nova.app"
RESOURCES_DIR="${APP_BUNDLE}/Contents/Resources"
BUILD_STAMP_FILE="${RESOURCES_DIR}/.build-stamp"

# shellcheck source=scripts/build-fingerprint.sh
source "${SCRIPT_DIR}/build-fingerprint.sh"

# Official prebuilt Linux libSqlitecore.so artifacts from github.com/egoist/mygo@v1.0.0-beta.11
# (plugins/sqlite/internal/sqlitecore/mygo-plugin.json).
SQLITECORE_AMD64_URL="https://github.com/egoist/mygo/releases/download/native-sqlitecore/Sqlitecore-linux-amd64-81aad721b6fd.so"
SQLITECORE_AMD64_SHA256="81aad721b6fd3673bca25436d9521b2896e4b01e75fa6d41af1b52cd1485fd33"

SQLITECORE_ARM64_URL="https://github.com/egoist/mygo/releases/download/native-sqlitecore/Sqlitecore-linux-arm64-2a0725d65873.so"
SQLITECORE_ARM64_SHA256="2a0725d6587388fefe3f04b28f9eafbd66b2f67aa6d413f89aee32238d1ff4ef"

SQLITECORE_CACHE_DIR="${NOVA_SQLITECORE_CACHE:-/tmp/nova-sqlitecore}"
PERSISTENT_BIN_CACHE="${HOME}/.glitched-nova/bin"
SIGN_IDENTITY="${NOVA_CODESIGN_IDENTITY:--}"

SKIP_VET=0
SKIP_LINUX_BUNDLE=0

info() {
  printf '[build-macos] %s\n' "$*"
}

warn() {
  printf '[build-macos] warning: %s\n' "$*" >&2
}

die() {
  printf '[build-macos] error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./scripts/build-macos.sh [options]

Build a complete, signed macOS bundle at build/darwin-arm64/Glitched Nova.app
including cross-compiled Linux novad daemons and verified libSqlitecore.so
shared libraries in Contents/Resources/ for Linux sandbox bootstrapping.

Options:
  --skip-vet            Skip `go tool mygo vet .` before building
  --skip-linux-bundle   Skip cross-compiling Linux novad and bundling libSqlitecore.so
  -h, --help            Show this help message

Environment:
  NOVA_SQLITECORE_CACHE  Cache directory for libSqlitecore-linux-*.so
                         (default: /tmp/nova-sqlitecore)
  NOVA_CODESIGN_IDENTITY macOS codesign identity (default: "-" ad-hoc)
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-vet)
      SKIP_VET=1
      shift
      ;;
    --skip-linux-bundle)
      SKIP_LINUX_BUNDLE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf '[build-macos] error: unknown option: %s\n' "$1" >&2
      printf 'Run "%s --help" for usage.\n' "$0" >&2
      exit 2
      ;;
  esac
done

file_sha256() {
  local path="$1"
  shasum -a 256 "${path}" | awk '{ print tolower($1) }'
}

verify_sha256() {
  local path="$1"
  local expected="$2"
  [[ -s "${path}" ]] || return 1
  local got
  got="$(file_sha256 "${path}")"
  [[ "${got}" == "${expected}" ]]
}

ensure_sqlitecore() {
  local arch="$1"
  local url="$2"
  local expected_sha="$3"
  local filename="libSqlitecore-linux-${arch}.so"
  local cached="${SQLITECORE_CACHE_DIR}/${filename}"
  local persistent="${PERSISTENT_BIN_CACHE}/${filename}"
  local dest="${RESOURCES_DIR}/${filename}"

  mkdir -p "${SQLITECORE_CACHE_DIR}"

  if verify_sha256 "${cached}" "${expected_sha}"; then
    info "Using cached ${filename} from ${cached}"
  elif verify_sha256 "${persistent}" "${expected_sha}"; then
    info "Copying verified ${filename} from ${persistent} to cache"
    cp -f "${persistent}" "${cached}.tmp.$$"
    chmod 0755 "${cached}.tmp.$$"
    mv -f "${cached}.tmp.$$" "${cached}"
  else
    if [[ -e "${cached}" ]]; then
      warn "Cached ${cached} failed SHA-256 verification; re-downloading"
      rm -f "${cached}"
    fi
    command -v curl >/dev/null 2>&1 || die "curl is required to download ${filename}"
    info "Downloading ${filename} from ${url}..."
    local tmp_dl="${cached}.tmp.$$"
    if ! curl -fsSL --retry 3 --retry-delay 2 -o "${tmp_dl}" "${url}"; then
      rm -f "${tmp_dl}"
      die "failed to download ${filename} from ${url}"
    fi
    if ! verify_sha256 "${tmp_dl}" "${expected_sha}"; then
      local got_sha
      got_sha="$(file_sha256 "${tmp_dl}" || true)"
      rm -f "${tmp_dl}"
      die "SHA-256 mismatch for ${filename}: got ${got_sha:-<none>}, expected ${expected_sha}"
    fi
    chmod 0755 "${tmp_dl}"
    mv -f "${tmp_dl}" "${cached}"
  fi

  cp -f "${cached}" "${dest}"
  chmod 0755 "${dest}"
  verify_sha256 "${dest}" "${expected_sha}" \
    || die "copied ${dest} failed SHA-256 verification"
}

cd "${REPO_ROOT}"

# 1. Vet the MyGo project unless --skip-vet is passed.
if [[ "${SKIP_VET}" -eq 0 ]]; then
  info "Running go tool mygo vet . ..."
  go tool mygo vet .
else
  info "Skipping mygo vet (--skip-vet)"
fi

# 2. Build the macOS .app bundle.
info "Building ${APP_BUNDLE} with go tool mygo build -skip-dmg ..."
go tool mygo build -skip-dmg
[[ -d "${APP_BUNDLE}" ]] || die "expected app bundle not found at ${APP_BUNDLE}"
mkdir -p "${RESOURCES_DIR}"

# 3 & 4. Cross-compile Linux novad binaries and bundle verified libSqlitecore.so libraries.
if [[ "${SKIP_LINUX_BUNDLE}" -eq 0 ]]; then
  info "Cross-compiling novad-linux-amd64..."
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "${RESOURCES_DIR}/novad-linux-amd64" ./cmd/novad

  info "Cross-compiling novad-linux-arm64..."
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "${RESOURCES_DIR}/novad-linux-arm64" ./cmd/novad

  ensure_sqlitecore "amd64" "${SQLITECORE_AMD64_URL}" "${SQLITECORE_AMD64_SHA256}"
  ensure_sqlitecore "arm64" "${SQLITECORE_ARM64_URL}" "${SQLITECORE_ARM64_SHA256}"

  chmod 0755 \
    "${RESOURCES_DIR}/novad-linux-amd64" \
    "${RESOURCES_DIR}/novad-linux-arm64" \
    "${RESOURCES_DIR}/libSqlitecore-linux-amd64.so" \
    "${RESOURCES_DIR}/libSqlitecore-linux-arm64.so"
else
  info "Skipping Linux sandbox bundle (--skip-linux-bundle)"
fi

# 5. Record source fingerprint inside the bundle before signing so start.sh
#    detects stale builds without invalidating the code signature.
BUILD_STAMP="$(nova_repo_build_fingerprint "${REPO_ROOT}")"
printf '%s\n' "${BUILD_STAMP}" >"${BUILD_STAMP_FILE}"

# 6. Re-sign and strictly verify the bundle.
info "Signing ${APP_BUNDLE} (identity=${SIGN_IDENTITY})..."
codesign --force --deep --sign "${SIGN_IDENTITY}" "${APP_BUNDLE}"

info "Verifying code signature..."
codesign --verify --deep --strict "${APP_BUNDLE}"

info "Build complete: ${APP_BUNDLE}"
