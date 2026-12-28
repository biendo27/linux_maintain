emulate -L zsh
setopt pipe_fail
local upstream=https://github.com/Genymobile/scrcpy
local current latest changes
cd -q "$HOME/.scrcpy" || return 1

current=$(scrcpy --version | awk 'NR == 1 && $1 == "scrcpy" {print $2}') || return 1
latest=$(git ls-remote --tags --refs --sort=-version:refname "$upstream" 'v*' |
  awk -F/v '!found && $2 ~ /^[0-9]+[.][0-9]+([.][0-9]+)?$/ {print $2; found=1}') || return 1
if [[ ! "$current" =~ '^[0-9]+[.][0-9]+([.][0-9]+)?$' || -z "$latest" ]]; then
  print -u2 "Cannot determine scrcpy versions (installed: $current, latest: $latest)"
  return 1
fi
autoload -Uz is-at-least
if is-at-least "$latest" "$current"; then
  print -r -- "scrcpy $current is up to date"
  return 0
fi

changes=$(git status --porcelain) || return 1
if [[ -n "$changes" || "$(git branch --show-current)" != master ]]; then
  print -u2 "scrcpy update requires a clean master branch in $PWD"
  return 1
fi
print -r -- "scrcpy $current → $latest"
git pull --ff-only "$upstream" "refs/tags/v$latest" || return 1
if [[ "$(git rev-parse HEAD)" != "$(git rev-parse 'FETCH_HEAD^{commit}')" ]]; then
  print -u2 "scrcpy checkout differs from v$latest, installation skipped"
  return 1
fi
# The upstream build calls plain sudo at the end. Scope noninteractive
# authentication to this one invocation without editing the checkout.
local guard
guard=$(mktemp -d) || return 1
{
  printf '%s\n' '#!/bin/sh' 'exec /usr/bin/sudo -n "$@"' > "$guard/sudo" || return 1
  chmod 0700 "$guard/sudo" || return 1
  PATH="$guard:$PATH" ./install_release.sh || return 1
} always {
  rm -f -- "$guard/sudo"
  rmdir -- "$guard"
}
scrcpy --version | awk -v expected="$latest" 'NR == 1 {ok = ($2 == expected)} END {exit !ok}'
