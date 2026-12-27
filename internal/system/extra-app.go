package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var repos = map[string]string{
	"antigravity-tools": "lbjlaq/Antigravity-Manager",
	"orca-ide":          "stablyai/orca",
	"openscreen":        "getopenscreen/openscreen",
	"ollama":            "ollama/ollama",
	"vicinae":           "vicinaehq/vicinae",
}
var roots = map[string]string{
	"antigravity-tools": "/usr/bin",
	"orca-ide":          "/opt/Orca",
	"openscreen":        "/opt/Openscreen",
	"discord":           "/usr/share/discord",
	"ollama":            "/usr/local/lib/ollama",
	"vicinae":           "/usr/local/lib/vicinae",
}

const releaseNumber = `[0-9]+\.[0-9]+\.[0-9]+`

var stable = regexp.MustCompile("^" + releaseNumber + "$")
var localNumber = regexp.MustCompile(`(?i)\bversion (?:is )?v?(` + releaseNumber + `)(?:\s|$)`)
var discordURL = regexp.MustCompile(`^https://stable\.dl2\.discordapp\.net/distro/app/stable/linux/x64/(` + releaseNumber + `)/Discord\.deb$`)
var curl = []string{"curl", "-q", "-fsSL", "--proto", "=https", "--proto-redir", "=https", "--connect-timeout", "10"}

type app struct {
	ctx                         context.Context
	name, work, bin, root, proc string
	out                         io.Writer
}

type installed struct{ version, arch string }
type asset struct {
	URL    string `json:"browser_download_url"`
	Digest string
}

type release struct {
	Tag               string `json:"tag_name"`
	Draft, Prerelease *bool
	Assets            []asset
}

