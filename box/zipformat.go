package box

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"time"
	"unicode/utf8"
)

const (
	sigLFH       uint32 = 0x04034b50
	sigCDH       uint32 = 0x02014b50
	sigEOCD      uint32 = 0x06054b50
	sigZip64EOCD uint32 = 0x06064b50
	sigZip64Loc  uint32 = 0x07064b50

	lfhFixedLen       = 30
	cdhFixedLen       = 46
	eocdFixedLen      = 22
	zip64EOCDFixedLen = 56
	zip64LocLen       = 20

	maxCommentLen = 0xffff
	maxEOCDWindow = eocdFixedLen + maxCommentLen // 65557

	maxUint16 uint64 = 0xffff
	maxUint32 uint64 = 0xffffffff

	zipVersion20 uint16 = 20
	zipVersion45 uint16 = 45
	creatorUnix  uint16 = 3 << 8

	methodStore uint16 = 0

	flagEncrypted      uint16 = 0x0001
	flagDataDescriptor uint16 = 0x0008
	flagUTF8           uint16 = 0x0800

	extraIDZip64 uint16 = 0x0001
)

type eocdInfo struct {
	eocdOffset    int64
	commentLen    uint16
	trailingBytes int64

	hasZip64EOCD bool
	zip64EOCDOff int64
	zip64LocOff  int64

	// Raw 16/32-bit values from the traditional EOCD record (preserved so
	// inspectArchive can verify sentinel agreement with ZIP64 EOCD).
	rawDiskNo       uint16
	rawCDDiskNo     uint16
	rawDiskEntries  uint16
	rawTotalEntries uint16
	rawCDSize       uint32
	rawCDOffset     uint32

	diskNo       uint32
	cdDiskNo     uint32
	diskEntries  uint64
	totalEntries uint64
	cdSize       uint64
	cdOffset     uint64

	// baseOffset is the prefix length before the ZIP payload (e.g. SFX stub).
	// For a NormalizedCbz, baseOffset must be 0.
	baseOffset int64
}

type cdEntry struct {
	name             string
	versionMadeBy    uint16
	versionNeeded    uint16
	flags            uint16
	method           uint16
	modTime          uint16
	modDate          uint16
	crc32            uint32
	compSize         uint64
	uncompSize       uint64
	localHeaderOff   uint64
	diskStart        uint32
	extraLen         uint16
	commentLen       uint16
	hasZip64Extra    bool
	hasNonZip64Extra bool

	// rawBytes holds the exact original CDH bytes from the Central Directory so
	// WriteMetadata can preserve untouched image entries verbatim.
	rawBytes []byte
}

type lfhHeader struct {
	versionNeeded    uint16
	flags            uint16
	method           uint16
	modTime          uint16
	modDate          uint16
	crc32            uint32
	compSize         uint64
	uncompSize       uint64
	nameLen          uint16
	extraLen         uint16
	name             string
	hasZip64Extra    bool
	hasNonZip64Extra bool
}

// findEOCD locates and validates the End of Central Directory record (and
// optional ZIP64 EOCD/Locator) using a two-stage reverse scan (1 KiB -> 65557B)
// with cross-validation against EOF alignment and CD#0 signature.
func findEOCD(r io.ReaderAt, fileSize int64) (*eocdInfo, error) {
	if fileSize < eocdFixedLen {
		return nil, fmt.Errorf("%w: file too small (%d bytes)", ErrInvalidZip, fileSize)
	}

	windows := []int64{1024, maxEOCDWindow}
	for pass := 0; pass < 2; pass++ {
		strictEOF := pass == 0
		var fallbackEmpty *eocdInfo
		for wIdx, wLen := range windows {
			if wLen > fileSize {
				wLen = fileSize
			}
			// On pass 1 (relaxed trailing bytes), jump directly to full window.
			if !strictEOF && wIdx == 0 && fileSize > 1024 {
				continue
			}
			winStart := fileSize - wLen
			buf := make([]byte, wLen)
			if _, err := r.ReadAt(buf, winStart); err != nil {
				return nil, err
			}
			info, emptyCand := scanEOCDWindow(r, fileSize, winStart, buf, strictEOF)
			if info != nil {
				return info, nil
			}
			if emptyCand != nil && fallbackEmpty == nil {
				fallbackEmpty = emptyCand
			}
			if wLen == fileSize {
				break
			}
		}
		if fallbackEmpty != nil {
			return fallbackEmpty, nil
		}
	}
	return nil, fmt.Errorf("%w: EOCD not found", ErrInvalidZip)
}

