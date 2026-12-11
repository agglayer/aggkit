package runarchive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"github.com/agglayer/aggkit/log"
	"github.com/klauspost/compress/zstd"
)

var (
	// ErrIncompleteRun is returned by Download when the prefix has no manifest: nothing was archived there,
	// or the upload did not complete. A local location (FSStore) also gives it, together with
	// ErrPartialManifest, for a manifest that is not whole JSON yet.
	ErrIncompleteRun = errors.New("no complete run archived at this prefix")
	// ErrPartialManifest is returned, wrapped with ErrIncompleteRun, when the manifest of a local location is
	// there but is not whole JSON (empty, or cut short): a directory is not written atomically, so it is taken
	// as a manifest still being written (the run is not archived yet), not as a damaged run. A manifest that is
	// whole JSON but not valid is not partial: it is a plain error.
	ErrPartialManifest = errors.New("the archive manifest cannot be parsed (still being written?)")
	// ErrIncompleteFiles is returned by Download when the run has a manifest but one of the selected files is
	// missing or does not match it (size, CRC32C or SHA-256; then together with ErrChecksumMismatch). The
	// error names the file. In a write-once bucket, whose manifest is uploaded last, it means a damaged run;
	// in a local directory it is what a run still being copied looks like, so the caller may try again later.
	ErrIncompleteFiles = errors.New("a file of the archived run is missing or does not match the manifest")
	// ErrChecksumMismatch is returned by Download when a downloaded file does not match the manifest.
	ErrChecksumMismatch = errors.New("downloaded file does not match the archive manifest")
	// ErrCacheDirMismatch is returned by Download when the local directory holds files of another run.
	ErrCacheDirMismatch = errors.New("the local directory does not hold this archived run")
	// ErrFileInUse is returned by Download when a local SQLite database has side files (WAL, shared memory,
	// rollback journal) and another process has it open: the side files are that process's, not stale.
	ErrFileInUse = errors.New("the local file is open by another process")
)

const (
	dirPermissions  = 0o755
	filePermissions = 0o600
)

// Select picks the files of an archived run to download (paths as listed in the manifest).
type Select func(m *Manifest) ([]string, error)

// SelectAll downloads every file of the run.
func SelectAll(m *Manifest) ([]string, error) {
	files := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		files = append(files, f.Path)
	}
	return files, nil
}

// DownloadResult is the outcome of Download.
type DownloadResult struct {
	// Dir is the local directory holding the run.
	Dir      string
	Manifest *Manifest
	// ManifestSHA256 is the hex SHA-256 of the manifest object.
	ManifestSHA256 string
	// Files are the selected files, now present in Dir and verified against the manifest.
	Files []string
	// Downloaded / Reused count the files fetched now and the ones already in Dir with the right content.
	Downloaded int
	Reused     int
}

// ReadManifest reads and validates the manifest of the run archived at loc, with a single request and
// without downloading anything else. It returns ErrIncompleteRun when loc has no manifest (nothing was
// archived there, or the upload did not complete) and ErrUnsupportedVersion when the manifest has a version
// this code does not know. In a local location a manifest that is not whole JSON yet is an ErrIncompleteRun too
// (ErrPartialManifest). The data version is the caller's to check (CheckDataVersion).
func ReadManifest(ctx context.Context, store ObjectStore, loc Location) (*Manifest, error) {
	manifest, _, err := readRunManifest(ctx, store, loc)
	if err != nil {
		return nil, err
	}
	return manifest, nil
}

// readRunManifest is readManifest for a reader of the run: no manifest is an ErrIncompleteRun, and so is,
// in a local location, a manifest that is not whole JSON (ErrPartialManifest: empty, or cut short). A
// manifest that is whole JSON but not a valid manifest (an unknown field, a bad entry...) is a plain error
// in both, so it is reported instead of waited for; one of an unsupported version is ErrUnsupportedVersion.
func readRunManifest(ctx context.Context, store ObjectStore, loc Location) (*Manifest, []byte, error) {
	manifest, raw, err := readManifest(ctx, store, loc)
	var parseErr *manifestParseError
	switch {
	case errors.Is(err, ErrObjectNotExist):
		return nil, nil, fmt.Errorf("%s has no %s (nothing archived there, or the upload did not complete): %w",
			loc, ManifestFile, ErrIncompleteRun)
	case loc.IsLocal() && errors.As(err, &parseErr) && parseErr.truncated:
		return nil, nil, fmt.Errorf("%s: %w: %w: %w", loc, ErrIncompleteRun, ErrPartialManifest, err)
	case err != nil:
		return nil, nil, fmt.Errorf("%s: %w", loc, err)
	}
	return manifest, raw, nil
}

