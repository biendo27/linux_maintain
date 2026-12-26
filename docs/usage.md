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

Run `maintain --check` to verify the active launchers and desktop entries. The check looks in the `applications` directory under `XDG_DATA_HOME` (default `~/.local/share`), then each directory in `XDG_DATA_DIRS` (default `/usr/local/share:/usr/share`). A broken personal entry takes precedence over a working system entry. Close the selected application before updating it. The installer checks the staged files, including executable permissions, before replacing an existing bundle.

## Upgrade an existing Zsh setup

For a checkout inside `~/.config/zsh`, build with `make build`. The two autoload functions prefer that checkout's `bin/maintain`, then `~/.local/bin/maintain`. When installing from a separate checkout, save the existing functions outside the autoload directory and copy the two files in `functions/update/` to your corresponding Zsh function directory. Open a fresh shell. Leave the original Python scripts in place until you have verified the switch.

To roll back, restore the saved Zsh functions together with the matching Python source and open a fresh shell. Remove the installed commands only if they are the ones you installed. The JSON history, schedule, lock and per-step logs use the existing paths. No data conversion is needed.

## Commands

| Command | Effect |
| --- | --- |
| `maintain` | Update installed tools, perform due tasks and check health. |
| `maintain --full` | Ignore the schedule and run all stages. |
| `maintain --update` | Run updates and health checks. |
| `maintain --clean` | Preview optional Mole cleanup and run weekly maintenance now. |
| `maintain --optimize` | Run Mole optimization now. |
| `maintain --check` | Check tools, services, shell, firmware and reboot status. Record the result. |
| `maintain --history [N]` | Read retained runs. Number 1 is the latest. |
| `maintain --dry-run` | Show the plan without authentication, updates or state writes. |

The same options work with `update-all`. Add `-v` or `--verbose` to start in the live log. During a run, press `v` to switch views. Scroll with ↑, ↓, PgUp or PgDn. The page keeps its colors and stays in place while new output arrives. Home jumps to the start and End resumes live output.

APT chooses its own colors in the live log and scrollback. Plain lines stay plain. Set `NO_COLOR` to disable color. APT runs with terminal output and disconnected input. The live log handles progress in place and disables APT's pinned footer. Scrollback and `--history` show the final database count and collapse consecutive identical fetch lines. Repeated warnings and errors stay visible. Saved logs contain plain text, and the history viewer leaves their contents unchanged.

Ctrl+C cancels a run. Exit codes are 0 for success including notices, 1 for failure, 2 for invalid arguments or an unavailable history index, and 130 for cancellation.

Every run of `maintain` or `update-all` in the default, `--update` or `--full` mode checks installed copies of Orca IDE, Openscreen, Ollama, Vicinae and Discord for new releases. Previous check dates do not delay these checks. Orca IDE and Openscreen can update automatically when closed, with sudo and a verified package. Ollama, Vicinae and Discord report available updates for manual installation.

When `fwupdmgr` is installed, every run checks local firmware metadata, including `--clean`, `--optimize` and `--check`. History and dry runs skip the query. The summary reports available updates for manual review with `fwupdmgr get-updates`. The check never refreshes metadata or installs firmware.

After each successful APT upgrade, `apt-get --simulate autoremove` counts unused dependencies and `apt list '?obsolete'` lists installed packages without a current source. The review never removes packages. See the APT review step in `maintain --history` for counts and up to 20 package names. Older monthly timestamps are ignored.

In the default mode, cleanup and optimization are due every 7 days. Cleanup also runs if free space falls below 10%. Each cleanup counts installed mise versions that are inactive in your home directory. Individual projects may still need them. The mise update compares global versions before and after the upgrade to report changes.

Mole cleanup requires a successful preview, an interactive terminal, an explicit `yes` and an unchanged whitelist. It can permanently empty Trash. The compatibility option `-y` never approves that action. Declining Mole still permits other scheduled maintenance.

State lives under `$XDG_STATE_HOME/update-all`, defaulting to `~/.local/state/update-all`. Both commands share one lock. The index retains 10 runs. Logs are private and redact common credentials, but review any output before sharing it. A normal update can use sudo, update registered AgentKit projects and refresh compatible Codex models. Use `--dry-run` first.
