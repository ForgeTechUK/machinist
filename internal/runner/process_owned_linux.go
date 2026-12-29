package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ownedProcesses lists the processes that carry owner's marker. It reads /proc
// itself: ps has to format every process, and on a busy host was killed by the
// time limit, which failed a step that had succeeded.
func ownedProcesses(owner string) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ownedScanTimeout)
	defer cancel()
	return ownedInProc(ctx, "/proc", owner)
}

// ownedInProc is ownedProcesses on the process filesystem at root. A process
// that has gone since the listing, or that belongs to someone else, cannot be
// read and is skipped.
func ownedInProc(ctx context.Context, root, owner string) ([]int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("enumerate owned command processes: %w", err)
	}
	marker := processOwnerVariable + "=" + owner
	var result []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("enumerate owned command processes: %w", err)
		}
		environ, err := os.ReadFile(filepath.Join(root, entry.Name(), "environ"))
		if err != nil {
			continue
		}
		if slices.Contains(strings.Split(string(environ), "\x00"), marker) {
			result = append(result, pid)
		}
	}
	return result, nil
}
