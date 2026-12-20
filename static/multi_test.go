//
// multi_test.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package static

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"
)

func TestMultiFS(t *testing.T) {
	a := fstest.MapFS{
		"only-a.txt": &fstest.MapFile{Data: []byte("a"), Mode: 0o644, ModTime: time.Unix(1, 0)},
		"shared.txt": &fstest.MapFile{Data: []byte("from-a"), Mode: 0o644, ModTime: time.Unix(1, 0)},
		"dir/x.txt":  &fstest.MapFile{Data: []byte("x"), Mode: 0o644, ModTime: time.Unix(1, 0)},
	}
	b := fstest.MapFS{
		"only-b.txt": &fstest.MapFile{Data: []byte("b"), Mode: 0o644, ModTime: time.Unix(2, 0)},
		"shared.txt": &fstest.MapFile{Data: []byte("from-b"), Mode: 0o644, ModTime: time.Unix(2, 0)},
		"dir/y.txt":  &fstest.MapFile{Data: []byte("y"), Mode: 0o644, ModTime: time.Unix(2, 0)},
	}
	m := NewMultiFS(a, nil, b)

	// Union: a later layer answers what earlier layers do not have.
	if data, err := fs.ReadFile(m, "only-b.txt"); err != nil || string(data) != "b" {
		t.Errorf("ReadFile(only-b.txt) = %q, %v", data, err)
	}
	// First match wins.
	if data, err := fs.ReadFile(m, "shared.txt"); err != nil || string(data) != "from-a" {
		t.Errorf("ReadFile(shared.txt) = %q, %v, want from-a", data, err)
	}
	f, err := m.Open("shared.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	info, err := fs.Stat(m, "only-b.txt")
	if err != nil || info.Size() != 1 {
		t.Errorf("Stat(only-b.txt) = %v, %v", info, err)
	}

	// ReadDir merges directory entries; first match wins for duplicate names.
	entries, err := fs.ReadDir(m, "dir")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != "x.txt" || entries[1].Name() != "y.txt" {
		t.Errorf("ReadDir(dir) = %v, want x.txt and y.txt", entries)
	}

	// WalkDir must see the same union as ReadFile; vhtml derives its resource
	// version by walking a MultiFS whose layers own separate root directories.
	walked := make(map[string]bool)
	if err := fs.WalkDir(m, ".", func(name string, _ fs.DirEntry, err error) error {
		if err == nil {
			walked[name] = true
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"only-a.txt", "only-b.txt", "dir/x.txt", "dir/y.txt"} {
		if !walked[name] {
			t.Errorf("WalkDir missed %q: %v", name, walked)
		}
	}

	for _, name := range []string{"missing.txt", "dir/missing.txt", "nodir/x"} {
		if _, err := fs.ReadFile(m, name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadFile(%q) error = %v, want not-exist", name, err)
		}
		if _, err := fs.Stat(m, name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Stat(%q) error = %v, want not-exist", name, err)
		}
	}
	if _, err := fs.ReadDir(m, "nodir"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadDir(nodir) error = %v, want not-exist", err)
	}
	if _, err := m.Open("missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open(missing.txt) error = %v, want not-exist", err)
	}

	// Names must be valid fs paths; nothing is cleaned or rooted.
	for _, name := range []string{"/only-a.txt", "dir/../only-a.txt", "", "./only-a.txt", "dir//x.txt"} {
		if _, err := fs.ReadFile(m, name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("ReadFile(%q) error = %v, want invalid", name, err)
		}
		if _, err := m.Open(name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Open(%q) error = %v, want invalid", name, err)
		}
		if _, err := fs.Stat(m, name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Stat(%q) error = %v, want invalid", name, err)
		}
		if _, err := fs.ReadDir(m, name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("ReadDir(%q) error = %v, want invalid", name, err)
		}
	}
}

func TestMultiFSStopsOnRealError(t *testing.T) {
	a := fstest.MapFS{"a.txt": &fstest.MapFile{Data: []byte("a"), Mode: 0o644}}
	denied := &errFS{fsys: a, err: &fs.PathError{Op: "open", Path: "a.txt", Err: fs.ErrPermission}}
	m := NewMultiFS(denied, a)
	// A layer that fails for a reason other than "not exist" answers; the
	// next layer must not be consulted.
	if _, err := fs.ReadFile(m, "a.txt"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("ReadFile error = %v, want permission", err)
	}
	if _, err := m.Open("a.txt"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Open error = %v, want permission", err)
	}
	if _, err := fs.Stat(m, "a.txt"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Stat error = %v, want permission", err)
	}
	if _, err := fs.ReadDir(m, "."); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("ReadDir error = %v, want permission", err)
	}
}
