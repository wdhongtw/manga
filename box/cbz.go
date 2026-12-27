package box

import (
	"compress/flate"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const methodDeflate uint16 = 8

// Cbz represents an ordinary CBZ archive in any valid ZIP layout or
// compression.
type Cbz struct {
	path string
}

// OpenCbz returns a Cbz handle after verifying path exists and is not a
// directory. It does not keep an open file descriptor.
func OpenCbz(path string) (*Cbz, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("box: %q is a directory, not a cbz file", clean)
	}
	return &Cbz{path: clean}, nil
}

// Path returns the cleaned file path.
func (z *Cbz) Path() string {
	return z.path
}

// ValidateNormalized returns nil if the archive satisfies every NormalizedCbz
// invariant, or an error wrapping ErrNotNormalized (or ErrInvalidZip / I/O
// error) otherwise.
func (z *Cbz) ValidateNormalized() error {
	f, err := os.Open(z.path)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	_, err = inspectArchive(f, info.Size(), true)
	return err
}

// IsNormalized reports whether the archive satisfies every NormalizedCbz
// invariant. A valid ZIP that fails normalization returns (false, nil).
func (z *Cbz) IsNormalized() (bool, error) {
	err := z.ValidateNormalized()
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrNotNormalized) {
		return false, nil
	}
	return false, err
}

// AsNormalized validates the archive and returns a NormalizedCbz handle if it
// already satisfies all NormalizedCbz invariants.
func (z *Cbz) AsNormalized() (*NormalizedCbz, error) {
	if err := z.ValidateNormalized(); err != nil {
		return nil, err
	}
	return &NormalizedCbz{path: z.path}, nil
}

