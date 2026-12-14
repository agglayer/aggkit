package runarchive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"github.com/agglayer/aggkit/aggkit/log"
)

const (
	// ParametersFile is the name of the object holding the parameters a run was made with
	// (<prefix>/exit-certificate-parameters.toml). Like the manifest it is stored uncompressed, and it has
	// its own entry in the manifest (Manifest.Parameters) instead of being one more of its files.
	ParametersFile = "exit-certificate-parameters.toml"
	// ParametersSourceTOML and ParametersSourceJSON are the formats of the file the archived parameters
	// were built from (ParametersEntry.SourceFormat).
	ParametersSourceTOML = "toml"
	ParametersSourceJSON = "json"
	// MetadataSourceFormat is the object metadata key holding the SourceFormat of the parameters object.
	// Its SourceSHA256 goes in MetadataSourceSHA256: the hash of the file the object was made from.
	MetadataSourceFormat = "source-format"
	// maxParametersSize bounds the parameters object, written or read (it is a small text file).
	maxParametersSize = 1 << 20
)

var (
	// ErrNoParameters is returned by ReadParameters when the archived run has no parameters: its manifest
	// is version 1, written before they were archived.
	ErrNoParameters = errors.New("the archived run has no parameters")
	// ErrParametersRequired is returned by Upload and PlanUpload when they are given no parameters: a run
	// is always archived with the parameters it was made with.
	ErrParametersRequired = errors.New("a run cannot be archived without its parameters")
	// ErrRunWithoutParameters is returned by Upload and PlanUpload when the prefix already holds this run
	// (same files) archived without parameters, by a tool that wrote version 1 manifests. The archive is
	// write-once, so the parameters cannot be added to it.
	ErrRunWithoutParameters = errors.New("the run is already archived without parameters")
	// ErrParametersConflict is returned by Upload and PlanUpload when the archive already holds parameters
	// for the run that are not the ones given: in a complete run (same files), or as the object an earlier,
	// partial upload left. They are never overwritten, and a run is not archived with parameters that are
	// not its own.
	ErrParametersConflict = errors.New("the archived parameters differ from the ones of this upload")
)

// ParametersEntry describes the archived parameters of a run. Unlike a FileEntry it has no separate
// object: the object is the file itself, uncompressed, so Size, SHA256 and CRC32C are those of the object.
type ParametersEntry struct {
	// Path is the name of the object relative to the run prefix: always ParametersFile.
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	CRC32C uint32 `json:"crc32c"`
	// SourceFormat is the format (ParametersSourceTOML or ParametersSourceJSON) of the parameters file the
	// run was given, and SourceSHA256 the hex SHA-256 of that file exactly as it was read. The archived
	// copy is a redacted rewrite of it, so this hash is what ties a local parameters file to the run.
	SourceFormat string `json:"sourceFormat"`
	SourceSHA256 string `json:"sourceSha256"`
}

// validate checks a parameters entry read from a manifest.
func (e *ParametersEntry) validate() error {
	if e.Path != ParametersFile {
		return fmt.Errorf("parameters path must be %q, got %q", ParametersFile, e.Path)
	}
	if e.Size < 0 || e.Size > maxParametersSize || len(e.SHA256) != sha256.Size*2 {
		return errors.New("invalid size or sha256 for the parameters")
	}
	return validateParametersSource(e.SourceFormat, e.SourceSHA256)
}

func validateParametersSource(format, sourceSHA256 string) error {
	if format != ParametersSourceTOML && format != ParametersSourceJSON {
		return fmt.Errorf("invalid parameters source format %q (want %q or %q)", format, ParametersSourceTOML,
			ParametersSourceJSON)
	}
	if len(sourceSHA256) != sha256.Size*2 {
		return fmt.Errorf("invalid parameters source sha256 %q", sourceSHA256)
	}
	return nil
}

