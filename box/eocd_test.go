package box

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEOCDCommentsAndFakeSignatureDecoys(t *testing.T) {
	tmp := t.TempDir()
	img := fakeImageBytes(7, 256)
	meta := []byte("<ComicInfo><Series>CommentTest</Series></ComicInfo>")

	// Craft a comment with both an invalid-offset EOCD decoy AND a 22-byte
	// empty-archive EOCD decoy at the very end of the comment.
	makeDecoyComment := func(totalLen int) []byte {
		c := bytes.Repeat([]byte("A"), totalLen)
		if totalLen >= 22 {
			// Put a valid-looking 0-entry EOCD decoy right at EOF inside comment!
			pos := totalLen - 22
			copy(c[pos:pos+4], []byte{'P', 'K', 0x05, 0x06})
			// disk=0, cdDisk=0, entries=0, total=0, cdSize=0, cdOff=0, commentLen=0
			for j := pos + 4; j < totalLen; j++ {
				c[j] = 0
			}
		}
		if totalLen >= 100 {
			// Also put a bogus-offset EOCD decoy earlier in the comment.
			pos := 10
			copy(c[pos:pos+4], []byte{'P', 'K', 0x05, 0x06})
			binary.LittleEndian.PutUint16(c[pos+8:pos+10], 1)
			binary.LittleEndian.PutUint16(c[pos+10:pos+12], 1)
			binary.LittleEndian.PutUint32(c[pos+12:pos+16], 100)
			binary.LittleEndian.PutUint32(c[pos+16:pos+20], 999999)
			binary.LittleEndian.PutUint16(c[pos+20:pos+22], uint16(totalLen-pos-22))
		}
		return c
	}

	for _, commentLen := range []int{0, 22, 512, 2048, maxCommentLen} {
		t.Run(fmt.Sprintf("comment_%d", commentLen), func(t *testing.T) {
			p := filepath.Join(tmp, fmt.Sprintf("c_%d.cbz", commentLen))
			comment := makeDecoyComment(commentLen)
			makeOrdinaryZip(t, p, func(zw *zip.Writer) {
				addZipEntry(t, zw, "1.jpg", zip.Store, img)
				addZipEntry(t, zw, "ComicInfo.xml", zip.Deflate, meta)
				if err := zw.SetComment(string(comment)); err != nil {
					t.Fatalf("SetComment(%d): %v", commentLen, err)
				}
			})

			b, err := OpenCbz(p)
			if err != nil {
				t.Fatal(err)
			}
			got, err := b.ReadMetadata()
			if err != nil {
				t.Fatalf("ReadMetadata(commentLen=%d): %v", commentLen, err)
			}
			if !bytes.Equal(got, meta) {
				t.Fatalf("ReadMetadata(commentLen=%d) = %q, want %q", commentLen, got, meta)
			}

			outPath := filepath.Join(tmp, fmt.Sprintf("out_%d.cbz", commentLen))
			norm, err := b.Normalize(outPath, nil)
			if err != nil {
				t.Fatalf("Normalize(commentLen=%d): %v", commentLen, err)
			}
			if ok, err := norm.IsNormalized(); err != nil || !ok {
				t.Fatalf("IsNormalized = (%v, %v)", ok, err)
			}
			if got2, err := norm.ReadMetadata(); err != nil || !bytes.Equal(got2, meta) {
				t.Fatalf("norm.ReadMetadata = (%q, %v)", got2, err)
			}
		})
	}
}

