package protocol

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
)

// MaxCheckpointControlBytes caps a checkpoint's control files once
// unpacked. They travel gzipped, so MaxCheckpointBytes bounds what is sent;
// this bounds what a small body may unpack to.
const MaxCheckpointControlBytes = 4 * MaxCheckpointBytes

// checkpointWire is a Checkpoint as JSON. Its control files travel as one
// gzipped JSON object: a job's state is mostly JSON, which packs about ten
// to one, and a big ticket's review alone passed the 4 MiB cap unpacked.
// An unpacked control_files is still read, from a runner or server not yet
// on this version.
type checkpointWire struct {
	FailedStep     string            `json:"failed_step"`
	HeadSHA        string            `json:"head_sha,omitempty"`
	BaseRef        string            `json:"base_ref,omitempty"`
	BaseSHA        string            `json:"base_sha,omitempty"`
	Patch          []byte            `json:"patch,omitempty"`
	Worktree       []byte            `json:"worktree,omitempty"`
	ControlFilesGz []byte            `json:"control_files_gz,omitempty"`
	ControlFiles   map[string]string `json:"control_files,omitempty"`
}

// MarshalJSON writes the checkpoint with its control files packed.
func (c Checkpoint) MarshalJSON() ([]byte, error) {
	packed, err := packControlFiles(c.ControlFiles)
	if err != nil {
		return nil, err
	}
	return json.Marshal(checkpointWire{
		FailedStep: c.FailedStep, HeadSHA: c.HeadSHA, BaseRef: c.BaseRef, BaseSHA: c.BaseSHA,
		Patch: c.Patch, Worktree: c.Worktree, ControlFilesGz: packed,
	})
}

// UnmarshalJSON reads a checkpoint, unpacking its control files.
func (c *Checkpoint) UnmarshalJSON(data []byte) error {
	var wire checkpointWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	files := wire.ControlFiles
	if len(wire.ControlFilesGz) > 0 {
		unpacked, err := unpackControlFiles(wire.ControlFilesGz)
		if err != nil {
			return err
		}
		files = unpacked
	}
	*c = Checkpoint{
		FailedStep: wire.FailedStep, HeadSHA: wire.HeadSHA, BaseRef: wire.BaseRef, BaseSHA: wire.BaseSHA,
		Patch: wire.Patch, Worktree: wire.Worktree, ControlFiles: files,
	}
	return nil
}

func packControlFiles(files map[string]string) ([]byte, error) {
	if len(files) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(files)
	if err != nil {
		return nil, err
	}
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write(body); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return packed.Bytes(), nil
}

func unpackControlFiles(packed []byte) (map[string]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, fmt.Errorf("checkpoint control files: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(zr, MaxCheckpointControlBytes+1))
	if err != nil {
		return nil, fmt.Errorf("checkpoint control files: %w", err)
	}
	if len(body) > MaxCheckpointControlBytes {
		return nil, fmt.Errorf("checkpoint control files unpack to more than %d bytes", MaxCheckpointControlBytes)
	}
	var files map[string]string
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("checkpoint control files: %w", err)
	}
	return files, nil
}
