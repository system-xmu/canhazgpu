#!/usr/bin/env bash
set -Eeuo pipefail

prefix=/usr/local
config_dir=/etc/canhazgpu
redis_host=127.0.0.1
redis_port=6379
redis_db=0
upgrade=0

usage() {
  cat <<'EOF'
Usage: sudo ./scripts/install-system.sh [--upgrade]

Install canhazgpu as a shared single-host GPU reservation service on
Ubuntu/Debian. Initial installation refuses to overwrite an existing
deployment or initialized GPU pool. --upgrade replaces the binary, shell
integration, shared policy, and guard unit while preserving Redis state and
/etc/canhazgpu/config.yaml.
EOF
}

die() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

while (($#)); do
  case "$1" in
    --upgrade)
      upgrade=1
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown option: $1"
      ;;
  esac
  shift
done

[[ $EUID -eq 0 ]] || die "run this script with sudo"
command -v apt-get >/dev/null || die "this installer supports Ubuntu/Debian only"
command -v nvidia-smi >/dev/null || command -v amd-smi >/dev/null || die "no NVIDIA or AMD GPU management tool found"

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_dir="$(cd "$script_dir/.." && pwd)"
config_file="$config_dir/config.yaml"
binary_path="$prefix/lib/canhazgpu/canhazgpu"
wrapper_path="$prefix/bin/canhazgpu"
guard_unit=/etc/systemd/system/canhazgpu-guard.service

for source_file in \
  "$repo_dir/go.mod" \
  "$repo_dir/main.go" \
  "$repo_dir/autocomplete_canhazgpu.sh" \
  "$repo_dir/autocomplete_canhazgpu.zsh" \
  "$repo_dir/share/canhazgpu/AGENTS.md" \
  "$repo_dir/deploy/canhazgpu.config.yaml" \
  "$repo_dir/deploy/canhazgpu-guard.service" \
  "$repo_dir/scripts/canhazgpu-wrapper.sh"; do
  [[ -f "$source_file" ]] || die "missing required source file: $source_file"
done

if (( ! upgrade )); then
  for target in "$binary_path" "$wrapper_path" "$prefix/bin/chg" "$config_file" "$guard_unit"; do
    [[ ! -e "$target" && ! -L "$target" ]] || die "existing deployment found at $target; use --upgrade after reviewing it"
  done
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y redis-server redis-tools bash-completion ca-certificates curl iproute2 jq
systemctl enable --now redis-server
redis-cli -h "$redis_host" -p "$redis_port" -n "$redis_db" ping | grep -qx PONG || die "Redis is not reachable without authentication"

listeners="$(ss -ltnH "( sport = :$redis_port )" | awk '{print $4}')"
grep -Eq "^(127\\.0\\.0\\.1|\\[::1\\]):${redis_port}$" <<<"$listeners" || die "Redis is not listening on loopback"
grep -Eq "^(0\\.0\\.0\\.0|\\[::\\]):${redis_port}$" <<<"$listeners" && die "Redis must not listen on every interface"

if command -v nvidia-smi >/dev/null; then
  gpu_provider=nvidia
  gpu_count="$(nvidia-smi -L | wc -l | tr -d ' ')"
else
  gpu_provider=amd
  gpu_count="$(amd-smi list --json | jq 'length')"
fi
[[ "$gpu_count" =~ ^[1-9][0-9]*$ ]] || die "could not determine GPU count"

pool_initialized="$(redis-cli -h "$redis_host" -p "$redis_port" -n "$redis_db" EXISTS canhazgpu:gpu_count)"
if [[ "$pool_initialized" == 1 && $upgrade -eq 0 ]]; then
  die "an existing canhazgpu GPU pool was found; inspect it and rerun with --upgrade"
fi

case "$(uname -m)" in
  x86_64)
    go_arch=amd64
    ;;
  aarch64|arm64)
    go_arch=arm64
    ;;
  *)
    die "unsupported architecture: $(uname -m)"
    ;;
esac

go_version="$(awk '$1 == "go" { print $2; exit }' "$repo_dir/go.mod")"
[[ -n "$go_version" ]] || die "could not read the Go version from go.mod"
go_release="go$go_version"
go_archive="$go_release.linux-$go_arch.tar.gz"
build_dir="$(mktemp -d /tmp/canhazgpu-install.XXXXXX)"
trap 'rm -rf "$build_dir"' EXIT

curl -fsSL --retry 3 -o "$build_dir/go-releases.json" 'https://go.dev/dl/?mode=json&include=all'
expected_sha="$(jq -er --arg version "$go_release" --arg archive "$go_archive" '.[] | select(.version == $version) | .files[] | select(.filename == $archive) | .sha256' "$build_dir/go-releases.json")"
curl -fL --retry 3 -o "$build_dir/$go_archive" "https://dl.google.com/go/$go_archive"
printf '%s  %s\n' "$expected_sha" "$build_dir/$go_archive" | sha256sum --check --status || die "Go archive checksum mismatch"
tar -C "$build_dir" -xzf "$build_dir/$go_archive"

version="$(git -C "$repo_dir" describe --tags --always --dirty 2>/dev/null || printf dev)"
(cd "$repo_dir" && "$build_dir/go/bin/go" build -trimpath -ldflags "-X main.version=$version" -o "$build_dir/canhazgpu" ./main.go)

install -d -m 0755 "$prefix/lib/canhazgpu" "$prefix/bin" "$config_dir"
install -m 0755 "$build_dir/canhazgpu" "$binary_path"
install -m 0755 "$repo_dir/scripts/canhazgpu-wrapper.sh" "$wrapper_path"
ln -sfn canhazgpu "$prefix/bin/chg"
install -D -m 0644 "$repo_dir/autocomplete_canhazgpu.sh" /etc/bash_completion.d/canhazgpu
install -D -m 0644 "$repo_dir/autocomplete_canhazgpu.zsh" "$prefix/share/zsh/site-functions/_canhazgpu"
install -D -m 0644 "$repo_dir/share/canhazgpu/AGENTS.md" "$prefix/share/canhazgpu/AGENTS.md"
install -m 0644 "$repo_dir/deploy/canhazgpu-guard.service" "$guard_unit"

if (( ! upgrade )) || [[ ! -e "$config_file" ]]; then
  install -m 0644 "$repo_dir/deploy/canhazgpu.config.yaml" "$config_file"
fi

if [[ "$pool_initialized" == 0 ]]; then
  "$wrapper_path" admin --gpus "$gpu_count" --provider "$gpu_provider"
fi

systemctl daemon-reload
if (( upgrade )); then
  systemctl restart canhazgpu-guard
else
  systemctl enable --now canhazgpu-guard
fi

"$wrapper_path" status --no-schedule
printf 'Installed canhazgpu. The guard is warning-only by default.\n'
