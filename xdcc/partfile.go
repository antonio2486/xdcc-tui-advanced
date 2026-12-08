package xdcc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A download of <dir>/<name> uses three helper files (see
// docs/DESIGN-resume-and-source-selection.md §5.2):
//
//	<name>.part       bytes received so far
//	<name>.part.json  metadata (Sidecar), written atomically
//	<name>.part.lock  flock-ed for the whole life of the download
//
// flock (not fcntl) is used on purpose: flock locks belong to the open file
// description, so two opens of the lock file conflict even within one process.

// Sidecar is the metadata stored next to a .part file.
type Sidecar struct {
	FileName     string        `json:"file_name"`
	ExpectedSize int64         `json:"expected_size"` // from the first DCC SEND; -1 = unknown
	Created      time.Time     `json:"created"`
	Sessions     []PartSession `json:"sessions"`
}

// PartSession records one attempt (one source) on a .part file.
type PartSession struct {
	Source      string    `json:"source"`
	Started     time.Time `json:"started"`
	Ended       time.Time `json:"ended"`
	StartOffset int64     `json:"start_offset"`
	Bytes       int64     `json:"bytes"`
	AvgBps      float64   `json:"avg_bps"`
	Result      string    `json:"result"` // completed | interrupted | failed
}

// ErrLocked is returned when another process (or request) is downloading the file.
type ErrLocked struct{ PID string }

func (e *ErrLocked) Error() string {
	return fmt.Sprintf("already being downloaded by another process (PID %s)", e.PID)
}

// ErrNoMetadata is returned for a .part file without a valid sidecar.
var ErrNoMetadata = errors.New("found .part without metadata; use --restart to overwrite it")

// PartFile is a locked download target.
type PartFile struct {
	Dir  string
	Name string // file name (already sanitized), the key of the helper files
	// Ext is appended to Name for the final file only, when the bot announces
	// an extension the indexed name lacks (e.g. ".mkv").
	Ext  string
	lock *os.File
}

func (p *PartFile) FinalPath() string { return filepath.Join(p.Dir, p.Name) + p.Ext }
func (p *PartFile) PartPath() string  { return filepath.Join(p.Dir, p.Name) + ".part" }
func (p *PartFile) MetaPath() string  { return p.PartPath() + ".json" }
func (p *PartFile) LockPath() string  { return p.PartPath() + ".lock" }

// AcquirePart locks the download target <dir>/<name> without blocking.
func AcquirePart(dir, name string) (*PartFile, error) {
	p := &PartFile{Dir: dir, Name: name}
	f, err := os.OpenFile(p.LockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		pid := "unknown"
		if data, rerr := os.ReadFile(p.LockPath()); rerr == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				if _, perr := strconv.Atoi(s); perr == nil {
					pid = s
				}
			}
		}
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &ErrLocked{PID: pid}
		}
		return nil, err
	}
	// informational only
	f.Truncate(0)
	f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	p.lock = f
	return p, nil
}

// Release closes the lock without removing anything (used on interrupt/failure).
func (p *PartFile) Release() {
	if p.lock != nil {
		p.lock.Close()
		p.lock = nil
	}
}

// State returns the current .part size and its metadata.
// No .part: offset 0 and nil metadata (a stale sidecar is removed).
// A .part without valid metadata: ErrNoMetadata.
func (p *PartFile) State() (int64, *Sidecar, error) {
	fi, err := os.Stat(p.PartPath())
	if errors.Is(err, os.ErrNotExist) {
		os.Remove(p.MetaPath()) // stale sidecar without .part
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	meta, err := p.ReadMeta()
	if err != nil {
		return fi.Size(), nil, ErrNoMetadata
	}
	return fi.Size(), meta, nil
}

// ReadMeta reads the sidecar.
func (p *PartFile) ReadMeta() (*Sidecar, error) {
	data, err := os.ReadFile(p.MetaPath())
	if err != nil {
		return nil, err
	}
	m := &Sidecar{}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, err
	}
	return m, nil
}

// WriteMeta writes the sidecar atomically.
func (p *PartFile) WriteMeta(m *Sidecar) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.MetaPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.MetaPath())
}

// Discard removes the .part and its metadata (--restart).
func (p *PartFile) Discard() error {
	if err := os.Remove(p.PartPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	os.Remove(p.MetaPath())
	return nil
}

// Finalize turns a complete (already fsync-ed and closed) .part into the final
// file, in the order required by the design: rename, remove metadata, remove
// lock file, close the lock. It never overwrites an existing final file.
func (p *PartFile) Finalize() error {
	if _, err := os.Stat(p.FinalPath()); err == nil {
		return fmt.Errorf("%s already exists, refusing to overwrite it (the complete data is in %s)", p.FinalPath(), p.PartPath())
	}
	if err := os.Rename(p.PartPath(), p.FinalPath()); err != nil {
		return err
	}
	os.Remove(p.MetaPath())
	os.Remove(p.LockPath())
	p.Release()
	return nil
}
