package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestCheckpointKeepsTheFilesALaterStepReads(t *testing.T) {
	control := t.TempDir()
	for _, name := range []string{"ticket.json", "red-lock.json", "tier.json", "held-findings.json"} {
		if err := os.WriteFile(filepath.Join(control, name), []byte(`{"x":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(control, "lint.log"), []byte(strings.Repeat("x", protocol.MaxControlFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ticket.json", "red-lock.json", "tier.json", "held-findings.json"} {
		if files[name] != `{"x":1}` {
			t.Fatalf("the checkpoint has no %s: %v", name, files)
		}
	}
	if _, ok := files["lint.log"]; ok {
		t.Fatal("the checkpoint kept a lint.log over the size limit")
	}
}
