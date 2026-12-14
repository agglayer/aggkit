package exit_certificate

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/agglayer/aggkit/aggkit/log"
)

// dirMetaFiles is the subdirectory of options.outputDir where --step upload copies options.archiveMetaFiles.
const dirMetaFiles = "metafiles"

// validateArchiveMetaFiles checks options.archiveMetaFiles: no empty entry and unique basenames (every file
// is copied as metafiles/<basename>, so two files with the same name would overwrite each other).
func validateArchiveMetaFiles(files []string) error {
	seen := make(map[string]string, len(files))
	for i, f := range files {
		if strings.TrimSpace(f) == "" {
			return fmt.Errorf("invalid options.archiveMetaFiles[%d]: empty path", i)
		}
		base := filepath.Base(filepath.Clean(f))
		if prev, ok := seen[base]; ok {
			return fmt.Errorf("invalid options.archiveMetaFiles: %q and %q have the same file name %q "+
				"(both would be copied to %s/%s)", prev, f, base, dirMetaFiles, base)
		}
		seen[base] = f
	}
	return nil
}

// copyMetaFiles copies every options.archiveMetaFiles entry, as is, into <outputDir>/metafiles/<basename>
// (files there that are no longer listed are removed). runUpload calls it right before collecting the files
// to archive, so the meta files are uploaded, zstd-compressed once, like any other file of the run.
// planMetaFiles mirrors it for the dry run: a change here must be reflected there.
func copyMetaFiles(opts Options) error {
	if len(opts.ArchiveMetaFiles) == 0 {
		return nil
	}
	dir := filepath.Join(opts.OutputDir, dirMetaFiles)
	if err := os.MkdirAll(dir, dirPermissions); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	keep := make(map[string]bool, len(opts.ArchiveMetaFiles))
	for _, src := range opts.ArchiveMetaFiles {
		name := filepath.Base(filepath.Clean(src))
		dst := filepath.Join(dir, name)
		if err := copyMetaFile(src, dst); err != nil {
			return fmt.Errorf("options.archiveMetaFiles: %w", err)
		}
		keep[name] = true
		log.Infof("Meta file %s copied to %s", src, dst)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		p := filepath.Join(dir, e.Name())
		log.Infof("Removing %s: not in options.archiveMetaFiles", p)
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("remove %s: %w", p, err)
		}
	}
	return nil
}

// checkMetaFile checks that the meta file src exists and is a regular file.
func checkMetaFile(src string) error {
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("meta file %s: %w", src, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("meta file %s is not a regular file", src)
	}
	return nil
}

// copyMetaFile copies src to dst (through dst+".partial", renamed once complete).
func copyMetaFile(src, dst string) (err error) {
	if err := checkMetaFile(src); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open meta file %s: %w", src, err)
	}
	defer in.Close()

	tmp := dst + ".partial"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, filePermissions)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmp, dst, err)
	}
	return nil
}

// planMetaFiles is copyMetaFiles without the writes, for the dry run of the upload: it goes through the same
// steps in the same order and fails where copyMetaFiles would, with the same error, on what it can see
// without writing (metafiles is not a directory, a source that is missing or not a regular file, a
// destination or its .partial that is a directory). It returns what metafiles/ would hold afterwards: file
// name → the source it would be copied from. Everything else in the directory would be removed, so it is
// not looked at. Keep it in step with copyMetaFiles and copyMetaFile.
func planMetaFiles(opts Options) (map[string]string, error) {
	if len(opts.ArchiveMetaFiles) == 0 {
		return nil, nil
	}
	dir := filepath.Join(opts.OutputDir, dirMetaFiles)
	// os.MkdirAll(dir): fine when it is a directory or does not exist (the output dir does).
	if info, err := os.Stat(dir); err == nil {
		if !info.IsDir() {
			return nil, fmt.Errorf("create %s: %w", dir, &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR})
		}
	} else if _, lerr := os.Lstat(dir); lerr == nil { // a dangling symlink
		return nil, fmt.Errorf("create %s: %w", dir, &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.EEXIST})
	}
	planned := make(map[string]string, len(opts.ArchiveMetaFiles))
	for _, src := range opts.ArchiveMetaFiles {
		name := filepath.Base(filepath.Clean(src))
		if err := planMetaFile(src, filepath.Join(dir, name)); err != nil {
			return nil, fmt.Errorf("options.archiveMetaFiles: %w", err)
		}
		planned[name] = src
	}
	return planned, nil
}

// planMetaFile is copyMetaFile without the writes (see planMetaFiles).
func planMetaFile(src, dst string) error {
	if err := checkMetaFile(src); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open meta file %s: %w", src, err)
	}
	_ = in.Close()
	// os.OpenFile(tmp, O_CREATE|O_WRONLY|O_TRUNC) fails on a directory.
	tmp := dst + ".partial"
	if info, err := os.Stat(tmp); err == nil && info.IsDir() {
		return fmt.Errorf("create %s: %w", tmp, &fs.PathError{Op: "open", Path: tmp, Err: syscall.EISDIR})
	}
	// os.Rename(tmp, dst) replaces a file or a symlink, and fails on a directory.
	if info, err := os.Lstat(dst); err == nil && info.IsDir() {
		return fmt.Errorf("rename %s to %s: %w", tmp, dst,
			&os.LinkError{Op: "rename", Old: tmp, New: dst, Err: syscall.EEXIST})
	}
	return nil
}
