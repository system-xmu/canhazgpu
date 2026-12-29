#compdef canhazgpu chg

_canhazgpu_common_options=(
  '(-h --help)'{-h,--help}'[show help]'
  '--version[show version]'
  '--config=[configuration file]:configuration file:_files'
  '--redis-host=[Redis host]:host:_hosts'
  '--redis-port=[Redis port]:port:'
  '--redis-db=[Redis database]:database:'
  '--memory-threshold=[GPU memory threshold in MB]:megabytes:'
  '--booking-protection-window=[booking protection window]:duration:'
)

_canhazgpu_admin() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-g --gpus)'{-g,--gpus}='[number of GPUs]:GPU count:' \
    '--force[force reinitialization]' \
    '(-p --provider)'{-p,--provider}='[GPU provider]:provider:(nvidia amd fake)'
}

_canhazgpu_reserve() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-g --gpus)'{-g,--gpus}='[number of GPUs]:GPU count:' \
    '(-G --gpu-ids)'{-G,--gpu-ids}='[comma-separated GPU IDs]:GPU IDs:' \
    '(-d --duration)'{-d,--duration}='[reservation duration]:duration:' \
    '(-f --force)'{-f,--force}'[reserve GPUs in unreserved use]' \
    '--claim[claim GPUs used only by the current user]' \
    '(-n --note)'{-n,--note}='[reservation note]:note:' \
    '(-u --user)'{-u,--user}='[custom user identifier]:user:' \
    '--nonblock[fail if GPUs are unavailable]' \
    '(-w --wait)'{-w,--wait}='[maximum queue wait]:duration:' \
    '(-s --short)'{-s,--short}'[output GPU IDs only]' \
    '--idle-timeout=[release when idle for this duration]:duration:' \
    '--start=[book a future window beginning at]:start time:' \
    '--end=[book a future window ending at]:end time:'
}

_canhazgpu_run_command() {
  local dash_index=$words[(i)--]

  if (( dash_index == 0 || CURRENT <= dash_index )); then
    return 1
  fi

  local -a saved_words
  local saved_current=$CURRENT
  saved_words=("${words[@]}")
  words=("${words[$((dash_index + 1)),-1]}")
  CURRENT=$((CURRENT - dash_index))
  _normal
  words=("${saved_words[@]}")
  CURRENT=$saved_current
  return 0
}

_canhazgpu_run() {
  _canhazgpu_run_command && return

  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-g --gpus)'{-g,--gpus}='[number of GPUs]:GPU count:' \
    '(-G --gpu-ids)'{-G,--gpu-ids}='[comma-separated GPU IDs]:GPU IDs:' \
    '(-t --timeout)'{-t,--timeout}='[command timeout]:duration:' \
    '--restart-on-reboot=[resubmit after a host reboot]:boolean:(true false)' \
    '--idle-timeout=[release when idle for this duration]:duration:' \
    '(-n --note)'{-n,--note}='[reservation note]:note:' \
    '(-u --user)'{-u,--user}='[custom user identifier]:user:' \
    '--nonblock[fail if GPUs are unavailable]' \
    '(-w --wait)'{-w,--wait}='[maximum queue wait]:duration:' \
    '--[run command after this separator]'
}

_canhazgpu_release() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-G --gpu-ids)'{-G,--gpu-ids}='[comma-separated GPU IDs]:GPU IDs:'
}

_canhazgpu_schedule() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '--date=[first date to display]:date:' \
    '--days=[number of days to display]:days:' \
    '--json[output JSON]' \
    '--cancel=[booking ID to cancel]:booking ID:' \
    '--force[cancel another user booking]' \
    '--no-color[disable colored output]'
}

_canhazgpu_status() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-j --json)'{-j,--json}'[output JSON]' \
    '--all[show all configured remote hosts]' \
    '(-r --remote)'{-r,--remote}='[show a specific remote host]:host:' \
    '(-s --summary)'{-s,--summary}'[show GPU count summary]' \
    '--no-color[disable colored output]' \
    '--no-schedule[do not print today schedule]' \
    '(-v --verbose)'{-v,--verbose}'[show more process detail]'
}

_canhazgpu_report() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-d --days)'{-d,--days}='[number of days to include]:days:' \
    '(-j --json)'{-j,--json}'[output JSON]'
}

_canhazgpu_queue() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" '--json[output JSON]'
}

