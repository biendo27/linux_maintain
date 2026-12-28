package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlatpakBlockerRejectsAmbiguousFailures(t *testing.T) {
	const fail = "Error: Failed to update md.obsidian.Obsidian: "
	for _, s := range []string{
		"Application md.obsidian.Obsidian is running",
		fail + "Device or resource busy",
		fail + "Unable to remove old checkout: Device or resource busy",
		fail + "application com.dbxio.dbx is running",
		fail + "Repository is locked",
		"error: Failed to update runtime/org.freedesktop.Platform/x86_64/24.08: Application is running",
		fail + "Application is running\nerror: unrelated failure",
		fail + "Application is running\n" + fail + "Application is running",
		"Error: Failed to update --command=/bin/sh: Application is running",
	} {
		if _, ok := flatpakBlocker(nil, s); ok {
			t.Fatalf("unexpected match: %q", s)
		}
	}
}

func TestFlatpakBlockerIdentityAndRestore(t *testing.T) {
	for _, scenario := range []string{"user", "system", "bwrap", "same-name-other-mount", "custom-exe", "duplicate", "branch", "hidden", "unknown-scope", "missing", "query-failed", "wrong-pid", "duplicate-install"} {
		t.Run(scenario, func(t *testing.T) {
			r := newStage(t)
			proc, base := t.TempDir(), t.TempDir()
			scope, id, command, exe := "system", "md.obsidian.Obsidian", "obsidian.sh", "obsidian"
			if scenario == "user" {
				scope, id, command, exe = "user", "com.dbxio.dbx", "dbx", "extra/dbx"
				base = filepath.Join(r.Home(), ".local/share/flatpak")
			}
			dir := filepath.Join(base, "app", id, "x86_64/stable/active")
			desktop := "[Desktop Entry]\nType=Application\nExec=/usr/bin/flatpak run " + id + "\nX-Flatpak=" + id + "\n"
			if scenario == "hidden" {
				desktop += "Terminal=true\n"
			}
			executable(t, dir, "files/"+exe, "exit 1")
			write := func(path, s string) {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(s), 0600); err != nil {
					t.Fatal(err)
				}
			}
			link := func(src, dst string) {
				if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(src, dst); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(dir, "export/share/applications", id+".desktop"), desktop)
			write(filepath.Join(dir, "metadata"), "[Application]\nname="+id+"\ncommand="+command+"\n\n[Context]\n")
			main, files := filepath.Join(dir, "files", exe), filepath.Join(dir, "files")
			if scenario == "same-name-other-mount" {
				files = t.TempDir()
			}
			if scenario == "custom-exe" {
				main = "/usr/bin/true"
			}
			link(files, filepath.Join(proc, "120/root/app"))
			link(main, filepath.Join(proc, "120/exe"))
			ref := id + "\tx86_64\tstable\t"
			ps, list := ref+"120", ref+scope
			switch scenario {
			case "bwrap":
				if !file("/usr/bin/bwrap") {
					t.Skip("no bwrap")
				}
				ps = ref + "119"
				link("/usr/bin/bwrap", filepath.Join(proc, "119/exe"))
				write(filepath.Join(proc, "119/task/119/children"), "120 ")
			case "duplicate":
				ps += "\n" + ref + "121"
			case "duplicate-install":
				list += "\n" + ref + "user"
			case "branch":
				ps = strings.Replace(ps, "stable", "beta", 1)
			case "wrong-pid":
				ps = ref + "1"
			case "unknown-scope":
				list = ref + "other"
			case "missing":
				ps = ""
			}
			r.probe = func(args, env []string) (string, bool) {
				if args[0] != "/usr/bin/flatpak" || len(env) != 1 || env[0] != "LC_ALL=C" {
					t.Fatal(args, env)
				}
				switch strings.Join(args[1:], " ") {
				case "ps --columns=application:full,arch,branch,child-pid":
					return ps, scenario != "query-failed"
				case "list --app --columns=application:full,arch,branch,installation":
					return list, true
				}
				t.Fatal(args)
				return "", false
			}
			msg := "Error: Failed to update app/" + id + "/x86_64/stable: Application " + id + " is still running\nerror: There were one or more errors"
			app, ok := resolveFlatpak(r, msg, proc, base)
			if scenario != "system" && scenario != "user" && scenario != "bwrap" {
				if ok {
					t.Fatal("unverified instance", app)
				}
				return
			}
			if !ok || app.pid != 120 || app.name != id || strings.Join(app.launch, " ") != "/usr/bin/flatpak run --"+scope+" --arch=x86_64 --branch=stable "+id {
				t.Fatal(ok, app)
			}
			for _, value := range []string{"", ref + "500", "bad row"} {
				ps = value
				busy, err := app.running()
				if busy != (value == ref+"500") || (err != nil) != (value == "bad row") {
					t.Fatal(value, busy, err)
				}
			}
		})
	}
}
