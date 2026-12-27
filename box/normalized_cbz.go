package box

import (
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"time"
)

// NormalizedCbz represents a CBZ archive verified to satisfy all normalized
// layout invariants. Only NormalizedCbz exposes WriteMetadata.
type NormalizedCbz struct {
	path string
}

// OpenNormalizedCbz verifies that path exists and satisfies all NormalizedCbz
// invariants before returning a handle. It does not keep an open file
// descriptor.
func OpenNormalizedCbz(path string) (*NormalizedCbz, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("box: %q is a directory, not a cbz file", clean)
	}
	n := &NormalizedCbz{path: clean}
	if err := n.ValidateNormalized(); err != nil {
		return nil, err
	}
	return n, nil
}

// Path returns the cleaned file path.
func (n *NormalizedCbz) Path() string {
	return n.path
}

// ValidateNormalized performs a full structural check of all NormalizedCbz
// invariants.
func (n *NormalizedCbz) ValidateNormalized() error {
	f, err := os.Open(n.path)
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

// IsNormalized reports whether the file still satisfies all NormalizedCbz
// invariants.
func (n *NormalizedCbz) IsNormalized() (bool, error) {
	err := n.ValidateNormalized()
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrNotNormalized) {
		return false, nil
	}
	return false, err
}

// ReadMetadata reads the tail ComicInfo.xml bytes directly from the
// NormalizedCbz archive without scanning image payloads.
func (n *NormalizedCbz) ReadMetadata() ([]byte, error) {
	f, err := os.Open(n.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	layout, err := inspectArchive(f, info.Size(), false)
	if err != nil {
		return nil, err
	}

	dataOff := int64(layout.metaEntry.localHeaderOff) + int64(lfhFixedLen) + int64(layout.metaLFH.nameLen) + int64(layout.metaLFH.extraLen)
	data := make([]byte, layout.metaEntry.uncompSize)
	if len(data) > 0 {
		if _, err := f.ReadAt(data, dataOff); err != nil {
			return nil, fmt.Errorf("%w: read ComicInfo.xml payload: %v", ErrInvalidZip, err)
		}
	}
	if crc := crc32.ChecksumIEEE(data); crc != layout.metaEntry.crc32 {
		return nil, fmt.Errorf("%w: ComicInfo.xml CRC-32 mismatch (got 0x%08x, want 0x%08x)", ErrInvalidZip, crc, layout.metaEntry.crc32)
	}
	return data, nil
}

// WriteMetadata updates the tail ComicInfo.xml in place in O(K+C) time without
// touching or moving any image bytes.
//
// It preserves all image Central Directory headers verbatim, rewrites only the
// tail ComicInfo.xml entry, Central Directory, and (ZIP64) EOCD via WriteAt +
// Truncate + Sync, and automatically upgrades/downgrades ZIP64 on demand.
func (n *NormalizedCbz) WriteMetadata(data []byte) error {
	f, err := os.OpenFile(n.path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	layout, err := inspectArchive(f, info.Size(), false)
	if err != nil {
		return err
	}

	writeOff := layout.metaEntry.localHeaderOff
	dosT, dosD := timeToDOSTimeDate(time.Now())
	crc := crc32.ChecksumIEEE(data)
	metaSize := uint64(len(data))

	newLFH := encodeLFH(MetadataFilename, dosT, dosD, crc, metaSize)
	newCDOff := writeOff + uint64(len(newLFH)) + metaSize
	newMetaCDH, metaUsedZ64 := encodeCDH(MetadataFilename, dosT, dosD, crc, metaSize, writeOff)

	var cdSize uint64
	imgCount := len(layout.entries) - 1
	for i := 0; i < imgCount; i++ {
		cdSize += uint64(len(layout.entries[i].rawBytes))
	}
	cdSize += uint64(len(newMetaCDH))

	anyEntryZ64 := layout.imageZip64 || metaUsedZ64
	estTailLen := uint64(len(newLFH)) + metaSize + cdSize + zip64EOCDFixedLen + zip64LocLen + eocdFixedLen
	buf := make([]byte, 0, estTailLen)
	buf = append(buf, newLFH...)
	buf = append(buf, data...)
	for i := 0; i < imgCount; i++ {
		buf = append(buf, layout.entries[i].rawBytes...)
	}
	buf = append(buf, newMetaCDH...)
	buf = appendEOCD(buf, uint64(len(layout.entries)), cdSize, newCDOff, anyEntryZ64)

	if _, err := f.WriteAt(buf, int64(writeOff)); err != nil {
		return err
	}
	newEOF := int64(writeOff) + int64(len(buf))
	if err := f.Truncate(newEOF); err != nil {
		return err
	}
	return f.Sync()
}

// Extract unpacks NormalizedCbz into a RawFolder at dstDir.
//
// If dstDir already exists (whether empty, non-empty, a file, or a symlink),
// Extract returns ErrDirExists unless WithOverwriteExtract is passed. Writes
// inside dstDir are confined via os.OpenRoot so pre-existing symlinks cannot
// escape dstDir.
func (n *NormalizedCbz) Extract(dstDir string, opts ...ExtractOption) (*RawFolder, error) {
	cfg := applyExtractOptions(opts)
	cleanDst := filepath.Clean(dstDir)

	if info, err := os.Lstat(cleanDst); err == nil {
		if !cfg.overwrite {
			return nil, fmt.Errorf("%w: %q", ErrDirExists, cleanDst)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("box: destination %q exists and is not a real directory", cleanDst)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.Open(n.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	layout, err := inspectArchive(f, info.Size(), true)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(cleanDst, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cleanDst)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	for i, e := range layout.entries {
		relPath := filepath.FromSlash(e.name)
		if dir := filepath.Dir(relPath); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		if err := extractStoredEntry(root, f, layout.dataOffsets[i], e, relPath); err != nil {
			return nil, err
		}
	}

	return &RawFolder{path: cleanDst}, nil
}

func extractStoredEntry(root *os.Root, r io.ReaderAt, dataOff int64, e cdEntry, relPath string) error {
	out, err := root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}

	sr := io.NewSectionReader(r, dataOff, int64(e.compSize))
	hasher := crc32.NewIEEE()
	n, copyErr := io.Copy(io.MultiWriter(out, hasher), sr)
	closeErr := out.Close()

	if copyErr != nil {
		_ = root.Remove(relPath)
		return copyErr
	}
	if closeErr != nil {
		_ = root.Remove(relPath)
		return closeErr
	}
	if uint64(n) != e.uncompSize {
		_ = root.Remove(relPath)
		return fmt.Errorf("%w: extracted %q size mismatch (got %d, want %d)", ErrInvalidZip, e.name, n, e.uncompSize)
	}
	if crc := hasher.Sum32(); crc != e.crc32 {
		_ = root.Remove(relPath)
		return fmt.Errorf("%w: extracted %q CRC-32 mismatch (got 0x%08x, want 0x%08x)", ErrInvalidZip, e.name, crc, e.crc32)
	}
	return nil
}