// Parameters is what Upload archives as the parameters of a run: the content of the object, already
// redacted by the caller (the archive is write-once: whatever is in Data stays there), and where it came from.
type Parameters struct {
	// Data is the content stored as ParametersFile, as it is.
	Data []byte
	// SourceFormat and SourceSHA256 are recorded in the manifest (see ParametersEntry).
	SourceFormat string
	SourceSHA256 string
}

// Validate reports whether the parameters can be archived: present, not empty, within the size limit of
// the object and with a known source. Upload and PlanUpload check it before anything else; a caller that
// writes the parameters somewhere first (a local copy) checks it before that.
func (p *Parameters) Validate() error {
	_, err := p.entry()
	return err
}

// entry returns the manifest entry of the parameters as this upload would store them.
func (p *Parameters) entry() (*ParametersEntry, error) {
	if p == nil {
		return nil, ErrParametersRequired
	}
	if len(p.Data) == 0 || len(p.Data) > maxParametersSize {
		return nil, fmt.Errorf("invalid parameters: %d bytes (want 1 to %d)", len(p.Data), maxParametersSize)
	}
	if err := validateParametersSource(p.SourceFormat, p.SourceSHA256); err != nil {
		return nil, err
	}
	return &ParametersEntry{
		Path: ParametersFile, Size: int64(len(p.Data)), SHA256: sha256Hex(p.Data), CRC32C: checksum(p.Data),
		SourceFormat: p.SourceFormat, SourceSHA256: p.SourceSHA256,
	}, nil
}

// ParametersAction is what Upload does (and PlanUpload would do) with the parameters object of a run.
type ParametersAction string

const (
	// ParametersNone: nothing was done with the parameters, because the run was already complete in the
	// archive, with these very parameters.
	ParametersNone ParametersAction = ""
	// ParametersToUpload: the object does not exist and is created.
	ParametersToUpload ParametersAction = "to upload"
	// ParametersReused: the object already exists with this very content (an earlier, partial upload).
	ParametersReused ParametersAction = "already archived"
)

