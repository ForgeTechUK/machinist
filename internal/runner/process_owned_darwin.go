package runner

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// ownedProcesses lists the processes that carry owner's marker.
func ownedProcesses(owner string) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ownedScanTimeout)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "ps", "axeww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("enumerate owned command processes: %w", err)
	}
	marker := processOwnerVariable + "=" + owner
	var result []int
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains(fields[1:], marker) {
			continue
		}
		if pid, e := strconv.Atoi(fields[0]); e == nil {
			result = append(result, pid)
		}
	}
	return result, nil
}