var eocdSigBytes = []byte{'P', 'K', 0x05, 0x06}

func scanEOCDWindow(r io.ReaderAt, fileSize, winStart int64, buf []byte, strictEOF bool) (best, emptyWithBase *eocdInfo) {
	if len(buf) < eocdFixedLen {
		return nil, nil
	}
	searchEnd := len(buf) - eocdFixedLen + 4
	for searchEnd >= 4 {
		idx := bytes.LastIndex(buf[:searchEnd], eocdSigBytes)
		if idx < 0 {
			return nil, emptyWithBase
		}
		searchEnd = idx // next iteration searches strictly before idx
		if idx+eocdFixedLen > len(buf) {
			continue
		}
		commentLen := binary.LittleEndian.Uint16(buf[idx+20 : idx+22])
		endInBuf := idx + eocdFixedLen + int(commentLen)
		if strictEOF {
			if endInBuf != len(buf) {
				continue
			}
		} else if endInBuf > len(buf) {
			continue
		}

		eocdOff := winStart + int64(idx)
		info, ok := validateEOCDCandidate(r, fileSize, eocdOff, buf[idx:idx+eocdFixedLen])
		if !ok {
			continue
		}
		// Do not let a 22-byte empty-archive decoy hidden inside a comment
		// shadow the real non-empty archive EOCD earlier in the window.
		if info.totalEntries == 0 && info.baseOffset > 0 {
			if emptyWithBase == nil {
				emptyWithBase = info
			}
			continue
		}
		return info, emptyWithBase
	}
	return nil, emptyWithBase
}

