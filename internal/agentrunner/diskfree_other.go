//go:build !unix

package agentrunner

// freeBytes can't tell here, so the runner doesn't hold work for space.
func freeBytes(string) (uint64, bool) { return 0, false }
