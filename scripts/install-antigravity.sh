#!/usr/bin/env bash
# install-antigravity.sh
#
# Replace the legacy `antigravity` deb package (v1.23.x) with the new
# Antigravity 2.0 hub + Antigravity IDE from https://antigravity.google/download
#
# Target: Debian / Ubuntu / KDE on x86_64.
# Installs to /opt and registers desktop entries system-wide.

set -euo pipefail

# ---------- defaults ----------
ASSUME_YES=0
MANAGED_VERSION=""
DO_BACKUP=0
KEEP_DOWNLOADS=0
DOWNLOAD_DIR="${TMPDIR:-/tmp}/antigravity-dl"
LOCAL_HUB=""
LOCAL_IDE=""
SKIP_HUB=0
SKIP_IDE=0
ICONS_ONLY=0
CHECK_ONLY=0
USER_INSTALL=0
APP_ROOT=/opt

DOWNLOAD_PAGE="https://antigravity.google/download"

# ---------- pretty print ----------
if [[ -t 1 ]]; then
  C_RESET=$'\033[0m'; C_BOLD=$'\033[1m'
  C_BLUE=$'\033[34m'; C_GREEN=$'\033[32m'; C_YELLOW=$'\033[33m'; C_RED=$'\033[31m'
else
  C_RESET=""; C_BOLD=""; C_BLUE=""; C_GREEN=""; C_YELLOW=""; C_RED=""
fi
log()  { printf "%s==>%s %s\n" "${C_BLUE}${C_BOLD}" "${C_RESET}" "$*"; }
ok()   { printf "%s  ok%s %s\n" "${C_GREEN}" "${C_RESET}" "$*"; }
warn() { printf "%swarn%s %s\n" "${C_YELLOW}" "${C_RESET}" "$*" >&2; }
die()  { printf "%serr %s %s\n" "${C_RED}${C_BOLD}" "${C_RESET}" "$*" >&2; exit 1; }

usage() {
  cat <<EOF
${C_BOLD}install-antigravity.sh${C_RESET} — replace legacy antigravity with v2.0 Hub + IDE

Usage: $0 [options]

Options:
  -y, --yes               Don't prompt; refuse to replace running apps.
  -b, --backup            Tar-gz user data (~/.antigravity, ~/.config/Antigravity)
                          to ~/antigravity-backup-YYYYMMDD-HHMMSS.tar.gz before install.
  -k, --keep-downloads    Don't delete the downloaded tarballs after install.
  -d, --download-dir DIR  Where to stage downloads (default: $DOWNLOAD_DIR).
      --hub-tarball PATH  Skip downloading the Hub and use this local tarball.
      --ide-tarball PATH  Skip downloading the IDE and use this local tarball.
      --only-hub          Install only Antigravity 2.0 (skip IDE).
      --only-ide          Install only Antigravity IDE (skip Hub).
      --user              Install app files only in ~/.local/opt, without sudo.
      --check             Show current release URLs without installing or sudo.
      --icons-only        Skip download/extract; just (re)install icons + desktop
                          entries against an existing /opt install. Use to fix
                          missing icons without re-downloading 400+ MB.
  -h, --help              Show this help.

What it does:
  1. Discover current download URLs from the official download page.
  2. Stop any running antigravity processes (with confirmation).
  3. Optionally back up ~/.config/Antigravity and ~/.antigravity.
  4. Remove the legacy 'antigravity' apt package (with confirmation).
  5. Download + extract both tarballs to /opt/antigravity and /opt/antigravity-ide.
  6. Set chrome-sandbox setuid root (required by Electron).
  7. Symlink /usr/local/bin/{antigravity,antigravity-ide} and write desktop entries.
EOF
}

# ---------- arg parsing ----------
while (( $# )); do
  case "$1" in
    -y|--yes) ASSUME_YES=1 ;;
    --managed-update) MANAGED_VERSION="${2:?missing release version}"; shift ;;
    -b|--backup) DO_BACKUP=1 ;;
    -k|--keep-downloads) KEEP_DOWNLOADS=1 ;;
    -d|--download-dir) DOWNLOAD_DIR="${2:?missing dir}"; shift ;;
    --hub-tarball) LOCAL_HUB="${2:?missing path}"; shift ;;
    --ide-tarball) LOCAL_IDE="${2:?missing path}"; shift ;;
    --only-hub) SKIP_IDE=1 ;;
    --only-ide) SKIP_HUB=1 ;;
    --icons-only) ICONS_ONLY=1 ;;
    --user) USER_INSTALL=1 ;;
    --check) CHECK_ONLY=1 ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown argument: $1 (try --help)" ;;
  esac
  shift