func validateEOCDCandidate(r io.ReaderAt, fileSize, eocdOff int64, rec []byte) (*eocdInfo, bool) {
	rawDiskNo := binary.LittleEndian.Uint16(rec[4:6])
	rawCDDiskNo := binary.LittleEndian.Uint16(rec[6:8])
	rawDiskEntries := binary.LittleEndian.Uint16(rec[8:10])
	rawTotalEntries := binary.LittleEndian.Uint16(rec[10:12])
	rawCDSize := binary.LittleEndian.Uint32(rec[12:16])
	rawCDOffset := binary.LittleEndian.Uint32(rec[16:20])
	commentLen := binary.LittleEndian.Uint16(rec[20:22])

	needsZip64 := uint64(rawDiskNo) == maxUint16 ||
		uint64(rawCDDiskNo) == maxUint16 ||
		uint64(rawDiskEntries) == maxUint16 ||
		uint64(rawTotalEntries) == maxUint16 ||
		uint64(rawCDSize) == maxUint32 ||
		uint64(rawCDOffset) == maxUint32

	info := &eocdInfo{
		eocdOffset:      eocdOff,
		commentLen:      commentLen,
		trailingBytes:   fileSize - (eocdOff + eocdFixedLen + int64(commentLen)),
		rawDiskNo:       rawDiskNo,
		rawCDDiskNo:     rawCDDiskNo,
		rawDiskEntries:  rawDiskEntries,
		rawTotalEntries: rawTotalEntries,
		rawCDSize:       rawCDSize,
		rawCDOffset:     rawCDOffset,
		diskNo:          uint32(rawDiskNo),
		cdDiskNo:        uint32(rawCDDiskNo),
		diskEntries:     uint64(rawDiskEntries),
		totalEntries:    uint64(rawTotalEntries),
		cdSize:          uint64(rawCDSize),
		cdOffset:        uint64(rawCDOffset),
	}

	// Always probe for a ZIP64 Locator immediately before EOCD because APPNOTE
	// 4.3.9.2 emits ZIP64 EOCD+Locator whenever any entry uses ZIP64 even if
	// EOCD fields themselves do not saturate 16/32-bit sentinels.
	dirEndAnchor := eocdOff
	if locOff := eocdOff - zip64LocLen; locOff >= 0 {
		var locBuf [zip64LocLen]byte
		if _, err := r.ReadAt(locBuf[:], locOff); err == nil && binary.LittleEndian.Uint32(locBuf[0:4]) == sigZip64Loc {
			z64Disk := binary.LittleEndian.Uint32(locBuf[4:8])
			z64OffU := binary.LittleEndian.Uint64(locBuf[8:16])
			totalDisks := binary.LittleEndian.Uint32(locBuf[16:20])
			if z64Disk == 0 && (totalDisks == 0 || totalDisks == 1) {
				// Probe direct offset first, then SFX-shifted offset immediately before Locator.
				probes := make([]int64, 0, 2)
				if z64OffU <= uint64(locOff) && uint64(locOff)-z64OffU >= zip64EOCDFixedLen {
					probes = append(probes, int64(z64OffU))
				}
				if sfxCand := locOff - zip64EOCDFixedLen; sfxCand >= 0 && uint64(sfxCand) > z64OffU {
					probes = append(probes, sfxCand)
				}
				for _, z64Off := range probes {
					var z64Buf [zip64EOCDFixedLen]byte
					if _, err := r.ReadAt(z64Buf[:], z64Off); err != nil || binary.LittleEndian.Uint32(z64Buf[0:4]) != sigZip64EOCD {
						continue
					}
					recSize := binary.LittleEndian.Uint64(z64Buf[4:12])
					maxRecSize := uint64(locOff-z64Off) - 12
					if recSize < zip64EOCDFixedLen-12 || recSize > maxRecSize {
						continue
					}
					info.hasZip64EOCD = true
					info.zip64LocOff = locOff
					info.zip64EOCDOff = z64Off
					info.diskNo = binary.LittleEndian.Uint32(z64Buf[16:20])
					info.cdDiskNo = binary.LittleEndian.Uint32(z64Buf[20:24])
					info.diskEntries = binary.LittleEndian.Uint64(z64Buf[24:32])
					info.totalEntries = binary.LittleEndian.Uint64(z64Buf[32:40])
					info.cdSize = binary.LittleEndian.Uint64(z64Buf[40:48])
					info.cdOffset = binary.LittleEndian.Uint64(z64Buf[48:56])
					dirEndAnchor = z64Off
					break
				}
			}
		}
	}

	if needsZip64 && !info.hasZip64EOCD {
		return nil, false
	}
	if info.diskNo != 0 || info.cdDiskNo != 0 || info.diskEntries != info.totalEntries {
		return nil, false
	}
	if info.cdSize > math.MaxInt64 || info.cdOffset > math.MaxInt64 {
		return nil, false
	}
	if info.cdSize > uint64(dirEndAnchor) {
		return nil, false
	}
	if info.cdOffset > uint64(dirEndAnchor)-info.cdSize {
		return nil, false
	}
	info.baseOffset = dirEndAnchor - int64(info.cdSize) - int64(info.cdOffset)
	if info.baseOffset < 0 {
		return nil, false
	}

	// Cross-check CD#0 signature to reject false-positive PK\x05\x06 in comments.
	actualCDOff := info.baseOffset + int64(info.cdOffset)
	if info.totalEntries == 0 {
		if info.cdSize != 0 {
			return nil, false
		}
		return info, true
	}
	if info.cdSize < cdhFixedLen {
		return nil, false
	}
	var sigBuf [4]byte
	if _, err := r.ReadAt(sigBuf[:], actualCDOff); err != nil {
		return nil, false
	}
	if binary.LittleEndian.Uint32(sigBuf[:]) != sigCDH {
		// Mirror Go archive/zip fallback for archives with broken baseOffset.
		if info.baseOffset > 0 && int64(info.cdOffset)+int64(info.cdSize) <= dirEndAnchor {
			if _, err := r.ReadAt(sigBuf[:], int64(info.cdOffset)); err == nil && binary.LittleEndian.Uint32(sigBuf[:]) == sigCDH {
				info.baseOffset = 0
				return info, true
			}
		}
		return nil, false
	}
	return info, true
}

