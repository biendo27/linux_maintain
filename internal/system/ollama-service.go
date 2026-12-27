package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var errOllamaBusy = errors.New("Ollama is in use")

// Only the standard system service can be restarted safely.
func (a app) ollamaUnit() (int, error) {
	out, err := a.output("systemctl", "show", "ollama.service", "--property=LoadState,ActiveState,SubState,MainPID,User,ExecStart")
	if err != nil {
		return 0, err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || props[key] != "" {
			return 0, errors.New("invalid Ollama service properties")
		}
		props[key] = value
	}
	const start = "{ path=/usr/local/bin/ollama ; argv[]=/usr/local/bin/ollama serve ; "
	if props["LoadState"] != "loaded" || props["User"] != "ollama" || !strings.HasPrefix(props["ExecStart"], start) {
		return 0, errors.New("unrecognized Ollama service")
	}
	pid, err := strconv.Atoi(props["MainPID"])
	if err == nil {
		if pid == 0 && props["ActiveState"] == "inactive" && props["SubState"] == "dead" {
			return 0, nil
		}
		if pid > 1 && props["ActiveState"] == "active" && props["SubState"] == "running" {
			return pid, nil
		}
	}
	return 0, errors.New("Ollama service state is uncertain")
}

// Read comm since /proc/PID/exe is normally inaccessible for processes owned by ollama.
func (a app) ollamaProcesses(mainPID int) error {
	entries, err := os.ReadDir(a.proc)
	if err != nil {
		return err
	}
	found := false
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(a.proc, entry.Name(), "comm"))
		if errors.Is(err, os.ErrNotExist) {
			continue // process exited during enumeration
		}
		if err != nil {
			return err
		}
		switch strings.TrimSpace(string(data)) {
		case "ollama":
			if pid != mainPID {
				return errOllamaBusy
			}
			found = true
		case "ollama_llama_se", "llama-server":
			return errOllamaBusy // Linux truncates ollama_llama_server to 15 bytes.
		}
	}
	if mainPID != 0 && !found {
		return errors.New("cannot confirm Ollama process")
	}
	return nil
}

func (a app) ollamaAPI(endpoint string, target any) error {
	data, err := a.command("curl", "-q", "-fsS", "--noproxy", "*", "--max-time", "2", "--max-filesize", "1048576",
		"http://127.0.0.1:11434/api/"+endpoint).Output()
	if err != nil {
		return toolError("curl", err)
	}
	return json.Unmarshal(data, target)
}

func (a app) ollamaVersion() (string, error) {
	var response struct{ Version string }
	if err := a.ollamaAPI("version", &response); err != nil {
		return "", err
	}
	if !stable.MatchString(response.Version) {
		return "", errors.New("invalid Ollama server version")
	}
	return response.Version, nil
}

func (a app) ollamaState() (bool, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	a.ctx = ctx
	pid, err := a.ollamaUnit()
	if err != nil {
		return false, err
	}
	if err := a.ollamaProcesses(pid); err != nil {
		return false, err
	}
	// Model transfers and requests can be active even with no loaded models.
	state := "established"
	if pid == 0 {
		state = "listening"
	}
	connections, err := a.command("ss", "-Hnt", "state", state, "sport", "=", ":11434").CombinedOutput()
	if err != nil {
		return false, toolError("ss", err)
	}
	if len(connections) != 0 {
		return false, errOllamaBusy
	}
	if pid == 0 {
		return false, nil
	}
	if _, err := a.ollamaVersion(); err != nil {
		return false, err
	}
	var response struct{ Models []struct{} }
	if err := a.ollamaAPI("ps", &response); err != nil {
		return false, err
	}
	if response.Models == nil {
		return false, errors.New("missing Ollama model status")
	}
	if len(response.Models) != 0 {
		return false, errOllamaBusy
	}
	return true, nil
}

func (a app) stopOllama() error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 15*time.Second)
	defer cancel()
	a.ctx = ctx
	if _, err := a.output("sudo", "-n", "systemctl", "stop", "ollama.service"); err != nil {
		return err
	}
	if pid, err := a.ollamaUnit(); err != nil {
		return err
	} else if pid != 0 {
		return errors.New("Ollama was not stopped")
	}
	return nil
}

func (a app) restartOllama(wantVersion string) error {
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	a.ctx = ctx
	if _, err := a.output("sudo", "-n", "systemctl", "restart", "ollama.service"); err != nil {
		return err
	}
	for {
		if version, err := a.ollamaVersion(); err == nil {
			if version != wantVersion {
				return fmt.Errorf("Ollama server version %s does not match %s", version, wantVersion)
			}
			pid, err := a.ollamaUnit()
			if err != nil {
				return err
			}
			if pid == 0 {
				return errors.New("Ollama service stopped after restart")
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Ollama health check failed: %w", ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}
