# Installation

## Requirements

- **Go 1.25+** (for building from source)
- **Redis server** running on localhost:6379
- **GPUs** with appropriate management tools:
  - **NVIDIA GPUs**: nvidia-smi available
  - **AMD GPUs**: amd-smi available (ROCm 5.7+)
- **System access** to `/proc` filesystem or `ps` command for user detection

## Dependencies

### Go Dependencies
If building from source, Go dependencies are automatically managed:

```bash
go mod download
```

## Redis Setup

### Ubuntu/Debian
```bash
sudo apt update
sudo apt install redis-server
sudo systemctl start redis-server
sudo systemctl enable redis-server
```

### macOS (via Homebrew)
```bash
brew install redis
brew services start redis
```

### CentOS/RHEL/Fedora
```bash
sudo dnf install redis
sudo systemctl start redis
sudo systemctl enable redis
```

### Verify Redis Installation
```bash
redis-cli ping
# Should return: PONG
```

## GPU Drivers

### NVIDIA GPUs

Ensure nvidia-smi is available:

```bash
nvidia-smi
# Should display GPU information
```

If not installed, install NVIDIA drivers for your system.

### AMD GPUs

Ensure amd-smi is available:

```bash
amd-smi list
# Should display GPU information
```

If not installed, install ROCm drivers for your system:

## Install canhazgpu

### Shared Ubuntu/Debian Host

For a single GPU server shared by multiple local users, use the repository's
system installer. It installs a dedicated Redis instance bound to loopback on
port 6380, builds the version from the checked-out source, installs the command
for all users, initializes the
detected GPU pool, and enables a root-owned warning-only `guard` service. It
uses a compatible system Go toolchain when available; otherwise it downloads a
checksum-verified Go toolchain into `/var/cache/canhazgpu`.

```bash
sudo ./scripts/install-system.sh
```

The installer intentionally refuses to overwrite an existing deployment or GPU
pool. To update the binary, completion files, shared agent policy, and systemd
unit while preserving Redis state and `/etc/canhazgpu/config.yaml`, run:

```bash
sudo ./scripts/install-system.sh --upgrade
```

When all dependencies are already present, `--upgrade` skips the APT refresh
and reuses the persistent Go module and compiler caches in
`/var/cache/canhazgpu`. It still verifies Redis is local and reachable before
installing the new binary.

The initial configuration is stored at `/etc/canhazgpu/config.yaml`; the
system-wide `canhazgpu` wrapper always loads it. The guard starts with
`enforce: false`, so it records and warns about unreserved usage but never kills
jobs. Review violations before changing that setting and restarting the guard.

The installer does not deploy the optional web dashboard because it has no
authentication. Bind it to loopback and place it behind an authenticated reverse
proxy or access it through SSH tunneling.

### Option 1: Homebrew (Recommended)

The easiest way to install on macOS or Linux:

```bash
brew tap russellb/canhazgpu
brew install canhazgpu
```

This installs:

- The `canhazgpu` binary
- The `chg` short alias (symlink)
- Bash completion for both `canhazgpu` and `chg`

!!! note "Agent instructions"
    The Homebrew formula lives in a separate tap and does not yet package the shared agent policy file. Use a source installation or a pre-built release archive when you need agent integration.

To upgrade to a new version:

```bash
brew update
brew upgrade canhazgpu
```

### Option 2: Install from GitHub with Go
```bash
# Install directly from GitHub using Go
go install github.com/russellb/canhazgpu@latest

# The binary will be installed to $GOPATH/bin or $HOME/go/bin
# Make sure this directory is in your PATH
export PATH="$HOME/go/bin:$PATH"
```

!!! note "Agent instructions"
    `go install` installs only the Go binary, so it does not install the shared agent policy file. Use a source installation or a pre-built release archive when you need Codex or Claude Code integration.

