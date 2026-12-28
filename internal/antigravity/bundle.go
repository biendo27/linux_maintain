// Package antigravity maintains the Hub, IDE and their shared CLI.
package antigravity

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/biendo27/linux_maintain/internal/appsession"
	"golang.org/x/sys/unix"
)

func isDir(path string) bool { st, err := os.Stat(path); return err == nil && st.IsDir() }

// ASAR contains two nested Pickle headers followed by a JSON index and file data.
// Read just the selected entry. Electron represents offsets as decimal strings.
func asar(path, name string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var header [4]uint32
	if err = binary.Read(file, binary.LittleEndian, &header); err != nil {
		return nil, err
	}
	start := 8 + int64(header[1])
	if header[3] > 16_000_000 || start < 16+int64(header[3]) {
		return nil, errors.New("invalid ASAR header")
	}
	var index struct {
		Files map[string]struct{ Offset, Size json.Number }
	}
	raw := make([]byte, header[3])
	if _, err = io.ReadFull(file, raw); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &index); err != nil {
		return nil, err
	}
	entry := index.Files[name]
	off, e1 := entry.Offset.Int64()
	size, e2 := entry.Size.Int64()
	st, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if e1 != nil || e2 != nil || off < 0 || size <= 0 || size > limit || off > st.Size()-size-start {
		return nil, fmt.Errorf("invalid Hub entry %s", name)
	}
	data := make([]byte, size)
	_, err = file.ReadAt(data, start+off)
	return data, err
}

func version(dir, kind string) (string, error) {
	var data []byte
	var err error
	key := "version"
	if kind == "Hub" {
		data, err = asar(filepath.Join(dir, "resources/app.asar"), "package.json", 1_000_000)
	} else {
		key = "ideVersion"
		data, err = os.ReadFile(filepath.Join(dir, "resources/app/product.json"))
	}
	if err != nil {
		return "", err
	}
	var info map[string]json.RawMessage
	var value string
	if json.Unmarshal(data, &info) != nil || json.Unmarshal(info[key], &value) != nil || value == "" {
		return "", fmt.Errorf("missing %s version", kind)
	}
	return value, nil
}