func ExtraApp(ctx context.Context, args []string) error {
	var name string
	var check bool
	for _, arg := range args {
		switch {
		case arg == "--check-only":
			check = true
		case name == "" && (repos[arg] != "" || arg == "discord"):
			name = arg
		default:
			return fmt.Errorf("unexpected app argument %q", arg)
		}
	}
	if name == "" {
		return errors.New("missing app name")
	}
	// GPU bundles can be several GiB. Keep them off the /tmp RAM disk.
	var parent string
	if name == "ollama" && !check {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		parent = home
	}
	work, err := os.MkdirTemp(parent, ".update-extra-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	a := app{ctx, name, work, "/usr/bin", roots[name], "/proc", os.Stdout}
	if err := a.update(check); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (a app) command(args ...string) *exec.Cmd {
	tool := args[0]
	if !filepath.IsAbs(tool) {
		tool = filepath.Join(a.bin, tool)
	}
	cmd := exec.CommandContext(a.ctx, tool, args[1:]...)
	cmd.Env = append(os.Environ(), "PATH=/usr/bin:/bin", "LC_ALL=C")
	return cmd
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func toolError(tool string, err error) error {
	if code := exitCode(err); code >= 0 {
		if tool == "sudo" && code == 100 {
			tool = "apt-get"
		}
		return fmt.Errorf("%s failed (exit %d)", filepath.Base(tool), code)
	}
	return err
}

func (a app) output(args ...string) (string, error) {
	cmd := a.command(args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), toolError(args[0], err)
}

func (a app) fetch(url, path, limit, seconds string) error {
	_, err := a.output(append(curl, "--max-time", seconds, "--max-filesize", limit, "-o", path, url)...)
	return err
}

func (a app) installed() (installed, error) {
	out, err := a.command("dpkg-query", "-W", "-f", "${db:Status-Abbrev}|${Version}|${Architecture}", a.name).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && strings.Contains(string(exit.Stderr), "no packages found matching") {
			return installed{}, nil
		}
		return installed{}, toolError("dpkg-query", err)
	}
	parts := strings.Split(strings.TrimRight(string(out), "\r\n"), "|")
	if len(parts) != 3 {
		return installed{}, errors.New("invalid dpkg-query response")
	}
	switch parts[0] {
	case "hi ":
		fmt.Fprintln(a.out, "Skipped (package held)")
	case "ii ":
		return installed{parts[1], parts[2]}, nil
	}
	return installed{}, nil
}

func (a app) prefix() string   { return filepath.Dir(filepath.Dir(a.root)) }
func (a app) launcher() string { return filepath.Join(a.prefix(), "bin", a.name) }

func (a app) local() (installed, error) {
	if a.name != "ollama" && a.name != "vicinae" {
		return a.installed()
	}
	path := a.launcher()
	if !file(path) {
		return installed{}, nil
	}
	version, err := a.binaryVersion(path)
	return installed{version: version}, err
}

func (a app) binaryVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	a.ctx = ctx
	var data []byte
	var err error
	if a.name == "ollama" {
		cmd := a.command(path, "--version")
		cmd.Env = append(cmd.Env, "OLLAMA_HOST=127.0.0.1:1")
		data, err = cmd.CombinedOutput()
	} else {
		data, err = a.command(path, "version").Output()
	}
	if err != nil {
		return "", toolError(path, err)
	}
	hit := localNumber.FindSubmatch(data)
	if hit == nil {
		return "", errors.New("Cannot determine installed version")
	}
	return string(hit[1]), nil
}

func (a app) latest() (string, []asset, error) {
	if a.name == "discord" {
		url, err := a.output("curl", "-q", "-fsS", "--proto", "=https", "--connect-timeout", "10",
			"-I", "--max-time", "30", "-o", "/dev/null", "-w", "%{redirect_url}",
			"https://discord.com/api/downloads/distributions/app/installers/latest?arch=x64&channel=stable&platform=linux&format=deb")
		if err != nil {
			return "", nil, err
		}
		match := discordURL.FindStringSubmatch(url)
		if match == nil {
			return "", nil, errors.New("Unrecognized Discord release URL")
		}
		return match[1], nil, nil
	}
	path := filepath.Join(a.work, "latest.json")
	if err := a.fetch("https://api.github.com/repos/"+repos[a.name]+"/releases/latest", path, "4000000", "30"); err != nil {
		return "", nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var rel release
	if err := json.Unmarshal(raw, &rel); err != nil {
		return "", nil, err
	}
	latest := strings.TrimPrefix(rel.Tag, "v")
	if rel.Draft == nil || *rel.Draft || rel.Prerelease == nil || *rel.Prerelease || !stable.MatchString(latest) {
		return "", nil, errors.New("Unexpected upstream release")
	}
	return latest, rel.Assets, nil
}

func (a app) update(check bool) error {
	local, err := a.local()
	if err != nil {
		return err
	}
	if local.version == "" {
		fmt.Fprintln(a.out, "No eligible installation")
		return nil
	}
	if a.name != "ollama" && a.name != "vicinae" {
		binary := filepath.Join(a.root, a.name)
		resolved, _ := filepath.EvalSymlinks(binary)
		owner := ""
		if file(binary) && resolved == binary {
			owner, err = a.output("dpkg-query", "-S", binary)
			if err != nil {
				return err
			}
		}
		if owner != a.name+": "+binary {
			fmt.Fprintln(a.out, "Skipped (unrecognized installation)")
			return nil
		}
	}
	if a.name == "discord" && local.arch != "amd64" {
		fmt.Fprintln(a.out, "Skipped (unsupported Discord architecture)")
		return nil
	}
	latest, assets, err := a.latest()
	if err != nil {
		return err
	}
	err = a.command("dpkg", "--compare-versions", local.version, "ge", latest).Run()
	if err == nil {
		fmt.Fprintln(a.out, local.version+" is current or newer")
		return nil
	}
	if exitCode(err) != 1 {
		return errors.New("Invalid version comparison")
	}
	fmt.Fprintf(a.out, "Update available: %s → %s\n", local.version, latest)
	switch a.name {
	case "discord":
		return a.upgradeDiscord(local, latest, check)
	case "ollama", "vicinae":
		return a.upgradeBundle(local, latest, assets, check)
	default:
		if assets == nil {
			return errors.New("Missing release assets")
		}
		return a.upgrade(local, latest, assets, check)
	}
}
