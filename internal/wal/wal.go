// Package wal is a write-ahead log: an append-only list of records on disk.
//
// The log is split into segment files named after their first record. Each
// record is
//
//	length  uint32  size of the data
//	crc     uint32  CRC-32C of seq and data
//	seq     uint64  one more than the record before it
//	data    bytes
//
// It does not know what the data means.
package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	magic      = "SXWAL001"
	headerSize = len(magic) + 8 // magic and first sequence number
	recordHead = 16
	// MaxData is the largest data in one record.
	MaxData = 64 << 10
)

var (
	// ErrDamaged means a record that is not the last one cannot be read.
	// Skipping it would silently lose confirmed orders, so the log won't open.
	ErrDamaged = errors.New("log is damaged")
	// ErrLocked means another process is using this folder.
	ErrLocked = errors.New("data folder is in use by another process")
	errBroken = errors.New("log stopped after an earlier write error")
	castagnol = crc32.MakeTable(crc32.Castagnoli)
)

// Record is one entry in the log.
type Record struct {
	Seq  uint64
	Data []byte
}

// File is the part of os.File used for writing. Tests replace it to fail.
type File interface {
	io.Writer
	Sync() error
	Close() error
}

// Options changes how a log behaves. The zero value is fine.
type Options struct {
	SegmentBytes int64 // start a new file after this size, default 16 MiB
	WrapFile     func(File) File
}

type segment struct {
	path  string
	first uint64
}

// Log is an open log. Append must not be called from two goroutines at once.
type Log struct {
	dir  string
	opts Options
	lock io.Closer
	last uint64
	file File
	size int64
	buf  []byte
	err  error // first write error, after which nothing else is written

	mu       sync.Mutex // guards segments
	segments []segment

	// TornBytes is how much of an incomplete last record Open removed.
	TornBytes int64
}

