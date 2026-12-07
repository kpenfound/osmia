// Package localstate persists kitchen bookkeeping outside execution directories.
package localstate

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// File holds exclusive ownership of one durable local record.
type File struct {
	lock *os.File
	path string
}

// Direct refuses symlinks in a destination and its ancestors.
func Direct(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) == "/" {
		return errors.New("choose a direct absolute local state path")
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return errors.New("local state path is redirected; inspect before retrying")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

// Open locks a hashed bookkeeping key without exposing it in execution paths.
// Record reads and writes wait for an existing writer to release ownership.
func Open(directory, key string) (*File, error) {
	return open(directory, key, false)
}

// TryOpen refuses an existing writer instead of waiting for it.
func TryOpen(directory, key string) (*File, error) { return open(directory, key, true) }

func open(directory, key string, nonblocking bool) (*File, error) {
	if err := Direct(directory); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(key))
	base := filepath.Join(directory, hex.EncodeToString(sum[:]))
	fd, err := syscall.Open(base+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), "local-state-lock")
	flags := syscall.LOCK_EX
	if nonblocking {
		flags |= syscall.LOCK_NB
	}
	if err := syscall.Flock(fd, flags); err != nil {
		lock.Close()
		return nil, errors.New("local record is busy; wait for its existing writer")
	}
	return &File{lock: lock, path: base + ".json"}, nil
}

// Close releases ownership without affecting any execution.
func (f *File) Close() error {
	unlockErr := syscall.Flock(int(f.lock.Fd()), syscall.LOCK_UN)
	return errors.Join(unlockErr, f.lock.Close())
}

// Load decodes a record; an absent record leaves the destination unchanged.
func (f *File) Load(destination any) error {
	if err := Direct(f.path); err != nil {
		return err
	}
	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, destination)
}

// Save atomically commits a record and synchronizes its parent directory.
func (f *File) Save(value any) error {
	if err := Direct(f.path); err != nil {
		return err
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(f.path), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(b)
	syncErr := temp.Sync()
	closeErr := temp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), f.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(f.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Name creates a neutral local name unrelated to an order or factory identity.
func Name() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
