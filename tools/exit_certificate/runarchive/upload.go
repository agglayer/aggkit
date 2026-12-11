package runarchive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/agglayer/aggkit/log"
	"github.com/klauspost/compress/zstd"
)

var (
	// ErrRunExists is returned by Upload when the prefix already holds a complete run with other files.
	ErrRunExists = errors.New("the archive prefix already holds a different run")
	// ErrObjectConflict is returned by Upload when an object of the run already exists with other content.
	ErrObjectConflict = errors.New("an archived object differs from the local file")
	// ErrFileChanged is returned by Upload when a file changed between hashing it for the manifest and
	// compressing it for upload: nothing is created for it.
	ErrFileChanged = errors.New("a file of the run changed while it was being archived")
)

// partialSuffix is the suffix of a file being downloaded.
const partialSuffix = ".partial"

// sqliteSideSuffixes are the SQLite side files (WAL, shared memory, rollback journal) that are never
// archived: the database must be checkpointed into its main file first (see Upload).
var sqliteSideSuffixes = []string{"-wal", "-shm", "-journal"}

// IsTransientFile reports whether rel is a file never archived nor expected in a run directory: SQLite side
// files, partial downloads and the local copy of the manifest.
func IsTransientFile(rel string) bool {
	if rel == ManifestFile || strings.HasSuffix(rel, partialSuffix) {
		return true
	}
	for _, s := range sqliteSideSuffixes {
		if strings.HasSuffix(rel, s) {
			return true
		}
	}
	return false
}

// CollectFiles walks dir and returns the slash-separated relative paths of the files of the run, sorted.
// SQLite side files, partial downloads and the manifest are always left out; skip (optional) excludes more
// files or whole directories. A symlink or any other non-regular file is an error: an archived run must
// be self-contained.
func CollectFiles(dir string, skip func(rel string, isDir bool) bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		relOS, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relOS)
		if skip != nil && skip(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file (symlinks are not archived)", p)
		}
		if IsTransientFile(rel) {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list files of %s: %w", dir, err)
	}
	sort.Strings(files)
	return files, nil
}

// UploadResult is the outcome of Upload.
type UploadResult struct {
	Manifest *Manifest
	// ManifestSHA256 is the hex SHA-256 of the manifest object as stored.
	ManifestSHA256 string
	// Uploaded / Reused count the files created now and the ones found already uploaded (same content).
	Uploaded int
	Reused   int
	// AlreadyComplete is true when the prefix already held this very run (same files): nothing was uploaded.
	AlreadyComplete bool
}

// Upload archives the files (relative to dir, see CollectFiles) under loc: each one compressed with zstd as
// <path>.zst, then the manifest (uncompressed) last. tmpDir holds each compressed file while it is uploaded
// (empty: the system temp dir); it needs room for the largest one.
//
// It never overwrites. An object that already exists for a file is kept when its metadata records the same
// original SHA-256 (so a retry after a partial upload resumes), otherwise Upload fails with
// ErrObjectConflict. If loc already holds a complete run, Upload succeeds without uploading when it lists
// the same files and fails with ErrRunExists otherwise.
//
// dataVersion is the version of the format of the files, recorded in the manifest (Manifest.DataVersion):
// the tool that produced them declares it.
func Upload(
	ctx context.Context, store ObjectStore, loc Location, dir string, files []string, dataVersion int,
	info map[string]string, tmpDir string,
) (*UploadResult, error) {
	if loc.IsLocal() {
		return nil, fmt.Errorf("upload to %s: a local archive location can only be read: %w", loc, ErrReadOnlyStore)
	}
	manifest, err := buildManifest(dir, files, nil, dataVersion, info)
	if err != nil {
		return nil, err
	}

	if done, err := checkExistingRun(ctx, store, loc, manifest); done != nil || err != nil {
		return done, err
	}

	result := &UploadResult{Manifest: manifest}
	for i := range manifest.Files {
		created, err := uploadFile(ctx, store, loc, dir, tmpDir, &manifest.Files[i])
		if err != nil {
			return nil, err
		}
		if created {
			result.Uploaded++
		} else {
			result.Reused++
		}
	}

	data, err := manifest.encode()
	if err != nil {
		return nil, err
	}
	err = store.Create(ctx, loc.ObjectName(ManifestFile), bytes.NewReader(data), checksum(data), nil)
	if err != nil {
		if errors.Is(err, ErrObjectExists) { // another upload completed meanwhile: accept it only if identical
			done, cErr := checkExistingRun(ctx, store, loc, manifest)
			if done == nil && cErr == nil {
				return nil, fmt.Errorf("upload %s: the store reports it exists but it cannot be read back", ManifestFile)
			}
			return done, cErr
		}
		return nil, fmt.Errorf("upload %s: %w", ManifestFile, err)
	}
	result.ManifestSHA256 = sha256Hex(data)
	log.Infof("archive: %s complete (%d files uploaded, %d already there)", loc, result.Uploaded, result.Reused)
	return result, nil
}

