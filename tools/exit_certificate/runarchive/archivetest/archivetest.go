// Package archivetest holds test helpers for code that uses a runarchive.ObjectStore.
package archivetest

import (
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/mocks"
	"github.com/stretchr/testify/mock"
)

// Modes of the directories and files WriteDir creates.
const (
	dirPermissions  = 0o755
	filePermissions = 0o600
)

// Objects is the content behind a store built by NewStore: object name → bytes, plus the names created
// through the store, in order.
type Objects struct {
	mu       sync.Mutex
	Data     map[string][]byte
	Metadata map[string]map[string]string
	Creates  []string
	// DenyCreate and CanCreateErr set the answer of CanCreateObjects: no permission, or the error of a store
	// that cannot say. By default the caller is allowed to create objects.
	DenyCreate   bool
	CanCreateErr error
}

// Get returns the content of an object.
func (o *Objects) Get(name string) ([]byte, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	d, ok := o.Data[name]
	return d, ok
}

// Delete removes an object, as a test needs to simulate an incomplete or damaged run (the real store is
// write-once), and returns its content.
func (o *Objects) Delete(name string) []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	d := o.Data[name]
	delete(o.Data, name)
	delete(o.Metadata, name)
	return d
}

// WriteDir writes the objects under the prefix of loc as files of dir, with the layout a local archive has
// (what mounting the bucket would show): the object "<prefix>/<rel>" becomes dir/<rel>. Objects that skip
// reports true for (by rel) are left out, to build a run that is still being copied. It returns the rels
// written.
func (o *Objects) WriteDir(t *testing.T, loc runarchive.Location, dir string, skip func(rel string) bool) []string {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	var written []string
	for name, data := range o.Data {
		rel, ok := strings.CutPrefix(name, loc.Prefix+"/")
		if !ok || (skip != nil && skip(rel)) {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), dirPermissions); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, data, filePermissions); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		written = append(written, rel)
	}
	return written
}

// NewStore returns an ObjectStore mock whose calls read and write objs, with the write-once semantics of
// the real store (Create never overwrites) and its CRC32C check on upload.
func NewStore(t *testing.T, objs *Objects) *mocks.ObjectStore {
	t.Helper()
	if objs.Data == nil {
		objs.Data = map[string][]byte{}
	}
	if objs.Metadata == nil {
		objs.Metadata = map[string]map[string]string{}
	}
	store := mocks.NewObjectStore(t)
	store.EXPECT().Attrs(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, name string) (runarchive.ObjectAttrs, error) {
			d, ok := objs.Get(name)
			if !ok {
				return runarchive.ObjectAttrs{}, runarchive.ErrObjectNotExist
			}
			objs.mu.Lock()
			defer objs.mu.Unlock()
			return runarchive.ObjectAttrs{Size: int64(len(d)), CRC32C: CRC32C(d), Metadata: objs.Metadata[name]}, nil
		}).Maybe()
	store.EXPECT().NewReader(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, name string) (io.ReadCloser, error) {
			d, ok := objs.Get(name)
			if !ok {
				return nil, runarchive.ErrObjectNotExist
			}
			return io.NopCloser(bytes.NewReader(d)), nil
		}).Maybe()
	store.EXPECT().Create(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, name string, r io.Reader, crc uint32, metadata map[string]string) error {
			d, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			if CRC32C(d) != crc {
				return fmt.Errorf("crc32c mismatch for %s", name)
			}
			objs.mu.Lock()
			defer objs.mu.Unlock()
			if _, ok := objs.Data[name]; ok {
				return runarchive.ErrObjectExists
			}
			objs.Data[name] = d
			objs.Metadata[name] = metadata
			objs.Creates = append(objs.Creates, name)
			return nil
		}).Maybe()
	store.EXPECT().CanCreateObjects(mock.Anything).RunAndReturn(func(context.Context) (bool, error) {
		objs.mu.Lock()
		defer objs.mu.Unlock()
		return !objs.DenyCreate, objs.CanCreateErr
	}).Maybe()
	return store
}

// Opener returns an open function (the signature of runarchive.Open) that hands out stores backed by objs.
func Opener(t *testing.T, objs *Objects) func(context.Context, string) (runarchive.ObjectStore, func() error, error) {
	t.Helper()
	return func(context.Context, string) (runarchive.ObjectStore, func() error, error) {
		return NewStore(t, objs), func() error { return nil }, nil
	}
}

// CRC32C returns the CRC32C (Castagnoli) checksum of d.
func CRC32C(d []byte) uint32 {
	return crc32.Checksum(d, crc32.MakeTable(crc32.Castagnoli))
}