func required(dir, name string, executable bool) error {
	path := filepath.Join(dir, name)
	if name == "antigravity" {
		if link, _ := os.Readlink(path); link == "antigravity-app" {
			path = filepath.Join(dir, link)
		}
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	st, err := os.Stat(real)
	if err != nil || real != path || !st.Mode().IsRegular() || st.Size() == 0 {
		return fmt.Errorf("invalid bundle file %s", name)
	}
	if executable {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		var header [4]byte
		n, _ := io.ReadFull(f, header[:])
		if unix.Access(path, unix.X_OK) != nil || (string(header[:]) != "\x7fELF" && !strings.HasPrefix(string(header[:n]), "#!")) {
			return fmt.Errorf("%s is not executable", name)
		}
	}
	return nil
}

func validate(dir, kind string) error {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("missing or redirected %s bundle", kind)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	executables := []string{"antigravity", "resources/bin/language_server"}
	files := []string{"resources/app.asar"}
	const extension = "resources/app/extensions/agy/vscode/extension.js"
	if kind == "IDE" {
		executables = []string{"antigravity-ide", "bin/antigravity-ide"}
		files = []string{"resources/app/out/cli.js", "resources/app/product.json", extension}
	}
	for _, name := range executables {
		if err := required(dir, name, true); err != nil {
			return err
		}
	}
	for _, name := range files {
		if err := required(dir, name, false); err != nil {
			return err
		}
	}
	if _, err := version(dir, kind); err != nil {
		return err
	}
	if kind == "IDE" {
		data, err := os.ReadFile(filepath.Join(dir, extension))
		if err != nil {
			return err
		}
		if !regexp.MustCompile("[\"'`]--app_data_dir=antigravity[\"'`]").Match(data) {
			return errors.New("cannot confirm IDE shared data directory")
		}
	}
	return nil
}

func publish(stage, dest string) error {
	return checkAndPublish(context.Background(), stage, dest, false, "")
}

// Only managed updates can close a session. Require an existing recognized
// installation and exactly the newer version selected by Desktop.
func closeForUpdate(ctx context.Context, stage, dest, kind, expected string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	parent := filepath.Dir(dest)
	if parent != systemOpt && parent != filepath.Join(home, ".local/opt") {
		return errors.New("unrecognized Antigravity installation directory")
	}
	if err := validate(dest, kind); err != nil {
		return err
	}
	actual, err := version(stage, kind)
	if err != nil || actual != expected {
		return errors.New("unexpected staged Antigravity version")
	}
	old, err := version(dest, kind)
	if err != nil {
		return err
	}
	before, e1 := parseRelease(old)
	after, e2 := parseRelease(actual)
	if e1 != nil || e2 != nil || slices.Compare(before[:], after[:]) >= 0 {
		return errors.New("expected a newer stable Antigravity version")
	}
	target := appsession.Target{Name: filepath.Base(dest), Root: dest, Proc: "/proc"}
	session, err := target.Prepare()
	if err != nil {
		return err
	}
	defer session.Release()
	if !session.PredatesInstaller(os.Getppid()) {
		return appsession.ErrChanged
	}
	return session.Shutdown(ctx)
}

func checkAndPublish(ctx context.Context, stage, dest string, checkOnly bool, expected string) error {
	kind := map[string]string{"antigravity": "Hub", "antigravity-ide": "IDE"}[filepath.Base(dest)]
	if kind == "" || filepath.Dir(stage) != filepath.Dir(dest) || !strings.HasPrefix(stage, dest+".new.") || filepath.Clean(stage) != stage || filepath.Clean(dest) != dest {
		return errors.New("expected sibling staging directory")
	}
	if err := validate(stage, kind); err != nil {
		return err
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if st, err := os.Lstat(dest); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("unexpected install target %s", dest)
		}
		flags = unix.RENAME_EXCHANGE
	} else if !os.IsNotExist(err) {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return err
	}
	target, err := filepath.Abs(filepath.Join(parent, filepath.Base(dest)))
	if err != nil {
		return err
	}
	if expected != "" {
		if dest != target {
			return errors.New("redirected Antigravity installation")
		}
		if err := closeForUpdate(ctx, stage, dest, kind, expected); err != nil {
			return err
		}
	}
	processes, err := filepath.Glob("/proc/[0-9]*/exe")
	if err != nil {
		return err
	}
	for _, exe := range processes {
		if path, _ := os.Readlink(exe); strings.HasPrefix(path, target+"/") {
			return fmt.Errorf("close Antigravity %s before updating", kind)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// For system installs the shell performs the privileged move separately.
	if checkOnly {
		return nil
	}
	// Exchange in one syscall. The shell removes the old bundle at stage.
	return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dest, flags)
}

func Helper(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "update-cli" {
		if err := updateCLI(ctx); err != nil {
			return fmt.Errorf("Antigravity CLI update stopped · %w", err)
		}
		return nil
	}
	if len(args) == 3 && args[0] == "icon" {
		data, err := asar(args[1], "icon.png", 64<<20)
		if err != nil {
			return err
		}
		return os.WriteFile(args[2], data, 0644)
	}
	if (len(args) == 3 || len(args) == 4) && (args[0] == "validate" || args[0] == "publish") {
		var expected string
		if len(args) == 4 {
			expected = args[3]
			if expected == "" {
				return errors.New("missing Antigravity update version")
			}
		}
		if err := checkAndPublish(ctx, args[1], args[2], args[0] == "validate", expected); err != nil {
			return fmt.Errorf("Antigravity install refused: %w", err)
		}
		return nil
	}
	return errors.New("expected update-cli, validate STAGING DEST, publish STAGING DEST or icon ASAR OUTPUT")
}