// Download fetches the files of the run archived at loc that sel picks into dir, verifying each one's size,
// SHA-256 and CRC32C against the manifest. A file already in dir with the right content is not fetched
// again; one with other content is replaced. dir is meant to hold this run only (see CacheDir): a copy of
// the manifest is kept there, and a different manifest or a file the manifest does not list is an
// ErrCacheDirMismatch.
//
// The manifest is the integrity check of the run, not only the marker that it is there: a selected file
// that is missing or does not match it is an ErrIncompleteFiles naming the file, whatever the store.
func Download(ctx context.Context, store ObjectStore, loc Location, dir string, sel Select) (*DownloadResult, error) {
	manifest, raw, err := readRunManifest(ctx, store, loc)
	if err != nil {
		return nil, err
	}
	// Select before touching dir: a run the caller rejects (e.g. an unsupported data version) leaves nothing
	// behind.
	files, err := selectFiles(manifest, sel)
	if err != nil {
		return nil, err
	}
	if err := prepareDir(dir, manifest, raw); err != nil {
		return nil, err
	}

	result := &DownloadResult{Dir: dir, Manifest: manifest, ManifestSHA256: sha256Hex(raw), Files: files}
	for _, rel := range files {
		entry, _ := manifest.File(rel)
		fetched, err := ensureFile(ctx, store, loc, dir, entry)
		if errors.Is(err, ErrObjectNotExist) || errors.Is(err, ErrChecksumMismatch) {
			return nil, fmt.Errorf("%s: file %s of the run: %w: %w", loc, entry.Path, ErrIncompleteFiles, err)
		}
		if err != nil {
			return nil, err
		}
		if fetched {
			result.Downloaded++
		} else {
			result.Reused++
		}
	}
	log.Infof("archive: %s ready in %s (%d files downloaded, %d already there)",
		loc, dir, result.Downloaded, result.Reused)
	return result, nil
}

// prepareDir creates dir, checks that it holds nothing but files of this run and stores the manifest copy.
func prepareDir(dir string, manifest *Manifest, raw []byte) error {
	if err := os.MkdirAll(dir, dirPermissions); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	localManifest := filepath.Join(dir, ManifestFile)
	existing, err := os.ReadFile(localManifest)
	switch {
	case err == nil:
		if !bytes.Equal(existing, raw) {
			return fmt.Errorf("%s holds the manifest of another run: %w (remove the directory)", dir, ErrCacheDirMismatch)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.WriteFile(localManifest, raw, filePermissions); err != nil {
			return fmt.Errorf("write %s: %w", localManifest, err)
		}
	default:
		return fmt.Errorf("read %s: %w", localManifest, err)
	}

	present, err := CollectFiles(dir, nil)
	if err != nil {
		return err
	}
	for _, rel := range present {
		if _, ok := manifest.File(rel); !ok {
			return fmt.Errorf("%s holds %s, which the archived run does not list: %w (remove the directory)",
				dir, rel, ErrCacheDirMismatch)
		}
	}
	return nil
}

func selectFiles(manifest *Manifest, sel Select) ([]string, error) {
	if sel == nil {
		sel = SelectAll
	}
	files, err := sel(manifest)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, rel := range files {
		if _, ok := manifest.File(rel); !ok {
			return nil, fmt.Errorf("%s is not in the archived run", rel)
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	return out, nil
}

// ensureFile makes dir/entry.Path hold the entry's content, downloading it when missing or different. It
// reports whether the file was downloaded.
func ensureFile(ctx context.Context, store ObjectStore, loc Location, dir string, entry FileEntry) (bool, error) {
	dest := filepath.Join(dir, filepath.FromSlash(entry.Path))
	if _, err := os.Stat(dest); err == nil {
		local, err := hashFile(dest, entry.Path)
		if err != nil {
			return false, err
		}
		if local.sameSource(entry) {
			// The file matches, but SQLite would replay a stale WAL or hot journal onto it when it is opened.
			if err := removeStaleSideFiles(dest); err != nil {
				return false, err
			}
			return false, nil
		}
		log.Warnf("archive: %s differs from the archived file, downloading it again", dest)
	}
	if err := downloadFile(ctx, store, loc.ObjectName(entry.Object), dest, entry); err != nil {
		return false, err
	}
	return true, nil
}

// downloadFile streams the object into dest.partial, verifies it and renames it to dest. Stale SQLite side
// files of dest are removed first (see removeStaleSideFiles): they would be replayed onto the new database.
func downloadFile(ctx context.Context, store ObjectStore, name, dest string, entry FileEntry) error {
	if err := os.MkdirAll(filepath.Dir(dest), dirPermissions); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dest), err)
	}
	if err := removeStaleSideFiles(dest); err != nil {
		return err
	}
	tmp := dest + partialSuffix
	if err := fetchVerified(ctx, store, name, tmp, entry); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", tmp, err)
	}
	return nil
}