func parseCentralDirectory(r io.ReaderAt, eocd *eocdInfo) ([]cdEntry, error) {
	if eocd.totalEntries == 0 {
		return nil, nil
	}
	cdBuf := make([]byte, int(eocd.cdSize))
	actualCDOff := eocd.baseOffset + int64(eocd.cdOffset)
	if _, err := r.ReadAt(cdBuf, actualCDOff); err != nil {
		return nil, fmt.Errorf("%w: read central directory: %v", ErrInvalidZip, err)
	}

	entries := make([]cdEntry, 0, min(eocd.totalEntries, 1<<20))
	pos := 0
	for i := uint64(0); i < eocd.totalEntries; i++ {
		if pos+cdhFixedLen > len(cdBuf) {
			return nil, fmt.Errorf("%w: truncated CDH at entry %d", ErrInvalidZip, i)
		}
		h := cdBuf[pos:]
		if binary.LittleEndian.Uint32(h[0:4]) != sigCDH {
			return nil, fmt.Errorf("%w: bad CDH signature at entry %d", ErrInvalidZip, i)
		}
		nameLen := int(binary.LittleEndian.Uint16(h[28:30]))
		extraLen := binary.LittleEndian.Uint16(h[30:32])
		commentLen := binary.LittleEndian.Uint16(h[32:34])
		totalLen := cdhFixedLen + nameLen + int(extraLen) + int(commentLen)
		if pos+totalLen > len(cdBuf) {
			return nil, fmt.Errorf("%w: truncated CDH variable fields at entry %d", ErrInvalidZip, i)
		}

		e := cdEntry{
			versionMadeBy:  binary.LittleEndian.Uint16(h[4:6]),
			versionNeeded:  binary.LittleEndian.Uint16(h[6:8]),
			flags:          binary.LittleEndian.Uint16(h[8:10]),
			method:         binary.LittleEndian.Uint16(h[10:12]),
			modTime:        binary.LittleEndian.Uint16(h[12:14]),
			modDate:        binary.LittleEndian.Uint16(h[14:16]),
			crc32:          binary.LittleEndian.Uint32(h[16:20]),
			compSize:       uint64(binary.LittleEndian.Uint32(h[20:24])),
			uncompSize:     uint64(binary.LittleEndian.Uint32(h[24:28])),
			extraLen:       extraLen,
			commentLen:     commentLen,
			diskStart:      uint32(binary.LittleEndian.Uint16(h[34:36])),
			localHeaderOff: uint64(binary.LittleEndian.Uint32(h[42:46])),
			name:           string(h[cdhFixedLen : cdhFixedLen+nameLen]),
			rawBytes:       cdBuf[pos : pos+totalLen],
		}

		extra := h[cdhFixedLen+nameLen : cdhFixedLen+nameLen+int(extraLen)]
		if err := applyZip64ExtraCDH(&e, extra); err != nil {
			return nil, err
		}

		entries = append(entries, e)
		pos += totalLen
	}
	if pos != len(cdBuf) {
		return nil, fmt.Errorf("%w: trailing bytes inside central directory (%d bytes)", ErrInvalidZip, len(cdBuf)-pos)
	}
	return entries, nil
}

// applyZip64ExtraCDH parses all Extra Field TLV blocks, resolving HeaderID
// 0x0001 in strict APPNOTE 4.5.3 order:
// uncompSize -> compSize -> localHeaderOff -> diskStart.
func applyZip64ExtraCDH(e *cdEntry, extra []byte) error {
	needUncomp := e.uncompSize == maxUint32
	needComp := e.compSize == maxUint32
	needOff := e.localHeaderOff == maxUint32
	needDisk := e.diskStart == uint32(maxUint16)

	for len(extra) >= 4 {
		id := binary.LittleEndian.Uint16(extra[0:2])
		sz := int(binary.LittleEndian.Uint16(extra[2:4]))
		extra = extra[4:]
		if sz > len(extra) {
			return fmt.Errorf("%w: truncated extra field 0x%04x in %q", ErrInvalidZip, id, e.name)
		}
		payload := extra[:sz]
		extra = extra[sz:]
		if id != extraIDZip64 {
			e.hasNonZip64Extra = true
			continue
		}
		if e.hasZip64Extra {
			return fmt.Errorf("%w: duplicate zip64 extra field in %q", ErrInvalidZip, e.name)
		}
		e.hasZip64Extra = true
		p := payload
		if needUncomp {
			if len(p) < 8 {
				return fmt.Errorf("%w: truncated zip64 uncompSize in %q", ErrInvalidZip, e.name)
			}
			e.uncompSize = binary.LittleEndian.Uint64(p[:8])
			p = p[8:]
		}
		if needComp {
			if len(p) < 8 {
				return fmt.Errorf("%w: truncated zip64 compSize in %q", ErrInvalidZip, e.name)
			}
			e.compSize = binary.LittleEndian.Uint64(p[:8])
			p = p[8:]
		}
		if needOff {
			if len(p) < 8 {
				return fmt.Errorf("%w: truncated zip64 localHeaderOff in %q", ErrInvalidZip, e.name)
			}
			e.localHeaderOff = binary.LittleEndian.Uint64(p[:8])
			p = p[8:]
		}
		if needDisk {
			if len(p) < 4 {
				return fmt.Errorf("%w: truncated zip64 diskStart in %q", ErrInvalidZip, e.name)
			}
			e.diskStart = binary.LittleEndian.Uint32(p[:4])
			p = p[4:]
		}
	}
	if len(extra) != 0 {
		// Malformed 1-3 trailing bytes in extra field; mark non-ZIP64 extra so
		// normalized inspection rejects it while tolerating eccentric ordinary ZIPs.
		e.hasNonZip64Extra = true
	}
	if (needUncomp || needComp || needOff || needDisk) && !e.hasZip64Extra {
		return fmt.Errorf("%w: missing zip64 extra field in %q", ErrInvalidZip, e.name)
	}
	return nil
}

