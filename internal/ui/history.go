package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Resolve each path component relative to an already open directory. A
// retained run may have been pruned, replaced, or only partially written.
func openAt(dir *os.File, name string, directory bool) *os.File {
	if dir == nil {
		return nil
	}
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(int(dir.Fd()), name, flags, 0)
	if err != nil {
		return nil
	}
	return os.NewFile(uintptr(fd), name)
}

func readFile(dir *os.File, name string) string {
	f := openAt(dir, name, false)
	if f == nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(b), "�")
}

var logID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (r run) folder(state *os.File) *os.File {
	id, _ := r.fields["log_id"].(string)
	if !logID.MatchString(id) {
		return nil
	}
	root := openAt(state, "logs", true)
	if root == nil {
		return nil
	}
	defer root.Close()
	return openAt(root, id, true)
}

type fields = map[string]any

type run struct {
	fields fields
	groups []group
	count  int
}
type group struct {
	name    string
	entries []entry
}
type entry struct {
	number              int
	name, status, group string
	data                fields
}

func integer(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := strconv.Atoi(n.String())
	return value, err == nil
}

func field(obj fields, key, fallback string) string {
	if value, ok := obj[key]; ok {
		return printable(fmt.Sprint(value))
	}
	return fallback
}

func (r run) title() string {
	started := field(r.fields, "started", "Unknown date")
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, started, time.Local); err == nil {
			started = t.Local().Format("2006-01-02 15:04:05 MST")
			break
		}
	}
	if mode := field(r.fields, "mode", ""); mode != "" {
		started += " · " + mode
	}
	return fmt.Sprintf("%s · %d steps · %ss", started, r.count, field(r.fields, "elapsed_s", "?"))
}

func decodeRun(data json.RawMessage) (run, bool) {
	var result run
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&result.fields) != nil {
		return run{}, false
	}
	steps, ok := result.fields["steps"].(fields)
	if !ok {
		return run{}, false
	}
	// Legacy steps without numbers use their original JSON object order.
	var raw struct{ Steps json.RawMessage }
	if json.Unmarshal(data, &raw) != nil {
		return run{}, false
	}
	keys := json.NewDecoder(bytes.NewReader(raw.Steps))
	if _, err := keys.Token(); err != nil {
		return run{}, false
	}
	var entries []entry
	for keys.More() {
		token, err := keys.Token()
		name, valid := token.(string)
		var skip json.RawMessage
		if err != nil || !valid || keys.Decode(&skip) != nil {
			return run{}, false
		}
		item, valid := steps[name].(fields)
		if !valid {
			return run{}, false
		}
		number, _ := integer(item["number"])
		if number < 1 {
			number = len(entries) + 1
		}
		g, _ := item["group"].(string)
		if g == "" {
			g = legacyGroup(name)
		}
		entries = append(entries, entry{number, name, field(item, "status", "unknown"), printable(g), item})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].number == entries[j].number {
			return entries[i].name < entries[j].name
		}
		return entries[i].number < entries[j].number
	})
	indices := map[string]int{}
	for _, item := range entries {
		pos, ok := indices[item.group]
		if !ok {
			pos = len(result.groups)
			indices[item.group] = pos
			result.groups = append(result.groups, group{name: item.group})
		}
		g := &result.groups[pos]
		g.entries = append(g.entries, item)
	}
	result.count = len(entries)
	return result, true
}

func History(state string, index int) int {
	dir, _ := os.Open(state)
	if dir != nil {
		defer dir.Close()
	}
	return history(dir, index, os.Stdout, os.Stderr, term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("TERM") != "" && os.Getenv("TERM") != "dumb")
}

func history(state *os.File, index int, out, stderr io.Writer, interactive bool) int {
	data := readFile(state, "history.json")
	if data == "" {
		data = "[]"
	}
	var raw []json.RawMessage
	if json.Unmarshal([]byte(data), &raw) != nil || raw == nil {
		fmt.Fprintln(stderr, "Could not read maintenance history.")
		return 1
	}
	var runs []run
	for i := len(raw) - 1; i >= 0 && len(runs) < 10; i-- {
		if r, ok := decodeRun(raw[i]); ok {
			runs = append(runs, r)
		}
	}
	if index < 0 || index > len(runs) {
		fmt.Fprintf(stderr, "Run unavailable. %d saved runs.\n", len(runs))
		return 2
	}
	if len(runs) == 0 {
		fmt.Fprintln(out, "No maintenance history yet.")
		return 0
	}
	current := max(0, index-1)
	if interactive {
		if code := browse(state, runs, current, out); code >= 0 {
			return code
		}
	}
	if index == 0 {
		for i, r := range runs {
			fmt.Fprintf(out, "%2d  %s\n", i+1, r.title())
		}
		fmt.Fprintln(out)
	}
	r := runs[current]
	folder := r.folder(state)
	fmt.Fprintf(out, "Run %d · %s\n", current+1, r.title())
	if folder != nil {
		defer folder.Close()
		fmt.Fprintln(out, "Step output")
	} else {
		fmt.Fprintln(out, "History only · no console output saved")
	}
	r.rows(folder, nil, func(line historyRow) { fmt.Fprintln(out, line.text) })
	return 0
}
