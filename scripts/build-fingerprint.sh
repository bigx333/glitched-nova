#!/usr/bin/env bash
# Shared source-fingerprint helper for scripts/build-macos.sh and scripts/start.sh.
# Computes a deterministic SHA-256 hash of all inputs that affect Glitched Nova.app.

NOVA_BUILD_INPUT_PATHS=(
  "cmd"
  "internal"
  "resources"
  "go.mod"
  "go.sum"
  "mygo.json"
  "scripts/build-macos.sh"
  "scripts/build-fingerprint.sh"
)

nova_sha256_stdin() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 | awk '{ print tolower($1) }'
  else
    sha256sum | awk '{ print tolower($1) }'
  fi
}

nova_sha256_file() {
  local path="$1"
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${path}" | awk '{ print tolower($1) }'
  else
    sha256sum "${path}" | awk '{ print tolower($1) }'
  fi
}

nova_exec_build_id() {
  local bin="$1"
  [[ -r "${bin}" ]] || return 1
  local sum
  sum="$(nova_sha256_file "${bin}")"
  printf 'bin-%s\n' "${sum:0:16}"
}

nova_repo_build_fingerprint() {
  local root="$1"
  if command -v git >/dev/null 2>&1 && git -C "${root}" rev-parse --verify HEAD >/dev/null 2>&1; then
    {
      printf 'git-v1\n'
      git -C "${root}" ls-tree -r HEAD -- "${NOVA_BUILD_INPUT_PATHS[@]}"
      printf '\0diff\0\n'
      git -C "${root}" diff --binary HEAD -- "${NOVA_BUILD_INPUT_PATHS[@]}"
      printf '\0untracked\0\n'
      while IFS= read -r -d '' rel; do
        local full="${root}/${rel}"
        if [[ -f "${full}" && ! -L "${full}" ]]; then
          printf 'F\t%s\t%s\n' "${rel}" "$(nova_sha256_file "${full}")"
        elif [[ -L "${full}" ]]; then
          printf 'L\t%s\t%s\n' "${rel}" "$(readlink "${full}" || true)"
        fi
      done < <(git -C "${root}" ls-files --others --exclude-standard -z -- "${NOVA_BUILD_INPUT_PATHS[@]}" | LC_ALL=C sort -z)
    } | nova_sha256_stdin
    return 0
  fi

  # Fallback for non-git source archives.
  (
    cd "${root}"
    local existing=()
    local p
    for p in "${NOVA_BUILD_INPUT_PATHS[@]}"; do
      [[ -e "${p}" ]] && existing+=("${p}")
    done
    printf 'fs-v1\n'
    if [[ ${#existing[@]} -gt 0 ]]; then
      while IFS= read -r rel; do
        printf 'F\t%s\t%s\n' "${rel}" "$(nova_sha256_file "${rel}")"
      done < <(find "${existing[@]}" -type f | LC_ALL=C sort)
    fi
  ) | nova_sha256_stdin
}
