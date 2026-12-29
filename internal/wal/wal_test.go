package wal

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func open(t *testing.T, dir string, opts Options) (*Log, []Record, error) {
	t.Helper()
	var got []Record
	l, err := Open(dir, 1, opts, func(r Record) error {
		got = append(got, Record{r.Seq, bytes.Clone(r.Data)})
		return nil
	})
	if err == nil {
		t.Cleanup(func() { l.Close() })
	}
	return l, got, err
}

func data(seq uint64) []byte { return []byte(fmt.Sprintf("record number %d", seq)) }

func appendN(t *testing.T, l *Log, n int) {
	t.Helper()
	for range n {
		seq := l.Last() + 1
		if err := l.Append([]Record{{seq, data(seq)}}); err != nil {
			t.Fatal(err)
		}
	}
}

func wantRecords(t *testing.T, got []Record, from, to uint64) {
	t.Helper()
	if len(got) != int(to-from+1) {
		t.Fatalf("got %d records, want %d to %d", len(got), from, to)
	}
	for i, r := range got {
		if r.Seq != from+uint64(i) || !bytes.Equal(r.Data, data(r.Seq)) {
			t.Fatalf("record %d is %d %q", i, r.Seq, r.Data)
		}
	}
}

func onlySegment(t *testing.T, dir string) string {
	t.Helper()
	s, err := listSegments(dir)
	if err != nil || len(s) != 1 {
		t.Fatalf("%d segments, %v", len(s), err)
	}
	return s[0].path
}

func TestReopenAcrossSegments(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := Options{SegmentBytes: 200}
	total := uint64(0)
	for range 4 {
		l, got, err := open(t, dir, opts)
		if err != nil {
			t.Fatal(err)
		}
		if total > 0 {
			wantRecords(t, got, 1, total)
		}
		appendN(t, l, 20)
		total += 20
		l.Close()
	}
	if s, _ := listSegments(dir); len(s) < 5 {
		t.Fatalf("only %d segments, rotation is not being tested", len(s))
	}
}

