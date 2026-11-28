package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// history_base names an immutable rollout, even though its wire field is
// called thread_id. A revert keeps the owner ID and changes the filename to
// rollout-<timestamp>-<owner>_<rollout>.jsonl.
type rolloutPosition struct {
	ID     string  `json:"thread_id"`
	End    *uint64 `json:"end_ordinal_exclusive"`
	Offset *int64  `json:"end_byte_offset"`
}

var errRolloutBoundary = errors.New("无法核实继承的会话历史边界")

func (s *SessionStore) restoreRolloutPrefix(owner, path string, raw []byte, budget int64) ([]byte, error) {
	revision, replaced := replacementRolloutID(owner, path)
	if !replaced {
		return raw, nil
	}
	if !canonicalRolloutID(owner) {
		return nil, errRolloutBoundary
	}
	parts := [][]byte{raw}
	seen := map[string]bool{revision: true}
	total := int64(len(raw))
	for {
		first, _, _ := bytes.Cut(raw, []byte{'\n'})
		var header struct {
			Type    string
			Ordinal *uint64
			Payload struct {
				ID         string
				Mode       string           `json:"history_mode"`
				Base       *rolloutPosition `json:"history_base"`
				ForkParent string           `json:"forked_from_id"`
				ForkEnd    *uint64          `json:"forked_from_ordinal_exclusive"`
			}
		}
		if json.Unmarshal(first, &header) != nil || header.Type != "session_meta" ||
			header.Payload.ID != owner || header.Payload.Mode != "paginated" {
			return nil, errRolloutBoundary
		}
		base := header.Payload.Base
		if base == nil {
			break
		}
		if !canonicalRolloutID(base.ID) || base.End == nil || base.Offset == nil || *base.Offset < 0 ||
			(header.Ordinal != nil && *header.Ordinal != *base.End) {
			return nil, errRolloutBoundary
		}
		// Crossing the logical fork boundary would import another chat's
		// transcript, including context-only history of an attached subagent.
		if header.Payload.ForkParent != "" && (revision == owner || base.ID == header.Payload.ForkParent ||
			(header.Payload.ForkEnd != nil && *base.End <= *header.Payload.ForkEnd)) {
			break
		}
		if *base.Offset == 0 && *base.End == 0 {
			break
		}
		if seen[base.ID] || *base.Offset <= 0 || *base.End == 0 {
			return nil, errRolloutBoundary
		}
		if budget >= 0 && *base.Offset > budget-total {
			return nil, ErrOfflineTooLarge
		}
		name := "rollout-*-" + owner
		if base.ID != owner {
			name += "_" + base.ID
		}
		prefix, err := s.readRolloutPrefix(name+".jsonl", *base.Offset, *base.End)
		if err != nil {
			return nil, err
		}
		raw = prefix
		parts = append(parts, raw)
		total += int64(len(raw))
		seen[base.ID], revision = true, base.ID
	}
	if len(parts) == 1 {
		return raw, nil
	}
	return joinReversed(parts), nil
}

func replacementRolloutID(owner, path string) (string, bool) {
	name, plain := strings.CutSuffix(filepath.Base(path), ".jsonl")
	stem, revision, replaced := strings.Cut(name, "_")
	return revision, plain && replaced && strings.HasPrefix(stem, "rollout-") &&
		strings.HasSuffix(stem, "-"+owner) && canonicalRolloutID(revision)
}

func canonicalRolloutID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func (s *SessionStore) readRolloutPrefix(name string, size int64, end uint64) ([]byte, error) {
	file, _, err := s.openRolloutFile(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRolloutBoundary, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || size > info.Size() {
		return nil, errRolloutBoundary
	}
	raw, err := io.ReadAll(io.LimitReader(file, size))
	if err != nil || int64(len(raw)) != size || raw[len(raw)-1] != '\n' {
		return nil, errRolloutBoundary
	}
	last := raw[:len(raw)-1]
	last = last[bytes.LastIndexByte(last, '\n')+1:]
	var record struct{ Ordinal *uint64 }
	if json.Unmarshal(last, &record) != nil || (record.Ordinal != nil && *record.Ordinal != end-1) {
		return nil, errRolloutBoundary
	}
	return raw, nil
}
