package box

import (
	"errors"
	"fmt"
)

var (
	// ErrNotNormalized indicates a valid ZIP file does not satisfy the
	// NormalizedCbz layout invariants.
	ErrNotNormalized = errors.New("box: cbz is not normalized")

	// ErrMetadataNotFound indicates no root ComicInfo.xml exists in the source.
	ErrMetadataNotFound = errors.New("box: ComicInfo.xml not found")

	// ErrDuplicateMetadata indicates multiple root ComicInfo.xml entries
	// (including case variants) exist in the source.
	ErrDuplicateMetadata = errors.New("box: duplicate ComicInfo.xml entries")

	// ErrDuplicateEntry indicates a case-insensitive duplicate archive path or
	// a file-vs-directory path collision.
	ErrDuplicateEntry = errors.New("box: duplicate or colliding archive entry path")

	// ErrInvalidZip indicates the file is not a valid ZIP archive.
	ErrInvalidZip = errors.New("box: invalid zip archive")

	// ErrUnsupportedFile indicates a non-image, non-junk file was encountered
	// when WithStrictImages is enabled.
	ErrUnsupportedFile = errors.New("box: unsupported non-image file")

	// ErrUnsafePath indicates an archive entry contains an unsafe path
	// (absolute path, parent traversal, backslash, or NUL byte).
	ErrUnsafePath = errors.New("box: unsafe archive path")

	// ErrDirExists indicates the Extract destination path already exists and
	// WithOverwriteExtract was not enabled.
	ErrDirExists = errors.New("box: destination directory already exists")
)

// NotNormalizedError describes why a CBZ file failed NormalizedCbz validation.
// It wraps ErrNotNormalized so callers can check with errors.Is.
type NotNormalizedError struct {
	Reason string
	Entry  string
}

func (e *NotNormalizedError) Error() string {
	if e.Entry != "" {
		return fmt.Sprintf("%s: %s (entry %q)", ErrNotNormalized.Error(), e.Reason, e.Entry)
	}
	return fmt.Sprintf("%s: %s", ErrNotNormalized.Error(), e.Reason)
}

func (e *NotNormalizedError) Unwrap() error {
	return ErrNotNormalized
}

func notNormalized(reason, entry string) error {
	return &NotNormalizedError{Reason: reason, Entry: entry}
}