// Cut the file at every possible byte inside the last record.
func TestCutOffLastRecordIsRemoved(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	l, _, _ := open(t, src, Options{})
	appendN(t, l, 4)
	before := l.size
	appendN(t, l, 1)
	l.Close()
	whole, err := os.ReadFile(onlySegment(t, src))
	if err != nil {
		t.Fatal(err)
	}
	for cut := before + 1; cut < int64(len(whole)); cut++ {
		dir := t.TempDir()
		path := filepath.Join(dir, segmentName(1))
		os.WriteFile(path, whole[:cut], 0o644)
		l, got, err := open(t, dir, Options{})
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		wantRecords(t, got, 1, 4)
		if l.TornBytes != cut-before {
			t.Fatalf("cut at %d: removed %d bytes, want %d", cut, l.TornBytes, cut-before)
		}
		if saved, _ := filepath.Glob(path + ".torn-*"); len(saved) != 1 {
			t.Fatalf("the removed bytes were not kept: %v", saved)
		}
		appendN(t, l, 2) // the log must be usable again
		l.Close()
		l, got, err = open(t, dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		wantRecords(t, got, 1, 6)
		l.Close()
	}
}

// Flip every byte of the file except those in the last record.
func TestDamageInTheMiddleIsReported(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	l, _, _ := open(t, src, Options{})
	appendN(t, l, 4)
	before := l.size
	appendN(t, l, 1)
	l.Close()
	whole, _ := os.ReadFile(onlySegment(t, src))
	for i := range int(before) {
		dir := t.TempDir()
		b := bytes.Clone(whole)
		b[i] ^= 0xFF
		path := filepath.Join(dir, segmentName(1))
		os.WriteFile(path, b, 0o644)
		if _, _, err := open(t, dir, Options{}); !errors.Is(err, ErrDamaged) {
			t.Fatalf("byte %d: got %v, want ErrDamaged", i, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(after, b) {
			t.Fatalf("byte %d: a damaged log must not be changed", i)
		}
	}
}

func TestDamageInAnOlderSegmentIsReported(t *testing.T) {
	t.Parallel()
	build := func(t *testing.T) (string, []segment) {
		dir := t.TempDir()
		l, _, _ := open(t, dir, Options{SegmentBytes: 200})
		appendN(t, l, 40)
		l.Close()
		s, _ := listSegments(dir)
		return dir, s
	}
	t.Run("cut short", func(t *testing.T) {
		dir, s := build(t)
		info, _ := os.Stat(s[1].path)
		os.Truncate(s[1].path, info.Size()-3)
		if _, _, err := open(t, dir, Options{}); !errors.Is(err, ErrDamaged) {
			t.Fatal(err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		dir, s := build(t)
		os.Remove(s[1].path)
		if _, _, err := open(t, dir, Options{}); !errors.Is(err, ErrDamaged) {
			t.Fatal(err)
		}
	})
}

func TestPruneKeepsWhatIsNeeded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, _, _ := open(t, dir, Options{SegmentBytes: 200})
	appendN(t, l, 60)
	if err := l.Prune(30); err != nil {
		t.Fatal(err)
	}
	if f := l.First(); f == 1 || f > 31 {
		t.Fatalf("first record is %d, want between 2 and 31", f)
	}
	first := l.First()
	l.Close()
	l, got, err := open(t, dir, Options{SegmentBytes: 200})
	if err != nil {
		t.Fatal(err)
	}
	wantRecords(t, got, first, 60)
	l.Prune(1000)
	appendN(t, l, 1)
}

func TestSecondProcessCannotOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	open(t, dir, Options{})
	if _, _, err := open(t, dir, Options{}); !errors.Is(err, ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
}

type badDisk struct {
	File
	failWrite, failSync bool
}

func (b *badDisk) Write(p []byte) (int, error) {
	if b.failWrite {
		n, _ := b.File.Write(p[:len(p)/2]) // a full disk often writes a part
		return n, errors.New("disk full")
	}
	return b.File.Write(p)
}

func (b *badDisk) Sync() error {
	if b.failSync {
		return errors.New("sync failed")
	}
	return b.File.Sync()
}

func TestNothingIsWrittenAfterAnError(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"write", "sync"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			disk := &badDisk{}
			l, _, _ := open(t, dir, Options{WrapFile: func(f File) File { disk.File = f; return disk }})
			appendN(t, l, 3)
			disk.failWrite, disk.failSync = kind == "write", kind == "sync"
			if err := l.Append([]Record{{4, data(4)}}); err == nil {
				t.Fatal("expected an error")
			}
			disk.failWrite, disk.failSync = false, false
			if err := l.Append([]Record{{4, data(4)}}); err == nil {
				t.Fatal("the log must stay stopped after an error")
			}
			l.Close()
			_, got, err := open(t, dir, Options{})
			if err != nil {
				t.Fatal(err)
			}
			wantRecords(t, got[:3], 1, 3)
		})
	}
}

func TestSnapshotFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, seq := range []uint64{5, 100, 20} {
		if err := WriteSnapshot(dir, seq, data(seq)); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "snap-00000000000000000200.json.tmp"), []byte("half"), 0o644)
	if s, _ := Snapshots(dir); fmt.Sprint(s) != "[5 20 100]" {
		t.Fatal(s)
	}
	if b, err := ReadSnapshot(dir, 20); err != nil || !bytes.Equal(b, data(20)) {
		t.Fatal(b, err)
	}
	b, _ := os.ReadFile(snapshotPath(dir, 20))
	for i := range b {
		c := bytes.Clone(b)
		c[i] ^= 0x01
		os.WriteFile(snapshotPath(dir, 20), c, 0o644)
		if _, err := ReadSnapshot(dir, 20); !errors.Is(err, ErrDamaged) {
			t.Fatalf("byte %d: damage was not noticed: %v", i, err)
		}
	}
}