func TestZipSlipAndUnsafePathsRejected(t *testing.T) {
	tmp := t.TempDir()
	unsafeNames := []string{
		"../escape.jpg",
		"sub/../../escape.jpg",
		"/abs/path.jpg",
		`dir\win.jpg`,
		"a/./b.jpg",
		"a//b.jpg",
		"bad\x00name.jpg",
		"C:drive.jpg",
		"../../.DS_Store",
		"/",
	}

	for i, badName := range unsafeNames {
		p := filepath.Join(tmp, fmt.Sprintf("bad_%d.cbz", i))
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		w := newNormalizedWriter(f)
		_ = w.writeBytesEntry(badName, 0, 33, []byte("evil"))
		_ = w.writeBytesEntry(MetadataFilename, 0, 33, []byte("<ComicInfo/>"))
		_ = w.finish()
		_ = f.Close()

		b, err := OpenCbz(p)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := b.IsNormalized(); err != nil || ok {
			t.Fatalf("unsafe %q IsNormalized = (%v, %v), want (false, nil)", badName, ok, err)
		}
		dst := filepath.Join(tmp, fmt.Sprintf("norm_%d.cbz", i))
		if _, err := b.Normalize(dst, []byte("<ComicInfo/>")); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("Normalize unsafe %q: got %v, want ErrUnsafePath", badName, err)
		}
	}
}