func readLFH(r io.ReaderAt, off int64) (*lfhHeader, error) {
	var fixed [lfhFixedLen]byte
	if _, err := r.ReadAt(fixed[:], off); err != nil {
		return nil, fmt.Errorf("%w: read LFH at %d: %v", ErrInvalidZip, off, err)
	}
	if binary.LittleEndian.Uint32(fixed[0:4]) != sigLFH {
		return nil, fmt.Errorf("%w: bad LFH signature at %d", ErrInvalidZip, off)
	}
	h := &lfhHeader{
		versionNeeded: binary.LittleEndian.Uint16(fixed[4:6]),
		flags:         binary.LittleEndian.Uint16(fixed[6:8]),
		method:        binary.LittleEndian.Uint16(fixed[8:10]),
		modTime:       binary.LittleEndian.Uint16(fixed[10:12]),
		modDate:       binary.LittleEndian.Uint16(fixed[12:14]),
		crc32:         binary.LittleEndian.Uint32(fixed[14:18]),
		compSize:      uint64(binary.LittleEndian.Uint32(fixed[18:22])),
		uncompSize:    uint64(binary.LittleEndian.Uint32(fixed[22:26])),
		nameLen:       binary.LittleEndian.Uint16(fixed[26:28]),
		extraLen:      binary.LittleEndian.Uint16(fixed[28:30]),
	}
	varLen := int(h.nameLen) + int(h.extraLen)
	varBuf := make([]byte, varLen)
	if varLen > 0 {
		if _, err := r.ReadAt(varBuf, off+lfhFixedLen); err != nil {
			return nil, fmt.Errorf("%w: read LFH name/extra at %d: %v", ErrInvalidZip, off, err)
		}
	}
	h.name = string(varBuf[:h.nameLen])
	extra := varBuf[h.nameLen:]

	needUncomp := h.uncompSize == maxUint32
	needComp := h.compSize == maxUint32
	for len(extra) >= 4 {
		id := binary.LittleEndian.Uint16(extra[0:2])
		sz := int(binary.LittleEndian.Uint16(extra[2:4]))
		extra = extra[4:]
		if sz > len(extra) {
			return nil, fmt.Errorf("%w: truncated LFH extra 0x%04x at %d", ErrInvalidZip, id, off)
		}
		payload := extra[:sz]
		extra = extra[sz:]
		if id != extraIDZip64 {
			h.hasNonZip64Extra = true
			continue
		}
		if h.hasZip64Extra {
			return nil, fmt.Errorf("%w: duplicate LFH zip64 extra at %d", ErrInvalidZip, off)
		}
		h.hasZip64Extra = true
		if needUncomp || needComp {
			// Per APPNOTE 4.5.3, LFH 0x0001 MUST contain both original and
			// compressed 64-bit sizes (16 bytes) whenever either overflows.
			if len(payload) >= 16 {
				h.uncompSize = binary.LittleEndian.Uint64(payload[0:8])
				h.compSize = binary.LittleEndian.Uint64(payload[8:16])
			} else if len(payload) == 8 && (needUncomp != needComp) {
				// Tolerate non-standard writers that emitted only the overflowing field.
				val := binary.LittleEndian.Uint64(payload[0:8])
				if needUncomp {
					h.uncompSize = val
				} else {
					h.compSize = val
				}
			} else {
				return nil, fmt.Errorf("%w: truncated LFH zip64 extra at %d", ErrInvalidZip, off)
			}
		}
	}
	if len(extra) != 0 {
		h.hasNonZip64Extra = true
	}
	if (needUncomp || needComp) && !h.hasZip64Extra {
		return nil, fmt.Errorf("%w: missing LFH zip64 extra at %d", ErrInvalidZip, off)
	}
	return h, nil
}

