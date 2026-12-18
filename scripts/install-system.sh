#!/usr/bin/env bash
set -Eeuo pipefail

prefix=/usr/local
config_dir=/etc/canhazgpu
redis_host=127.0.0.1
redis_port=6380
redis_db=0
upgrade=0
go_proxy="${GOPROXY:-https://goproxy.cn,direct}"

usage() {
  cat <<'EOF'
Usage: sudo ./scripts/install-system.sh [--upgrade] [--goproxy URL]

Install canhazgpu as a shared single-host GPU reservation service on
Ubuntu/Debian. Initial installation refuses to overwrite an existing
deployment or initialized GPU pool. --upgrade replaces the binary, shell
integration, shared policy, guard unit, and recovery unit while preserving
Redis state and /etc/canhazgpu/config.yaml. Source builds use goproxy.cn by default; --goproxy
overrides GOPROXY only for the source build.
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
    --goproxy)
      (($# >= 2)) || die "--goproxy requires a URL"
      go_proxy="$2"
      shift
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
redis_config_file="$config_dir/redis.conf"
redis_unit=/etc/systemd/system/canhazgpu-redis.service
recovery_unit=/etc/systemd/system/canhazgpu-recovery.service
redis_data_dir=/var/lib/canhazgpu-redis

for source_file in \
  "$repo_dir/go.mod" \
  "$repo_dir/main.go" \
  "$repo_dir/autocomplete_canhazgpu.sh" \
  "$repo_dir/autocomplete_canhazgpu.zsh" \
  "$repo_dir/share/canhazgpu/AGENTS.md" \
  "$repo_dir/deploy/canhazgpu.config.yaml" \
  "$repo_dir/deploy/canhazgpu-redis.conf" \
  "$repo_dir/deploy/canhazgpu-redis.service" \
  "$repo_dir/deploy/canhazgpu-guard.service" \
  "$repo_dir/deploy/canhazgpu-recovery.service" \
  "$repo_dir/scripts/canhazgpu-wrapper.sh"; do
  [[ -f "$source_file" ]] || die "missing required source file: $source_file"
done

if (( ! upgrade )); then
  for target in "$binary_path" "$wrapper_path" "$prefix/bin/chg" "$config_file" "$redis_config_file" "$redis_unit" "$guard_unit" "$recovery_unit"; do
    [[ ! -e "$target" && ! -L "$target" ]] || die "existing deployment found at $target; use --upgrade after reviewing it"
  done
fi

export DEBIAN_FRONTEND=noninteractive
missing_packages=()
command -v redis-server >/dev/null || missing_packages+=(redis-server)
command -v redis-cli >/dev/null || missing_packages+=(redis-tools)
command -v curl >/dev/null || missing_packages+=(curl)
command -v jq >/dev/null || missing_packages+=(jq)
command -v ss >/dev/null || missing_packages+=(iproute2)
[[ -e /etc/ssl/certs/ca-certificates.crt ]] || missing_packages+=(ca-certificates)
dpkg-query -W -f='${db:Status-Status}' bash-completion 2>/dev/null | grep -qx installed || missing_packages+=(bash-completion)

if ((${#missing_packages[@]})); then
  apt-get update
  apt-get install -y "${missing_packages[@]}"
else
  printf 'Reusing installed system dependencies; skipping APT refresh.\n'
fi

install -d -m 0755 "$config_dir"
install -d -o redis -g redis -m 0750 "$redis_data_dir"
if (( ! upgrade )) || [[ ! -e "$redis_config_file" ]]; then
  install -m 0640 -o root -g redis "$repo_dir/deploy/canhazgpu-redis.conf" "$redis_config_file"
fi
install -m 0644 "$repo_dir/deploy/canhazgpu-redis.service" "$redis_unit"
systemctl daemon-reload
systemctl enable --now canhazgpu-redis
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
go_cache_dir=/var/cache/canhazgpu
go_toolchain_dir="$go_cache_dir/toolchains/$go_release.linux-$go_arch"
go_archive_path="$go_cache_dir/toolchains/$go_archive"
go_checksum_path="$go_archive_path.sha256"
go_minor_version="$(cut -d. -f1,2 <<<"$go_version")"
install -d -m 0755 "$go_cache_dir/toolchains" "$go_cache_dir/go-mod" "$go_cache_dir/go-build"

go_bin=
if [[ -x /usr/local/go/bin/go ]]; then
  installed_go_version="$(/usr/local/go/bin/go version | awk '{print $3}')"
  if [[ "$installed_go_version" =~ ^go${go_minor_version//./\\.}\\.[0-9]+$ ]]; then
    go_bin=/usr/local/go/bin/go
    printf 'Reusing system Go toolchain: %s\n' "$installed_go_version"
  fi
fi

if [[ -z "$go_bin" ]]; then
  if [[ -f "$go_archive_path" && -f "$go_checksum_path" ]] && sha256sum --check --status "$go_checksum_path"; then
    printf 'Reusing verified Go archive: %s\n' "$go_archive"
  else
    rm -f "$go_archive_path" "$go_checksum_path"
    curl -fsSL --retry 3 -o "$build_dir/go-releases.json" 'https://go.dev/dl/?mode=json&include=all'
    expected_sha="$(jq -er --arg version "$go_release" --arg archive "$go_archive" '.[] | select(.version == $version) | .files[] | select(.filename == $archive) | .sha256' "$build_dir/go-releases.json")"
    curl -fL --retry 3 -o "$go_archive_path" "https://dl.google.com/go/$go_archive"
    printf '%s  %s\n' "$expected_sha" "$go_archive_path" | sha256sum --check --status || die "Go archive checksum mismatch"
    printf '%s  %s\n' "$expected_sha" "$go_archive_path" >"$go_checksum_path"
  fi
  rm -rf "$go_toolchain_dir"
  tar -C "$go_cache_dir/toolchains" -xzf "$go_archive_path"
  mv "$go_cache_dir/toolchains/go" "$go_toolchain_dir"
  go_bin="$go_toolchain_dir/bin/go"
fi

version="$(git -C "$repo_dir" describe --tags --always --dirty 2>/dev/null || printf dev)"
export GOMODCACHE="$go_cache_dir/go-mod"
export GOCACHE="$go_cache_dir/go-build"
export GOPROXY="$go_proxy"
printf 'Using Go module proxy: %s\n' "$GOPROXY"
(cd "$repo_dir" && "$go_bin" build -trimpath -ldflags "-X main.version=$version" -o "$build_dir/canhazgpu" ./main.go)

install -d -m 0755 "$prefix/lib/canhazgpu" "$prefix/bin" "$config_dir"
install -m 0755 "$build_dir/canhazgpu" "$binary_path"
install -m 0755 "$repo_dir/scripts/canhazgpu-wrapper.sh" "$wrapper_path"
ln -sfn canhazgpu "$prefix/bin/chg"
install -D -m 0644 "$repo_dir/autocomplete_canhazgpu.sh" /etc/bash_completion.d/canhazgpu
install -D -m 0644 "$repo_dir/autocomplete_canhazgpu.zsh" "$prefix/share/zsh/site-functions/_canhazgpu"
install -D -m 0644 "$repo_dir/share/canhazgpu/AGENTS.md" "$prefix/share/canhazgpu/AGENTS.md"
install -m 0644 "$repo_dir/deploy/canhazgpu-guard.service" "$guard_unit"
install -m 0644 "$repo_dir/deploy/canhazgpu-recovery.service" "$recovery_unit"

if (( ! upgrade )) || [[ ! -e "$config_file" ]]; then
  install -m 0644 "$repo_dir/deploy/canhazgpu.config.yaml" "$config_file"
fi

if [[ "$pool_initialized" == 0 && $upgrade -eq 0 ]]; then
  "$wrapper_path" admin --gpus "$gpu_count" --provider "$gpu_provider"
fi

systemctl daemon-reload
if (( upgrade )); then
  systemctl restart canhazgpu-guard
else
  systemctl enable --now canhazgpu-guard
fi

systemctl enable canhazgpu-recovery
systemctl restart canhazgpu-recovery

"$wrapper_path" status --no-schedule
printf 'Installed canhazgpu. The guard is warning-only by default.\n'
