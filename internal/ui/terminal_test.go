package ui

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// The helper must have its own controlling terminal and foreground group.
func TestTTYChild(t *testing.T) {
	mode := os.Getenv("MAINTAIN_UI_TEST_CHILD")
	if mode == "" {
		return
	}
	if mode == "history" {
		fmt.Println("history exit", History(os.Getenv("MAINTAIN_UI_TEST_STATE"), 0))
		return
	}
	if mode == "colors" || mode == "apt-colors" {
		if err := os.Unsetenv("NO_COLOR"); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)
	d := New([]string{"System", "Health"}, false)
	defer d.Close()
	d.SetGroup("Health")
	d.Update("Read", "Read local data", "running", 1, "")
	control := os.NewFile(3, "control")
	defer control.Close()
	advance := func() {
		var buf [1]byte
		if _, err := io.ReadFull(control, buf[:]); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "apt-colors" || mode == "apt-plain" {
		fmt.Println("APT ready")
		advance()
		stream := NewStream(d, "APT upgrade")
		io.WriteString(stream, "(Reading database ... 5%\r(Reading database ... 100%\r"+
			"(Reading database ... 123 files and directories currently installed.)\r\n"+
			"\x1b[32m  demo\x1b[0m\r\nUnpacking demo (2) over (1) ...\r\n")
		for i := 0; i < 30; i++ {
			fmt.Fprintf(stream, "row-%02d\r\n", i)
		}
		stream.Close()
		fmt.Println("Batch ready")
		advance()
		d.Close()
		fmt.Println("Finished")
		return
	}
	if mode == "colors" || mode == "plain" {
		for i := 0; i < 66; i++ {
			fmt.Fprintf(d, "\x1b[2K\x1b[3C%s row-%02d\n", Paint("WARN", "notice"), i)
		}
		fmt.Println("Batch ready")
		advance()
		fmt.Fprintln(d, Paint("WARN", "notice"), "newest")
		fmt.Println("Scroll ready")
		advance()
		return
	}
	for i := 0; i < 35; i++ {
		fmt.Fprintf(d, "line-%02d\n", i)
	}
	fmt.Println("Batch ready")
	if mode == "interrupt" {
		<-stop
		d.Close()
		fmt.Println("Interrupted")
		return
	}
	advance()
	io.WriteString(d, "received-while-scrolling\n")
	fmt.Println("Scroll ready")
	advance()
	d.Pause(func() {
		fmt.Print("Test confirmation: ")
		answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || answer != "no\n" {
			t.Fatalf("answer %q (%v)", answer, err)
		}
	})
	d.Update("Read", "Read local data", "ok", 1, "")
	d.Complete("Health")
	fmt.Println("Resumed")
	advance()
	stream := NewStream(d, "Flatpak")
	io.WriteString(stream, "pkg name\nUpdating…\nUpdating… ▍ 2%\nUpdating… █ 100%\nWarning: space below 5%\nUpdates complete.")
	stream.Close()
	d.Close()
	fmt.Println("Finished")
}

type session struct {
	t                      *testing.T
	cmd                    *exec.Cmd
	master, slave, control *os.File
	before                 unix.Termios
	pending                string
}

func startSession(t *testing.T, mode, state string) *session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTTYChild$")
	cmd.Env = append(os.Environ(), "TERM=xterm", "NO_COLOR=1", "MAINTAIN_UI_TEST_CHILD="+mode, "MAINTAIN_UI_TEST_STATE="+state)
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	if err = pty.Setsize(slave, &pty.Winsize{Cols: 78, Rows: 22}); err != nil {
		t.Fatal(err)
	}
	attrs, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	t.Cleanup(func() { writer.Close() })
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.ExtraFiles = []*os.File{reader}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return &session{t, cmd, master, slave, writer, *attrs, ""}
}

