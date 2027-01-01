package harness

import (
	"os"
	"path/filepath"
	"strings"
)

// Antigravity is the harness a person can switch off for the whole fleet.
const Antigravity = "agy"

// offDir holds a file for each harness a person switched off, beside the
// marks of those out of credit, so a real mark outlives the switch.
func offDir(dir string) string { return filepath.Join(filepath.Dir(creditDir(dir)), "off") }

func isOff(dir, harnessName string) bool {
	_, err := os.Stat(filepath.Join(offDir(dir), harnessName))
	return err == nil
}

// SetOff switches a harness off, or on again, for every step on the machine.
// While it is off, each of its credit pools reads as out of credit, so an
// agent that starts runs on its next choice. An agent already running on it
// carries on.
func SetOff(dir, harnessName string, off bool) error {
	path := filepath.Join(offDir(dir), harnessName)
	if off == isOff(dir, harnessName) {
		return nil
	}
	if !off {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(offDir(dir), 0o777); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o666)
}

// Off lists the harnesses a person switched off.
func Off(dir string) []string {
	entries, _ := os.ReadDir(offDir(dir))
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// OutWhy says why steps skip harnesses now: "claude until 23:00, agy switched
// off".
func OutWhy(dir string) string {
	var parts []string
	if out := OutNow(dir); len(out) > 0 {
		parts = append(parts, OutLine(out))
	}
	for _, name := range Off(dir) {
		parts = append(parts, name+" switched off")
	}
	return strings.Join(parts, ", ")
}
