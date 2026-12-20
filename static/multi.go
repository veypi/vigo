//
// multi.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package static

import (
	"errors"
	"io/fs"
	"sort"
)

// multiFS is a read-only union file system that searches through layers in order.
type multiFS struct {
	layers []fs.FS
}

// NewMultiFS creates a read-only union file system from multiple layers.
// Layers are searched in order, first match wins; nil layers are ignored.
// Names must be valid fs.FS paths (unrooted, slash separated).
func NewMultiFS(layers ...fs.FS) fs.FS {
	valid := make([]fs.FS, 0, len(layers))
	for _, l := range layers {
		if l != nil {
			valid = append(valid, l)
		}
	}
	return &multiFS{layers: valid}
}

func validName(op, name string) error {
	if !fs.ValidPath(name) {
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	return nil
}

// ReadFile implements fs.ReadFileFS.
func (f *multiFS) ReadFile(name string) ([]byte, error) {
	if err := validName("read", name); err != nil {
		return nil, err
	}
	for _, layer := range f.layers {
		data, err := fs.ReadFile(layer, name)
		if err == nil {
			return data, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

// Open implements fs.FS.
func (f *multiFS) Open(name string) (fs.File, error) {
	if err := validName("open", name); err != nil {
		return nil, err
	}
	for _, layer := range f.layers {
		file, err := layer.Open(name)
		if err == nil {
			return file, nil
		}
		// A layer that fails for another reason (e.g. permission denied) is
		// an answer, not a miss: only "not exist" continues to the next layer.
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// ReadDir implements fs.ReadDirFS. Directory entries are merged across
// layers so WalkDir sees the same union as Open and ReadFile. First match wins.
func (f *multiFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := validName("readdir", name); err != nil {
		return nil, err
	}
	byName := make(map[string]fs.DirEntry)
	found := false
	for _, layer := range f.layers {
		entries, err := fs.ReadDir(layer, name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		found = true
		for _, entry := range entries {
			if _, exists := byName[entry.Name()]; !exists {
				byName[entry.Name()] = entry
			}
		}
	}
	if !found {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	entries := make([]fs.DirEntry, 0, len(byName))
	for _, entry := range byName {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

// Stat implements fs.StatFS.
func (f *multiFS) Stat(name string) (fs.FileInfo, error) {
	if err := validName("stat", name); err != nil {
		return nil, err
	}
	for _, layer := range f.layers {
		info, err := fs.Stat(layer, name)
		if err == nil {
			return info, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}
