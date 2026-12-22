package projects

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRollbackReportsNewOutputsWithoutDeletingThem(t *testing.T) {
	_, root := fixture(t)
	existing := filepath.Join(root, ".codex/agents/local-only.toml")
	put(t, existing, "untouched")
	s := snapshot{root: root, folder: t.TempDir()}
	agent := filepath.Join(root, agentFile)
	must(t, s.save(paths{agent: true}))
	put(t, agent, "partial update")
	extra := filepath.Join(root, ".codex/agents/new.toml")
	index := filepath.Join(root, adapter, "new-file")
	put(t, extra, "newly generated")
	put(t, index, "new index")
	err := s.restore(nil)
	if err == nil || !strings.Contains(err.Error(), "new.toml") || !strings.Contains(err.Error(), "new-file") || strings.Contains(err.Error(), "local-only") {
		t.Fatal(err)
	}
	if read(t, extra) != "newly generated" || read(t, index) != "new index" || read(t, agent) != initialAgent || read(t, existing) != "untouched" {
		t.Fatal("unsafe restore")
	}
}