func expectedEntryFlags(name string) uint16 {
	if !isPureASCII(name) && utf8.ValidString(name) {
		return flagUTF8
	}
	return 0
}

func encodeLFH(name string, modTime, modDate uint16, crc uint32, size uint64) []byte {
	flags := expectedEntryFlags(name)
	verNeeded := zipVersion20
	var extra []byte
	size32 := uint32(size)
	if size >= maxUint32 {
		// APPNOTE 4.5.3: in LFH, ZIP64 extra MUST include BOTH original and
		// compressed sizes (16 bytes payload + 4 bytes TLV header = 20 bytes).
		verNeeded = zipVersion45
		size32 = uint32(maxUint32)
		extra = make([]byte, 20)
		binary.LittleEndian.PutUint16(extra[0:2], extraIDZip64)
		binary.LittleEndian.PutUint16(extra[2:4], 16)
		binary.LittleEndian.PutUint64(extra[4:12], size)
		binary.LittleEndian.PutUint64(extra[12:20], size)
	}

	buf := make([]byte, lfhFixedLen+len(name)+len(extra))
	binary.LittleEndian.PutUint32(buf[0:4], sigLFH)
	binary.LittleEndian.PutUint16(buf[4:6], verNeeded)
	binary.LittleEndian.PutUint16(buf[6:8], flags)
	binary.LittleEndian.PutUint16(buf[8:10], methodStore)
	binary.LittleEndian.PutUint16(buf[10:12], modTime)
	binary.LittleEndian.PutUint16(buf[12:14], modDate)
	binary.LittleEndian.PutUint32(buf[14:18], crc)
	binary.LittleEndian.PutUint32(buf[18:22], size32)
	binary.LittleEndian.PutUint32(buf[22:26], size32)
	binary.LittleEndian.PutUint16(buf[26:28], uint16(len(name)))
	binary.LittleEndian.PutUint16(buf[28:30], uint16(len(extra)))
	copy(buf[lfhFixedLen:], name)
	copy(buf[lfhFixedLen+len(name):], extra)
	return buf
}

