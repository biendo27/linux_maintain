package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSanitize(t *testing.T) {
	for _, key := range []string{"NPM_TOKEN=", "password: ", "passwd\t= ", "client.secret': ", "api_key\": ", "api-key=", "accessKey:", "ACCESS_KEY=", "Authorization: ", "cookie=", "_auth=", "credential=", "signature:", "proxy-auth=", "--token ", "--password ", "--api-key\t", "--secret ", "bEaReR ", "BASIC ", "Baſıc\t"} {
		if got := sanitize(key + "hidden text\nOK"); got != key+"[redacted]\nOK" {
			t.Errorf("redaction %q: %q", key, got)
		}
	}
	if got := sanitize("Get:1 pkg\r\nBe\033[32marer hidden\rpas\x00swd=hidden\nnpm_1234567890 eyJabc.abc.abc\nhttps://user:pass@example.org/path?a=b /Users/person/log"); got != "Get:1 pkg\nBearer [redacted]\npasswd=[redacted]\n[redacted] [redacted]\nhttps://[redacted]@example.org/path?[redacted] ~/log" {
		t.Error(got)
	}
}

func TestPrivateSplitLogs(t *testing.T) {
	dir := t.TempDir()
	l, err := NewLogs(dir)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "logs", l.ID)
	input := "\033[32mViệt Nam\033[0m\r\nAuthorization: Bearer hidden\nhttps://user:hidden@host/path?q=hidden\rNPM_TOKEN=hidden\n\033]8;;https://hidden\aLink\033]8;;\a\npassword: hidden value\n/home/hidden/file"
	var wg sync.WaitGroup
	for n := 1; n <= 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, b := range []byte(input) {
				l.Write(n, []byte{b})
			}
			if n == 1 {
				l.Result(n, "fail api_key=hidden")
			}
		}()
	}
	wg.Wait()
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(folder)
	if len(files) != 9 {
		t.Fatal(len(files))
	}
	info, _ := os.Stat(folder)
	if info.Mode().Perm() != 0700 {
		t.Error(info.Mode())
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(folder, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		info, _ := f.Info()
		text := string(data)
		if info.Mode().Perm() != 0600 || strings.Contains(text, "hidden") || strings.Contains(text, "\033") {
			t.Error(f.Name(), text)
		}
		if strings.HasSuffix(f.Name(), ".log") && (!strings.HasPrefix(text, "Việt Nam\nAuthorization") || !strings.HasSuffix(text, "~/file")) {
			t.Error(text)
		}
	}
}

func TestSymlinkAndRetention(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "safe")
	os.WriteFile(outside, []byte("safe"), 0600)
	for i := 0; i < 13; i++ {
		l, err := NewLogs(dir)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := os.Symlink(outside, filepath.Join(dir, "logs", l.ID, "1.log")); err != nil {
				t.Fatal(err)
			}
		}
		l.Write(1, []byte("new\n"))
		l.Result(1, "ok")
		if err = l.Close(); (err != nil) != (i == 0) {
			t.Fatal(err)
		}
		if err := Append(dir, map[string]any{"log_id": l.ID, "number": i}); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := os.ReadDir(filepath.Join(dir, "logs"))
	if len(files) != 11 {
		t.Fatal(len(files))
	}
	data, _ := os.ReadFile(outside)
	if string(data) != "safe" {
		t.Fatal("outside changed")
	}
	var history []map[string]any
	raw, _ := os.ReadFile(filepath.Join(dir, "history.json"))
	if json.Unmarshal(raw, &history) != nil || len(history) != 10 || history[0]["number"] != float64(3) {
		t.Fatal(string(raw))
	}
}

func TestLockAndCorruptHistory(t *testing.T) {
	dir := t.TempDir()
	f, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if g, err := Lock(dir); err == nil {
		g.Close()
		t.Error("duplicate lock")
	}
	p := filepath.Join(dir, "history.json")
	os.WriteFile(p, []byte("{"), 0600)
	if err := Append(dir, map[string]any{}); err == nil {
		t.Fatal("corrupt history replaced")
	}
	data, _ := os.ReadFile(p)
	if string(data) != "{" {
		t.Fatal("history lost")
	}
}
