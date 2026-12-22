package state

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var (
	logID    = regexp.MustCompile(`^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`)
	logName  = regexp.MustCompile(`^[0-9]+\.(log|result)$`)
	escapes  = regexp.MustCompile("\x1b(?:\\][^\x07\x1b]*(?:\x07|\x1b\\\\|$)|\\[[0-?]*[ -/]*[@-~]|[@-_])")
	controls = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f-\x9f]`)
	homes    = regexp.MustCompile(`/(home|Users)/[^/\s]+`)
	authURL  = regexp.MustCompile(`://[^\s/]+@`)
	query    = regexp.MustCompile(`\?[^?\s]*=[^\s]*`)
	secret   = regexp.MustCompile(`(?i)([\w.-]*(?:token|password|passwd|secret|api[_-]?key|access[_-]?key|authorization|cookie|_auth|credential|signature|proxy[_-]?auth)["']?[ \t]*[:=][ \t]*|--(?:token|password|api-key|secret)[ \t]+|\b(?:bearer|bas[iıİ]c)[ \t]+)[^\n]*`)
	token    = regexp.MustCompile(`(?:npm_|gh[pousr]_|github_pat_|sk-|glpat-|xox[baprs]-)[\w-]{10,}|eyJ[\w-]+\.[\w-]+\.[\w-]+`)
)

func sanitize(s string) string {
	s = escapes.ReplaceAllString(strings.ToValidUTF8(s, "�"), "")
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	s = controls.ReplaceAllString(s, "")
	if home := os.Getenv("HOME"); len(home) > 1 {
		s = strings.ReplaceAll(s, home, "~")
	}
	s = homes.ReplaceAllString(s, "~")
	s = authURL.ReplaceAllString(s, "://[redacted]@")
	s = query.ReplaceAllString(s, "?[redacted]")
	s = secret.ReplaceAllString(s, "$1[redacted]")
	return token.ReplaceAllString(s, "[redacted]")
}

// Keep directory descriptors open across operations so replacing a directory
// with a symlink cannot redirect an append or a retention cleanup.
func directory(parent int, path string) (*os.File, error) {
	fd, err := unix.Openat(parent, path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || int(st.Uid) != os.Getuid() {
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		return nil, errors.New("unexpected log owner")
	}
	return os.NewFile(uintptr(fd), path), nil
}

type Logs struct {
	ID      string
	mu      sync.Mutex
	dir     *os.File
	pending map[int][]byte
	err     error
}

func NewLogs(state string) (*Logs, error) {
	path := filepath.Join(state, "logs")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	root, err := directory(unix.AT_FDCWD, path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = root.Chmod(0700); err != nil {
		return nil, err
	}
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	id := hex.EncodeToString(b[:])
	if err = unix.Mkdirat(int(root.Fd()), id, 0700); err != nil {
		return nil, err
	}
	folder, err := directory(int(root.Fd()), id)
	if err != nil {
		return nil, err
	}
	return &Logs{ID: id, dir: folder, pending: make(map[int][]byte)}, nil
}

func (l *Logs) save(number int, suffix string, data []byte) error {
	name := fmt.Sprintf("%d.%s", number, suffix)
	fd, err := unix.Openat(int(l.dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_APPEND|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() {
		return errors.New("unexpected log file")
	}
	if suffix == "result" {
		if err = f.Truncate(0); err != nil {
			return err
		}
	}
	_, err = f.WriteString(sanitize(string(data)))
	return err
}

// Buffer incomplete lines so secrets, UTF-8 and CRLF split over reads survive
// as a single unit for normalization and redaction.
func (l *Logs) Write(n int, data []byte) {
	if l == nil || len(data) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return
	}
	buf := append(l.pending[n], data...)
	start := len(buf) - len(data)
	end := bytes.LastIndexAny(buf[max(0, start-1):], "\n\r")
	if end >= 0 {
		end += max(0, start-1)
		if end == len(buf)-1 && buf[end] == '\r' {
			end = bytes.LastIndexAny(buf[:end], "\r\n")
		}
		if end >= 0 {
			l.err = l.save(n, "log", buf[:end+1])
			buf = buf[end+1:]
		}
	}
	l.pending[n] = buf
}

func (l *Logs) Result(n int, detail string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return
	}
	l.err = l.save(n, "log", l.pending[n])
	delete(l.pending, n)
	if l.err == nil {
		l.err = l.save(n, "result", []byte(strings.TrimRight(detail, "\r\n")+"\n"))
	}
}
func (l *Logs) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for n, buf := range l.pending {
		if l.err == nil {
			l.err = l.save(n, "log", buf)
		}
	}
	return errors.Join(l.err, l.dir.Close())
}
func prune(dir, id string) error {
	root, err := directory(unix.AT_FDCWD, filepath.Join(dir, "logs"))
	if err != nil {
		return err
	}
	defer root.Close()
	sub, err := directory(int(root.Fd()), id)
	if err != nil {
		return err
	}
	defer sub.Close()
	names, err := sub.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		var st unix.Stat_t
		if !logName.MatchString(name) || unix.Fstatat(int(sub.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			return nil
		}
	}
	for _, name := range names {
		if err = unix.Unlinkat(int(sub.Fd()), name, 0); err != nil {
			return err
		}
	}
	return unix.Unlinkat(int(root.Fd()), id, unix.AT_REMOVEDIR)
}