_canhazgpu_cancel() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '--force[cancel another user task]' \
    '*:task ID:'
}

_canhazgpu_jobs() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '1:action:(retry cancel)' \
    '2:job ID:'
}

_canhazgpu_recover() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '--once[run one recovery scan]'
}

_canhazgpu_guard() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '--interval=[GPU scan interval]:duration:' \
    '--once[run a single scan and exit]' \
    '--grace=[grace period before reporting]:duration:' \
    '--confirmations=[required consecutive scans]:count:' \
    '--warn-interval=[interval between warnings]:duration:' \
    '--max-warnings=[warnings before enforcement]:count:' \
    '--enforce[terminate offending processes]' \
    '--enforce-users=[limit enforcement to comma-separated OS accounts]:users:' \
    '--dry-run[report enforcement without signals]' \
    '--kill-signal=[first escalation signal]:signal:(SIGINT SIGTERM SIGKILL)' \
    '--kill-grace=[grace between termination signals]:duration:' \
    '--max-kills-per-hour=[maximum terminations per hour]:count:' \
    '--exclude-users=[comma-separated excluded users]:users:' \
    '--exclude-commands=[comma-separated excluded process names]:commands:' \
    '--min-memory=[minimum GPU memory in MB]:megabytes:' \
    '--channels=[warning channels]:channels:(process tty log wall process,tty,log)' \
    '--log-file=[warning log file]:file:_files' \
    '--no-maintenance[disable booking and reservation maintenance]' \
    '--notify-holder[notify reservation holders about foreign use]'
}

_canhazgpu_violations() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '--json[output JSON]' \
    '--history[show resolved violations]' \
    '--days=[number of history days]:days:'
}

_canhazgpu_web() {
  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '(-p --port)'{-p,--port}='[web server port]:port:' \
    '--host=[web server host]:host:_hosts' \
    '--demo[run with simulated data]'
}

_canhazgpu_agents() {
  local -a subcommands
  subcommands=(
    'check:show agent CLI policy configuration status'
    'status:show agent CLI policy configuration status'
    'install:install or update the shared GPU policy for agent CLIs'
    'uninstall:remove the shared GPU policy from agent CLIs'
  )

  _arguments -S -s "${_canhazgpu_common_options[@]}" \
    '1:subcommand:->subcommand' \
    '(-c --client)'{-c,--client}='[target specific CLI(s)]:client:(codex claude opencode gemini antigravity copilot)' \
    '--policy=[path to shared AGENTS.md policy file]:file:_files' \
    '(-j --json)'{-j,--json}'[output JSON]' \
    '--all[configure all supported CLIs]' \
    '(-y --yes)'{-y,--yes}'[skip interactive selection prompt]' \
    '--dry-run[preview changes without writing files]'

  case $state in
    subcommand)
      _describe -t subcommands 'agents subcommand' subcommands
      ;;
  esac
}

_canhazgpu_help() {
  local -a commands
  commands=(admin agents reserve release run schedule status report queue cancel jobs recover guard violations web)
  _describe -t commands 'canhazgpu command' commands
}

_canhazgpu() {
  local state command
  local -a commands

  commands=(
    'admin:initialize the GPU pool'
    'agents:configure AI coding CLIs to use the shared GPU policy'
    'reserve:reserve GPUs manually'
    'release:release manual reservations'
    'run:reserve GPUs and run a command'
    'schedule:show or cancel bookings'
    'status:show GPU allocation status'
    'report:show reservation usage'
    'queue:show the allocation queue'
    'cancel:cancel queued or running tasks'
    'jobs:show or manage saved jobs'
    'recover:resubmit unfinished jobs from earlier boots'
    'guard:monitor unreserved GPU use'
    'violations:show reservation violations'
    'web:start the web dashboard'
    'help:show help for a command'
  )

  _arguments -C -S -s "${_canhazgpu_common_options[@]}" \
    '1:command:->command' \
    '*::argument:->argument'

  case $state in
    command)
      _describe -t commands 'canhazgpu command' commands
      ;;
    argument)
      for command in "${words[@]}"; do
        case $command in
          admin|agents|reserve|release|run|schedule|status|report|queue|cancel|jobs|recover|guard|violations|web|help)
            _canhazgpu_$command
            return
            ;;
        esac
      done
      ;;
  esac
}

_canhazgpu "$@"