done

(( SKIP_HUB == 0 || SKIP_IDE == 0 )) || die "--only-hub and --only-ide cannot be combined"

# Only the maintenance command passes a release it has already compared.
if [[ -n "$MANAGED_VERSION" ]]; then
  (( ASSUME_YES && SKIP_HUB + SKIP_IDE == 1 && ! CHECK_ONLY && ! ICONS_ONLY )) ||
    die "managed updates require one selected application"
  [[ -z "$LOCAL_HUB$LOCAL_IDE" && "$MANAGED_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
    die "managed updates require a stable upstream release"
fi

confirm() {
  (( ASSUME_YES )) && return 0
  local prompt="${1:-Continue?} [y/N] " ans
  read -r -p "$prompt" ans
  [[ "$ans" =~ ^[Yy]$ ]]
}

# ---------- preflight ----------
helper() {
  local root binary
  root="$(dirname "$(dirname "$(realpath "${BASH_SOURCE[0]}")")")" || return 1
  binary="${MAINTAIN_BIN:-$root/bin/maintain}"
  if [[ "$binary" != /* || ! -x "$binary" ]]; then
    warn "expected absolute path to maintain executable: $binary"
    return 1
  fi
  "$binary" __antigravity "$@"
}

log "preflight checks"

[[ "$(uname -s)" == "Linux" ]] || die "this script is Linux-only"
ARCH="$(uname -m)"
[[ "$ARCH" == "x86_64" ]] || die "only x86_64 is supported (got: $ARCH)"

if (( USER_INSTALL )); then
  (( ! ICONS_ONLY && ! DO_BACKUP )) || die "--user only installs application files"
  APP_ROOT="$HOME/.local/opt"
  if [[ "$DOWNLOAD_DIR" == "${TMPDIR:-/tmp}/antigravity-dl" ]]; then
    DOWNLOAD_DIR="$HOME/.cache/antigravity/downloads"
  fi
elif (( ! CHECK_ONLY )); then
  command -v sudo >/dev/null || die "missing required command: sudo"
fi
for cmd in curl tar grep sed awk install ln chmod chown pgrep; do
  command -v "$cmd" >/dev/null || die "missing required command: $cmd"
done

ok "running on $(. /etc/os-release && echo "${PRETTY_NAME}") / $ARCH"

# ---------- discover download URLs ----------
discover_urls() {
  log "discovering current download URLs from $DOWNLOAD_PAGE"
  local html
  html="$(curl --proto '=https' --proto-redir '=https' -fsSL --compressed -A "Mozilla/5.0" --max-time 20 "$DOWNLOAD_PAGE")" || die "failed to fetch download page"

  HUB_URL="$(grep -oE 'https://storage\.googleapis\.com/antigravity-public/antigravity-hub/[0-9][^/"[:space:]]*/linux-x64/Antigravity\.tar\.gz' <<<"$html" | sed -n '1p')" || true
  IDE_URL="$(grep -oE 'https://edgedl\.me\.gvt1\.com/edgedl/release2/j0qc3/antigravity/stable/[0-9][^/"[:space:]]*/linux-x64/Antigravity(%20| )IDE\.tar\.gz' <<<"$html" | sed -n '1p')" || true
  IDE_URL="${IDE_URL// /%20}"

  if (( SKIP_HUB == 0 )) && [[ -z "$LOCAL_HUB" ]]; then
    [[ -n "$HUB_URL" ]] || die "could not find Hub download URL on the page"
  fi
  if (( SKIP_IDE == 0 )) && [[ -z "$LOCAL_IDE" ]]; then
    [[ -n "$IDE_URL" ]] || die "could not find IDE download URL on the page"
  fi

  HUB_VER="$(awk -F/ '{ for(i=1;i<=NF;i++) if ($i ~ /^[0-9]/) { print $i; exit } }' <<<"${HUB_URL#*antigravity-hub/}")"
  IDE_VER="$(awk -F/ '{ for(i=1;i<=NF;i++) if ($i ~ /^[0-9]/) { print $i; exit } }' <<<"${IDE_URL#*stable/}")"

  if (( SKIP_HUB == 0 )); then ok "Hub: ${HUB_VER} ${HUB_URL}"; fi
  if (( SKIP_IDE == 0 )); then ok "IDE: ${IDE_VER} ${IDE_URL}"; fi
}

if (( CHECK_ONLY )); then
  LOCAL_HUB=""; LOCAL_IDE=""
  discover_urls
  exit 0
fi

if (( ICONS_ONLY == 0 )) && { (( SKIP_HUB == 0 && ${#LOCAL_HUB} == 0 )) || (( SKIP_IDE == 0 && ${#LOCAL_IDE} == 0 )); }; then
  discover_urls
fi

# Standalone unattended installs refuse running apps. Managed updates wait
# until the unprivileged helper has validated the staged release.
RUNNING_PATTERN='/(usr/share|opt)/antigravity(-ide)?/'
(( SKIP_HUB )) && RUNNING_PATTERN='/(usr/share|opt)/antigravity-ide/'
(( SKIP_IDE )) && RUNNING_PATTERN='/(usr/share|opt)/antigravity/'
running_apps() {
  if (( USER_INSTALL )); then
    # Match actual executables, not installer arguments or shell commands.
    local exe target
    for exe in /proc/[0-9]*/exe; do
      target="$(readlink "$exe" 2>/dev/null)" || continue
      if { (( ! SKIP_HUB )) && [[ "$target" == "$APP_ROOT/antigravity/"* ]]; } ||
         { (( ! SKIP_IDE )) && [[ "$target" == "$APP_ROOT/antigravity-ide/"* ]]; }; then
        exe="${exe%/exe}"
        echo "${exe##*/}"
      fi
    done
  else
    pgrep -f "$RUNNING_PATTERN" || true
  fi
}

if [[ -z "$MANAGED_VERSION" ]] && (( ICONS_ONLY == 0 && ASSUME_YES )) && [[ -n "$(running_apps)" ]]; then
  die "close the selected Antigravity app before updating; running sessions were left untouched"
fi

# A managed run has already authenticated. Never open a second prompt,
# including when the original ticket has been revoked.
as_root() {
  if [[ -n "$MANAGED_VERSION" ]]; then
    sudo -n "$@"
  else
    sudo "$@"
  fi
}
if (( ! USER_INSTALL && EUID != 0 )); then
  log "this script needs sudo for /opt, /usr/local/bin, and removing the old deb"
  as_root -v || die "sudo authentication failed"
fi

# ---------- download (or accept local) ----------
download_one() {
  local url="$1" out="$2"
  log "downloading $(basename "$out")"
  local expected
  expected="$(curl --proto '=https' --proto-redir '=https' -fsSLI --max-time 20 "$url" | awk '/^HTTP/ { len="" } tolower($1) == "content-length:" { gsub("\r",""); len=$2 } END { print len }' )" || expected=""
  curl --proto '=https' --proto-redir '=https' -fL --retry 2 --connect-timeout 10 --max-time 900 --progress-bar -A "Mozilla/5.0" -o "$out" "$url"
  if [[ -n "$expected" ]]; then
    local actual
    actual="$(stat -c%s "$out")"
    [[ "$actual" == "$expected" ]] \
      || die "size mismatch for $(basename "$out"): got $actual, expected $expected"
    ok "size verified ($actual bytes)"
  fi
}

HUB_FILE=""; IDE_FILE=""
if (( ICONS_ONLY == 0 )); then
mkdir -p "$DOWNLOAD_DIR"
if (( SKIP_HUB == 0 )); then
  if [[ -n "$LOCAL_HUB" ]]; then
    [[ -f "$LOCAL_HUB" ]] || die "hub tarball not found: $LOCAL_HUB"
    HUB_FILE="$LOCAL_HUB"
    ok "using local Hub tarball: $HUB_FILE"
  else
    HUB_FILE="$DOWNLOAD_DIR/Antigravity-${HUB_VER}.tar.gz"
    download_one "$HUB_URL" "$HUB_FILE"
  fi
fi
if (( SKIP_IDE == 0 )); then
  if [[ -n "$LOCAL_IDE" ]]; then
    [[ -f "$LOCAL_IDE" ]] || die "IDE tarball not found: $LOCAL_IDE"
    IDE_FILE="$LOCAL_IDE"
    ok "using local IDE tarball: $IDE_FILE"
  else
    IDE_FILE="$DOWNLOAD_DIR/Antigravity-IDE-${IDE_VER}.tar.gz"
    download_one "$IDE_URL" "$IDE_FILE"
  fi
fi
fi  # end ICONS_ONLY guard around downloads

if (( ICONS_ONLY == 0 )); then
# ---------- stop running instances ----------
log "checking for running antigravity processes"
if [[ -n "$MANAGED_VERSION" ]]; then
  log "checking the selected session after release validation"
elif RUNNING_PIDS="$(running_apps)" && [[ -n "$RUNNING_PIDS" ]]; then
  (( ASSUME_YES == 0 )) || die "close the selected Antigravity app before updating; running sessions were left untouched"
  warn "antigravity is currently running (PIDs: $(tr '\n' ' ' <<<"$RUNNING_PIDS"))"
  if confirm "Kill running antigravity processes?"; then
    # shellcheck disable=SC2086
    kill $RUNNING_PIDS 2>/dev/null || true
    for (( attempt=0; attempt<10; attempt++ )); do
      [[ -n "$(running_apps)" ]] || break
      sleep 1
    done
    if [[ -n "$(running_apps)" ]]; then
      die "selected Antigravity processes are still running; close them and retry"
    fi
    ok "running processes stopped"
  else
    die "aborting: cannot replace files while antigravity is running"
  fi
else
  ok "no running antigravity processes"
fi

# ---------- optional backup ----------
if (( DO_BACKUP )); then
  BACKUP_FILE="$HOME/antigravity-backup-$(date +%Y%m%d-%H%M%S).tar.gz"
  log "backing up user data to $BACKUP_FILE"
  backup_paths=()
  [[ -e "$HOME/.antigravity"        ]] && backup_paths+=(".antigravity")
  [[ -e "$HOME/.config/Antigravity" ]] && backup_paths+=(".config/Antigravity")
  if (( ${#backup_paths[@]} == 0 )); then
    warn "no user data found to back up — skipping"
  else
    tar -czf "$BACKUP_FILE" -C "$HOME" "${backup_paths[@]}" \
      || warn "backup tar reported errors (continuing)"
    ok "backup written"
  fi
fi

# ---------- remove legacy deb ----------
if (( USER_INSTALL )); then
  mkdir -p "$APP_ROOT"
elif grep -q '^ii' < <(dpkg -l antigravity 2>/dev/null); then
  [[ -z "$MANAGED_VERSION" ]] || die "resolve the legacy deb installation before a managed update"
  log "legacy 'antigravity' deb package is installed"
  if confirm "Remove it with 'apt remove --purge antigravity'?"; then
    sudo apt-get remove --purge -y antigravity
    ok "legacy deb removed"
  else
    warn "leaving legacy deb installed — its /usr/bin/antigravity will shadow the new one"
  fi
else
  ok "no legacy 'antigravity' deb installed"
fi

# ---------- extract ----------
extract_to() {
  local tarball="$1" dest="$2" executable="$3" staging previous
  log "installing to $dest"
  local -a prefix=(sudo)
  if [[ -n "${MANAGED_VERSION:-}" ]]; then prefix+=(-n); fi
  if (( USER_INSTALL )); then prefix=(); fi
  staging="$("${prefix[@]}" mktemp -d "${dest}.new.XXXXXX")"
  previous="${staging}.previous"
  # The tarball top-level is e.g. "Antigravity-x64/" or "Antigravity IDE/"; strip it.
  if ! "${prefix[@]}" tar -xzf "$tarball" -C "$staging" --strip-components=1; then
    "${prefix[@]}" rm -rf -- "$staging"
    die "extraction failed; existing install at $dest is unchanged"
  fi
  # Hub 2.42 renamed its binary. Keep existing CLI and desktop launchers working.
  if [[ "$executable" == antigravity ]] && ! "${prefix[@]}" test -e "$staging/antigravity" &&
      "${prefix[@]}" test -f "$staging/antigravity-app"; then
    "${prefix[@]}" ln -s antigravity-app "$staging/antigravity" || {
      "${prefix[@]}" rm -rf -- "$staging"
      die "could not create Hub launcher; existing install at $dest is unchanged"
    }
  fi
  if ! "${prefix[@]}" test -f "$staging/$executable"; then
    "${prefix[@]}" rm -rf -- "$staging"
    die "archive is missing $executable; existing install at $dest is unchanged"
  fi
  if (( USER_INSTALL )); then
    find "$staging" -type f -perm /6000 -exec chmod ug-s {} +
    chmod 0755 "$staging"
    if ! helper publish "$staging" "$dest" ${MANAGED_VERSION:+"$MANAGED_VERSION"}; then
      rm -rf -- "$staging"
      die "could not publish $dest"
    fi
    # On exchange the previous bundle now occupies the staging path.
    rm -rf -- "$staging"
    ok "installed $(basename "$tarball") -> $dest"
    return
  fi
  "${prefix[@]}" chown -R root:root "$staging"
  "${prefix[@]}" chmod 0755 "$staging"
  # chrome-sandbox needs setuid root for the Electron sandbox to work.
  if [[ -L "$staging/chrome-sandbox" ]]; then
    "${prefix[@]}" rm -rf -- "$staging"
    die "refusing redirected chrome-sandbox; existing install at $dest is unchanged"
  fi
  # Keep the user-owned helper unprivileged. Check the extracted bundle
  # and running processes before moving the live installation.
  if ! helper validate "$staging" "$dest" ${MANAGED_VERSION:+"$MANAGED_VERSION"}; then
    "${prefix[@]}" rm -rf -- "$staging"
    die "validation failed; existing install at $dest is unchanged"
  fi
  if "${prefix[@]}" test -f "$staging/chrome-sandbox"; then
    "${prefix[@]}" chmod 4755 "$staging/chrome-sandbox"
  fi
  if [[ -e "$dest" ]]; then
    "${prefix[@]}" mv -- "$dest" "$previous"
  fi
  if ! "${prefix[@]}" mv -- "$staging" "$dest"; then
    if [[ -e "$previous" ]]; then "${prefix[@]}" mv -- "$previous" "$dest"; fi
    die "could not replace $dest; staged files remain at $staging"
  fi
  if [[ -e "$previous" ]]; then "${prefix[@]}" rm -rf -- "$previous"; fi
  ok "extracted $(basename "$tarball") -> $dest"
}

if (( SKIP_HUB == 0 )); then
  extract_to "$HUB_FILE" "$APP_ROOT/antigravity" antigravity
fi
if (( SKIP_IDE == 0 )); then
  extract_to "$IDE_FILE" "$APP_ROOT/antigravity-ide" bin/antigravity-ide
fi

fi  # end ICONS_ONLY guard
if (( ! USER_INSTALL )); then
if (( ! ICONS_ONLY )); then
# ---------- symlinks ----------
log "creating /usr/local/bin symlinks"
if (( SKIP_HUB == 0 )); then
  as_root ln -sfn /opt/antigravity/antigravity /usr/local/bin/antigravity
  ok "/usr/local/bin/antigravity -> /opt/antigravity/antigravity"
fi
if (( SKIP_IDE == 0 )); then
  as_root ln -sfn /opt/antigravity-ide/bin/antigravity-ide /usr/local/bin/antigravity-ide
  ok "/usr/local/bin/antigravity-ide -> /opt/antigravity-ide/bin/antigravity-ide"
fi
fi  # end ICONS_ONLY guard

# ---------- icons ----------
# Use the names the apps themselves declare: 'antigravity' (Hub, matches legacy deb)
# and 'antigravity-ide' (IDE, matches product.json linuxIconName). Files go to
# /usr/share/pixmaps/ — same location the old deb used, picked up by any DE.
install_icons() {
  local tmpdir
  tmpdir="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf '$tmpdir'" RETURN

  if (( SKIP_HUB == 0 )) && [[ -f /opt/antigravity/resources/app.asar ]]; then
    log "extracting Hub icon from app.asar"
    if helper icon /opt/antigravity/resources/app.asar "$tmpdir/antigravity.png"; then
      as_root install -D -m 0644 "$tmpdir/antigravity.png" /usr/share/pixmaps/antigravity.png
      ok "installed /usr/share/pixmaps/antigravity.png"
    else
      warn "could not extract Hub icon from app.asar — Hub will show a generic icon"
    fi
  fi

  if (( SKIP_IDE == 0 )) && [[ -f /opt/antigravity-ide/resources/app/resources/linux/code.png ]]; then
    as_root install -D -m 0644 \
      /opt/antigravity-ide/resources/app/resources/linux/code.png \
      /usr/share/pixmaps/antigravity-ide.png
    ok "installed /usr/share/pixmaps/antigravity-ide.png"
  fi

  # Refresh DE caches so icons appear without a logout.
  if command -v gtk-update-icon-cache >/dev/null 2>&1 && [[ -d /usr/share/icons/hicolor ]]; then
    as_root gtk-update-icon-cache -q -f -t /usr/share/icons/hicolor 2>/dev/null || true
  fi
  for k in kbuildsycoca6 kbuildsycoca5; do
    if command -v "$k" >/dev/null 2>&1; then
      "$k" --noincremental >/dev/null 2>&1 || true
      break
    fi
  done
}
install_icons

# ---------- desktop entries ----------
log "writing desktop entries"

write_desktop() {
  local path="$1" content="$2"
  echo "$content" | as_root tee "$path" >/dev/null
  as_root chmod 0644 "$path"
}

if (( SKIP_HUB == 0 )); then
  write_desktop /usr/share/applications/antigravity.desktop "[Desktop Entry]
Name=Antigravity
Comment=Experience liftoff
GenericName=Antigravity Hub
Exec=/opt/antigravity/antigravity %U
Icon=antigravity
Type=Application
StartupNotify=false
StartupWMClass=Antigravity
Categories=Development;IDE;
Keywords=antigravity;google;"
  # The Hub's URL handler reuses the same binary.
  write_desktop /usr/share/applications/antigravity-url-handler.desktop "[Desktop Entry]
Name=Antigravity - URL Handler
Comment=Experience liftoff
GenericName=Antigravity Hub
Exec=/opt/antigravity/antigravity --open-url %U
Icon=antigravity
Type=Application
NoDisplay=true
StartupNotify=true
Categories=Utility;Development;
MimeType=x-scheme-handler/antigravity;
Keywords=antigravity;google;"
fi

if (( SKIP_IDE == 0 )); then
  write_desktop /usr/share/applications/antigravity-ide.desktop "[Desktop Entry]
Name=Antigravity IDE
Comment=Antigravity IDE
GenericName=Text Editor
Exec=/opt/antigravity-ide/bin/antigravity-ide %F
Icon=antigravity-ide
Type=Application
StartupNotify=false
StartupWMClass=Antigravity IDE
Categories=TextEditor;Development;IDE;
Keywords=antigravity;ide;editor;"
fi

if command -v update-desktop-database >/dev/null; then
  as_root update-desktop-database /usr/share/applications >/dev/null 2>&1 || true
  ok "desktop database updated"
fi

fi  # system-wide launchers only

# ---------- cleanup ----------
if (( KEEP_DOWNLOADS == 0 )); then
  if [[ -n "$HUB_FILE" && "$HUB_FILE" == "$DOWNLOAD_DIR"/* ]]; then rm -f "$HUB_FILE"; fi
  if [[ -n "$IDE_FILE" && "$IDE_FILE" == "$DOWNLOAD_DIR"/* ]]; then rm -f "$IDE_FILE"; fi
  rmdir "$DOWNLOAD_DIR" 2>/dev/null || true
fi

# ---------- done ----------
log "done"
(( SKIP_HUB == 0 )) && echo "  Antigravity 2.0  → run: ${C_BOLD}antigravity${C_RESET}      (or via app launcher)"
(( SKIP_IDE == 0 )) && echo "  Antigravity IDE  → run: ${C_BOLD}antigravity-ide${C_RESET}  (or via app launcher)"
echo "  Old user data preserved at ~/.antigravity and ~/.config/Antigravity"
