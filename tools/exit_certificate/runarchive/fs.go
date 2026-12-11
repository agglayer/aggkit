package runarchive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ErrReadOnlyStore is returned by the Create of a store that cannot be written to (FSStore).
var ErrReadOnlyStore = errors.New("the archive store is read-only")

// FSStore is a read-only ObjectStore over the local filesystem, for an archive kept in a directory with the
// layout of the bucket (for example the bucket itself, mounted with Cloud Storage FUSE). The name of an
// object is the absolute path of its file without the leading slash, which is what a local Location gives
// (Location.ObjectName).
//
// Unlike a bucket, a directory is not write-once and its files do not appear atomically: a run can be seen
// while it is still being copied. Readers must take the manifest as the integrity check (Download does),
// not as a marker that the run is complete.
type FSStore struct{}

// NewFSStore returns the read-only store of the local filesystem.
func NewFSStore() *FSStore {
	return &FSStore{}
}

// OpenLocal returns the store of the local filesystem with a no-op close function, the counterpart of Open
// for a local Location.
func OpenLocal() (ObjectStore, func() error, error) {
	return NewFSStore(), func() error { return nil }, nil
}

// filePath returns the file an object name stands for. It refuses a name that is not a clean relative path,
// so a name cannot point outside the location it was built from.
func (s *FSStore) filePath(name string) (string, error) {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return "", fmt.Errorf("invalid object name %q", name)
	}
	return string(filepath.Separator) + filepath.FromSlash(name), nil
}

// Attrs implements ObjectStore with the size of the file. A file has no stored checksum and no custom
// metadata: CRC32C and Metadata are left empty (the SHA-256 of a file comes from the manifest).
func (s *FSStore) Attrs(_ context.Context, name string) (ObjectAttrs, error) {
	p, err := s.filePath(name)
	if err != nil {
		return ObjectAttrs{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ObjectAttrs{}, fmt.Errorf("%s: %w", p, ErrObjectNotExist)
		}
		return ObjectAttrs{}, fmt.Errorf("stat %s: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		return ObjectAttrs{}, fmt.Errorf("stat %s: not a regular file", p)
	}
	return ObjectAttrs{Size: info.Size()}, nil
}

// NewReader implements ObjectStore: it opens the file.
func (s *FSStore) NewReader(_ context.Context, name string) (io.ReadCloser, error) {
	p, err := s.filePath(name)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", p, ErrObjectNotExist)
		}
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat %s: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("read %s: not a regular file", p)
	}
	return f, nil
}

// Create implements ObjectStore: a local archive is read-only, so it always fails with ErrReadOnlyStore.
func (s *FSStore) Create(_ context.Context, name string, _ io.Reader, _ uint32, _ map[string]string) error {
	return fmt.Errorf("create %s: %w", name, ErrReadOnlyStore)
}

// CanCreateObjects implements ObjectStore: never.
func (s *FSStore) CanCreateObjects(context.Context) (bool, error) {
	return false, nil
}