// ReadMetadata reads the root ComicInfo.xml (case-insensitive) from any valid
// CBZ archive (32-bit or ZIP64, STORE or DEFLATE).
func (z *Cbz) ReadMetadata() ([]byte, error) {
	f, err := os.Open(z.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	eocd, err := findEOCD(f, info.Size())
	if err != nil {
		return nil, err
	}
	entries, err := parseCentralDirectory(f, eocd)
	if err != nil {
		return nil, err
	}

	var matched *cdEntry
	for i := range entries {
		if isRootMetadataName(entries[i].name) {
			if matched != nil {
				return nil, fmt.Errorf("%w: %q and %q", ErrDuplicateMetadata, matched.name, entries[i].name)
			}
			matched = &entries[i]
		}
	}
	if matched == nil {
		return nil, ErrMetadataNotFound
	}
	return readEntryBytes(f, eocd.baseOffset, *matched)
}

// Normalize transforms an ordinary Cbz into a NormalizedCbz written atomically
// via a temporary file in dstPath's directory.
//
// When dstPath resolves to the same file as z.Path(), the conversion safely
// replaces it in place. If the source is already normalized and
// WithOverrideMetadata is not set, dstPath == srcPath is a fast no-op.
func (z *Cbz) Normalize(dstPath string, fallbackMetadata []byte, opts ...NormalizeOption) (*NormalizedCbz, error) {
	cfg := applyNormalizeOptions(opts)
	cleanDst := filepath.Clean(dstPath)

	sameFile, err := isSameFilePath(z.path, cleanDst)
	if err != nil {
		return nil, err
	}
	if sameFile && !cfg.overrideMetadata {
		if err := z.ValidateNormalized(); err == nil {
			return &NormalizedCbz{path: cleanDst}, nil
		}
	}

	src, err := os.Open(z.path)
	if err != nil {
		return nil, err
	}
	srcClosed := false
	closeSrc := func() error {
		if srcClosed {
			return nil
		}
		srcClosed = true
		return src.Close()
	}
	defer closeSrc()

	info, err := src.Stat()
	if err != nil {
		return nil, err
	}
	outPerm := fs.FileMode(0o644)
	if sameFile {
		outPerm = info.Mode().Perm()
	}

	eocd, err := findEOCD(src, info.Size())
	if err != nil {
		return nil, err
	}
	entries, err := parseCentralDirectory(src, eocd)
	if err != nil {
		return nil, err
	}

	var images []cdEntry
	collisions := newPathCollisionTracker(len(entries))
	var metaEntry *cdEntry

	for i := range entries {
		e := entries[i]
		// Validate path safety before skipping OS junk or directory entries so
		// crafted traversal names like "../../.DS_Store" or "/" are rejected.
		if strings.HasSuffix(e.name, "/") {
			trimmed := strings.TrimSuffix(e.name, "/")
			if trimmed == "" {
				return nil, fmt.Errorf("%w: root directory entry %q", ErrUnsafePath, e.name)
			}
			if err := validateArchivePath(trimmed); err != nil {
				return nil, err
			}
			continue
		}
		if err := validateArchivePath(e.name); err != nil {
			return nil, err
		}
		if isOSJunkPath(e.name) {
			continue
		}
		if e.flags&flagEncrypted != 0 {
			return nil, fmt.Errorf("%w: encrypted entry %q is not supported", ErrInvalidZip, e.name)
		}
		if isRootMetadataName(e.name) {
			if metaEntry != nil {
				return nil, fmt.Errorf("%w: %q and %q", ErrDuplicateMetadata, metaEntry.name, e.name)
			}
			copyEntry := e
			metaEntry = &copyEntry
			continue
		}
		if !isImagePath(e.name) {
			if cfg.strictImages {
				return nil, fmt.Errorf("%w: %q", ErrUnsupportedFile, e.name)
			}
			continue
		}
		if err := collisions.add(e.name); err != nil {
			return nil, err
		}
		images = append(images, e)
	}

	// Reject archives containing a directory named "ComicInfo.xml/...".
	if err := collisions.add(MetadataFilename); err != nil {
		return nil, err
	}

	slices.SortFunc(images, func(a, b cdEntry) int {
		return compareNatural(a.name, b.name)
	})

	metaBytes := fallbackMetadata
	dosT, dosD := timeToDOSTimeDate(time.Now())
	if metaEntry != nil && !cfg.overrideMetadata {
		metaBytes, err = readEntryBytes(src, eocd.baseOffset, *metaEntry)
		if err != nil {
			return nil, err
		}
		dosT, dosD = metaEntry.modTime, metaEntry.modDate
	}

	if err := writeNormalizedAtomic(cleanDst, outPerm, closeSrc, func(w *normalizedWriter) error {
		for _, img := range images {
			rc, err := openEntryReader(src, eocd.baseOffset, img)
			if err != nil {
				return err
			}
			gotCRC, werr := w.writeStreamEntry(img.name, img.modTime, img.modDate, img.uncompSize, rc)
			cerr := rc.Close()
			if werr != nil {
				return fmt.Errorf("%w: %v", ErrInvalidZip, werr)
			}
			if cerr != nil {
				return cerr
			}
			if gotCRC != img.crc32 {
				return fmt.Errorf("%w: CRC-32 mismatch for %q (got 0x%08x, want 0x%08x)", ErrInvalidZip, img.name, gotCRC, img.crc32)
			}
		}
		return w.writeBytesEntry(MetadataFilename, dosT, dosD, metaBytes)
	}); err != nil {
		return nil, err
	}

	return &NormalizedCbz{path: cleanDst}, nil
}

func openEntryReader(r io.ReaderAt, baseOffset int64, e cdEntry) (io.ReadCloser, error) {
	if e.flags&flagEncrypted != 0 {
		return nil, fmt.Errorf("%w: encrypted entry %q", ErrInvalidZip, e.name)
	}
	if e.localHeaderOff > math.MaxInt64 || e.compSize > math.MaxInt64 || e.uncompSize > math.MaxInt64-1 {
		return nil, fmt.Errorf("%w: entry %q offset or size overflows int64", ErrInvalidZip, e.name)
	}
	if baseOffset < 0 || int64(e.localHeaderOff) > math.MaxInt64-baseOffset {
		return nil, fmt.Errorf("%w: entry %q offset overflows int64", ErrInvalidZip, e.name)
	}
	lfhOff := baseOffset + int64(e.localHeaderOff)
	lfh, err := readLFH(r, lfhOff)
	if err != nil {
		return nil, err
	}
	hdrLen := int64(lfhFixedLen) + int64(lfh.nameLen) + int64(lfh.extraLen)
	if hdrLen > math.MaxInt64-lfhOff {
		return nil, fmt.Errorf("%w: entry %q data offset overflows int64", ErrInvalidZip, e.name)
	}
	dataOff := lfhOff + hdrLen
	sr := io.NewSectionReader(r, dataOff, int64(e.compSize))

	switch e.method {
	case methodStore:
		return io.NopCloser(sr), nil
	case methodDeflate:
		return flate.NewReader(sr), nil
	default:
		return nil, fmt.Errorf("%w: unsupported compression method %d for %q", ErrInvalidZip, e.method, e.name)
	}
}

func readEntryBytes(r io.ReaderAt, baseOffset int64, e cdEntry) ([]byte, error) {
	rc, err := openEntryReader(r, baseOffset, e)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	// Bound read to uncompSize+1 to defeat DEFLATE bombs lying about uncompSize.
	limited := io.LimitReader(rc, int64(e.uncompSize)+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("%w: read entry %q: %v", ErrInvalidZip, e.name, err)
	}
	if uint64(len(data)) != e.uncompSize {
		return nil, fmt.Errorf("%w: entry %q size mismatch (got %d, want %d)", ErrInvalidZip, e.name, len(data), e.uncompSize)
	}
	if crc := crc32.ChecksumIEEE(data); crc != e.crc32 {
		return nil, fmt.Errorf("%w: CRC-32 mismatch for %q (got 0x%08x, want 0x%08x)", ErrInvalidZip, e.name, crc, e.crc32)
	}
	return data, nil
}

func isSameFilePath(a, b string) (bool, error) {
	absA, err := filepath.Abs(a)
	if err != nil {
		return false, err
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		return false, err
	}
	if absA == absB {
		return true, nil
	}
	infoA, errA := os.Stat(absA)
	infoB, errB := os.Stat(absB)
	if errA == nil && errB == nil {
		return os.SameFile(infoA, infoB), nil
	}
	return false, nil
}
