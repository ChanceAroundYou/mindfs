#!/usr/bin/env bash
# 首次由用户在独立终端运行 migrate；部署只接管已经迁移的实例。
set -euo pipefail
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
self=$(realpath "${BASH_SOURCE[0]}")
bin=$HOME/.local/bin/mindfs
prop() { local key=$1; shift; systemctl "$@" show -p "$key" --value mindfs; }

owner() {
  local system user
  system=$(prop ActiveState) || return 1
  user=$(prop ActiveState --user) || return 1
  case $system:$user in
    active:inactive|active:failed) printf system;;
    inactive:active) [[ $(prop UnitFileState) == disabled ]] && printf user;;
    *) printf '无法确认唯一服务：system=%s user=%s\n' "$system" "$user" >&2; return 1;;
  esac
}

listening() {
  [[ $1 =~ ^[1-9][0-9]*$ ]] && ss -Hlnpt 'sport = :7331' | grep -F '127.0.0.1:7331 ' | grep -F "pid=$1," >/dev/null
}

verify_user() {
  local pid i
  for i in {1..240}; do
    if (( i % 30 == 0 )); then printf "等待用户服务接管 7331 (%ss/240s)\n" "$i"; fi
    pid=$(prop MainPID --user) || return 1
    if listening "$pid" && cmp -s "$bin" "/proc/$pid/exe" && [[ $(prop ActiveState --user) == active ]]; then
      printf '用户服务已接管 7331，PID=%s，运行文件与安装文件一致\n' "$pid"
      return 0
    fi
    sleep 1
  done
  printf '用户服务启动验证失败\n' >&2
  return 1
}

deploy_local() {
  [[ $1 == 1 ]] || return 0
  local current
  current=$(owner) || return 1
  if [[ $current == system ]]; then
    printf '本机仅安装。请在独立终端运行 bash %q migrate\n' "$self"
    return 0
  fi
  # 独立 cgroup：即使调用者随服务退出，验证继续在 journal 中记录。
  printf '重启结果见 journalctl --user -u mindfs-deploy-restart.service\n'
  systemd-run --user --wait --collect --unit=mindfs-deploy-restart /bin/bash "$self" restart-user
}

# systemctl disable also removes links to units managed outside the unit path.
restore_link() {
  local unit=$HOME/.dotfiles/systemd/mindfs.service
  local link=$HOME/.config/systemd/user/mindfs.service
  if [[ ! -e $link && ! -L $link && -f $unit ]]; then
    systemctl --user link "$unit" || return 1
    systemctl --user daemon-reload || return 1
  fi
}

preflight() {
  local cfg=$HOME/.local/share/mindfs/agents.json
  [[ $(owner) == system && $(prop UnitFileState) == enabled && $(prop UnitFileState --user) =~ ^(enabled|linked|disabled)$ ]]
  [[ $(prop User) == "$(id -un)" && $(prop Group) == "$(id -gn)" ]]
  [[ $(loginctl show-user "$(id -un)" -p Linger --value) == yes ]]
  [[ -x $bin && -r $cfg && $(prop LoadState --user) == loaded ]]
  [[ $(prop ExecStart --user) == *"argv[]=$bin -foreground -agent-config $cfg -addr 127.0.0.1:7331 ;"* ]]
  [[ $(prop ExecStart) == *"argv[]=$bin -foreground -addr 127.0.0.1:7331 -agent-config $cfg ;"* ]]
  listening "$(prop MainPID)"
  service_path=$(prop Environment | tr ' ' '\n' | grep '^PATH=')
  [[ $service_path =~ ^PATH=/[a-zA-Z0-9_./:+-]+$ ]]
  PATH=${service_path#PATH=} type -P node >/dev/null
  [[ " $(prop Environment --user) " == *' TMPDIR=/var/tmp '* ]]
  printf '迁移预检通过\n'
}

rollback() {
  printf '切换失败，尝试恢复系统服务\n' >&2
  systemctl --user stop mindfs || return 1
  if [[ $(prop UnitFileState --user) == enabled ]]; then
    systemctl --user disable mindfs || printf '请检查用户服务开机启动状态\n' >&2
  fi
  restore_link || printf '请在下次迁移时重新链接用户单元\n' >&2
  sudo systemctl enable mindfs && sudo systemctl start mindfs || printf '自动恢复失败，请检查两个单元状态\n' >&2
}

switch_owner() {
  trap 'exit 1' INT TERM HUP
  trap rollback EXIT
  if sudo systemctl stop mindfs && sudo systemctl disable mindfs &&
     systemctl --user start mindfs && verify_user && systemctl --user enable "$(realpath "$HOME/.config/systemd/user/mindfs.service")"; then
    trap - EXIT INT TERM HUP
    return 0
  fi
  trap - EXIT INT TERM HUP
  rollback
  return 1
}

migrate() {
  [[ -t 0 && $EUID != 0 ]] && ! grep -q '/mindfs.service' /proc/self/cgroup || {
    printf '请在独立终端以普通用户执行\n' >&2; return 1;
  }
  [[ $(prop ActiveState) == active ]]
  restore_link
  preflight
  sudo -v
  local dir=$HOME/.config/systemd/user/mindfs.service.d text
  mkdir -p "$dir"
  text=$(printf '[Service]\nEnvironment=%s\nWorkingDirectory=%%h' "$service_path")
  if [[ -e $dir/controller-path.conf ]]; then
    [[ $(<"$dir/controller-path.conf") == "$text" ]] || return 1
  else
    (set -C; printf '%s\n' "$text" > "$dir/controller-path.conf")
  fi
  systemctl --user daemon-reload
  preflight
  [[ " $(prop Environment --user) " == *" $service_path "* && $(prop WorkingDirectory --user) == "$HOME" ]]
  switch_owner
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case ${1:-} in
    check) preflight;;
    migrate) migrate;;
    deploy) deploy_local "${2:?}";;
    restart-user) [[ $(owner) == user ]]; systemctl --user restart mindfs; verify_user;;
    *) exit 2;;
  esac
fi
