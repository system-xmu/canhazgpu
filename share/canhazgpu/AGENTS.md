# canhazgpu GPU Policy

On this shared GPU host, every GPU workload must reserve GPUs through
canhazgpu. Do not start an unreserved GPU process directly.

- For a single command or stateless task, use
  `canhazgpu run --gpus <count> -- <command>`. It sets
  `CUDA_VISIBLE_DEVICES` and releases the GPUs when the command ends.
- Use `canhazgpu reserve` only for an interactive session that needs multiple
  commands. Set the returned `CUDA_VISIBLE_DEVICES` value and run
  `canhazgpu release` as soon as the session is complete.
- If GPUs cannot be reserved, do not bypass canhazgpu to run a GPU workload.
  Report the reason and available next steps to the user.
- If GPU use, GPU count, or the waiting policy is unclear, inspect the
  workload or ask the user. Do not let a task wait in the queue indefinitely
  without the user's intent.
