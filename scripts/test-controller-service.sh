#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/controller-service.sh"
# Override all service operations; never contact either manager.
sys=active; usr=inactive; enabled=enabled
systemctl() {
  local scope=sys
  if [[ $1 == --user ]]; then scope=usr; shift; fi
  case $1 in
    show) case $3 in
      ActiveState) printf '%s\n' "${!scope}";;
      UnitFileState) printf '%s\n' "$enabled";;
      *) return 1;; esac;;
    start) printf -v "$scope" active;;
    stop) printf -v "$scope" inactive;;
    disable) enabled=disabled;;
    enable) enabled=enabled;;
    *) return 1;;
  esac
}
sudo() { "$@"; }
systemd-run() { printf 'job:%s\n' "$*"; }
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
verify_user() { return 1; }
if switch_owner; then exit 1; fi
[[ $sys:$usr:$enabled == active:inactive:enabled ]]
verify_user() { return 0; }
switch_owner
[[ $sys:$usr:$enabled == inactive:active:disabled ]]
printf 'controller service tests passed\n'
