package main

import (
	"fmt"
	"strconv"
	"strings"
)

const help = `Usage: maintain [--full | --update | --clean | --optimize | --check | --history [N]]
                [--dry-run] [-v] [-y]

Update software, maintain caches when due, and check system health.

  --full          Run updates and automatic maintenance regardless of schedule
  --update        Update software including Mole, then verify the results
  --clean         Review optional removals and Mole cleanup interactively
  --optimize      Run Mole optimization now
  --check         Check local tools, services, shell, firmware and reboot status
  --history [N]   Browse the last 10 runs, starting at run N (1 = latest)
  --dry-run       Preview the plan without making changes
  -v, --verbose   Show live output from the start
  -y, --yes       Accepted for update-all compatibility
  -h, --help      Show this help

Use --clean --dry-run to inspect storage without deleting files.
Updates remove obsolete APT downloads, unused Flatpak runtimes and eligible
old Snap revisions including their revision data after a successful refresh.
Save your work first. To skip automatic app closing, set MAINTAIN_CLOSE_APPS=0.
Every run checks local firmware metadata if fwupdmgr is installed.
History and dry runs skip this check. Firmware installation is always manual.
Press v to switch views, PgUp/PgDn to browse the live log and End to follow it.
Only --clean asks about optional removals or emptying Trash through Mole.`

type options struct {
	mode                    string
	verbose, dry, yes, help bool
	index                   int
}

func parse(args []string) (options, error) {
	o := options{mode: "auto"}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			o.help = true
			return o, nil
		case arg == "-v" || arg == "--verbose":
			o.verbose = true
		case arg == "-y" || arg == "--yes":
			o.yes = true
		case arg == "--dry-run":
			o.dry = true
		case arg == "--full" || arg == "--update" || arg == "--clean" || arg == "--optimize" || arg == "--check" || arg == "--history" || strings.HasPrefix(arg, "--history="):
			mode, value, has := strings.Cut(arg[2:], "=")
			if o.mode != "auto" && o.mode != mode {
				return o, fmt.Errorf("cannot combine --%s with --%s", o.mode, mode)
			}
			o.mode = mode
			if mode == "history" {
				o.index = 0
				if !has && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					value = args[i]
					has = true
				}
				if has {
					n, err := strconv.Atoi(value)
					if err != nil || n < 1 {
						return o, fmt.Errorf("invalid history index %q", value)
					}
					o.index = n
				}
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1 && strings.Trim(arg[1:], "vy") == "":
			o.verbose = o.verbose || strings.Contains(arg, "v")
			o.yes = o.yes || strings.Contains(arg, "y")
		default:
			return o, fmt.Errorf("unrecognized argument %q", arg)
		}
	}
	if o.mode == "history" && (o.dry || o.yes || o.verbose) {
		return o, fmt.Errorf("--history is read-only and cannot be combined with run options")
	}
	return o, nil
}
