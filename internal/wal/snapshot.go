package wal

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const snapshotMagic = "SXSNAP1"

func snapshotPath(dir string, seq uint64) string {
	return filepath.Join(dir, fmt.Sprintf("snap-%020d.json", seq))
}

// WriteSnapshot saves data as the state after record seq.
func WriteSnapshot(dir string, seq uint64, data []byte) error {
	head := fmt.Sprintf("%s %d %08x %d\n", snapshotMagic, seq, crc32.Checksum(data, castagnol), len(data))
	return WriteFileAtomic(snapshotPath(dir, seq), append([]byte(head), data...))
}

// ReadSnapshot returns a snapshot, or an error if it is damaged.
func ReadSnapshot(dir string, seq uint64) ([]byte, error) {
	b, err := os.ReadFile(snapshotPath(dir, seq))
	if err != nil {
		return nil, err
	}
	head, data, ok := bytes.Cut(b, []byte("\n"))
	want := fmt.Sprintf("%s %d %08x %d", snapshotMagic, seq, crc32.Checksum(data, castagnol), len(data))
	if !ok || string(head) != want {
		return nil, fmt.Errorf("%w: snapshot %d", ErrDamaged, seq)
	}
	return data, nil
}

// Snapshots lists the saved snapshots, oldest first.
func Snapshots(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []uint64
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), "snap-")
		if !ok {
			continue
		}
		if name, ok = strings.CutSuffix(name, ".json"); !ok {
			continue
		}
		if seq, err := strconv.ParseUint(name, 10, 64); err == nil {
			out = append(out, seq)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// RemoveSnapshot deletes one snapshot.
func RemoveSnapshot(dir string, seq uint64) error { return os.Remove(snapshotPath(dir, seq)) }
