package fleet

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kpenfound/osmia/internal/workspace"
)

const maxFile = 256 << 20

// Pack writes directories, regular files and symbolic links to a gzipped
// tar without following links or including version control metadata.
func Pack(dir string, w io.Writer) error {
	return pack(dir, w, false)
}

func pack(dir string, w io.Writer, withGit bool) error {
	zip := gzip.NewWriter(w)
	archive := tar.NewWriter(zip)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return err
		}
		if strings.EqualFold(d.Name(), ".git") && !(withGit && rel == ".git" && d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return archive.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel) + "/", Typeflag: tar.TypeDir, Mode: 0700})
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return archive.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Typeflag: tar.TypeSymlink, Linkname: link})
		case info.Mode().IsRegular():
			if err := archive.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()), Size: info.Size()}); err != nil {
				return err
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = io.Copy(archive, file)
			return err
		}
		return nil
	})
	return errors.Join(err, archive.Close(), zip.Close())
}

// Unpack replaces the contents of dir, preserving version control metadata.
// It installs links after all file writes and refuses links outside the view.
func Unpack(r io.Reader, dir string) error {
	return unpack(r, dir, false)
}

func unpack(r io.Reader, dir string, withGit bool) error {
	zip, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if !withGit && entry.Name() == ".git" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var links []*tar.Header
	archive := tar.NewReader(zip)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(filepath.FromSlash(name)) {
			return fmt.Errorf("the archive holds %q, which may not be unpacked", header.Name)
		}
		metadata := withGit && (name == ".git" || strings.HasPrefix(name, ".git/"))
		if metadata && header.Typeflag == tar.TypeSymlink {
			return fmt.Errorf("the repository holds a symbolic link at %q", name)
		}
		for i, part := range strings.Split(name, "/") {
			if strings.EqualFold(part, ".git") && !(metadata && i == 0) {
				return fmt.Errorf("the archive holds version control metadata at %q", header.Name)
			}
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			links = append(links, header)
		case tar.TypeReg:
			if !metadata && header.Size > maxFile {
				return fmt.Errorf("%s is larger than a view may hold", header.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(header.Mode)&0700|0600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(file, io.LimitReader(archive, header.Size)); err != nil {
				file.Close()
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the archive holds %q, which is not a regular file, directory or symbolic link", header.Name)
		}
	}
	if _, err := io.Copy(io.Discard, zip); err != nil {
		return err
	}
	for _, link := range links {
		if err := os.Symlink(link.Linkname, filepath.Join(dir, filepath.FromSlash(link.Name))); err != nil {
			return err
		}
	}
	if len(links) == 0 {
		return nil
	}
	return workspace.CheckViewLinks(dir)
}
