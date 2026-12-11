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

// FSStore is a read-only ObjectStore over a directory of the local filesystem, for an archive kept with the
// layout of the bucket (for example the bucket itself, mounted with Cloud Storage FUSE). The name of an
// object is the one a local Location under the root gives (Location.ObjectName): the absolute path of its
// file without the leading slash.
//
// Every read is confined to the root directory: a name outside it is refused, and so is a file reached
// through a symbolic link that leaves the root (as its last component or as a directory on the way), so a
// link planted in the archive cannot make the reader open another file of the host. The confinement is
// the one of os.Root, which holds against a path being replaced while it is resolved. A link that stays
// inside the root is followed.
//
// Unlike a bucket, a directory is not write-once and its files do not appear atomically: a run can be seen
// while it is still being copied. Readers must take the manifest as the integrity check (Download does),
// not as a marker that the run is complete.
type FSStore struct {
	// prefix is the Prefix of the root location; dir is the root directory.
	prefix string
	dir    string
}

// NewFSStore returns the read-only store of the local archive rooted at root, which must be a local
// location (ParseLocation): the archive base, or a run served on its own. The directory need not exist
// yet: until it does, every object is reported as missing.
func NewFSStore(root Location) (*FSStore, error) {
	if !root.IsLocal() {
		return nil, fmt.Errorf("%s is not a local archive location", root)
	}
	return &FSStore{prefix: root.Prefix, dir: string(filepath.Separator) + filepath.FromSlash(root.Prefix)}, nil
}

// OpenLocal returns the store of the local archive rooted at root with a no-op close function, the
// counterpart of Open for a local Location.
func OpenLocal(root Location) (ObjectStore, func() error, error) {
	store, err := NewFSStore(root)
	if err != nil {
		return nil, nil, err
	}
	return store, func() error { return nil }, nil
}

// relPath returns the path of an object relative to the root. It refuses a name that is not a clean relative
// path under the root, so a name cannot point outside it.
func (s *FSStore) relPath(name string) (string, error) {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return "", fmt.Errorf("invalid object name %q", name)
	}
	rel, ok := strings.CutPrefix(name, s.prefix+"/")
	if !ok || rel == "" {
		return "", fmt.Errorf("invalid object name %q: outside the archive root %s", name, s.dir)
	}
	return filepath.FromSlash(rel), nil
}

// open opens the file of an object through an os.Root of the root directory, which refuses to leave it. The
// root is opened for each call and not kept: a handle kept open would go stale if the directory is a mount
// that is mounted again. A missing file, or a missing root, is ErrObjectNotExist.
func (s *FSStore) open(name string) (*os.File, error) {
	rel, err := s.relPath(name)
	if err != nil {
		return nil, err
	}
	p := filepath.Join(s.dir, rel)
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", p, ErrObjectNotExist)
		}
		return nil, fmt.Errorf("open the archive root %s: %w", s.dir, err)
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", p, ErrObjectNotExist)
		}
		return nil, fmt.Errorf("read %s (inside the archive root %s only): %w", p, s.dir, err)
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

// Attrs implements ObjectStore with the size of the file. A file has no stored checksum and no custom
// metadata: CRC32C and Metadata are left empty (the SHA-256 of a file comes from the manifest).
func (s *FSStore) Attrs(_ context.Context, name string) (ObjectAttrs, error) {
	f, err := s.open(name)
	if err != nil {
		return ObjectAttrs{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ObjectAttrs{}, fmt.Errorf("stat %s: %w", f.Name(), err)
	}
	return ObjectAttrs{Size: info.Size()}, nil
}

// NewReader implements ObjectStore: it opens the file, confined to the root.
func (s *FSStore) NewReader(_ context.Context, name string) (io.ReadCloser, error) {
	return s.open(name)
}

// Create implements ObjectStore: a local archive is read-only, so it always fails with ErrReadOnlyStore.
func (s *FSStore) Create(_ context.Context, name string, _ io.Reader, _ uint32, _ map[string]string) error {
	return fmt.Errorf("create %s: %w", name, ErrReadOnlyStore)
}

// CanCreateObjects implements ObjectStore: never.
func (s *FSStore) CanCreateObjects(context.Context) (bool, error) {
	return false, nil
}
