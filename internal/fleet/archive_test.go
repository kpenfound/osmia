package fleet

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestViewArchiveCannotRedirectWrites(t *testing.T) {
	outside := t.TempDir()
	link := func(name, target string) tar.Header {
		return tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target}
	}
	file := func(name string) tar.Header {
		return tar.Header{Name: name, Typeflag: tar.TypeReg}
	}
	for name, entries := range map[string][]tar.Header{
		"absolute":          {link("skills", outside)},
		"parent":            {link("skills", "../outside")},
		"chain":             {link("a/up", ".."), link("a/out", "up/../outside")},
		"file through link": {link("skills", outside), file("skills/created")},
		"link through link": {link("skills", outside), link("skills/created", "README")},
		"alias":             {link("skills", "safe"), file("skills/created")},
		"Git config":        {file(".git/config")},
		"nested repository": {file("project/.Git/index")},
		"metadata":          {link("skills", ".git"), file("skills/config")},
		"unclean":           {file("skills/../.git/config")},
		"hardlink":          {{Name: "skills", Typeflag: tar.TypeLink, Linkname: "README"}},
	} {
		t.Run(name, func(t *testing.T) {
			var data bytes.Buffer
			zip := gzip.NewWriter(&data)
			archive := tar.NewWriter(zip)
			for _, entry := range entries {
				if err := archive.WriteHeader(&entry); err != nil {
					t.Fatal(err)
				}
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			if err := zip.Close(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := Unpack(&data, dir); err == nil {
				t.Error("accepted an unsafe view")
			}
			for _, path := range []string{filepath.Join(outside, "created"), filepath.Join(dir, ".git", "config")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("unexpected archive write at %s: %v", path, err)
				}
			}
		})
	}
}
