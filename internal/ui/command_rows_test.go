package ui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const dpkgFrames = "(Reading database ... \r(Reading database ... 5%\r(Reading database ... 100%\r(Reading database ... 123 files and directories currently installed.)\r\n"

func TestPackageRows(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, c := range []struct{ name, data, want string }{
		{"APT upgrade", dpkgFrames + "Unpacking gói (2) ...\r\nSetting up gói (2) ...", "│  (Reading database ... 123 files and directories currently installed.)\n│  Unpacking gói (2) ...\n│  Setting up gói (2) ...\n"},
		{"APT update", "Get:1 source\nGet:1 source\nGet:2 other\nW: again\nW: again\nGet:1 source\n", "│  Get:1 source\n│  Get:2 other\n│  W: again\n│  W: again\n│  Get:1 source\n"},
		{"APT update", "\nGet:1 source\n10% [Working]\rGet:1 source\nErr:2 source\nErr:2 source\n", "│  Get:1 source\n│  Err:2 source\n│  Err:2 source\n"},
		{"APT update", "\rGet:1 source  \n\r65% [1 demo 1 MB/2 MB 50%]  1.5 MB/s 1s\r   \rGet:1 source\nFetched 2 MB\n", "│  Get:1 source  \n│  Fetched 2 MB\n"},
		{"APT upgrade", "\x1b[36mUnpacking demo\x1b[0m\r\n", "│  Unpacking demo\n"},
		{"Command", "10%\r\n20%\r\n", "│  10%\n│  20%\n"},
		{"Command", "   10%\r  25%\rDone\n", "│  Done\n"},
		{"App · demo", "  (Reading database ... 5%\r  (Reading database ... 100%\rDone\n", "│  Done\n"},
		{"App · demo", dpkgFrames + "E: cannot install\nE: cannot install\n", "│  (Reading database ... 123 files and directories currently installed.)\n│  E: cannot install\n│  E: cannot install\n"},
		{"Command", "10%\r20%\rDone\nWarning: low 5%\rE: failed 10%\nagain\nagain\n", "│  Done\n│  Warning: low 5%\n│  E: failed 10%\n│  again\n│  again\n"},
		{"APT upgrade", "(Reading database ... 15%\r(Reading database ... 20%", "│  (Reading database ... 20%\n"},
	} {
		for _, n := range []int{1, 2, 7, 4096} {
			var live, replay bytes.Buffer
			log := newTranscript()
			s := NewStream(&Display{out: &live, verbose: true, log: log}, c.name)
			for i := 0; i < len(c.data); i += n {
				io.WriteString(s, c.data[i:min(i+n, len(c.data))])
			}
			s.Close()
			log.replay(&replay, 0, 0)
			log.close()
			if live.String() != c.want || replay.String() != c.want {
				t.Errorf("%s read=%d live=%q replay=%q", c.name, n, live.String(), replay.String())
				break
			}
		}
	}
}

func TestSavedPackageRows(t *testing.T) {
	state, folder := sampleHistory(t)
	write(t, filepath.Join(state, "history.json"), fmt.Sprintf(`[{"log_id":"%s","steps":{"APT upgrade":{"status":"ok","number":1,"group":"System"}}}]`, filepath.Base(folder)))
	write(t, filepath.Join(folder, "1.result"), "")
	saved := strings.ReplaceAll(dpkgFrames, "\r", "\n") + "Get:1 source\nGet:1 source\n\x1b[2JUnpacking demo ...\nW: repeat\nW: repeat\n"
	write(t, filepath.Join(folder, "1.log"), saved)
	output := report(t, state, 1, 0)
	if strings.Count(output, "Reading database") != 1 || strings.Count(output, "Get:1 source") != 1 || strings.Count(output, "W: repeat") != 2 || !strings.Contains(output, "Unpacking demo") || strings.Contains(output, "\x1b") {
		t.Errorf("history: %q", output)
	}
	if b, err := os.ReadFile(filepath.Join(folder, "1.log")); err != nil || string(b) != saved {
		t.Fatal("changed saved file", err)
	}
}

func TestPackageNativeColors(t *testing.T) {
	// APT can reset a style on its own line after a multi-line package list.
	const list = "Upgrading:\n\x1b[32m  pkg-one\n  pkg-two\n\x1b[0m\nSummary:\n"
	const errLine = "\x1b[1;31mError: \x1b[0m\x1b[1mUnable to fetch\x1b[0m"
	const plain = "Get:1 demo\nUnpacking demo ...\nSetting up demo ...\nW: notice\nE: failed\n"
	for _, name := range []string{"APT upgrade", "APT update"} {
		for _, n := range []int{1, 3, 4096} {
			var live, replay bytes.Buffer
			log := newTranscript()
			s := stream{d: &Display{out: &live, verbose: true, log: log}, colors: true, rail: "│  ", rows: commandRows{name: name}}
			input := plain + list + "\x1b[2K" + errLine + "\n"
			for i := 0; i < len(input); i += n {
				io.WriteString(&s, input[i:min(i+n, len(input))])
			}
			s.Close()
			log.replay(&replay, 0, 0)
			log.close()
			want := "│  " + strings.ReplaceAll(plain, "\n", "\n│  ") + "Upgrading:\n│  \x1b[32m  pkg-one\x1b[0m\n│  \x1b[32m  pkg-two\x1b[0m\n│  Summary:\n│  " + errLine + "\n"
			if live.String() != want || replay.String() != want {
				t.Errorf("%s n=%d live=%q replay=%q", name, n, live.String(), replay.String())
			}
		}
	}
}

func TestPartialCommandOutput(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var live, saved bytes.Buffer
	s := NewLoggedStream(&Display{out: &live, verbose: true}, "Command", &saved)
	io.WriteString(s, "Waiting for a response")
	if live.String() != "│  Waiting for a response" {
		t.Fatal("partial row delayed", live.String())
	}
	io.WriteString(s, " ...\n")
	s.Close()
	if saved.String() != "Waiting for a response ...\n" {
		t.Fatal(saved.String())
	}
	long := strings.Repeat("gói", 10000)
	live.Reset()
	saved.Reset()
	s = NewLoggedStream(&Display{out: &live, verbose: true}, "APT upgrade", &saved)
	for i := 0; i < len(long); i += 109 {
		io.WriteString(s, long[i:min(i+109, len(long))])
	}
	if live.Len() == 0 {
		t.Fatal("unbounded buffering")
	}
	s.Close()
	if saved.String() != long+"\n" || live.String() != "│  "+long+"\n" {
		t.Fatal("long row was split or lost")
	}
}

func BenchmarkPackageProgress(b *testing.B) {
	data := []byte("Get:1 source\nGet:1 source\n" + strings.Repeat(dpkgFrames, 50) + "Unpacking demo ...\nSetting up demo ...\n")
	d := &Display{out: io.Discard, verbose: true}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		s := NewLoggedStream(d, "APT upgrade", io.Discard)
		s.Write(data)
		s.Close()
	}
}
