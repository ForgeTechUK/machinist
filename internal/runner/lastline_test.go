package runner

import "testing"

func TestLastLineLeavesOutTerminalEscapes(t *testing.T) {
	line := &lastLine{}
	written := "first\n\x1b[31mlint:\x1b[0m \x1b]8;;https://example.com/rule\x1b\\useIndexOf\x1b]8;;\x1b\\ failed\n\x1b[0m\n"
	if _, err := line.Write([]byte(written)); err != nil {
		t.Fatal(err)
	}
	if got, want := line.String(), "lint: useIndexOf failed"; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
	}
}