### Option 3: Pre-built Binary
```bash
# Download and extract the release archive matching your platform
wget https://github.com/russellb/canhazgpu/releases/latest/download/canhazgpu_Linux_x86_64.tar.gz
tar -xzf canhazgpu_Linux_x86_64.tar.gz

# Install system-wide, including shared agent instructions
sudo mkdir -p /usr/local/bin /usr/local/share/canhazgpu /etc/bash_completion.d
sudo install -m 755 canhazgpu /usr/local/bin/canhazgpu
sudo install -m 644 autocomplete_canhazgpu.sh /etc/bash_completion.d/autocomplete_canhazgpu.sh
sudo install -m 644 share/canhazgpu/AGENTS.md /usr/local/share/canhazgpu/AGENTS.md

# Optional: Create short alias symlink
sudo ln -s /usr/local/bin/canhazgpu /usr/local/bin/chg
```

### Option 4: Build from Source
```bash
# Clone the repository
git clone https://github.com/russellb/canhazgpu.git
cd canhazgpu

# Build and install using Makefile
make install
# Installs the shared policy at /usr/local/share/canhazgpu/AGENTS.md

# Optional: Install documentation dependencies for building docs
make docs-deps
```

## Shell Completion

### Bash Completion

The bash completion script provides tab completion for canhazgpu commands and options. It also supports the short alias `chg` if you've created the symlink.

!!! important "Required for `canhazgpu run` Commands"
    Installing bash completion is required for proper tab completion when using commands with `canhazgpu run`. Without it, bash completion won't work for the commands you run after the `--` separator.

### Enable Completion

After installing the completion script to `/etc/bash_completion.d/`, enable it:

```bash
# Reload bash completion
source /etc/bash_completion

# Or restart your shell
exec bash
```

### Usage Examples

With bash completion enabled, you can use tab completion:

```bash
# Complete commands
canhazgpu <TAB>
# Shows: admin  release  report  reserve  run  status  web

# Complete commands (works with chg alias too)
chg <TAB>
# Shows: admin  release  report  reserve  run  status  web

# Complete options
canhazgpu run --<TAB>
# Shows: --gpus  --help

# Complete duration formats
canhazgpu reserve --duration <TAB>
# Shows common duration examples

# Complete commands after 'canhazgpu run --'
canhazgpu run --gpus 1 -- python <TAB>
# Shows available Python files and completion

# Complete GPU management tool options
canhazgpu run --gpus 1 -- nvidia-smi --<TAB>  # For NVIDIA
# Shows nvidia-smi options
canhazgpu run --gpus 1 -- amd-smi --<TAB>     # For AMD
# Shows amd-smi options
```

### Manual Installation

If the automatic installation doesn't work, you can source the completion script manually:

```bash
# Add to your ~/.bashrc
echo "source /path/to/autocomplete_canhazgpu.sh" >> ~/.bashrc
source ~/.bashrc
```

### Zsh Completion

The native zsh completion covers `canhazgpu`, its `chg` alias, and commands
passed through `canhazgpu run --`. It uses zsh's normal completion system, so
the command after `--` continues to receive its own completion behavior.

`make install` copies the completion file to
`/usr/local/share/zsh/site-functions/_canhazgpu`. Ensure that this directory
is in `fpath` before `compinit` runs, then start a new zsh session:

```zsh
autoload -Uz compinit
compinit
```

For a per-user installation without modifying the system directories:

```zsh
mkdir -p ~/.local/share/zsh/site-functions
cp autocomplete_canhazgpu.zsh ~/.local/share/zsh/site-functions/_canhazgpu

# Add this before compinit in ~/.zshrc when the directory is not already in fpath.
fpath=(~/.local/share/zsh/site-functions $fpath)
```

Open a new zsh session after copying the file, or rerun `compinit` in the
current shell.

## Verification

Test the installation:

```bash
canhazgpu --help
```

You should see the help output with available commands.

**Test bash completion** (if installed):
```bash
canhazgpu <TAB><TAB>
```

Should show available commands.

## Next Steps

- **[Quick Start Guide](quickstart.md)** - Initialize and start using canhazgpu
- **[Configuration](configuration.md)** - Set up defaults and customize behavior
