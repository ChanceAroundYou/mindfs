#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/controller-service.sh"
HOME=$(mktemp -d)
mkdir -p "$HOME/.config/systemd/user"
touch "$HOME/.config/systemd/user/mindfs.service"
# Override all service operations; never contact either manager.
sys=active; usr=inactive; enabled=enabled; user_enabled=linked
systemctl() {
  local scope=sys
  if [[ $1 == --user ]]; then scope=usr; shift; fi
  case $1 in
    show) case $3 in
      ActiveState) printf '%s\n' "${!scope}";;
      UnitFileState) if [[ $scope == usr ]]; then printf "%s" "$user_enabled"; return; fi; printf '%s\n' "$enabled";;
      *) return 1;; esac;;
    link) linked=$2;;
    daemon-reload) reloaded=yes;;
    start) printf -v "$scope" active;;
    stop) printf -v "$scope" inactive;;
    disable|enable)
      if [[ $scope == usr ]]; then user_enabled=${1}d; else enabled=${1}d; fi;;
    *) return 1;;
  esac
}
sudo() { "$@"; }
systemd-run() { printf 'job:%s\n' "$*"; }
(
  HOME=$(mktemp -d)
  mkdir -p "$HOME/.dotfiles/systemd"
  touch "$HOME/.dotfiles/systemd/mindfs.service"
  restore_link
  [[ $linked == "$HOME/.dotfiles/systemd/mindfs.service" && $reloaded == yes ]]
)
[[ $(deploy_local 1) == *migrate* ]]
[[ -z $(deploy_local 0) ]]
sys=inactive
if deploy_local 1; then exit 1; fi
usr=active; enabled=disabled
[[ $(deploy_local 1) == *job:--user* ]]
[[ -z $(deploy_local 0) ]]
sys=active
if deploy_local 1; then exit 1; fi
usr=inactive; enabled=enabled
(
  ticks=0
  sleep() { ticks=$((ticks+1)); }
  prop() { if [[ $1 == MainPID ]]; then printf 123; else printf active; fi; }
  listening() { (( ticks >= 80 )); }
  cmp() { [[ $3 == /proc/123/exe ]]; }
  verify_user
  [[ $ticks == 80 ]]
)
verify_user() { return 1; }
if switch_owner; then exit 1; fi
[[ $sys:$usr:$enabled == active:inactive:enabled ]]
verify_user() { return 0; }
switch_owner
[[ $sys:$usr:$enabled:$user_enabled == inactive:active:disabled:enabled ]]
printf 'controller service tests passed\n'
