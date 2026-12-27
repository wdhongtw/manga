package box

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// RawFolder represents a directory containing comic images and an optional
// root ComicInfo.xml file.
type RawFolder struct {
	path string
}

// OpenRawFolder returns a RawFolder handle after verifying dir exists and is a
// directory. It does not keep an open file descriptor.
func OpenRawFolder(dir string) (*RawFolder, error) {
	clean := filepath.Clean(dir)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("box: %q is not a directory", clean)
	}
	return &RawFolder{path: clean}, nil
}

// Path returns the cleaned directory path.
func (f *RawFolder) Path() string {
	return f.path
}

// ReadMetadata reads the root ComicInfo.xml file (matched case-insensitively)
// from the folder. It returns ErrMetadataNotFound if absent, or
// ErrDuplicateMetadata if multiple case variants exist at the folder root.
func (f *RawFolder) ReadMetadata() ([]byte, error) {
	entries, err := os.ReadDir(f.path)
	if err != nil {
		return nil, err
	}
	var matched string
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), MetadataFilename) {
			continue
		}
		full := filepath.Join(f.path, entry.Name())
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if matched != "" {
			return nil, fmt.Errorf("%w: %q and %q", ErrDuplicateMetadata, matched, entry.Name())
		}
		matched = entry.Name()
	}
	if matched == "" {
		return nil, ErrMetadataNotFound
	}
	return os.ReadFile(filepath.Join(f.path, matched))
}

type folderImageFile struct {
	archivePath string
	diskPath    string
	size        uint64
	modTime     time.Time
}

// Normalize transforms RawFolder into a NormalizedCbz written
// atomically via a temporary file in dstPath's directory.
//
// If the folder contains a root ComicInfo.xml, its bytes are preserved unless
// WithOverrideMetadata is passed. Otherwise, fallbackMetadata is written as the
// tail ComicInfo.xml verbatim.
func (f *RawFolder) Normalize(dstPath string, fallbackMetadata []byte, opts ...NormalizeOption) (*NormalizedCbz, error) {
	cfg := applyNormalizeOptions(opts)

	var images []folderImageFile
	collisions := newPathCollisionTracker(64)
	var metaDiskPath string
	var metaModTime time.Time

	err := filepath.WalkDir(f.path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == f.path {
			return nil
		}
		relOS, err := filepath.Rel(f.path, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(relOS)

		if d.IsDir() {
			if isOSJunkPath(relSlash) {
				return fs.SkipDir
			}
			return nil
		}
		if isOSJunkPath(relSlash) {
			return nil
		}

		isMeta := isRootMetadataName(relSlash)
		isImg := !isMeta && isImagePath(relSlash)

		// In non-strict mode, skip non-image/non-metadata files before running
		// path checks or os.Stat so unrelated files or dangling symlinks do not
		// abort normalization.
		if !isMeta && !isImg {
			if cfg.strictImages {
				return fmt.Errorf("%w: %q", ErrUnsupportedFile, relSlash)
			}
			return nil
		}

		if err := validateArchivePath(relSlash); err != nil {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			statInfo, statErr := os.Stat(p)
			if statErr != nil {
				return statErr
			}
			if !statInfo.Mode().IsRegular() {
				return nil
			}
			info = statInfo
		}

		if isMeta {
			if metaDiskPath != "" {
				return fmt.Errorf("%w: %q and %q", ErrDuplicateMetadata, metaDiskPath, p)
			}
			metaDiskPath = p
			metaModTime = info.ModTime()
			return nil
		}

		if err := collisions.add(relSlash); err != nil {
			return err
		}
		images = append(images, folderImageFile{
			archivePath: relSlash,
			diskPath:    p,
			size:        uint64(info.Size()),
			modTime:     info.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Ensure ComicInfo.xml does not collide with an existing subdirectory name.
	if err := collisions.add(MetadataFilename); err != nil {
		return nil, err
	}

	slices.SortFunc(images, func(a, b folderImageFile) int {
		return compareNatural(a.archivePath, b.archivePath)
	})

	metaBytes := fallbackMetadata
	if metaDiskPath != "" && !cfg.overrideMetadata {
		metaBytes, err = os.ReadFile(metaDiskPath)
		if err != nil {
			return nil, err
		}
	} else {
		metaModTime = time.Now()
	}

	cleanDst := filepath.Clean(dstPath)
	if err := writeNormalizedAtomic(cleanDst, 0o644, nil, func(w *normalizedWriter) error {
		for _, img := range images {
			sf, err := os.Open(img.diskPath)
			if err != nil {
				return err
			}
			dosT, dosD := timeToDOSTimeDate(img.modTime)
			_, werr := w.writeStreamEntry(img.archivePath, dosT, dosD, img.size, sf)
			cerr := sf.Close()
			if werr != nil {
				return werr
			}
			if cerr != nil {
				return cerr
			}
		}
		dosT, dosD := timeToDOSTimeDate(metaModTime)
		return w.writeBytesEntry(MetadataFilename, dosT, dosD, metaBytes)
	}); err != nil {
		return nil, err
	}

	return &NormalizedCbz{path: cleanDst}, nil
}

func writeNormalizedAtomic(dstPath string, perm fs.FileMode, beforeRename func() error, writeFn func(w *normalizedWriter) error) error {
	if st, err := os.Stat(dstPath); err == nil && st.IsDir() {
		return fmt.Errorf("box: destination %q is a directory", dstPath)
	}

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dstDir, ".cbz-norm-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	w := newNormalizedWriter(tmp)
	if err := writeFn(w); err != nil {
		return err
	}
	if err := w.finish(); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	success = true
	return nil
}