func encodeCDH(name string, modTime, modDate uint16, crc uint32, size, lfhOff uint64) (raw []byte, usedZip64 bool) {
	flags := expectedEntryFlags(name)
	verNeeded := zipVersion20
	size32 := uint32(size)
	off32 := uint32(lfhOff)

	var z64Fields [24]byte
	z64Len := 0
	if size >= maxUint32 {
		usedZip64 = true
		size32 = uint32(maxUint32)
		binary.LittleEndian.PutUint64(z64Fields[z64Len:z64Len+8], size)
		z64Len += 8
		binary.LittleEndian.PutUint64(z64Fields[z64Len:z64Len+8], size)
		z64Len += 8
	}
	if lfhOff >= maxUint32 {
		usedZip64 = true
		off32 = uint32(maxUint32)
		binary.LittleEndian.PutUint64(z64Fields[z64Len:z64Len+8], lfhOff)
		z64Len += 8
	}

	var extraLen int
	if usedZip64 {
		verNeeded = zipVersion45
		extraLen = 4 + z64Len
	}

	buf := make([]byte, cdhFixedLen+len(name)+extraLen)
	binary.LittleEndian.PutUint32(buf[0:4], sigCDH)
	binary.LittleEndian.PutUint16(buf[4:6], creatorUnix|verNeeded) // version made by (Unix)
	binary.LittleEndian.PutUint16(buf[6:8], verNeeded)             // version needed
	binary.LittleEndian.PutUint16(buf[8:10], flags)
	binary.LittleEndian.PutUint16(buf[10:12], methodStore)
	binary.LittleEndian.PutUint16(buf[12:14], modTime)
	binary.LittleEndian.PutUint16(buf[14:16], modDate)
	binary.LittleEndian.PutUint32(buf[16:20], crc)
	binary.LittleEndian.PutUint32(buf[20:24], size32)
	binary.LittleEndian.PutUint32(buf[24:28], size32)
	binary.LittleEndian.PutUint16(buf[28:30], uint16(len(name)))
	binary.LittleEndian.PutUint16(buf[30:32], uint16(extraLen))
	binary.LittleEndian.PutUint16(buf[32:34], 0)             // commentLen
	binary.LittleEndian.PutUint16(buf[34:36], 0)             // diskStart
	binary.LittleEndian.PutUint16(buf[36:38], 0)             // internalAttrs
	binary.LittleEndian.PutUint32(buf[38:42], 0o100644<<16)  // externalAttrs (S_IFREG | 0644)
	binary.LittleEndian.PutUint32(buf[42:46], off32)         // localHeaderOff
	copy(buf[cdhFixedLen:], name)
	if usedZip64 {
		ex := buf[cdhFixedLen+len(name):]
		binary.LittleEndian.PutUint16(ex[0:2], extraIDZip64)
		binary.LittleEndian.PutUint16(ex[2:4], uint16(z64Len))
		copy(ex[4:], z64Fields[:z64Len])
	}
	return buf, usedZip64
}

func appendEOCD(dst []byte, totalEntries, cdSize, cdOffset uint64, anyEntryUsedZip64 bool) []byte {
	needZ64 := anyEntryUsedZip64 || totalEntries >= maxUint16 || cdSize >= maxUint32 || cdOffset >= maxUint32
	if needZ64 {
		zip64EOCDOff := cdOffset + cdSize

		// ZIP64 EOCD Record (56 bytes)
		var z64 [zip64EOCDFixedLen]byte
		binary.LittleEndian.PutUint32(z64[0:4], sigZip64EOCD)
		binary.LittleEndian.PutUint64(z64[4:12], zip64EOCDFixedLen-12)
		binary.LittleEndian.PutUint16(z64[12:14], creatorUnix|zipVersion45)
		binary.LittleEndian.PutUint16(z64[14:16], zipVersion45)
		binary.LittleEndian.PutUint32(z64[16:20], 0)
		binary.LittleEndian.PutUint32(z64[20:24], 0)
		binary.LittleEndian.PutUint64(z64[24:32], totalEntries)
		binary.LittleEndian.PutUint64(z64[32:40], totalEntries)
		binary.LittleEndian.PutUint64(z64[40:48], cdSize)
		binary.LittleEndian.PutUint64(z64[48:56], cdOffset)
		dst = append(dst, z64[:]...)

		// ZIP64 EOCD Locator (20 bytes)
		var loc [zip64LocLen]byte
		binary.LittleEndian.PutUint32(loc[0:4], sigZip64Loc)
		binary.LittleEndian.PutUint32(loc[4:8], 0)
		binary.LittleEndian.PutUint64(loc[8:16], zip64EOCDOff)
		binary.LittleEndian.PutUint32(loc[16:20], 1)
		dst = append(dst, loc[:]...)
	}

	entries16 := uint16(min(totalEntries, maxUint16))
	cdSize32 := uint32(min(cdSize, maxUint32))
	cdOffset32 := uint32(min(cdOffset, maxUint32))

	var eocd [eocdFixedLen]byte
	binary.LittleEndian.PutUint32(eocd[0:4], sigEOCD)
	binary.LittleEndian.PutUint16(eocd[4:6], 0)
	binary.LittleEndian.PutUint16(eocd[6:8], 0)
	binary.LittleEndian.PutUint16(eocd[8:10], entries16)
	binary.LittleEndian.PutUint16(eocd[10:12], entries16)
	binary.LittleEndian.PutUint32(eocd[12:16], cdSize32)
	binary.LittleEndian.PutUint32(eocd[16:20], cdOffset32)
	binary.LittleEndian.PutUint16(eocd[20:22], 0) // commentLen = 0
	return append(dst, eocd[:]...)
}

func isPureASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func timeToDOSTimeDate(t time.Time) (dosTime, dosDate uint16) {
	if t.IsZero() {
		return 0, (1 << 5) | 1 // 1980-01-01 00:00:00
	}
	t = t.UTC()
	year := t.Year()
	if year < 1980 {
		return 0, (1 << 5) | 1
	}
	if year > 2107 {
		year = 2107
	}
	dosTime = uint16((t.Hour() << 11) | (t.Minute() << 5) | (t.Second() >> 1))
	dosDate = uint16(((year - 1980) << 9) | (int(t.Month()) << 5) | t.Day())
	return dosTime, dosDate
}

// normalizedWriter streams STORE entries sequentially to a temp file and
// writes a compliant on-demand ZIP64 Central Directory and EOCD on finish.
type normalizedWriter struct {
	f             *os.File
	bw            *bufio.Writer
	offset        uint64
	cdhs          [][]byte
	anyEntryZip64 bool
}

func newNormalizedWriter(f *os.File) *normalizedWriter {
	return &normalizedWriter{
		f:  f,
		bw: bufio.NewWriterSize(f, 256*1024),
	}
}

// writeStreamEntry writes a single STORE entry whose uncompressed byte length
// is known upfront, bounding reads to size+1 bytes to guard against lying
// streams/DEFLATE bombs, computing CRC-32 once, and patching the LFH CRC.
func (w *normalizedWriter) writeStreamEntry(name string, modTime, modDate uint16, size uint64, src io.Reader) (uint32, error) {
	if size > math.MaxInt64-1 {
		return 0, fmt.Errorf("box: entry %q size %d exceeds int64 limit", name, size)
	}
	lfhOff := w.offset
	lfh := encodeLFH(name, modTime, modDate, 0, size)
	if _, err := w.bw.Write(lfh); err != nil {
		return 0, err
	}
	w.offset += uint64(len(lfh))

	hasher := crc32.NewIEEE()
	limited := io.LimitReader(src, int64(size)+1)
	n, err := io.Copy(io.MultiWriter(w.bw, hasher), limited)
	if err != nil {
		return 0, err
	}
	if uint64(n) != size {
		return 0, fmt.Errorf("box: entry %q size mismatch (expected %d, got %d)", name, size, n)
	}
	w.offset += size

	if err := w.bw.Flush(); err != nil {
		return 0, err
	}
	crc := hasher.Sum32()
	var crcBuf [4]byte
	binary.LittleEndian.PutUint32(crcBuf[:], crc)
	if _, err := w.f.WriteAt(crcBuf[:], int64(lfhOff)+14); err != nil {
		return 0, err
	}

	cdh, usedZ64 := encodeCDH(name, modTime, modDate, crc, size, lfhOff)
	if usedZ64 {
		w.anyEntryZip64 = true
	}
	w.cdhs = append(w.cdhs, cdh)
	return crc, nil
}

// writeBytesEntry writes an in-memory STORE entry (e.g. ComicInfo.xml) in one pass.
func (w *normalizedWriter) writeBytesEntry(name string, modTime, modDate uint16, data []byte) error {
	lfhOff := w.offset
	crc := crc32.ChecksumIEEE(data)
	size := uint64(len(data))
	lfh := encodeLFH(name, modTime, modDate, crc, size)
	if _, err := w.bw.Write(lfh); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := w.bw.Write(data); err != nil {
			return err
		}
	}
	w.offset += uint64(len(lfh)) + size

	cdh, usedZ64 := encodeCDH(name, modTime, modDate, crc, size, lfhOff)
	if usedZ64 {
		w.anyEntryZip64 = true
	}
	w.cdhs = append(w.cdhs, cdh)
	return nil
}

func (w *normalizedWriter) finish() error {
	cdOffset := w.offset
	var cdSize uint64
	for _, cdh := range w.cdhs {
		if _, err := w.bw.Write(cdh); err != nil {
			return err
		}
		cdSize += uint64(len(cdh))
	}
	tail := appendEOCD(nil, uint64(len(w.cdhs)), cdSize, cdOffset, w.anyEntryZip64)
	if _, err := w.bw.Write(tail); err != nil {
		return err
	}
	if err := w.bw.Flush(); err != nil {
		return err
	}
	return w.f.Sync()
}
