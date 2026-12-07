package skills

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Consumer owns local preparation records, never catalog selection or installation.
type Consumer struct {
	directory string
	adapter   Adapter
	approvals ApprovalVerifier
}

// Open configures a consumer without supplying any default external supplier.
func Open(directory string, adapter Adapter, approvals ApprovalVerifier) (*Consumer, error) {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) == "/" || noRedirect(directory) != nil {
		return nil, errors.New("choose a direct absolute skills state directory outside the kitchen home")
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, errors.New("cannot create skills state directory")
	}
	return &Consumer{directory: filepath.Clean(directory), adapter: adapter, approvals: approvals}, nil
}

func (c *Consumer) lock(home string) (*os.File, string, error) {
	if !filepath.IsAbs(home) || home == "/" || home != filepath.Clean(home) || noRedirect(home) != nil {
		return nil, "", errors.New("repair the designated home or remove its redirects")
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return nil, "", errors.New("prepare the designated home before skills synchronization")
	}
	rel, err := filepath.Rel(home, c.directory)
	if err != nil || filepath.IsLocal(rel) || rel == "." {
		return nil, "", errors.New("skills state must be outside the shared home")
	}
	if noRedirect(c.directory) != nil {
		return nil, "", errors.New("repair skills state directory redirects")
	}
	key := filepath.Join(c.directory, digest([]byte(home)))
	fd, err := syscall.Open(key+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, "", errors.New("cannot acquire preparation ownership")
	}
	f := os.NewFile(uintptr(fd), "skills-lock")
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, "", errors.New("skills synchronization is owned by another process; wait and reconcile before retrying")
	}
	return f, key + ".json", nil
}

func load(path string) (Record, error) {
	var r Record
	if noRedirect(path) != nil {
		return r, errors.New("unsafe preparation state path")
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, errors.New("cannot read skills preparation state; inspect retained records")
	}
	if err := decode(b, &r); err != nil {
		return r, errors.New("cannot decode skills preparation state; inspect retained records")
	}
	if r.Current.State == "in-progress" {
		r.Current.State = "interrupted"
		r.Current.Reason = "completion is unknown after interruption"
		r.Current.Repair = repairPrerequisites
		r.Current.Partial = "managed files may be partially synchronized; supplier inspection is required"
	}
	return r, nil
}

func save(path string, r Record) error {
	if noRedirect(path) != nil {
		return errors.New("unsafe preparation state path")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return errors.New("cannot encode preparation state")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".preparation-*")
	if err != nil {
		return errors.New("cannot persist preparation hold")
	}
	temp := f.Name()
	defer os.Remove(temp)
	_, writeErr := f.Write(b)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return errors.New("cannot persist preparation hold")
	}
	if err := os.Rename(temp, path); err != nil {
		return errors.New("cannot commit preparation hold")
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.New("cannot open preparation state directory")
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return errors.New("cannot make preparation hold durable")
	}
	return nil
}

// Status reads the persisted hold. A vanished writer never establishes completion.
func (c *Consumer) Status(home string) (Record, error) {
	lock, path, err := c.lock(home)
	if err != nil {
		return Record{}, err
	}
	defer lock.Close()
	r, err := load(path)
	if err != nil {
		return r, err
	}
	if r.Current.State == "ready" {
		inv := Invocation{Attempt: r.Current.ID, Home: home, Identity: r.Current.Identity}
		if r.Current.Planned == nil || !r.Current.Verified || r.Current.Installation == nil {
			r.Current.State = "failed"
		} else {
			inv.Artifact = *r.Current.Planned
			if !validateInstallation(inv, SyncResult{Status: "complete", Installation: r.Current.Installation}, nil) {
				r.Current.State = "failed"
			}
		}
		if r.Current.State != "ready" {
			r.Current.Stage = "installation"
			r.Current.Reason = "installed evidence no longer matches the approved attempt"
			r.Current.Repair = repairPrerequisites
		}
	}
	if r.Current.ID != "" {
		if err := save(path, r); err != nil {
			return r, err
		}
	}
	return r, nil
}
