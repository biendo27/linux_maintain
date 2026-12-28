# Linux maintain

Build the Go executable on Linux with Go 1.24 or newer, a C compiler and Make. The standard build uses cgo to query unused Flatpak references through the optional system library `libflatpak.so.0`. A build with cgo disabled reports that check as unavailable. There is no Python runtime dependency. The health check still reports the Python version when installed.

## Install

```sh
make test
make install
"$HOME/.local/bin/maintain" --full --dry-run
```

The default install writes `~/.local/bin/maintain` and a relative `update-all` symlink. Add that directory to PATH if needed. To choose a different destination use `make install BINDIR=/absolute/path`. Existing shell functions take precedence over executables.

The binary embeds the scrcpy and Antigravity shell integrations and Zsh entry points. The external tools they call must be installed separately. The standalone `scripts/install-antigravity.sh` uses the checkout build at `bin/maintain` or an absolute path supplied through `MAINTAIN_BIN`.

For an existing shared Antigravity installation with `~/.local/opt/antigravity-bin`, the updater checks the standalone Linux x86-64 CLI before Hub and IDE. It uses Google's release manifest, verifies SHA-512 and tests the staged CLI before replacing `~/.gemini/bin/agy`. It restores missing launcher links and leaves existing links alone. The health check verifies the shared profile, chat history location, MCP configuration and launcher paths without updating the CLI.

The personal launcher can use Hub and IDE in either `/opt` or `~/.local/opt`. The `agy-hub` and `agy-ide` links select the installation, even if an older copy remains elsewhere. Conflicting links stop the Antigravity update. If both links are missing and both apps are installed under `/opt`, the updater selects that pair and the health check reports missing launchers. Updating either system app requires sudo. The CLI and shared data remain in your home directory.

Run `maintain --check` to verify the active launchers and desktop entries. The check looks in the `applications` directory under `XDG_DATA_HOME` (default `~/.local/share`), then each directory in `XDG_DATA_DIRS` (default `/usr/local/share:/usr/share`). A broken personal entry takes precedence over a working system entry. The standalone unattended installer refuses a running application. Managed updates can close the selected Hub or IDE after checking the staged files and version.

## Upgrade an existing Zsh setup

For a checkout inside `~/.config/zsh`, build with `make build`. The two autoload functions prefer that checkout's `bin/maintain`, then `~/.local/bin/maintain`. When installing from a separate checkout, save the existing functions outside the autoload directory and copy the two files in `functions/update/` to your corresponding Zsh function directory. Open a fresh shell. Leave the original Python scripts in place until you have verified the switch.

To roll back, restore the saved Zsh functions together with the matching Python source and open a fresh shell. Remove the installed commands only if they are the ones you installed. The JSON history, schedule, lock and per-step logs use the existing paths. No data conversion is needed.

## Commands

| Command | Effect |
| --- | --- |
| `maintain` | Update installed tools, perform due tasks and check health. |
| `maintain --full` | Run updates, automatic maintenance and health checks regardless of schedule. Add `--dry-run` to preview automatic storage candidates. |
| `maintain --update` | Run updates and health checks. |
| `maintain --clean --dry-run` | Inspect disk usage, estimates and optional items without making changes. |
| `maintain --clean` | Run weekly maintenance now, review optional removals and choose whether to run Mole cleanup. |
| `maintain --optimize` | Run Mole optimization now. |
| `maintain --check` | Check tools, services, shell, firmware and reboot status. Record the result. |
| `maintain --history [N]` | Read retained runs. Number 1 is the latest. |
| `maintain --dry-run` | Show the plan without authentication, updates or state writes. |

The same options work with `update-all`. Add `-v` or `--verbose` to start in the live log. During a run, press `v` to switch views. Scroll with ↑, ↓, PgUp or PgDn. The page keeps its colors and stays in place while new output arrives. Home jumps to the start and End resumes live output.

APT chooses its own colors in the live log and scrollback. Plain lines stay plain. Set `NO_COLOR` to disable color. APT runs with terminal output and disconnected input. The live log handles progress in place and disables APT's pinned footer. Scrollback and `--history` show the final database count and collapse consecutive identical fetch lines. Repeated warnings and errors stay visible. Saved logs contain plain text, and the history viewer leaves their contents unchanged.

For privileged work, the updater may ask for sudo at startup. It refreshes the cached ticket noninteractively while running and stops renewing it on exit. Revoking the ticket can cause privileged steps to fail or skip. Third-party tools and desktop policies may have their own authentication requirements.

