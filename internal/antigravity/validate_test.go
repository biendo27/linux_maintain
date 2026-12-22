package antigravity

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateWithoutPublishing(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "antigravity-ide")
	stage := dest + ".new.test"
	put(t, filepath.Join(dest, "original"), "keep")
	ide(t, stage)
	args := []string{"validate", stage, dest}
	must(t, Helper(t.Context(), args))
	must(t, validate(stage, "IDE"))
	must(t, os.Remove(filepath.Join(stage, "resources/app/out/cli.js")))
	if Helper(t.Context(), args) == nil {
		t.Fatal("incomplete staged IDE passed validation")
	}
	data, err := os.ReadFile(filepath.Join(dest, "original"))
	must(t, err)
	if string(data) != "keep" {
		t.Fatal("validation changed installed bundle")
	}
}
