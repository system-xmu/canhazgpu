# canhazgpu GPU Policy

On this shared GPU host, every GPU workload must reserve GPUs through
canhazgpu. Do not start an unreserved GPU process directly.

- For a single command or stateless task, use
  `canhazgpu run --gpus <count> --timeout <duration> --note <note> -- <command>`. It sets
  `CUDA_VISIBLE_DEVICES` and releases the GPUs when the command ends.
  To request specific GPUs, use `--gpu-ids <id,...>`.
- Use `canhazgpu reserve` only for an interactive session that needs multiple
  commands. Set the returned `CUDA_VISIBLE_DEVICES` value and run
  `canhazgpu release` as soon as the session is complete.
- If GPUs cannot be reserved, do not bypass canhazgpu to run a GPU workload.
  Report the reason and available next steps to the user.
- If GPU use, GPU count, or the waiting policy is unclear, inspect the
  workload or ask the user.
- For other options, use `canhazgpu <command> --help` instead of guessing.

## Tests, benchmarks and reruns

- Before rerunning an old experiment, inspect its launcher and nested scripts
  for existing reservations, sweeps, seeds, retries and train/eval loops.
  Keep the loop outside CHG. Reserve once per independent point. Never nest
  reservations. Keep coupled distributed ranks together. Preserve checkpoints,
  use distinct logs and skip verified completed outputs when resuming.
- Set a realistic runtime limit with `--timeout`. A run up to 10m is eligible
  for priority where enabled. The limit terminates the command. Never shorten
  it just for priority. For long training, checkpoint at safe boundaries.
- Use `--wait` to bound queue time according to the user's intent. Check
  `canhazgpu queue` for the host policy. Running jobs are not preempted.