// Open checks every record, passes each to fn in order, and gets ready to
// append. next is the first sequence number to use if the log is empty.
func Open(dir string, next uint64, opts Options, fn func(Record) error) (*Log, error) {
	if opts.SegmentBytes <= 0 {
		opts.SegmentBytes = 16 << 20
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	l := &Log{dir: dir, opts: opts, lock: lock}
	if err := l.load(next, fn); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// lockDir waits a moment, because a killed process can take a little time to
// let go of its files.
func lockDir(dir string) (io.Closer, error) {
	path := filepath.Join(dir, "LOCK")
	for try := 0; ; try++ {
		c, err := lockFile(path)
		if err == nil {
			return c, nil
		}
		if try == 30 {
			return nil, fmt.Errorf("%w: %s (%v)", ErrLocked, dir, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func segmentName(first uint64) string { return fmt.Sprintf("wal-%020d.log", first) }

func listSegments(dir string) ([]segment, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []segment
	for _, e := range entries {
		num, ok := strings.CutPrefix(e.Name(), "wal-")
		if !ok {
			continue
		}
		if num, ok = strings.CutSuffix(num, ".log"); !ok {
			continue // a leftover temporary file or saved torn bytes
		}
		first, err := strconv.ParseUint(num, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: unexpected file %s", ErrDamaged, e.Name())
		}
		out = append(out, segment{filepath.Join(dir, e.Name()), first})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].first < out[j].first })
	return out, nil
}

func (l *Log) load(next uint64, fn func(Record) error) error {
	segments, err := listSegments(l.dir)
	if err != nil {
		return err
	}
	l.segments = segments
	if len(segments) == 0 {
		l.last = next - 1
		return l.startSegment()
	}
	l.last = segments[0].first - 1
	for i, s := range segments {
		if err := l.loadSegment(s, i == len(segments)-1, fn); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(segments[len(segments)-1].path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.setFile(f, info.Size())
	return nil
}

func (l *Log) loadSegment(s segment, isLast bool, fn func(Record) error) error {
	b, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	name := filepath.Base(s.path)
	if s.first != l.last+1 {
		return fmt.Errorf("%w: %s should start at record %d, so a file is missing", ErrDamaged, name, l.last+1)
	}
	// Segments are created complete and then renamed, so even a crash cannot
	// leave a bad header.
	if len(b) < headerSize || string(b[:len(magic)]) != magic || binary.LittleEndian.Uint64(b[len(magic):]) != s.first {
		return fmt.Errorf("%w: %s has a bad header", ErrDamaged, name)
	}
	off := headerSize
	for off < len(b) {
		r, n := parse(b[off:], l.last+1, 0)
		if n == 0 {
			if !isLast {
				return fmt.Errorf("%w: record %d in %s at byte %d is unreadable, and newer files follow it", ErrDamaged, l.last+1, name, off)
			}
			if later, at := findRecord(b, off+1, l.last+1); at > 0 {
				return fmt.Errorf("%w: record %d in %s at byte %d is unreadable, but record %d after it is fine", ErrDamaged, l.last+1, name, off, later)
			}
			return l.cutTail(s.path, b, off)
		}
		if err := fn(r); err != nil {
			return fmt.Errorf("record %d in %s: %w", r.Seq, name, err)
		}
		l.last = r.Seq
		off += n
	}
	return nil
}

// parse reads the record at the start of b. Its number must be from seq to
// seq+slack. It returns size 0 if there is no such record.
func parse(b []byte, seq, slack uint64) (Record, int) {
	if len(b) < recordHead {
		return Record{}, 0
	}
	size := int(binary.LittleEndian.Uint32(b))
	got := binary.LittleEndian.Uint64(b[8:])
	if size > MaxData || size > len(b)-recordHead || got < seq || got > seq+slack {
		return Record{}, 0
	}
	if crc32.Checksum(b[8:recordHead+size], castagnol) != binary.LittleEndian.Uint32(b[4:]) {
		return Record{}, 0
	}
	return Record{Seq: got, Data: b[recordHead : recordHead+size : recordHead+size]}, recordHead + size
}

// findRecord looks for any intact record after a bad spot. If there is one,
// the bad spot is damage in the middle and not an unfinished last write.
func findRecord(b []byte, from int, seq uint64) (uint64, int) {
	for off := from; off+recordHead <= len(b); off++ {
		if r, n := parse(b[off:], seq, uint64(len(b))); n > 0 {
			return r.Seq, off
		}
	}
	return 0, 0
}

// cutTail removes an unfinished last record. The bytes are kept in a separate
// file, so that nothing is ever thrown away without a trace.
func (l *Log) cutTail(path string, b []byte, off int) error {
	l.TornBytes = int64(len(b) - off)
	if err := os.WriteFile(fmt.Sprintf("%s.torn-%d", path, off), b[off:], 0o644); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(int64(off)), f.Sync()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (l *Log) setFile(f File, size int64) {
	if l.opts.WrapFile != nil {
		f = l.opts.WrapFile(f)
	}
	l.file, l.size = f, size
}

// startSegment creates the next file under a temporary name, syncs it, and
// only then gives it its real name.
func (l *Log) startSegment() error {
	first := l.last + 1
	path := filepath.Join(l.dir, segmentName(first))
	header := binary.LittleEndian.AppendUint64([]byte(magic), first)
	if err := WriteFileAtomic(path, header); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if l.file != nil {
		if err := l.file.Close(); err != nil {
			f.Close()
			return err
		}
	}
	l.setFile(f, int64(len(header)))
	l.mu.Lock()
	l.segments = append(l.segments, segment{path, first})
	l.mu.Unlock()
	return nil
}

// Append writes records with one write and one sync. When it returns nil they
// are safely on disk. After any error the log refuses further writes: the disk
// may hold part of the data, and a failed sync must not be retried.
func (l *Log) Append(records []Record) error {
	if l.err != nil {
		return l.err
	}
	if len(records) == 0 {
		return nil
	}
	l.buf = l.buf[:0]
	next := l.last
	for _, r := range records {
		next++
		if r.Seq != next {
			return l.fail(fmt.Errorf("record %d appended after %d", r.Seq, next-1))
		}
		if len(r.Data) > MaxData {
			return l.fail(fmt.Errorf("record %d has %d bytes, the limit is %d", r.Seq, len(r.Data), MaxData))
		}
		start := len(l.buf)
		l.buf = binary.LittleEndian.AppendUint32(l.buf, uint32(len(r.Data)))
		l.buf = append(l.buf, 0, 0, 0, 0)
		l.buf = binary.LittleEndian.AppendUint64(l.buf, r.Seq)
		l.buf = append(l.buf, r.Data...)
		binary.LittleEndian.PutUint32(l.buf[start+4:], crc32.Checksum(l.buf[start+8:], castagnol))
	}
	if l.size >= l.opts.SegmentBytes {
		if err := l.startSegment(); err != nil {
			return l.fail(err)
		}
	}
	if _, err := l.file.Write(l.buf); err != nil {
		return l.fail(err)
	}
	if err := l.file.Sync(); err != nil {
		return l.fail(err)
	}
	l.size += int64(len(l.buf))
	l.last = next
	return nil
}

func (l *Log) fail(err error) error {
	l.err = fmt.Errorf("%w: %w", errBroken, err)
	return err
}

// Last is the number of the newest record, or one less than the first number
// to be used if there are none.
func (l *Log) Last() uint64 { return l.last }

// First is the number of the oldest record that is still kept.
func (l *Log) First() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.segments[0].first
}

// Prune deletes files that only hold records up to and including seq. The
// newest file always stays. It may be called while Append is running.
func (l *Log) Prune(seq uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.segments) > 1 && l.segments[1].first <= seq+1 {
		if err := os.Remove(l.segments[0].path); err != nil {
			return err
		}
		l.segments = l.segments[1:]
	}
	return nil
}

// Close closes the file and unlocks the folder.
func (l *Log) Close() error {
	var err error
	if l.file != nil {
		err = l.file.Close()
		l.file = nil
	}
	if l.err == nil {
		l.err = errors.New("log is closed")
	}
	if l.lock != nil {
		err = errors.Join(err, l.lock.Close())
		l.lock = nil
	}
	return err
}

// WriteFileAtomic writes a temporary file, syncs it and renames it, so that
// the name only ever refers to a complete file.
func WriteFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// FirstRecord is the number of the oldest record kept in a folder, or 0 if
// there is no log yet.
func FirstRecord(dir string) (uint64, error) {
	segments, err := listSegments(dir)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(segments) == 0) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return segments[0].first, nil
}