Ctrl+C cancels a run. Exit codes are 0 for success including notices, 1 for failure, 2 for invalid arguments or an unavailable history index, and 130 for cancellation.

### Application updates

Each default, `--update` or `--full` run of `maintain` or `update-all` checks the five apps below, regardless of previous check dates. With sudo it installs eligible updates one at a time and verifies the installed versions. Without sudo it checks releases in parallel and skips installation.

**Save your work before updating.** For Discord, Orca IDE, Openscreen and managed Antigravity Hub or IDE, the updater can ask the current user's recognized main process to exit with SIGTERM after validating an upgrade. It waits up to 12 seconds and skips replacement if the app stays open. It does not force-kill processes, close the desktop login or reopen GUI windows. The helper avoids closing the IDE hosting the command. Run `MAINTAIN_CLOSE_APPS=0 maintain --update` to leave running applications and their services alone during these managed updates.

| Installed copy | Update behavior |
|---|---|
| Orca IDE and Openscreen | Match the official GitHub release and verify its SHA-256. |
| Discord | Use the official stable amd64 Debian package over HTTPS. The CDN provides an MD5 transfer checksum, without an independent publisher signature. The installer can stop Discord and clear its caches. Keep Discord closed until installation finishes. |
| Vicinae | Verify the AppImage SHA-256 and extract with `unsquashfs` from `squashfs-tools`. Replace the recognized bundle in `/usr/local/lib/vicinae` while keeping the launchers, including an existing `vicinae-node`. |
| Ollama | Verify the Linux release and any matching GPU add-ons with SHA-256. Requires `zstd`, `ss` and the standard systemd service. Downloads can total several GB. Skip active clients, loaded models and uncertain service states. Keep an inactive service stopped. Briefly stop an idle running service during replacement, then verify the server version. Model data remains outside the replaced files. |

Vicinae can stay active after its window closes. The updater prepares the new bundle, briefly stops its standard user service, then starts and pings it after verifying the new version. An inactive service stays stopped. Set `MAINTAIN_RESTART_VICINAE=0` to opt out for Vicinae alone.

For Ollama, a predownloaded release archive with its official filename under `$XDG_CACHE_HOME/update-all/ollama/` (normally `~/.cache/update-all/ollama/`) can be consumed once on the same filesystem as the home directory. The updater checks the latest official SHA-256 and downloads again on mismatch. It removes staged archives after extraction and the previous runtime after successful installation. Models and configuration stay in place.

For Debian packages, the updater checks ownership, hold status, package name, architecture and version, then simulates the APT transaction. It skips plans affecting other packages. Failed package transactions are reported without automatic retries or rollback.

For Vicinae and Ollama, GNU `mv --exchange --no-copy` and a filesystem supporting atomic exchanges are required. The updater stages each verified release before replacing the installed files. If verification fails, it attempts to restore the previous files and service state. If restoration fails, the error identifies the retained backup directory. Unsupported layouts and missing verification data are reported for review. Only recognized installations are eligible.

### Package managers and firmware

On Debian, `apt upgrade` covers the installed `apt`, `snapd` and `flatpak` packages when an eligible version is available from configured sources. `snap refresh` also updates the separate `snapd` snap where installed. Flatpak updates applications and runtimes. The health check compares the installed CLI versions before and after updates.

Every default, `--update` and `--full` run cleans up after each successful package manager update, including a successful deferred retry. These steps run independently of the weekly schedule.

When Snap or Flatpak explicitly reports a running desktop application blocking an update, the updater can ask the verified main process to exit, retry the transaction once and reopen the application as your user. It also attempts to reopen applications it closed if the retry fails or is cancelled. It never restores a window that was already closed, and reopening cannot guarantee recovery of unsaved work. Set `MAINTAIN_CLOSE_APPS=0` to disable this behavior.

This requires a graphical session, systemd user manager and native package manager. Supported Snap installations include Telegram Desktop, Android Studio, Rider, XMind and Zoom with matching process and desktop scope. For Flatpak, a single active instance must match its installation, branch, sandbox, desktop entry and main executable. Successful live updates, silent deferrals, generic locks, unrecognized layouts and ambiguous sessions do not trigger a shutdown. The updater never force-kills a desktop app or stops a VPN or remote-access service for this retry.

