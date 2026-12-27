package box

import (
	"fmt"
	"io"
)

type normalizedLayout struct {
	eocd        *eocdInfo
	entries     []cdEntry
	dataOffsets []int64 // populated when checkAllLFH == true
	metaEntry   cdEntry
	metaLFH     *lfhHeader
	imageZip64  bool // true if any non-metadata (image) entry uses ZIP64 extra
	totalLength int64
}

// inspectArchive verifies all NormalizedCbz invariants. When checkAllLFH is
// true, every entry's LFH is read and checked for physical contiguity and
// header consistency; when false (fast path for tail ReadMetadata/WriteMetadata),
// all EOCD and CD invariants plus the tail ComicInfo.xml LFH are verified.
func inspectArchive(r io.ReaderAt, fileSize int64, checkAllLFH bool) (*normalizedLayout, error) {
	eocd, err := findEOCD(r, fileSize)
	if err != nil {
		return nil, err
	}
	if eocd.baseOffset != 0 {
		return nil, notNormalized("archive has non-zero base offset (SFX prefix)", "")
	}
	if eocd.commentLen != 0 {
		return nil, notNormalized("archive has non-empty EOCD comment", "")
	}
	if eocd.trailingBytes != 0 {
		return nil, notNormalized("archive has trailing bytes after EOCD", "")
	}
	if eocd.totalEntries == 0 {
		return nil, notNormalized("archive has no entries (missing ComicInfo.xml)", "")
	}

	entries, err := parseCentralDirectory(r, eocd)
	if err != nil {
		return nil, err
	}
	if uint64(len(entries)) != eocd.totalEntries {
		return nil, fmt.Errorf("%w: entry count mismatch", ErrInvalidZip)
	}

	var anyEntryZip64 bool
	var imageZip64 bool
	collisions := newPathCollisionTracker(len(entries))
	lastIdx := len(entries) - 1

	for i, e := range entries {
		if e.hasZip64Extra {
			anyEntryZip64 = true
			if i < lastIdx {
				imageZip64 = true
			}
		}
		if err := validateArchivePath(e.name); err != nil {
			return nil, notNormalized(err.Error(), e.name)
		}
		if isOSJunkPath(e.name) {
			return nil, notNormalized("archive contains OS junk file", e.name)
		}
		if err := collisions.add(e.name); err != nil {
			return nil, notNormalized(err.Error(), e.name)
		}
		if e.diskStart != 0 {
			return nil, notNormalized("entry has non-zero disk start number", e.name)
		}
		if e.commentLen != 0 {
			return nil, notNormalized("entry has non-empty CDH comment", e.name)
		}
		if e.hasNonZip64Extra {
			return nil, notNormalized("entry has unexpected non-ZIP64 extra field", e.name)
		}
		if e.flags&flagEncrypted != 0 {
			return nil, notNormalized("entry is encrypted", e.name)
		}
		if e.flags&flagDataDescriptor != 0 {
			return nil, notNormalized("entry uses data descriptor", e.name)
		}
		if e.flags != expectedEntryFlags(e.name) {
			return nil, notNormalized("entry has unexpected general-purpose bit flags", e.name)
		}
		if e.method != methodStore {
			return nil, notNormalized("entry is not stored uncompressed (STORE)", e.name)
		}
		if e.compSize != e.uncompSize {
			return nil, notNormalized("STORE entry has mismatched compressed and uncompressed sizes", e.name)
		}

		if i < lastIdx {
			if isRootMetadataName(e.name) {
				return nil, notNormalized("ComicInfo.xml must be the final entry", e.name)
			}
			if !isImagePath(e.name) {
				return nil, notNormalized("archive contains non-image file", e.name)
			}
			if i > 0 && compareNatural(entries[i-1].name, e.name) >= 0 {
				return nil, notNormalized("image entries are not in natural sort order", e.name)
			}
		} else {
			if e.name != MetadataFilename {
				if isRootMetadataName(e.name) {
					return nil, notNormalized("metadata filename must have exact casing ComicInfo.xml", e.name)
				}
				return nil, notNormalized("final entry must be root ComicInfo.xml", e.name)
			}
		}
	}

	// Verify on-demand ZIP64 consistency (Strategy 1).
	needZ64 := anyEntryZip64 ||
		eocd.totalEntries >= maxUint16 ||
		eocd.cdSize >= maxUint32 ||
		eocd.cdOffset >= maxUint32
	if needZ64 && !eocd.hasZip64EOCD {
		return nil, notNormalized("missing required ZIP64 EOCD", "")
	}
	if !needZ64 && eocd.hasZip64EOCD {
		return nil, notNormalized("unexpected ZIP64 EOCD below thresholds", "")
	}
	if eocd.hasZip64EOCD {
		expectedZ64Off := int64(eocd.cdOffset + eocd.cdSize)
		if eocd.zip64EOCDOff != expectedZ64Off ||
			eocd.zip64LocOff != eocd.zip64EOCDOff+zip64EOCDFixedLen ||
			eocd.eocdOffset != eocd.zip64LocOff+zip64LocLen {
			return nil, notNormalized("non-contiguous ZIP64 EOCD/Locator layout", "")
		}
		// Verify 32-bit EOCD fields agree with ZIP64 EOCD via exact min(val, sentinel).
		wantEntries16 := uint16(min(eocd.totalEntries, maxUint16))
		wantCDSize32 := uint32(min(eocd.cdSize, maxUint32))
		wantCDOff32 := uint32(min(eocd.cdOffset, maxUint32))
		if eocd.rawDiskNo != 0 || eocd.rawCDDiskNo != 0 ||
			eocd.rawDiskEntries != wantEntries16 || eocd.rawTotalEntries != wantEntries16 ||
			eocd.rawCDSize != wantCDSize32 || eocd.rawCDOffset != wantCDOff32 {
			return nil, notNormalized("32-bit EOCD fields disagree with ZIP64 EOCD", "")
		}
	} else {
		if eocd.eocdOffset != int64(eocd.cdOffset+eocd.cdSize) {
			return nil, notNormalized("gap between central directory and EOCD", "")
		}
	}

	var metaLFH *lfhHeader
	var dataOffsets []int64
	if checkAllLFH {
		dataOffsets = make([]int64, len(entries))
		var expectedOff uint64
		for i, e := range entries {
			if e.localHeaderOff != expectedOff {
				return nil, notNormalized("non-contiguous LFH offset or gap detected", e.name)
			}
			if expectedOff >= eocd.cdOffset {
				return nil, notNormalized("entry offset exceeds central directory start", e.name)
			}
			lfh, err := readLFH(r, int64(e.localHeaderOff))
			if err != nil {
				return nil, err
			}
			if err := verifyLFHMatchesCDH(lfh, e, eocd.hasZip64EOCD); err != nil {
				return nil, err
			}
			hdrLen := uint64(lfhFixedLen) + uint64(lfh.nameLen) + uint64(lfh.extraLen)
			rem := eocd.cdOffset - expectedOff
			if hdrLen > rem || e.compSize > rem-hdrLen {
				return nil, notNormalized("entry payload extends past central directory start", e.name)
			}
			dataOffsets[i] = int64(expectedOff + hdrLen)
			expectedOff += hdrLen + e.compSize
			if i == lastIdx {
				metaLFH = lfh
			}
		}
		if expectedOff != eocd.cdOffset {
			return nil, notNormalized("gap between final entry payload and central directory", entries[lastIdx].name)
		}
	} else {
		// Fast check for tail operations: verify entry[0] starts at 0, all
		// non-tail entries are non-overlapping within [0, cdOffset), and the
		// tail ComicInfo.xml LFH+payload ends exactly at cdOffset.
		if entries[0].localHeaderOff != 0 {
			return nil, notNormalized("first entry does not start at offset 0", entries[0].name)
		}
		for i := 0; i < lastIdx; i++ {
			cur := entries[i]
			next := entries[i+1]
			if next.localHeaderOff <= cur.localHeaderOff || next.localHeaderOff >= eocd.cdOffset {
				return nil, notNormalized("non-increasing or out-of-range physical entry offsets", next.name)
			}
			minHdr := uint64(lfhFixedLen) + uint64(len(cur.name))
			gap := next.localHeaderOff - cur.localHeaderOff
			if minHdr > gap || cur.compSize > gap-minHdr {
				return nil, notNormalized("overlapping entry payload detected", cur.name)
			}
		}
		last := entries[lastIdx]
		if last.localHeaderOff >= eocd.cdOffset {
			return nil, notNormalized("ComicInfo.xml LFH offset is out of range", last.name)
		}
		lfh, err := readLFH(r, int64(last.localHeaderOff))
		if err != nil {
			return nil, err
		}
		if err := verifyLFHMatchesCDH(lfh, last, eocd.hasZip64EOCD); err != nil {
			return nil, err
		}
		hdrLen := uint64(lfhFixedLen) + uint64(lfh.nameLen) + uint64(lfh.extraLen)
		rem := eocd.cdOffset - last.localHeaderOff
		if hdrLen > rem || last.compSize != rem-hdrLen {
			return nil, notNormalized("ComicInfo.xml does not end immediately before central directory", last.name)
		}
		metaLFH = lfh
	}

	return &normalizedLayout{
		eocd:        eocd,
		entries:     entries,
		dataOffsets: dataOffsets,
		metaEntry:   entries[lastIdx],
		metaLFH:     metaLFH,
		imageZip64:  imageZip64,
		totalLength: fileSize,
	}, nil
}

func verifyLFHMatchesCDH(lfh *lfhHeader, e cdEntry, hasZip64EOCD bool) error {
	if lfh.name != e.name {
		return notNormalized("LFH filename does not match CDH", e.name)
	}
	if lfh.hasNonZip64Extra {
		return notNormalized("LFH has unexpected non-ZIP64 extra field", e.name)
	}
	if lfh.hasZip64Extra && !hasZip64EOCD {
		return notNormalized("LFH has ZIP64 extra without ZIP64 EOCD", e.name)
	}
	if lfh.flags&flagEncrypted != 0 {
		return notNormalized("LFH is encrypted", e.name)
	}
	if lfh.flags&flagDataDescriptor != 0 {
		return notNormalized("LFH uses data descriptor", e.name)
	}
	if lfh.flags != e.flags {
		return notNormalized("LFH flags disagree with CDH", e.name)
	}
	if lfh.method != methodStore {
		return notNormalized("LFH method is not STORE", e.name)
	}
	if lfh.crc32 != e.crc32 || lfh.compSize != e.compSize || lfh.uncompSize != e.uncompSize {
		return notNormalized("LFH metadata disagrees with CDH", e.name)
	}
	return nil
}
