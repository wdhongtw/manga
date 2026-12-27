package box

import (
	"fmt"
	"path"
	"strings"
)

// MetadataFilename is the canonical root filename for ComicInfo metadata inside
// a NormalizedCbz archive.
const MetadataFilename = "ComicInfo.xml"

var supportedImageExts = map[string]struct{}{
	".jpg":  {},
	".jpeg": {},
	".png":  {},
	".webp": {},
	".gif":  {},
	".avif": {},
	".jxl":  {},
	".bmp":  {},
	".tif":  {},
	".tiff": {},
}

func isRootMetadataName(name string) bool {
	return !strings.Contains(name, "/") && strings.EqualFold(name, MetadataFilename)
}

func isImagePath(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	_, ok := supportedImageExts[ext]
	return ok
}

func isOSJunkPath(name string) bool {
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return false
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if strings.EqualFold(seg, "__MACOSX") {
			return true
		}
	}
	base := parts[len(parts)-1]
	if strings.HasPrefix(base, "._") {
		return true
	}
	switch strings.ToLower(base) {
	case ".ds_store", "thumbs.db", "desktop.ini":
		return true
	}
	return false
}

// validateArchivePath checks that a ZIP entry path is a clean, safe, relative
// forward-slash file path (no leading/trailing slash, no backslashes, no NUL,
// no "." or ".." segments, no Windows drive prefix, <= 65535 bytes).
func validateArchivePath(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty entry name", ErrUnsafePath)
	}
	if len(name) > int(maxUint16) {
		return fmt.Errorf("%w: entry name exceeds 65535 bytes", ErrUnsafePath)
	}
	if strings.ContainsRune(name, '\x00') {
		return fmt.Errorf("%w: NUL byte in %q", ErrUnsafePath, name)
	}
	if strings.ContainsRune(name, '\\') {
		return fmt.Errorf("%w: backslash in %q", ErrUnsafePath, name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("%w: leading slash in %q", ErrUnsafePath, name)
	}
	if strings.HasSuffix(name, "/") {
		return fmt.Errorf("%w: directory entry %q", ErrUnsafePath, name)
	}
	if len(name) >= 2 && name[1] == ':' && ((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return fmt.Errorf("%w: drive prefix in %q", ErrUnsafePath, name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid path segment in %q", ErrUnsafePath, name)
		}
	}
	return nil
}

// pathCollisionTracker detects case-insensitive duplicate file paths as well as
// file-vs-directory collisions (e.g. "ch1.jpg" alongside "ch1.jpg/01.jpg").
type pathCollisionTracker struct {
	files map[string]string
	dirs  map[string]string
}

func newPathCollisionTracker(capHint int) *pathCollisionTracker {
	return &pathCollisionTracker{
		files: make(map[string]string, capHint),
		dirs:  make(map[string]string),
	}
}

func (t *pathCollisionTracker) add(name string) error {
	lower := strings.ToLower(name)
	if prev, ok := t.files[lower]; ok {
		return fmt.Errorf("%w: %q and %q", ErrDuplicateEntry, prev, name)
	}
	if prev, ok := t.dirs[lower]; ok {
		return fmt.Errorf("%w: file %q collides with directory prefix of %q", ErrDuplicateEntry, name, prev)
	}
	t.files[lower] = name

	// Check every parent directory prefix against existing files and record it.
	for idx := strings.IndexByte(lower, '/'); idx >= 0; {
		prefix := lower[:idx]
		if prev, ok := t.files[prefix]; ok {
			return fmt.Errorf("%w: directory prefix of %q collides with file %q", ErrDuplicateEntry, name, prev)
		}
		if _, ok := t.dirs[prefix]; !ok {
			t.dirs[prefix] = name
		}
		next := strings.IndexByte(lower[idx+1:], '/')
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	return nil
}

// compareNatural defines a strict total order over archive paths using
// segment-by-segment natural sorting (numeric runs compared by integer value,
// text runs compared case-insensitively, with raw byte comparison as the final
// deterministic tie-breaker).
func compareNatural(a, b string) int {
	if a == b {
		return 0
	}
	segsA := strings.Split(a, "/")
	segsB := strings.Split(b, "/")
	n := min(len(segsA), len(segsB))
	for i := 0; i < n; i++ {
		if cmp := compareNaturalSegment(segsA[i], segsB[i]); cmp != 0 {
			return cmp
		}
	}
	if len(segsA) != len(segsB) {
		if len(segsA) < len(segsB) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func compareNaturalSegment(a, b string) int {
	ia, ib := 0, 0
	na, nb := len(a), len(b)
	for ia < na && ib < nb {
		da := isASCIIDigit(a[ia])
		db := isASCIIDigit(b[ib])
		if da && db {
			ja := ia
			for ja < na && isASCIIDigit(a[ja]) {
				ja++
			}
			jb := ib
			for jb < nb && isASCIIDigit(b[jb]) {
				jb++
			}
			if cmp := compareDigitRuns(a[ia:ja], b[ib:jb]); cmp != 0 {
				return cmp
			}
			ia, ib = ja, jb
			continue
		}
		if da != db {
			// Digits sort before non-digits in natural segment ordering.
			if da {
				return -1
			}
			return 1
		}
		ca := toLowerASCII(a[ia])
		cb := toLowerASCII(b[ib])
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	if ia < na {
		return 1
	}
	if ib < nb {
		return -1
	}
	return 0
}

func compareDigitRuns(a, b string) int {
	sa := strings.TrimLeft(a, "0")
	sb := strings.TrimLeft(b, "0")
	if len(sa) != len(sb) {
		if len(sa) < len(sb) {
			return -1
		}
		return 1
	}
	return strings.Compare(sa, sb)
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func toLowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
