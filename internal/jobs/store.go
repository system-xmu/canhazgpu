// Package jobs stores reboot recovery records in the submitting account's home.
// Commands and environment variables must never be copied into shared Redis data.
package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/russellb/canhazgpu/internal/types"
)

const (
	Queued    = "queued"
	Running   = "running"
	Retry     = "retry"
	Finished  = "finished"
	Failed    = "failed"
	Cancelled = "cancelled"
)

var ErrTerminal = errors.New("job is already terminal")

type Options struct {
	GPUCount    int
	GPUIDs      []int
	Timeout     string
	IdleTimeout string
	Note        string
	DisplayUser string
	Nonblock    bool
	Wait        string
}

type Record struct {
	Version      int
	ID           string
	Submitted    time.Time
	Updated      time.Time
	BootID       string
	Status       string
	Executable   string
	Command      []string
	Directory    string
	Environment  []string
	Config       types.Config
	Options      Options
	Attempts     int
	LastError    string
	PID          int
	ProcessStart string
}

func (r *Record) Terminal() bool {
	return r.Status == Finished || r.Status == Failed || r.Status == Cancelled
}

func (r *Record) Recoverable(boot string) bool {
	return !r.Terminal() && (r.BootID != boot || r.Status == Retry)
}

type Store struct{ Directory string }

func Open(home string) (*Store, error) {
	machine, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return nil, err
	}
	hostID := strings.TrimSpace(string(machine))
	if len(hostID) != 32 || strings.Trim(hostID, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("invalid machine ID")
	}
	// Home directories can be shared across GPU hosts. Each machine restores
	// only the records submitted on that machine.
	dir := filepath.Join(home, ".local", "state", "canhazgpu", "jobs", hostID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for _, p := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir), dir} {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("job state path is not a directory")
		}
		if err := os.Chmod(p, 0700); err != nil {
			return nil, err
		}
	}
	return &Store{Directory: dir}, nil
}

func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func (s *Store) Path(id, suffix string) string { return filepath.Join(s.Directory, id+suffix) }

// Lock returns an exclusive lock. A nil file means another attempt owns it.
// Closing an inherited duplicate keeps the lock until the final holder closes.
func (s *Store) Lock(id string, execution bool, nonblock bool) (*os.File, error) {
	if !validID(id) {
		return nil, fmt.Errorf("invalid job ID")
	}
	suffix := ".state.lock"
	if execution {
		suffix = ".run.lock"
	}
	f, err := os.OpenFile(s.Path(id, suffix), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	flags := syscall.LOCK_EX
	if nonblock {
		flags |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), flags); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return f, nil
}

func (s *Store) Read(id string) (*Record, error) {
	if !validID(id) {
		return nil, fmt.Errorf("invalid job ID")
	}
	f, err := os.OpenFile(s.Path(id, ".json"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var r Record
	if err := json.NewDecoder(f).Decode(&r); err != nil {
		return nil, err
	}
	if r.Version != 1 || r.ID != id || len(r.Command) == 0 || !filepath.IsAbs(r.Executable) || r.BootID == "" {
		return nil, fmt.Errorf("invalid recovery record %s", id)
	}
	switch r.Status {
	case Queued, Running, Retry, Finished, Failed, Cancelled:
	default:
		return nil, fmt.Errorf("unknown recovery state %q", r.Status)
	}
	return &r, nil
}

func (s *Store) save(r *Record) error {
	r.Updated = time.Now()
	f, err := os.CreateTemp(s.Directory, ".job-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	defer func() { _ = f.Close() }()
	if err := json.NewEncoder(f).Encode(r); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), s.Path(r.ID, ".json")); err != nil {
		return err
	}
	dir, err := os.Open(s.Directory)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func (s *Store) Create(r *Record) error {
	lock, err := s.Lock(r.ID, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if _, err := os.Lstat(s.Path(r.ID, ".json")); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("recovery record already exists or is inaccessible")
	}
	r.Version = 1
	return s.save(r)
}

// Change serializes transitions against cancellation. Only explicit manual
// retries can reopen a terminal record.
func (s *Store) Change(id string, reopen bool, change func(*Record)) error {
	lock, err := s.Lock(id, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	r, err := s.Read(id)
	if err != nil {
		return err
	}
	if r.Terminal() && !reopen {
		return ErrTerminal
	}
	change(r)
	return s.save(r)
}

func (s *Store) List() ([]*Record, error) {
	files, err := os.ReadDir(s.Directory)
	if err != nil {
		return nil, err
	}
	var records []*Record
	var failures []error
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		r, err := s.Read(strings.TrimSuffix(f.Name(), ".json"))
		if err != nil {
			failures = append(failures, fmt.Errorf("read %s: %w", f.Name(), err))
			continue
		}
		records = append(records, r)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Submitted.Before(records[j].Submitted) })
	return records, errors.Join(failures...)
}

func (s *Store) Find(ref string) (*Record, error) {
	if len(ref) < types.TaskShortIDLength {
		return nil, fmt.Errorf("job ID needs at least %d characters", types.TaskShortIDLength)
	}
	records, err := s.List()
	var match *Record
	for _, r := range records {
		if strings.HasPrefix(r.ID, ref) {
			if match != nil {
				return nil, fmt.Errorf("ambiguous job ID %q", ref)
			}
			match = r
		}
	}
	if match == nil {
		if err != nil {
			return nil, err
		}
		return nil, os.ErrNotExist
	}
	return match, nil
}

func BootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if !validID(id) {
		return "", fmt.Errorf("invalid boot ID")
	}
	return id, nil
}

// ProcessStart distinguishes a still-live attempt from a reused PID.
func ProcessStart(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	end := strings.LastIndexByte(string(b), ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(string(b)[end+1:])
	if len(fields) < 20 || fields[0] == "Z" {
		return ""
	}
	return fields[19]
}