func (s *session) expect(needle string) string {
	s.t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !strings.Contains(s.pending, needle) {
		fds := []unix.PollFd{{Fd: int32(s.master.Fd()), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil || time.Now().After(deadline) {
			s.t.Fatalf("waiting for %q, got %q (%v)", needle, s.pending[max(0, len(s.pending)-600):], err)
		}
		if n == 0 {
			continue
		}
		var data [8192]byte
		count, err := s.master.Read(data[:])
		if err != nil {
			s.t.Fatal(err)
		}
		s.pending += string(data[:count])
	}
	before, after, _ := strings.Cut(s.pending, needle)
	s.pending = after
	return before
}

func (s *session) finish() {
	s.t.Helper()
	if err := s.cmd.Wait(); err != nil {
		s.t.Fatal(err, s.pending)
	}
	after, err := unix.IoctlGetTermios(int(s.slave.Fd()), unix.TCGETS)
	if err != nil || *after != s.before {
		s.t.Fatalf("terminal not restored: %v", err)
	}
}

func TestTTYInterrupt(t *testing.T) {
	s := startSession(t, "interrupt", "")
	s.expect("[v] Live log")
	s.expect("Batch ready")
	s.master.WriteString("v")
	s.expect("line-34")
	s.master.WriteString("\x03")
	s.expect(leave)
	s.expect("Interrupted")
	s.finish()
}

func TestTTYViews(t *testing.T) {
	for _, verbose := range []bool{true, false} {
		t.Run(fmt.Sprint(verbose), func(t *testing.T) {
			s := startSession(t, "views", "")
			s.expect(enter)
			s.expect("[v] Live log")
			if strings.Contains(s.expect("Batch ready"), "line-") {
				t.Fatal("dashboard leaked output")
			}
			s.master.WriteString("v")
			s.expect("line-34")
			s.master.WriteString("\x1b[5~")
			s.expect("End live")
			s.expect("line-00")
			s.control.WriteString("1")
			if strings.Contains(s.expect("Scroll ready"), "received-while-scrolling") {
				t.Fatal("page not frozen")
			}
			s.master.WriteString("\x1b[F")
			s.expect("received-while-scrolling")
			s.master.WriteString("V")
			s.expect("[v] Live log")
			s.control.WriteString("2")
			s.expect(leave)
			s.expect("Test confirmation: ")
			s.master.WriteString("no\n")
			s.expect(enter)
			s.expect("Resumed")
			if verbose {
				s.master.WriteString("v")
				s.expect("received-while-scrolling")
			}
			s.control.WriteString("3")
			live := s.expect(leave)
			final := s.expect("Finished")
			if verbose {
				if strings.Count(live, "\r\n\r\x1b[1A\x1b[J") != 3 {
					t.Fatalf("flatpak progress: %q", live)
				}
				for _, word := range []string{"line-00", "line-34", "received-while-scrolling", "Warning: space below 5%", "Updates complete."} {
					if strings.Count(final, word) != 1 {
						t.Fatalf("final replay %q: %q", word, final)
					}
				}
				if strings.Contains(final, "Updating…") {
					t.Fatal("progress persisted")
				}
			} else if strings.Contains(final, "line-") {
				t.Fatal("dashboard exit leaked transcript")
			}
			s.finish()
		})
	}
}

func TestTTYScrollColors(t *testing.T) {
	for _, mode := range []string{"colors", "plain"} {
		t.Run(mode, func(t *testing.T) {
			s := startSession(t, mode, "")
			s.expect("Batch ready")
			check := func(key, header, row string) {
				t.Helper()
				s.master.WriteString(key)
				s.expect(header)
				body := s.expect(" " + row)
				if strings.Contains(body, "\x1b[2K") || strings.Contains(body, "\x1b[3C") {
					t.Fatalf("replayed terminal action in %q", body)
				}
				want := paint("WARN", "notice", mode == "colors")
				if !strings.HasSuffix(body, want) || (mode == "plain" && strings.Contains(body, "\x1b[33m")) {
					t.Fatalf("expected %q before %s, got %q", want, row, body)
				}
			}
			check("v", "Live log", "row-65")
			// The test PTY has room for 20 scrollback rows.
			check("\x1b[A", "End live", "row-45")
			s.control.WriteString("1")
			if strings.Contains(s.expect("Scroll ready"), "newest") {
				t.Fatal("fresh output leaked into frozen page")
			}
			check("\x1b[5~", "End live", "row-25")
			check("\x1b[H", "End live", "row-00")
			check("\x1b[6~", "End live", "row-20")
			check("\x1b[F", "Live log", "newest")
			s.control.WriteString("2")
			s.expect(leave)
			s.finish()
		})
	}
}

func TestTTYAPTUpgrade(t *testing.T) {
	sgr := regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	for _, mode := range []string{"apt-colors", "apt-plain"} {
		t.Run(mode, func(t *testing.T) {
			s := startSession(t, mode, "")
			check := func(view, body string) {
				t.Helper()
				plain := Plain(body)
				if strings.Count(plain, "(Reading database ... 123 files and directories currently installed.)") != 1 ||
					strings.Count(plain, "Unpacking demo (2) over (1) ...") != 1 ||
					(view != "live" && strings.Count(plain, "(Reading database") != 1) {
					t.Fatalf("%s: unexpected APT rows %q", view, body)
				}
				if !strings.Contains(body, "│  Unpacking demo") ||
					(mode == "apt-colors" && !strings.Contains(body, "│  \x1b[32m  demo\x1b[0m")) ||
					(mode == "apt-plain" && sgr.MatchString(body)) {
					t.Fatalf("%s: unexpected APT color %q", view, body)
				}
			}
			s.expect("APT ready")
			s.master.WriteString("v")
			s.expect("━━ Live log")
			s.control.WriteString("1")
			check("live", s.expect("Batch ready"))
			for _, key := range []string{"\x1b[5~", "\x1b[H"} {
				s.master.WriteString(key)
				s.expect("End live")
				check(key, s.expect("row-15"))
			}
			s.control.WriteString("2")
			s.expect(leave)
			check("replay", s.expect("Finished"))
			s.finish()
		})
	}
}

func TestTTYHistory(t *testing.T) {
	state, _ := sampleHistory(t)
	s := startSession(t, "history", state)
	s.expect("Latest")
	s.master.WriteString("aj\r")
	s.expect("Verified")
	s.master.WriteString(strings.Repeat("\x1b[6~", 4))
	s.expect("Finished")
	s.master.WriteString("l")
	s.expect("Earlier")
	s.master.WriteString("q")
	s.expect(leave)
	s.expect("history exit 0")
	s.finish()
}

func TestTTYHistoryInterrupt(t *testing.T) {
	state, _ := sampleHistory(t)
	s := startSession(t, "history", state)
	s.expect("Latest")
	s.master.WriteString("\x03")
	s.expect(leave)
	s.expect("history exit 130")
	s.finish()
}

func TestCompletedStages(t *testing.T) {
	for _, c := range []struct {
		statuses []string
		want     row
	}{
		{nil, row{"·", "Nothing due", "skipped"}},
		{[]string{"ok"}, row{"✓", "1 step", "ok"}},
		{[]string{"skipped"}, row{"–", "Skipped", "skipped"}},
		{[]string{"skipped", "ok"}, row{"✓", "2 steps · 1 skipped", "ok"}},
		{[]string{"retry", "notice"}, row{"!", "2 steps · 2 to review", "notice"}},
		{[]string{"notice", "failed"}, row{"×", "2 steps · 1 failed", "failed"}},
	} {
		d := Display{steps: map[string]step{}, finished: map[string]row{}}
		d.SetGroup("System")
		for i, status := range c.statuses {
			d.Update(fmt.Sprint(i), "", status, i+1, "")
		}
		d.Complete("System")
		if got := d.finished["System"]; got != c.want {
			t.Errorf("statuses %v: %v, want %v", c.statuses, got, c.want)
		}
	}
}

func TestKeyboardAfterEmptyRead(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	fd := int(slave.Fd())
	attr, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	k := keyboard{fd: fd, old: *attr, active: *attr}
	k.active.Lflag &^= unix.ICANON
	k.active.Cc[unix.VMIN] = 0
	k.active.Cc[unix.VTIME] = 0
	if err = k.resume(); err != nil {
		t.Fatal(err)
	}
	defer k.restore()
	if keys, ok := k.read(); !ok || len(keys) != 0 {
		t.Fatal("an empty read disabled input")
	}
}
