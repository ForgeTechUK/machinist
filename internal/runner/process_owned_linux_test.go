package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestOwnedProcessesFindsAChildWithTheMarker(t *testing.T) {
	owner := "owner_test_finds_child"
	start := func(marker string) int {
		child := exec.Command("sleep", "60")
		child.Env = append(os.Environ(), processOwnerVariable+"="+marker)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = child.Process.Kill()
			_ = child.Wait()
		})
		return child.Process.Pid
	}
	marked := start(owner)
	// A longer marker that starts the same is another execution's.
	start(owner + "_other")

	got, err := ownedProcesses(owner)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []int{marked}) {
		t.Fatalf("owned = %v, want [%d]", got, marked)
	}
}

func TestOwnedProcessesSkipsAProcessThatExitsDuringTheListing(t *testing.T) {
	root := t.TempDir()
	// Process 11 is listed, but has exited by the time it is read.
	for _, dir := range []string{"11", "12", "self"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	environ := "PATH=/bin\x00" + processOwnerVariable + "=owner_x\x00"
	if err := os.WriteFile(filepath.Join(root, "12", "environ"), []byte(environ), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ownedInProc(t.Context(), root, "owner_x")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []int{12}) {
		t.Fatalf("owned = %v, want [12]", got)
	}
}

func TestOwnedProcessesReportsAListingThatFails(t *testing.T) {
	if _, err := ownedInProc(t.Context(), filepath.Join(t.TempDir(), "missing"), "owner_x"); err == nil {
		t.Fatal("a listing that fails must be an error")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "11"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ownedInProc(ctx, root, "owner_x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the time limit's", err)
	}
}
