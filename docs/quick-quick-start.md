# 用户快速上手

这份指南给所有在共享 GPU 机器上使用 canhazgpu 的同事。工具已经配置好，你只需要学会下面几个命令。

## 1. 先看看现在有什么

```bash
canhazgpu status
canhazgpu status -v    # 显示进程名（最多两个）
canhazgpu status -vv   # 显示所有进程
```

`status` 默认还会在下面附带打印今天的 schedule 排期；只想看状态可以用 `canhazgpu status --no-schedule`。

## 2. 跑一个任务（推荐）

```bash
canhazgpu run --gpus 1 -- python train.py
```

`run` 会自动预约 GPU、设置 `CUDA_VISIBLE_DEVICES`、跑完自动释放。注意 `--` 必须写，它分隔 canhazgpu 的参数和你的命令。

常用选项：

```bash
# 多卡训练
canhazgpu run --gpus 2 -- python -m torch.distributed.launch --nproc_per_node=2 train.py

# 指定某几张卡
canhazgpu run --gpu-ids 2,3 -- python train.py

# 防止失控任务：最多跑 12 小时
canhazgpu run --gpus 2 --timeout 12h -- python train.py

# 没卡时最多等 30 分钟
canhazgpu run --gpus 2 --wait 30m -- python train.py

# 没卡就立刻失败（适合脚本）
canhazgpu run --gpus 1 --nonblock -- python train.py

# 给任务加个说明，别人 status 时能看到
canhazgpu run --gpus 1 --note "finetune-bert" -- python train.py
```

GPU 忙的时候 `run` 会自动排队，排队情况用 `canhazgpu queue` 查看。

`queue` 会同时列出排队中和正在占卡的任务，每个任务都有一个 ID，用 `cancel` 取消（类似 slurm 的 `scancel`）：

```bash
canhazgpu queue            # 看 ID
canhazgpu cancel 45b590f7  # 排队中的直接出队；跑着的会被 SIGTERM，卡上的 GPU 进程也会一并停掉，卡自动释放
```

## 3. 让 Agent 使用 canhazgpu

从源码执行 `make install` 或按预编译归档的安装步骤安装后，会安装[共享 GPU规则](../share/canhazgpu/AGENTS.md)
到 `/usr/local/share/canhazgpu/AGENTS.md`。将它导入 Agent 的全局
指令文件后，Agent 会在启动 GPU 工作负载前使用 canhazgpu。

### Codex

复制执行下面一条命令。它会创建缺失的全局指令文件，并且重复执行不会重复添加引用；如果已有生效的 `AGENTS.override.md`，也会一并添加。

```bash
policy=/usr/local/share/canhazgpu/AGENTS.md; dir="${CODEX_HOME:-$HOME/.codex}"; if [ -r "$policy" ]; then mkdir -p "$dir" && for file in "$dir/AGENTS.md" "$dir/AGENTS.override.md"; do [ "$file" = "$dir/AGENTS.md" ] || [ -s "$file" ] || continue; touch "$file" && { grep -qxF "@$policy" "$file" || printf '\n@%s\n' "$policy" >> "$file"; }; done; else printf 'cannot read canhazgpu agent policy: %s\n' "$policy" >&2; fi
```

### Claude Code

复制执行下面一条命令，将同一份策略导入 `~/.claude/CLAUDE.md`：

```bash
policy=/usr/local/share/canhazgpu/AGENTS.md; file="$HOME/.claude/CLAUDE.md"; if [ -r "$policy" ]; then mkdir -p "${file%/*}" && touch "$file" && { grep -qxF "@$policy" "$file" || printf '\n@%s\n' "$policy" >> "$file"; }; else printf 'cannot read canhazgpu agent policy: %s\n' "$policy" >&2; fi
```

如果安装时设置了自定义 `PREFIX`，把命令开头的 `policy=` 改为实际安装路径，例如
`policy=/opt/canhazgpu/share/canhazgpu/AGENTS.md`。重启 Codex 或 Claude Code 后生效；
Codex 可让它总结当前指令，Claude Code 可用 `/context` 确认文件已加载。

## 4. 交互式使用（notebook、调试、多步实验）

```bash
# 预约 1 张 GPU 4 小时，并把卡号写进环境变量
export CUDA_VISIBLE_DEVICES=$(canhazgpu reserve --gpus 1 --duration 4h --short)

jupyter notebook
```

用完立刻释放：

```bash
canhazgpu release                 # 释放你所有的 manual 预约
canhazgpu release --gpu-ids 0,2   # 只释放某几张卡
```

几个小知识：

- 如果忘了先预约、自己的进程已经跑在某张卡上，可以补一个预约；只有你自己的进程占着这张卡时会立即成功，还有别人的进程时会自动排队：

```bash
canhazgpu reserve --gpu-ids 6 --claim --duration 2h
```

- 预约时长要显式写，默认只有 30 分钟
- 连续 15 分钟没有使用会自动释放，防止忘记（`--idle-timeout` 可调，上限 3 小时）
- `release` 不带参数会释放你的全部 manual 预约，脚本里建议用 `--gpu-ids`

## 5. 预约未来时段

```bash
canhazgpu schedule                       # 查看今天的排期
canhazgpu schedule --date tomorrow       # 查看明天

# 预约今天 14:00-16:00 的 2 张卡
canhazgpu reserve --start 14:00 --end 16:00 --gpus 2 --note "demo"

# 取消预约
canhazgpu schedule --cancel 4f89853e
```

预约到点后会自动占用你选的卡；如果之前有人占着，他们的预约会被释放（进程不会被杀掉），所以约别人的卡之前先打个招呼。

## 6. 查看自己的使用历史

```bash
canhazgpu report --days 7
```

## 7. 收到警告怎么办

如果你没预约就用了 GPU，可能会在终端收到 canhazgpu 的提醒。不用慌：

- 先 `canhazgpu status` 看看哪些卡空闲
- 用 `canhazgpu run` 或 `canhazgpu reserve` 正常预约后再继续
- 想了解情况可以看 `canhazgpu violations`

## 8. 几条好习惯

1. 开始任务前先 `canhazgpu status`
2. 长任务用 `run` + `--timeout`，不要裸跑
3. 用完马上 `release`
4. 不要绕过预约直接用 GPU，会占用别人等着的资源
5. 加 `--note`，让同事知道这张卡在跑什么

## 9. 常见问题

| 现象 | 怎么办 |
| --- | --- |
| `Not enough GPUs available` | `canhazgpu status` / `canhazgpu queue`，等一会或减少请求 |
| 命令报错退出 | GPU 会自动释放，检查命令本身即可 |
| 忘了自己约了哪张卡 | `canhazgpu status` 看 USER 列 |
| 自己的卡被别人用了 | `canhazgpu status` 会标注 FOREIGN，找对方协调 |

## 详细文档

- [中文快速上手](quickstart-zh.md)
- [run 详细用法](usage-run.md)
- [reserve 详细用法](usage-reserve.md)
- [schedule 预约详解](usage-schedule.md)