// removeStaleSideFiles removes the SQLite side files (WAL, shared memory, rollback journal) next to dest.
// They are never part of an archived run, and SQLite would replay a WAL or a hot journal onto dest when it
// opens it, so a verified dest would no longer serve the archived content. If another process has dest
// open, the side files are its own and removing them would corrupt what it sees: ErrFileInUse.
//
// The probe and the removal are not atomic: a process that opens dest between them can lose its side files.
// This is accepted: SQLite offers no lock that would let us take the database exclusively from outside, the
// window is a few syscalls, and the only expected concurrent user is a claimer on the same host, which must
// not be started against a cache dir that is being (re)populated anyway.
func removeStaleSideFiles(dest string) error {
	var stale []string
	for _, s := range sqliteSideSuffixes {
		_, err := os.Lstat(dest + s)
		switch {
		case err == nil:
			stale = append(stale, dest+s)
		case !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("stat %s: %w", dest+s, err)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	inUse, err := sqliteOpenElsewhere(dest)
	if err != nil {
		return fmt.Errorf("check whether %s is in use: %w", dest, err)
	}
	if inUse {
		return fmt.Errorf("%s has SQLite side files and another process has it open: %w (stop that process first)",
			dest, ErrFileInUse)
	}
	for _, p := range stale {
		log.Warnf("archive: removing stale %s", p)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale %s: %w", p, err)
		}
	}
	return nil
}

// fetchVerified streams the compressed object into tmp, decompressing it on the fly, and checks both the
// object (size, CRC32C) and the decompressed file (size, SHA-256) against the manifest entry.
func fetchVerified(ctx context.Context, store ObjectStore, name, tmp string, entry FileEntry) error {
	r, err := store.NewReader(ctx, name)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, filePermissions)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer f.Close()

	log.Infof("archive: downloading %s (%d bytes compressed, %d bytes)", entry.Object, entry.ObjectSize, entry.Size)
	objCRC := crc32.New(crc32cTable)
	objSize := &countingWriter{}
	compressed := io.TeeReader(r, io.MultiWriter(objCRC, objSize))
	dec, err := zstd.NewReader(compressed)
	if err != nil {
		return fmt.Errorf("decompress %s: %w", name, err)
	}
	defer dec.Close()
	sha := sha256.New()
	// Never write more than the manifest's size (+1 to detect a longer file): a corrupt or tampered object
	// cannot fill the disk before the checks below.
	size, err := io.Copy(io.MultiWriter(&destWriter{w: f}, sha), io.LimitReader(dec, entry.Size+1))
	var writeErr *destWriteError
	if errors.As(err, &writeErr) {
		// Our own disk (full, read-only...), not the archived object: never a checksum mismatch.
		return fmt.Errorf("write %s: %w", tmp, writeErr.err)
	}
	if err != nil {
		return fmt.Errorf("decompress %s: %w: %w", name, ErrChecksumMismatch, err)
	}
	if size > entry.Size {
		return fmt.Errorf("%s: decompresses to more than the %d bytes the manifest says: %w", name, entry.Size,
			ErrChecksumMismatch)
	}
	// Count any bytes the decoder did not need, so the object checksum covers the whole object (bounded too).
	if _, err := io.Copy(io.Discard, io.LimitReader(compressed, entry.ObjectSize+1)); err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	if objSize.n != entry.ObjectSize || objCRC.Sum32() != entry.ObjectCRC32C {
		return fmt.Errorf("%s: object size %d crc32c %d, manifest says size %d crc32c %d: %w",
			name, objSize.n, objCRC.Sum32(), entry.ObjectSize, entry.ObjectCRC32C, ErrChecksumMismatch)
	}
	if got := hex.EncodeToString(sha.Sum(nil)); size != entry.Size || got != entry.SHA256 {
		return fmt.Errorf("%s: decompressed size %d sha256 %s, manifest says size %d sha256 %s: %w",
			name, size, got, entry.Size, entry.SHA256, ErrChecksumMismatch)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", tmp, err)
	}
	return f.Close()
}

// destWriter writes to the local destination of a download and marks its errors (destWriteError), so a
// failure of the local disk is told apart from a failure to read or decompress the archived object.
type destWriter struct{ w io.Writer }

func (d *destWriter) Write(p []byte) (int, error) {
	n, err := d.w.Write(p)
	if err != nil {
		return n, &destWriteError{err: err}
	}
	return n, nil
}

// destWriteError is an error writing the local destination of a download.
type destWriteError struct{ err error }

func (e *destWriteError) Error() string { return e.err.Error() }
func (e *destWriteError) Unwrap() error { return e.err }