| Manager | Automatic cleanup |
| --- | --- |
| APT | `apt-get autoclean` clears downloaded package files no longer available from configured sources. The separate weekly kernel checks are described below. |
| Flatpak | `uninstall --unused` asks Flatpak to remove unused references from existing default user and system installations. System cleanup requires sudo. Keeps application data and respects runtime pins. |
| Snap | For a single newer active revision, remove older disabled revisions individually with `snap remove --revision`. This **discards each old revision's data and rollback option**. The updater checks the mount with `fuser`, then checks the revision list again. It skips busy or unverified mounts, local builds, held snaps, broken states and apparent rollbacks. |

When `fwupdmgr` is installed, every run checks local firmware metadata, including `--clean`, `--optimize` and `--check`. History and dry runs skip the query. The summary reports available updates for manual review with `fwupdmgr get-updates`. The check never refreshes metadata or installs firmware.

After each successful APT upgrade, `apt-get --simulate autoremove` counts unused dependencies and `apt list '?obsolete'` lists installed packages without a current source. The review never removes packages. See the APT review step in `maintain --history` for counts and up to 20 package names. Older monthly timestamps are ignored.

## Storage review

Use `maintain --full --dry-run` to preview automatic removals, or `maintain --clean --dry-run` for the optional selection list. Neither preview uses sudo, deletes files or writes history. Default maintenance runs when you launch the command at least 7 days after the previous successful run. Cleanup also runs if free space falls below 10%. The installer does not create a background timer.

The weekly review separates three groups.

* **Automatic.** In the default and `--full` modes, verified old kernels, obsolete Orca installers and unreachable objects in an inactive user Flatpak repository can be removed without a prompt. Regular cache maintenance also runs with `--clean`. HTTP cache cleanup requires recognized, single-link entries at least 7 days old in standard Chrome, Claude, Antigravity and Antigravity IDE cache directories. It skips linked paths, active apps and uncertain process checks. A custom cache or configuration root or a Mole whitelist disables these direct cache deletions.
* **Optional.** Only `--clean` offers interactive selection. Enter individual numbers separated by commas, check the selected names, then type `yes` to confirm permanent removal. Press Enter to skip. Invalid input, a non-interactive session and `-y` cannot authorize optional removal. Each operation rechecks its target before acting.
* **Report only.** Usage includes models, Codex runtimes, Aube tool versions, browser binaries and application data. Possible duplicate installations and leftover profiles are hints based on installed packages, known aliases and common executable paths. Custom installations can be missed. No profile, model or runtime is removed by this review.

Automatic kernel cleanup requires the newest kernel of the running flavour to be active. It preserves that kernel and its predecessor and verifies the retained images, initrds and module indexes. Older releases with held packages or mismatched headers are excluded. APT must simulate exactly the expected removal before dpkg can remove a kernel and its matching headers. Shared headers are preserved. Orca installers must be older than the installed version, idle and no longer pending.

With `--clean`, these items go through manual selection instead. Disabled Snap revisions with an active counterpart can also appear. Removing a revision discards its revision data and rollback option.

For the default user Flatpak repository, a Linux build with cgo and a compatible `libostree-1.so.1` can measure objects unreachable from current references. A user repository without deployed applications, runtimes or static deltas can offer native pruning. This also expires stale repository temporary data. The command locks the repository and checks the preview again before pruning. Unverified repository usage is excluded from savings. The system repository is never pruned by this action.

The storage estimate covers automatic and selected actions. The overall free-space change includes other maintenance, shared data and concurrent disk activity. The counters can differ. The review saves measurements in `storage.json` next to the command history. Growth of at least 512 MiB and 50%, or at least 2 GiB, triggers a notice compared with the last scan. Use `maintain --history` for the per-item log. A dry run leaves the comparison point unchanged.

Each cleanup counts installed mise versions that are inactive in your home directory. Individual projects may still need them. The mise update compares global versions before and after the upgrade to report changes.

Only `maintain --clean` offers Mole cleanup. It requires a successful preview, an interactive terminal, an explicit `yes` and an unchanged whitelist. It can permanently empty Trash. The compatibility option `-y` never approves that action. Automatic runs can still update and optimize Mole without invoking `mo clean`.

State lives under `$XDG_STATE_HOME/update-all`, defaulting to `~/.local/state/update-all`. Both commands share one lock. The index retains 10 runs. Logs are private and redact common credentials, but review any output before sharing it. A normal update can use sudo, update registered AgentKit projects and refresh compatible Codex models. Use `--dry-run` first.