// buildManifest hashes the files (relative to dir, see CollectFiles) and returns the manifest of the run:
// the source fields of every entry, the object ones still empty. sources (optional) gives the local path of
// the files that are not at dir/<rel> yet (PlanUpload).
func buildManifest(
	dir string, files []string, sources map[string]string, dataVersion int, info map[string]string,
) (*Manifest, error) {
	if dataVersion < 1 {
		return nil, fmt.Errorf("invalid data version %d: it starts at 1", dataVersion)
	}
	manifest := &Manifest{
		Version: ManifestVersion, DataVersion: dataVersion, Compression: CompressionZstd, Info: info,
		Files: make([]FileEntry, 0, len(files)),
	}
	for _, rel := range files {
		if err := validateRelPath(rel); err != nil {
			return nil, err
		}
		localPath, ok := sources[rel]
		if !ok {
			localPath = filepath.Join(dir, filepath.FromSlash(rel))
		}
		log.Infof("archive: hashing %s", rel)
		entry, err := hashFile(localPath, rel)
		if err != nil {
			return nil, err
		}
		manifest.Files = append(manifest.Files, entry)
	}
	return manifest, nil
}

// checkExistingRun returns a non-nil result when loc already holds a complete run with the same files, an
// ErrRunExists error when it holds a different one, and (nil, nil) when it has no manifest yet.
func checkExistingRun(ctx context.Context, store ObjectStore, loc Location, manifest *Manifest) (*UploadResult, error) {
	existing, raw, err := readManifest(ctx, store, loc)
	if errors.Is(err, ErrObjectNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !existing.sameFiles(manifest) {
		return nil, fmt.Errorf("%s already has a %s listing other files: %w", loc, ManifestFile, ErrRunExists)
	}
	log.Infof("archive: %s already holds this run (same %d files), nothing to upload", loc, len(manifest.Files))
	return &UploadResult{Manifest: existing, ManifestSHA256: sha256Hex(raw), AlreadyComplete: true}, nil
}

// uploadFile uploads the compressed object of one file unless it already exists for the same original
// content, and fills the entry's object size and CRC32C. It reports whether the object was created.
func uploadFile(
	ctx context.Context, store ObjectStore, loc Location, dir, tmpDir string, entry *FileEntry,
) (bool, error) {
	name := loc.ObjectName(entry.Object)
	if reused, err := matchExisting(ctx, store, name, entry); err != nil || reused {
		return false, err
	}

	log.Infof("archive: compressing %s (%d bytes)", entry.Path, entry.Size)
	tmp, size, crc, src, err := compressToTemp(filepath.Join(dir, filepath.FromSlash(entry.Path)), tmpDir)
	if err != nil {
		return false, fmt.Errorf("compress %s: %w", entry.Path, err)
	}
	defer os.Remove(tmp)
	// The object is labelled with the sha256 hashed for the manifest: what was compressed must be that file.
	if src.sha256 != entry.SHA256 || src.size != entry.Size {
		return false, fmt.Errorf("%s: compressed %d bytes with sha256 %s, but the manifest has %d bytes with "+
			"sha256 %s (is something still writing it?): %w", entry.Path, src.size, src.sha256, entry.Size,
			entry.SHA256, ErrFileChanged)
	}
	f, err := os.Open(tmp)
	if err != nil {
		return false, fmt.Errorf("open %s: %w", tmp, err)
	}
	defer f.Close()

	log.Infof("archive: uploading %s (%d bytes compressed)", entry.Object, size)
	err = store.Create(ctx, name, f, crc, map[string]string{MetadataSourceSHA256: entry.SHA256})
	if errors.Is(err, ErrObjectExists) { // created by a concurrent upload: same rule as before
		reused, mErr := matchExisting(ctx, store, name, entry)
		if mErr != nil {
			return false, mErr
		}
		if reused {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	entry.ObjectSize, entry.ObjectCRC32C = size, crc
	return true, nil
}

// matchExisting reports whether the object of the entry already exists for the same original file (its
// MetadataSourceSHA256), filling the entry's object size and CRC32C from it. An object made from another
// file is an ErrObjectConflict.
func matchExisting(ctx context.Context, store ObjectStore, name string, entry *FileEntry) (bool, error) {
	attrs, err := store.Attrs(ctx, name)
	if errors.Is(err, ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if got := attrs.Metadata[MetadataSourceSHA256]; got != entry.SHA256 {
		return false, fmt.Errorf("%s was made from a file with sha256 %q, the local file has %s: %w",
			name, got, entry.SHA256, ErrObjectConflict)
	}
	entry.ObjectSize, entry.ObjectCRC32C = attrs.Size, attrs.CRC32C
	log.Infof("archive: %s already uploaded, skipping", entry.Object)
	return true, nil
}

// sourceDigest is the SHA-256 (hex) and size of the bytes compressToTemp read from the source file.
type sourceDigest struct {
	sha256 string
	size   int64
}

// compressToTemp compresses the file at src with zstd into a new temp file in tmpDir and returns its path,
// size and CRC32C, and the digest of the source bytes it compressed (to check them against the manifest). The
// checksum must be known before the upload starts: the store checks it.
func compressToTemp(src, tmpDir string) (string, int64, uint32, sourceDigest, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", 0, 0, sourceDigest{}, err
	}
	defer in.Close()
	out, err := os.CreateTemp(tmpDir, "archive-*"+objectSuffix)
	if err != nil {
		return "", 0, 0, sourceDigest{}, err
	}
	fail := func(err error) (string, int64, uint32, sourceDigest, error) {
		_ = out.Close()
		_ = os.Remove(out.Name())
		return "", 0, 0, sourceDigest{}, err
	}
	crc := crc32.New(crc32cTable)
	counter := &countingWriter{}
	enc, err := zstd.NewWriter(io.MultiWriter(out, crc, counter))
	if err != nil {
		return fail(err)
	}
	srcSHA := sha256.New()
	read, err := io.Copy(enc, io.TeeReader(in, srcSHA))
	if err != nil {
		_ = enc.Close()
		return fail(err)
	}
	if err := enc.Close(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		return fail(err)
	}
	return out.Name(), counter.n, crc.Sum32(), sourceDigest{hex.EncodeToString(srcSHA.Sum(nil)), read}, nil
}

// readManifest reads and validates the manifest of loc, returning it with its raw bytes.
func readManifest(ctx context.Context, store ObjectStore, loc Location) (*Manifest, []byte, error) {
	r, err := store.NewReader(ctx, loc.ObjectName(ManifestFile))
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, maxManifestSize+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", loc.ObjectName(ManifestFile), err)
	}
	if len(raw) > maxManifestSize {
		return nil, nil, fmt.Errorf("%s is larger than %d bytes", loc.ObjectName(ManifestFile), maxManifestSize)
	}
	m, err := parseManifest(raw)
	if err != nil {
		return nil, nil, &manifestParseError{err: err, truncated: isTruncatedJSON(raw, err)}
	}
	return m, raw, nil
}

// manifestParseError marks an error of readManifest that comes from the content of the manifest (it was
// read, but it is not a valid manifest), as opposed to a failure to read it. truncated says the content is
// not even whole JSON (isTruncatedJSON), which is what a manifest still being written looks like; a manifest
// that is whole JSON but not valid (unknown field, bad entry, wrong compression...) is damaged, not partial.
type manifestParseError struct {
	err       error
	truncated bool
}

// isTruncatedJSON reports whether err, the error of parsing raw as a manifest, says that raw is not a whole
// JSON document: it is empty, or its syntax is broken or ends early.
func isTruncatedJSON(raw []byte, err error) bool {
	var syntaxErr *json.SyntaxError
	return len(bytes.TrimSpace(raw)) == 0 || errors.As(err, &syntaxErr) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (e *manifestParseError) Error() string { return e.err.Error() }
func (e *manifestParseError) Unwrap() error { return e.err }
