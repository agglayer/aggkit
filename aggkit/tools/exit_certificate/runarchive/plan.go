package runarchive

import (
	"context"
	"errors"
	"fmt"

	"github.com/agglayer/aggkit/aggkit/log"
)

// ErrNoCreatePermission is returned by PlanUpload when the store says the caller cannot create objects.
var ErrNoCreatePermission = errors.New("no permission to create objects in the archive")

// UploadPlan is what Upload would do with a run, as worked out by PlanUpload without writing anything.
type UploadPlan struct {
	// Manifest is the manifest Upload would write. The object size and CRC32C of an entry are only set
	// for the files whose object is already archived (the others are not compressed in a dry run).
	Manifest *Manifest
	// AlreadyComplete is true when the prefix already holds this very run (same files, same parameters):
	// Upload would succeed without uploading, so the objects and the create permission are not looked at.
	AlreadyComplete bool
	// ToUpload / Reused / Conflicts are the paths of the files whose object Upload would create, would
	// find already archived with the same content, and would refuse (ErrObjectConflict).
	ToUpload  []string
	Reused    []string
	Conflicts []string
	// Parameters is what Upload would do with the parameters object, whose entry is Manifest.Parameters:
	// ParametersNone when the run is AlreadyComplete.
	Parameters ParametersAction
	// CreatePermissionErr is why the store could not say whether the caller can create objects (nil when
	// it answered). It is a warning, not a failure of the plan.
	CreatePermissionErr error
}

// PlanUpload is the dry run of Upload: it does everything Upload does before writing and never calls
// ObjectStore.Create. It hashes the files, reads the archive (the manifest of loc and the attributes of
// every object of the run) and asks the store whether the caller can create objects.
//
// It fails where Upload would: ErrRunExists when loc holds a complete run with other files,
// ErrRunWithoutParameters and ErrParametersConflict when it holds this run archived with no parameters or
// with other ones, ErrParametersConflict too when a partial upload left a parameters object with other content,
// ErrObjectConflict when an object exists with other content (every file is checked first; the error is the
// one of the first conflict, also when a later object cannot be read), and ErrNoCreatePermission when the
// store says the caller cannot create objects. A store that cannot answer that question is not a failure:
// see UploadPlan.CreatePermissionErr.
// The plan is returned along with these errors (it is nil only when the files could not be hashed or the
// parameters given are invalid).
//
// sources (optional) maps a relative path to the local file to hash for it, for files that Upload would
// find in dir but are not there yet; every other file is read from dir.
//
// The plan covers the parameters object too (params, required as in Upload): the existing one, if any, is
// read back (it is small) to tell whether it holds the same content (UploadPlan.Parameters: to upload, or
// already archived; other content is the ErrParametersConflict above).
func PlanUpload(
	ctx context.Context, store ObjectStore, loc Location, dir string, files []string, sources map[string]string,
	dataVersion int, info map[string]string, params *Parameters,
) (*UploadPlan, error) {
	wantParameters, err := params.entry()
	if err != nil {
		return nil, err
	}
	manifest, err := buildManifest(dir, files, sources, dataVersion, info)
	if err != nil {
		return nil, err
	}
	plan := &UploadPlan{Manifest: manifest}

	done, err := checkExistingRun(ctx, store, loc, manifest, wantParameters)
	if err != nil {
		return plan, err
	}
	if done != nil {
		plan.Manifest, plan.AlreadyComplete = done.Manifest, true
		return plan, nil
	}

	var firstConflict error
	for i := range manifest.Files {
		entry := &manifest.Files[i]
		reused, err := matchExisting(ctx, store, loc.ObjectName(entry.Object), entry)
		switch {
		case errors.Is(err, ErrObjectConflict):
			plan.Conflicts = append(plan.Conflicts, entry.Path)
			if firstConflict == nil {
				firstConflict = err
			}
		case err != nil:
			if firstConflict != nil { // Upload would have stopped at that conflict, before this object
				return plan, firstConflict
			}
			return plan, err
		case reused:
			plan.Reused = append(plan.Reused, entry.Path)
		default:
			plan.ToUpload = append(plan.ToUpload, entry.Path)
		}
	}
	if firstConflict != nil {
		return plan, firstConflict
	}
	manifest.Parameters, plan.Parameters, err = planParameters(ctx, store, loc, params)
	if err != nil {
		return plan, err
	}

	allowed, err := store.CanCreateObjects(ctx)
	switch {
	case err != nil:
		log.Warnf("archive: could not check the permission to create objects in %s: %v", loc, err)
		plan.CreatePermissionErr = err
	case !allowed:
		return plan, fmt.Errorf("%s: %w", loc, ErrNoCreatePermission)
	}
	return plan, nil
}
