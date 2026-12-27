// Package state maintains the on-disk contract shared with update-all.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

func Directory(home string) string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home, ".local/state")
	}
	return filepath.Join(base, "update-all")
}

// Keep the last measurements separately so frequent updates do not age the
// weekly comparison out of the ten-entry history.
func Storage(dir string) (map[string]int64, error) {
	var values map[string]int64
	err := read(filepath.Join(dir, "storage.json"), &values)
	if err != nil {
		return nil, err
	}
	for _, n := range values {
		if n < 0 {
			return nil, errors.New("invalid storage size")
		}
	}
	return values, nil
}
func SaveStorage(dir string, values map[string]int64) error {
	return write(filepath.Join(dir, "storage.json"), values)
}

func Lock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "run.lock"), os.O_WRONLY|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("another maintain or update-all run is already active")
		}
		return nil, err
	}
	return f, nil
}

// Missing state is normal for the first run. Corrupt history must never be
// silently overwritten with just the latest entry.
func read(path string, dest any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dest)
}

func write(path string, value any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".maintain-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	err = enc.Encode(value)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func Schedule(dir string) (map[string]any, error) {
	var data map[string]any
	err := read(filepath.Join(dir, "schedule.json"), &data)
	if data == nil {
		data = make(map[string]any)
	}
	return data, err
}
func SaveSchedule(dir string, dates map[string]any) error {
	return write(filepath.Join(dir, "schedule.json"), dates)
}

func Append(dir string, summary map[string]any) error {
	path := filepath.Join(dir, "history.json")
	var history []json.RawMessage
	if err := read(path, &history); err != nil {
		return err
	}
	next, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	start := max(0, len(history)-9)
	if err := write(path, append(history[start:], next)); err != nil {
		return err
	}
	retained := map[string]bool{}
	for i := len(history) - 1; i >= 0; i-- {
		var record struct {
			ID string `json:"log_id"`
		}
		if json.Unmarshal(history[i], &record) != nil || !logID.MatchString(record.ID) {
			continue
		}
		if i >= start {
			retained[record.ID] = true
			continue
		}
		if !retained[record.ID] {
			if err := prune(dir, record.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "Could not expire old step logs:", err)
			}
		}
	}
	return nil
}