// existingParameters describes the parameters object already stored at loc, read back whole: its size,
// SHA-256 and CRC32C, and the source recorded in its metadata. It returns nil when there is none, and
// ErrObjectConflict when the object was not written as the parameters of a run (no valid source metadata).
func existingParameters(ctx context.Context, store ObjectStore, loc Location) (*ParametersEntry, error) {
	name := loc.ObjectName(ParametersFile)
	attrs, err := store.Attrs(ctx, name)
	if errors.Is(err, ErrObjectNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	format, sourceSHA := attrs.Metadata[MetadataSourceFormat], attrs.Metadata[MetadataSourceSHA256]
	if err := validateParametersSource(format, sourceSHA); err != nil || attrs.Size > maxParametersSize {
		return nil, fmt.Errorf("%s exists (%d bytes) but was not archived as the parameters of a run: %w",
			name, attrs.Size, ErrObjectConflict)
	}
	data, err := readObject(ctx, store, name, attrs.Size)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != attrs.Size || checksum(data) != attrs.CRC32C {
		return nil, fmt.Errorf("%s: read %d bytes with crc32c %d, the store says size %d crc32c %d: %w",
			name, len(data), checksum(data), attrs.Size, attrs.CRC32C, ErrChecksumMismatch)
	}
	return &ParametersEntry{
		Path: ParametersFile, Size: attrs.Size, SHA256: sha256Hex(data), CRC32C: attrs.CRC32C,
		SourceFormat: format, SourceSHA256: sourceSHA,
	}, nil
}

// planParameters works out, without writing, the manifest entry of the parameters and what Upload would do
// with their object: create it, or reuse the one an earlier partial upload left when it holds the same
// content. An object with other content is an ErrParametersConflict.
func planParameters(
	ctx context.Context, store ObjectStore, loc Location, p *Parameters,
) (*ParametersEntry, ParametersAction, error) {
	want, err := p.entry()
	if err != nil {
		return nil, ParametersNone, err
	}
	existing, err := existingParameters(ctx, store, loc)
	switch {
	case err != nil:
		return nil, ParametersNone, err
	case existing == nil:
		return want, ParametersToUpload, nil
	case existing.sameContent(want):
		// The manifest describes the object as stored, with the source recorded when it was created.
		log.Infof("archive: %s already uploaded, skipping", ParametersFile)
		return existing, ParametersReused, nil
	default:
		return nil, ParametersNone, fmt.Errorf("%s was left at %s by an earlier, partial upload with sha256 %s "+
			"(from a %s parameters file with sha256 %s), and this upload would archive sha256 %s: %w. The archive is "+
			"write-once, so the object cannot be replaced: complete the upload with the parameters of that first "+
			"attempt (same parameters file and same version of the tool)", ParametersFile, loc, existing.SHA256,
			existing.SourceFormat, existing.SourceSHA256, want.SHA256, ErrParametersConflict)
	}
}

// sameContent reports whether both entries describe the same archived bytes, whatever file they came from.
func (e *ParametersEntry) sameContent(other *ParametersEntry) bool {
	return e.Size == other.Size && e.SHA256 == other.SHA256
}

// uploadParameters stores the parameters object unless it is already there, and returns its manifest
// entry: the one of the object as stored (see planParameters).
func uploadParameters(
	ctx context.Context, store ObjectStore, loc Location, p *Parameters,
) (*ParametersEntry, ParametersAction, error) {
	entry, action, err := planParameters(ctx, store, loc, p)
	if err != nil || action != ParametersToUpload {
		return entry, action, err
	}
	name := loc.ObjectName(ParametersFile)
	log.Infof("archive: uploading %s (%d bytes, uncompressed)", ParametersFile, entry.Size)
	err = store.Create(ctx, name, bytes.NewReader(p.Data), entry.CRC32C, map[string]string{
		MetadataSourceFormat: entry.SourceFormat, MetadataSourceSHA256: entry.SourceSHA256,
	})
	if errors.Is(err, ErrObjectExists) { // created by a concurrent upload: same rule as before
		entry, action, err = planParameters(ctx, store, loc, p)
		if err == nil && action == ParametersToUpload {
			err = fmt.Errorf("upload %s: the store reports it exists but it cannot be read back", name)
		}
		return entry, action, err
	}
	if err != nil {
		return nil, ParametersNone, err
	}
	return entry, ParametersToUpload, nil
}

// ReadParameters fetches the parameters of the archived run whose manifest is m and verifies them against
// its entry (size, SHA-256 and CRC32C; the object is stored uncompressed). Nothing else reads the object:
// a reader that only serves the run (Download) never fetches it. It returns ErrNoParameters when the run
// has none and ErrChecksumMismatch when the object is not the one the manifest describes.
func ReadParameters(ctx context.Context, store ObjectStore, loc Location, m *Manifest) ([]byte, error) {
	entry := m.Parameters
	if entry == nil {
		return nil, fmt.Errorf("%s (manifest version %d): %w", loc, m.Version, ErrNoParameters)
	}
	name := loc.ObjectName(entry.Path)
	data, err := readObject(ctx, store, name, entry.Size)
	if err != nil {
		return nil, err
	}
	if got := sha256Hex(data); int64(len(data)) != entry.Size || got != entry.SHA256 ||
		checksum(data) != entry.CRC32C {
		return nil, fmt.Errorf("%s: size %d sha256 %s crc32c %d, manifest says size %d sha256 %s crc32c %d: %w",
			name, len(data), got, checksum(data), entry.Size, entry.SHA256, entry.CRC32C, ErrChecksumMismatch)
	}
	return data, nil
}

// readObject reads an object expected to hold size bytes, never more than size+1 (so a longer object is
// detected without reading it whole).
func readObject(ctx context.Context, store ObjectStore, name string, size int64) ([]byte, error) {
	r, err := store.NewReader(ctx, name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return data, nil
}