func TestDeflateBombRejectedImmediately(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "bomb.cbz")

	// Compress 1 MiB of zeros into ~1 KiB DEFLATE stream, but lie in CDH/LFH
	// claiming uncompSize = 10 bytes.
	var comp bytes.Buffer
	fw, err := flate.NewWriter(&comp, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(make([]byte, 1<<20))
	_ = fw.Close()
	compBytes := comp.Bytes()
	fakeUncomp := uint32(10)
	fakeCRC := crc32.ChecksumIEEE(make([]byte, 10))

	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	writeBombEntry := func(name string, lfhOff uint32) []byte {
		lfh := make([]byte, lfhFixedLen+len(name))
		binary.LittleEndian.PutUint32(lfh[0:4], sigLFH)
		binary.LittleEndian.PutUint16(lfh[4:6], zipVersion20)
		binary.LittleEndian.PutUint16(lfh[8:10], methodDeflate)
		binary.LittleEndian.PutUint32(lfh[14:18], fakeCRC)
		binary.LittleEndian.PutUint32(lfh[18:22], uint32(len(compBytes)))
		binary.LittleEndian.PutUint32(lfh[22:26], fakeUncomp)
		binary.LittleEndian.PutUint16(lfh[26:28], uint16(len(name)))
		copy(lfh[lfhFixedLen:], name)
		_, _ = f.Write(lfh)
		_, _ = f.Write(compBytes)

		cdh := make([]byte, cdhFixedLen+len(name))
		binary.LittleEndian.PutUint32(cdh[0:4], sigCDH)
		binary.LittleEndian.PutUint16(cdh[4:6], creatorUnix|zipVersion20)
		binary.LittleEndian.PutUint16(cdh[6:8], zipVersion20)
		binary.LittleEndian.PutUint16(cdh[10:12], methodDeflate)
		binary.LittleEndian.PutUint32(cdh[16:20], fakeCRC)
		binary.LittleEndian.PutUint32(cdh[20:24], uint32(len(compBytes)))
		binary.LittleEndian.PutUint32(cdh[24:28], fakeUncomp)
		binary.LittleEndian.PutUint16(cdh[28:30], uint16(len(name)))
		binary.LittleEndian.PutUint32(cdh[42:46], lfhOff)
		copy(cdh[cdhFixedLen:], name)
		return cdh
	}

	cdh1 := writeBombEntry("1.jpg", 0)
	off2 := uint32(lfhFixedLen + len("1.jpg") + len(compBytes))
	cdh2 := writeBombEntry(MetadataFilename, off2)
	cdOff := uint64(off2) + uint64(lfhFixedLen+len(MetadataFilename)+len(compBytes))
	cdBuf := append(cdh1, cdh2...)
	tail := appendEOCD(cdBuf, 2, uint64(len(cdBuf)), cdOff, false)
	_, _ = f.Write(tail)
	_ = f.Close()

	b, err := OpenCbz(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReadMetadata(); !errors.Is(err, ErrInvalidZip) {
		t.Fatalf("ReadMetadata on DEFLATE bomb: got %v, want ErrInvalidZip", err)
	}
	if _, err := b.Normalize(filepath.Join(tmp, "out.cbz"), []byte("<ComicInfo/>"), WithOverrideMetadata()); !errors.Is(err, ErrInvalidZip) {
		t.Fatalf("Normalize on DEFLATE bomb: got %v, want ErrInvalidZip", err)
	}
}

func TestUint64OverflowCraftedZip64Rejected(t *testing.T) {
	// 1. Crafted recSize = math.MaxUint64 - 5 in ZIP64 EOCD must not wrap around.
	var buf bytes.Buffer
	var z64 [zip64EOCDFixedLen]byte
	binary.LittleEndian.PutUint32(z64[0:4], sigZip64EOCD)
	binary.LittleEndian.PutUint64(z64[4:12], math.MaxUint64-5)
	buf.Write(z64[:])
	var loc [zip64LocLen]byte
	binary.LittleEndian.PutUint32(loc[0:4], sigZip64Loc)
	binary.LittleEndian.PutUint64(loc[8:16], 0)
	binary.LittleEndian.PutUint32(loc[16:20], 1)
	buf.Write(loc[:])
	var eocd [eocdFixedLen]byte
	binary.LittleEndian.PutUint32(eocd[0:4], sigEOCD)
	binary.LittleEndian.PutUint16(eocd[8:10], 0xffff)
	binary.LittleEndian.PutUint16(eocd[10:12], 0xffff)
	binary.LittleEndian.PutUint32(eocd[12:16], 0xffffffff)
	binary.LittleEndian.PutUint32(eocd[16:20], 0xffffffff)
	buf.Write(eocd[:])

	if _, err := findEOCD(bytes.NewReader(buf.Bytes()), int64(buf.Len())); !errors.Is(err, ErrInvalidZip) {
		t.Fatalf("crafted MaxUint64 recSize: got %v, want ErrInvalidZip", err)
	}

	// 2. Crafted LFH+CDH with compSize = math.MaxUint64 - 40 must not wrap around in inspectArchive!
	var wrap bytes.Buffer
	fakeSize := uint64(math.MaxUint64 - 62) // 0 + 30 + 13 + 20 + (MaxUint64-62) == 0 mod 2^64!
	lfh := encodeLFH(MetadataFilename, 0, 33, 0, fakeSize)
	wrap.Write(lfh)
	cdOff := uint64(wrap.Len())
	cdh, _ := encodeCDH(MetadataFilename, 0, 33, 0, fakeSize, 0)
	wrap.Write(cdh)
	tail := appendEOCD(nil, 1, uint64(len(cdh)), cdOff, true)
	wrap.Write(tail)

	r := bytes.NewReader(wrap.Bytes())
	if _, err := inspectArchive(r, int64(wrap.Len()), true); !errors.Is(err, ErrNotNormalized) {
		t.Fatalf("crafted wraparound compSize (checkAllLFH=true): got %v, want ErrNotNormalized", err)
	}
	if _, err := inspectArchive(r, int64(wrap.Len()), false); !errors.Is(err, ErrNotNormalized) {
		t.Fatalf("crafted wraparound compSize (checkAllLFH=false): got %v, want ErrNotNormalized", err)
	}
}

func TestReadLFHAppnote16ByteExtraWhenOnlyCompOverflows(t *testing.T) {
	// Per APPNOTE 4.5.3, LFH 0x0001 holds BOTH [uncompSize(8B), compSize(8B)]
	// even if only compSize == 0xFFFFFFFF in the 32-bit LFH slot.
	name := "page.jpg"
	extra := make([]byte, 20)
	binary.LittleEndian.PutUint16(extra[0:2], extraIDZip64)
	binary.LittleEndian.PutUint16(extra[2:4], 16)
	binary.LittleEndian.PutUint64(extra[4:12], 12345)            // uncompSize
	binary.LittleEndian.PutUint64(extra[12:20], maxUint32+99999) // compSize

	lfh := make([]byte, lfhFixedLen+len(name)+len(extra))
	binary.LittleEndian.PutUint32(lfh[0:4], sigLFH)
	binary.LittleEndian.PutUint16(lfh[4:6], zipVersion45)
	binary.LittleEndian.PutUint32(lfh[18:22], uint32(maxUint32)) // only comp overflows
	binary.LittleEndian.PutUint32(lfh[22:26], 12345)             // uncomp fits in 32-bit
	binary.LittleEndian.PutUint16(lfh[26:28], uint16(len(name)))
	binary.LittleEndian.PutUint16(lfh[28:30], uint16(len(extra)))
	copy(lfh[lfhFixedLen:], name)
	copy(lfh[lfhFixedLen+len(name):], extra)

	h, err := readLFH(bytes.NewReader(lfh), 0)
	if err != nil {
		t.Fatalf("readLFH: %v", err)
	}
	if h.uncompSize != 12345 || h.compSize != maxUint32+99999 {
		t.Fatalf("readLFH decoded (uncomp=%d, comp=%d), want (12345, %d)", h.uncompSize, h.compSize, maxUint32+99999)
	}
}

func TestApplyZip64ExtraStrictOrderAndTruncation(t *testing.T) {
	// Test full 3-field 0x0001 (uncompSize, compSize, localHeaderOff) + diskStart
	var extra []byte
	extra = append(extra, 0x99, 0x99, 0x02, 0x00, 0xaa, 0xbb) // unrelated TLV skipped
	var z64 [4 + 8 + 8 + 8 + 4]byte
	binary.LittleEndian.PutUint16(z64[0:2], extraIDZip64)
	binary.LittleEndian.PutUint16(z64[2:4], 28)
	binary.LittleEndian.PutUint64(z64[4:12], 0x111111111)
	binary.LittleEndian.PutUint64(z64[12:20], 0x222222222)
	binary.LittleEndian.PutUint64(z64[20:28], 0x333333333)
	binary.LittleEndian.PutUint32(z64[28:32], 7)
	extra = append(extra, z64[:]...)

	e := cdEntry{
		name:           "big.jpg",
		uncompSize:     maxUint32,
		compSize:       maxUint32,
		localHeaderOff: maxUint32,
		diskStart:      uint32(maxUint16),
	}
	if err := applyZip64ExtraCDH(&e, extra); err != nil {
		t.Fatalf("applyZip64ExtraCDH: %v", err)
	}
	if !e.hasZip64Extra || !e.hasNonZip64Extra {
		t.Fatalf("expected hasZip64Extra=true and hasNonZip64Extra=true, got %+v", e)
	}
	if e.uncompSize != 0x111111111 || e.compSize != 0x222222222 || e.localHeaderOff != 0x333333333 || e.diskStart != 7 {
		t.Fatalf("unexpected decoded values: %+v", e)
	}

	// Truncated 0x0001 must fail with ErrInvalidZip
	trunc := []byte{0x01, 0x00, 0x04, 0x00, 0x01, 0x02, 0x03, 0x04}
	e2 := cdEntry{name: "bad.jpg", localHeaderOff: maxUint32}
	if err := applyZip64ExtraCDH(&e2, trunc); !errors.Is(err, ErrInvalidZip) {
		t.Fatalf("truncated 0x0001: got %v, want ErrInvalidZip", err)
	}

	// Missing 0x0001 when sentinel set must fail with ErrInvalidZip
	e3 := cdEntry{name: "missing.jpg", localHeaderOff: maxUint32}
	if err := applyZip64ExtraCDH(&e3, nil); !errors.Is(err, ErrInvalidZip) {
		t.Fatalf("missing 0x0001: got %v, want ErrInvalidZip", err)
	}
}

func TestNaturalSortStrictWeakOrder(t *testing.T) {
	items := []string{
		"ch1/01.jpg",
		"ch1/1.jpg",
		"ch1/2.jpg",
		"ch1/10.jpg",
		"ch1-extra/01.jpg",
		"ch2/1.jpg",
		"ch10/1.jpg",
	}
	for i := range items {
		for j := range items {
			c1 := compareNatural(items[i], items[j])
			c2 := compareNatural(items[j], items[i])
			if c1 != -c2 {
				t.Fatalf("antisymmetry failed for %q vs %q: %d vs %d", items[i], items[j], c1, c2)
			}
			if i < j && c1 >= 0 {
				t.Fatalf("expected %q < %q, got %d", items[i], items[j], c1)
			}
		}
	}
	if !strings.Contains(notNormalized("bad", "a.jpg").Error(), "a.jpg") {
		t.Fatalf("unexpected NotNormalizedError formatting")
	}
}
