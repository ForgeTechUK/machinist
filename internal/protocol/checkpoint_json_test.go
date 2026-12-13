package protocol

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A big ticket's review left about 5 MiB of JSON in the control directory:
// the state after review couldn't be saved under the 4 MiB cap (#1782).
func bigReview() map[string]string {
	files := map[string]string{}
	for lens := 0; lens < 7; lens++ {
		var b strings.Builder
		b.WriteString(`{"findings":[`)
		for i := 0; i < 7000; i++ {
			fmt.Fprintf(&b, `{"file":"internal/pkg%d/file.go","line":%d,"severity":"minor","note":"the name doesn't say what it holds"},`, i%40, i)
		}
		b.WriteString(`{}]}`)
		files[fmt.Sprintf("review-lens%d.json", lens)] = b.String()
	}
	return files
}

func TestACheckpointsControlFilesTravelPacked(t *testing.T) {
	cp := Checkpoint{FailedStep: "revise", HeadSHA: "abc", Patch: []byte("patch"), ControlFiles: bigReview()}
	unpacked := 0
	for name, body := range cp.ControlFiles {
		unpacked += len(name) + len(body)
	}
	if unpacked <= MaxPatchBytes {
		t.Fatalf("the review is %d bytes; the test needs more than %d", unpacked, MaxPatchBytes)
	}
	if size := cp.SizeBytes(); size > MaxPatchBytes {
		t.Fatalf("SizeBytes = %d, want it packed under %d", size, MaxPatchBytes)
	}
	body, err := json.Marshal(&cp)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > MaxPatchBytes || bytes.Contains(body, []byte(`"control_files"`)) {
		t.Fatalf("the JSON is %d bytes and must carry the files packed", len(body))
	}
	var back Checkpoint
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if back.FailedStep != "revise" || back.HeadSHA != "abc" || string(back.Patch) != "patch" || len(back.ControlFiles) != 7 {
		t.Fatalf("round trip lost something: %+v", back.FailedStep)
	}
	for name, want := range cp.ControlFiles {
		if back.ControlFiles[name] != want {
			t.Fatalf("%s changed on the round trip", name)
		}
	}
}

func TestACheckpointWithUnpackedControlFilesIsStillRead(t *testing.T) {
	var cp Checkpoint
	if err := json.Unmarshal([]byte(`{"failed_step":"red","control_files":{"red.json":"{}"}}`), &cp); err != nil {
		t.Fatal(err)
	}
	if cp.ControlFiles["red.json"] != "{}" {
		t.Fatalf("control files = %v", cp.ControlFiles)
	}
}

func TestPackedControlFilesMayNotUnpackWithoutLimit(t *testing.T) {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	zw.Write([]byte(`{"a.json":"`))
	zw.Write(bytes.Repeat([]byte("a"), MaxCheckpointControlBytes+1))
	zw.Write([]byte(`"}`))
	zw.Close()
	body, _ := json.Marshal(map[string]any{"failed_step": "red", "control_files_gz": packed.Bytes()})
	var cp Checkpoint
	if err := json.Unmarshal(body, &cp); err == nil || !strings.Contains(err.Error(), "unpack to more than") {
		t.Fatalf("err = %v, want the unpack limit", err)
	}
}
