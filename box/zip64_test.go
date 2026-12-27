package box

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// crc32Zeros computes the exact IEEE CRC-32 of n zero bytes in O(log n) time
// using GF(2) matrix exponentiation (zlib crc32_combine algorithm), enabling
// fast sparse > 4 GiB ZIP64 tests without writing gigabytes of real blocks.
func crc32Zeros(n uint64) uint32 {
	if n == 0 {
		return 0
	}
	resCRC := uint32(0)
	curCRC := crc32.ChecksumIEEE([]byte{0})
	curLen := uint64(1)
	for n > 0 {
		if n&1 != 0 {
			resCRC = crc32Combine(resCRC, curCRC, curLen)
		}
		n >>= 1
		if n > 0 {
			curCRC = crc32Combine(curCRC, curCRC, curLen)
			curLen <<= 1
		}
	}
	return resCRC
}

func gf2MatrixTimes(mat *[32]uint32, vec uint32) uint32 {
	var sum uint32
	for i := 0; vec != 0; i++ {
		if vec&1 != 0 {
			sum ^= mat[i]
		}
		vec >>= 1
	}
	return sum
}

func gf2MatrixSquare(square, mat *[32]uint32) {
	for i := 0; i < 32; i++ {
		square[i] = gf2MatrixTimes(mat, mat[i])
	}
}

// crc32Combine mirrors zlib's crc32_combine(crc1, crc2, len2).
func crc32Combine(crc1, crc2 uint32, len2 uint64) uint32 {
	if len2 == 0 {
		return crc1
	}
	var even, odd [32]uint32
	odd[0] = crc32.IEEE
	row := uint32(1)
	for i := 1; i < 32; i++ {
		odd[i] = row
		row <<= 1
	}
	gf2MatrixSquare(&even, &odd)
	gf2MatrixSquare(&odd, &even)

	for {
		gf2MatrixSquare(&even, &odd)
		if len2&1 != 0 {
			crc1 = gf2MatrixTimes(&even, crc1)
		}
		len2 >>= 1
		if len2 == 0 {
			break
		}
		gf2MatrixSquare(&odd, &even)
		if len2&1 != 0 {
			crc1 = gf2MatrixTimes(&odd, crc1)
		}
		len2 >>= 1
		if len2 == 0 {
			break
		}
	}
	return crc1 ^ crc2
}

func TestCRC32ZerosHelper(t *testing.T) {
	for _, n := range []uint64{0, 1, 2, 7, 1024, 65537, 1 << 20} {
		want := crc32.ChecksumIEEE(make([]byte, n))
		got := crc32Zeros(n)
		if got != want {
			t.Fatalf("crc32Zeros(%d) = 0x%08x, want 0x%08x", n, got, want)
		}
	}
}

type sparseEntrySpec struct {
	name string
	size uint64
}

// buildSparseNormalizedCbz creates a real sparse NormalizedCbz on disk using
// WriteAt/Truncate so multi-GiB offsets occupy only a few KiB of real blocks.
func buildSparseNormalizedCbz(t *testing.T, path string, images []sparseEntrySpec, meta []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create sparse cbz: %v", err)
	}
	defer f.Close()

	var off uint64
	var cdhs [][]byte
	var anyZ64 bool
	const dosT, dosD = 0, (1 << 5) | 1

	for _, img := range images {
		lfhOff := off
		crc := crc32Zeros(img.size)
		lfh := encodeLFH(img.name, dosT, dosD, crc, img.size)
		if _, err := f.WriteAt(lfh, int64(off)); err != nil {
			t.Fatalf("write sparse LFH %s: %v", img.name, err)
		}
		off += uint64(len(lfh)) + img.size
		cdh, usedZ64 := encodeCDH(img.name, dosT, dosD, crc, img.size, lfhOff)
		if usedZ64 {
			anyZ64 = true
		}
		cdhs = append(cdhs, cdh)
	}

	metaOff := off
	metaCRC := crc32.ChecksumIEEE(meta)
	metaLFH := encodeLFH(MetadataFilename, dosT, dosD, metaCRC, uint64(len(meta)))
	if _, err := f.WriteAt(metaLFH, int64(off)); err != nil {
		t.Fatalf("write meta LFH: %v", err)
	}
	off += uint64(len(metaLFH))
	if len(meta) > 0 {
		if _, err := f.WriteAt(meta, int64(off)); err != nil {
			t.Fatalf("write meta payload: %v", err)
		}
		off += uint64(len(meta))
	}
	metaCDH, metaZ64 := encodeCDH(MetadataFilename, dosT, dosD, metaCRC, uint64(len(meta)), metaOff)
	if metaZ64 {
		anyZ64 = true
	}
	cdhs = append(cdhs, metaCDH)

	cdOffset := off
	var cdBuf []byte
	for _, cdh := range cdhs {
		cdBuf = append(cdBuf, cdh...)
	}
	tail := appendEOCD(cdBuf, uint64(len(cdhs)), uint64(len(cdBuf)), cdOffset, anyZ64)
	if _, err := f.WriteAt(tail, int64(cdOffset)); err != nil {
		t.Fatalf("write CD+EOCD: %v", err)
	}
	if err := f.Truncate(int64(cdOffset) + int64(len(tail))); err != nil {
		t.Fatalf("truncate: %v", err)
	}
}

func readMetaViaStdlibZip(t *testing.T, path string) ([]byte, int) {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("stdlib zip.OpenReader(%s): %v", path, err)
	}
	defer r.Close()
	last := r.File[len(r.File)-1]
	if last.Name != MetadataFilename {
		t.Fatalf("stdlib last entry = %q, want %q", last.Name, MetadataFilename)
	}
	rc, err := last.Open()
	if err != nil {
		t.Fatalf("stdlib open meta: %v", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("stdlib read meta: %v", err)
	}
	return data, len(r.File)
}

func TestZip64Over4GiBSparseArchive(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "over_4gib.cbz")

	// Two 2.1 GiB sparse STORE images -> total > 4.2 GiB so ComicInfo.xml
	// sits at lfhOff > 0xFFFFFFFF (CDH needs 12B 0x0001 extra; LFH needs none).
	const imgSize uint64 = 2_200_000_000
	initMeta := []byte("<ComicInfo><Series>Big 4GiB+ Archive</Series></ComicInfo>")
	buildSparseNormalizedCbz(t, path, []sparseEntrySpec{
		{name: "001.jpg", size: imgSize},
		{name: "002.jpg", size: imgSize},
	}, initMeta)

	// Confirm file size > 4 GiB and EOCD uses ZIP64
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := f.Stat()
	eocd, err := findEOCD(f, st.Size())
	f.Close()
	if err != nil {
		t.Fatalf("findEOCD on >4GiB: %v", err)
	}
	if !eocd.hasZip64EOCD || eocd.cdOffset <= maxUint32 {
		t.Fatalf("expected ZIP64 with cdOffset > 4GiB, got hasZip64=%v cdOffset=%d", eocd.hasZip64EOCD, eocd.cdOffset)
	}

	norm, err := OpenNormalizedCbz(path)
	if err != nil {
		t.Fatalf("OpenNormalizedCbz(>4GiB): %v", err)
	}
	gotMeta, err := norm.ReadMetadata()
	if err != nil || !bytes.Equal(gotMeta, initMeta) {
		t.Fatalf("ReadMetadata(>4GiB) = (%q, %v), want %q", gotMeta, err, initMeta)
	}

	// Cross-check with Go stdlib archive/zip
	stdMeta, count := readMetaViaStdlibZip(t, path)
	if count != 3 || !bytes.Equal(stdMeta, initMeta) {
		t.Fatalf("stdlib initial = (count=%d, meta=%q)", count, stdMeta)
	}

	// Perform O(K+C) WriteMetadata updates (grow, shrink, empty) on > 4 GiB file!
	for _, nextMeta := range [][]byte{
		bytes.Repeat([]byte("<Note>ZIP64 tail update</Note>"), 200),
		[]byte("<ComicInfo><Number>99</Number></ComicInfo>"),
		{},
	} {
		if err := norm.WriteMetadata(nextMeta); err != nil {
			t.Fatalf("WriteMetadata(>4GiB): %v", err)
		}
		if ok, err := norm.IsNormalized(); err != nil || !ok {
			t.Fatalf("IsNormalized(>4GiB) after write = (%v, %v)", ok, err)
		}
		got, err := norm.ReadMetadata()
		if err != nil || !bytes.Equal(got, nextMeta) {
			t.Fatalf("ReadMetadata(>4GiB) after write mismatch: got len %d, want %d (err=%v)", len(got), len(nextMeta), err)
		}
		stdGot, stdCount := readMetaViaStdlibZip(t, path)
		if stdCount != 3 || !bytes.Equal(stdGot, nextMeta) {
			t.Fatalf("stdlib after write = (count=%d, len=%d), want (3, %d)", stdCount, len(stdGot), len(nextMeta))
		}
	}
}

func TestZip64SingleEntryOver4GiB(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "single_entry_over_4gib.cbz")

	// Single sparse image > 4 GiB: exercises LFH 20B 0x0001 extra + CDH 20B 0x0001 extra.
	const hugeSize uint64 = maxUint32 + 4096
	meta := []byte("<ComicInfo><Title>Huge Single Page</Title></ComicInfo>")
	buildSparseNormalizedCbz(t, path, []sparseEntrySpec{
		{name: "huge.png", size: hugeSize},
	}, meta)

	norm, err := OpenNormalizedCbz(path)
	if err != nil {
		t.Fatalf("OpenNormalizedCbz(single >4GiB): %v", err)
	}
	updated := []byte("<ComicInfo><Title>Updated Huge Single Page</Title></ComicInfo>")
	if err := norm.WriteMetadata(updated); err != nil {
		t.Fatalf("WriteMetadata(single >4GiB): %v", err)
	}
	if ok, err := norm.IsNormalized(); err != nil || !ok {
		t.Fatalf("IsNormalized = (%v, %v)", ok, err)
	}
	stdMeta, count := readMetaViaStdlibZip(t, path)
	if count != 2 || !bytes.Equal(stdMeta, updated) {
		t.Fatalf("stdlib mismatch: count=%d meta=%q", count, stdMeta)
	}
}

func TestZip64BoundaryUpgradeAndDowngrade(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "boundary.cbz")

	// Place ComicInfo.xml LFH just below 0xFFFFFFFF so initial cdOffset < 0xFFFFFFFF (pure 32-bit).
	// LFH(001.jpg) = 30 + 7 = 37 bytes; img1Size + 37 = metaOff.
	// LFH(ComicInfo.xml) = 30 + 13 = 43 bytes.
	// With 10-byte meta, cdOffset = metaOff + 43 + 10.
	// Choose metaOff = 0xFFFFFFFF - 100 so initially cdOffset = 0xFFFFFFFF - 47 (32-bit!).
	// Wait: img1Size would be ~4GiB - 137 < 0xFFFFFFFF, so img1 itself is also 32-bit!
	// Even better, split into two 2GiB images so each image is ~2GiB (well below 4GiB).
	const img1Size uint64 = 2_000_000_000
	lfh1 := uint64(lfhFixedLen + len("001.jpg"))
	lfh2 := uint64(lfhFixedLen + len("002.jpg"))
	targetMetaOff := maxUint32 - 100
	img2Size := targetMetaOff - (lfh1 + img1Size) - lfh2

	shortMeta := []byte("<ComicInfo/>") // 12 bytes -> cdOffset = 0xFFFFFFFF - 45 < 0xFFFFFFFF (32-bit!)
	buildSparseNormalizedCbz(t, path, []sparseEntrySpec{
		{name: "001.jpg", size: img1Size},
		{name: "002.jpg", size: img2Size},
	}, shortMeta)

	// Step 1: Confirm starts as pure 32-bit ZIP
	checkZ64 := func(wantZ64 bool) {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := f.Stat()
		eocd, err := findEOCD(f, st.Size())
		f.Close()
		if err != nil {
			t.Fatalf("findEOCD: %v", err)
		}
		if eocd.hasZip64EOCD != wantZ64 {
			t.Fatalf("hasZip64EOCD = %v, want %v (cdOffset=0x%x)", eocd.hasZip64EOCD, wantZ64, eocd.cdOffset)
		}
	}
	checkZ64(false)

	norm, err := OpenNormalizedCbz(path)
	if err != nil {
		t.Fatalf("OpenNormalizedCbz initial 32-bit: %v", err)
	}
	if stdMeta, _ := readMetaViaStdlibZip(t, path); !bytes.Equal(stdMeta, shortMeta) {
		t.Fatalf("stdlib initial mismatch")
	}

	// Step 2: WriteMetadata with 1 KiB -> pushes cdOffset >= 0xFFFFFFFF -> live upgrade to ZIP64!
	longMeta := bytes.Repeat([]byte("<X>upgrade</X>"), 80) // 1120 bytes
	if err := norm.WriteMetadata(longMeta); err != nil {
		t.Fatalf("WriteMetadata upgrade: %v", err)
	}
	checkZ64(true)
	if ok, err := norm.IsNormalized(); err != nil || !ok {
		t.Fatalf("IsNormalized after upgrade = (%v, %v)", ok, err)
	}
	if stdMeta, _ := readMetaViaStdlibZip(t, path); !bytes.Equal(stdMeta, longMeta) {
		t.Fatalf("stdlib after upgrade mismatch")
	}

	// Step 3: WriteMetadata back to shortMeta -> cdOffset < 0xFFFFFFFF -> live downgrade to 32-bit!
	if err := norm.WriteMetadata(shortMeta); err != nil {
		t.Fatalf("WriteMetadata downgrade: %v", err)
	}
	checkZ64(false)
	if ok, err := norm.IsNormalized(); err != nil || !ok {
		t.Fatalf("IsNormalized after downgrade = (%v, %v)", ok, err)
	}
	if stdMeta, _ := readMetaViaStdlibZip(t, path); !bytes.Equal(stdMeta, shortMeta) {
		t.Fatalf("stdlib after downgrade mismatch")
	}
}

func TestZip64EntryCountThreshold65535(t *testing.T) {
	tmp := t.TempDir()

	// Helper building an archive with nImages tiny 1-byte images + 1 ComicInfo.xml = nImages + 1 entries.
	buildMany := func(path string, nImages int, meta []byte) {
		t.Helper()
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		w := newNormalizedWriter(f)
		payload := []byte{'x'}
		for i := 0; i < nImages; i++ {
			name := fmt.Sprintf("p%05d.jpg", i)
			if err := w.writeBytesEntry(name, 0, 33, payload); err != nil {
				f.Close()
				t.Fatal(err)
			}
		}
		if err := w.writeBytesEntry(MetadataFilename, 0, 33, meta); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := w.finish(); err != nil {
			f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	meta1 := []byte("<ComicInfo><Count>65534</Count></ComicInfo>")
	// K = 65534 (65533 images + 1 XML) -> strictly below 0xFFFF -> pure 32-bit EOCD
	p65534 := filepath.Join(tmp, "k65534.cbz")
	buildMany(p65534, 65533, meta1)
	{
		f, _ := os.Open(p65534)
		st, _ := f.Stat()
		eocd, err := findEOCD(f, st.Size())
		f.Close()
		if err != nil || eocd.hasZip64EOCD || eocd.totalEntries != 65534 {
			t.Fatalf("K=65534 eocd = (%+v, %v), want 32-bit", eocd, err)
		}
		norm, err := OpenNormalizedCbz(p65534)
		if err != nil {
			t.Fatalf("OpenNormalizedCbz(K=65534): %v", err)
		}
		if stdMeta, cnt := readMetaViaStdlibZip(t, p65534); cnt != 65534 || !bytes.Equal(stdMeta, meta1) {
			t.Fatalf("stdlib K=65534 mismatch: cnt=%d", cnt)
		}
		_ = norm
	}

	// K = 65535 (65534 images + 1 XML) -> EXACTLY 0xFFFF -> MUST trigger ZIP64!
	metaExact := []byte("<ComicInfo><Count>65535</Count></ComicInfo>")
	p65535 := filepath.Join(tmp, "k65535.cbz")
	buildMany(p65535, 65534, metaExact)
	{
		f, _ := os.Open(p65535)
		st, _ := f.Stat()
		eocd, err := findEOCD(f, st.Size())
		f.Close()
		if err != nil || !eocd.hasZip64EOCD || eocd.totalEntries != 65535 || eocd.rawTotalEntries != 0xffff {
			t.Fatalf("K=65535 eocd = (%+v, %v), want ZIP64 with sentinel 0xFFFF", eocd, err)
		}
		if _, err := OpenNormalizedCbz(p65535); err != nil {
			t.Fatalf("OpenNormalizedCbz(K=65535): %v", err)
		}
		if stdMeta, cnt := readMetaViaStdlibZip(t, p65535); cnt != 65535 || !bytes.Equal(stdMeta, metaExact) {
			t.Fatalf("stdlib K=65535 mismatch: cnt=%d", cnt)
		}
	}

	// K = 65536 (65535 images + 1 XML) -> >= 0xFFFF -> triggers ZIP64 EOCD + Locator!
	meta2 := []byte("<ComicInfo><Count>65536</Count></ComicInfo>")
	p65536 := filepath.Join(tmp, "k65536.cbz")
	buildMany(p65536, 65535, meta2)
	{
		f, _ := os.Open(p65536)
		st, _ := f.Stat()
		eocd, err := findEOCD(f, st.Size())
		f.Close()
		if err != nil || !eocd.hasZip64EOCD || eocd.totalEntries != 65536 {
			t.Fatalf("K=65536 eocd = (%+v, %v), want ZIP64", eocd, err)
		}

		norm, err := OpenNormalizedCbz(p65536)
		if err != nil {
			t.Fatalf("OpenNormalizedCbz(K=65536): %v", err)
		}
		updated := []byte("<ComicInfo><Count>65536</Count><Title>Updated</Title></ComicInfo>")
		if err := norm.WriteMetadata(updated); err != nil {
			t.Fatalf("WriteMetadata(K=65536): %v", err)
		}
		if ok, err := norm.IsNormalized(); err != nil || !ok {
			t.Fatalf("IsNormalized(K=65536) after write = (%v, %v)", ok, err)
		}
		stdMeta, cnt := readMetaViaStdlibZip(t, p65536)
		if cnt != 65536 || !bytes.Equal(stdMeta, updated) {
			t.Fatalf("stdlib K=65536 after write = (cnt=%d, meta=%q)", cnt, stdMeta)
		}
	}
}

func TestZip64PreservesImageZip64ExtraUnder4GiB(t *testing.T) {
	// Per APPNOTE 4.3.9.2, if an image entry already has a 0x0001 ZIP64 extra
	// field even in a < 4 GiB file, WriteMetadata must preserve its CDH bytes
	// and keep the ZIP64 EOCD+Locator present.
	tmp := t.TempDir()
	path := filepath.Join(tmp, "img_z64_small.cbz")
	imgData := fakeImageBytes(5, 128)
	meta1 := []byte("<ComicInfo><Series>Z64Extra</Series></ComicInfo>")
	meta2 := []byte("<ComicInfo><Series>Z64ExtraUpdated</Series></ComicInfo>")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	imgCRC := crc32.ChecksumIEEE(imgData)
	imgLFH := encodeLFH("1.jpg", 0, 33, imgCRC, uint64(len(imgData)))
	_, _ = f.Write(imgLFH)
	_, _ = f.Write(imgData)

	metaOff := uint64(len(imgLFH) + len(imgData))
	metaCRC := crc32.ChecksumIEEE(meta1)
	metaLFH := encodeLFH(MetadataFilename, 0, 33, metaCRC, uint64(len(meta1)))
	_, _ = f.Write(metaLFH)
	_, _ = f.Write(meta1)

	// Hand-craft image CDH with 0x0001 extra (storing localHeaderOff=0 via sentinel).
	imgCDH := make([]byte, cdhFixedLen+len("1.jpg")+12)
	binary.LittleEndian.PutUint32(imgCDH[0:4], sigCDH)
	binary.LittleEndian.PutUint16(imgCDH[4:6], creatorUnix|zipVersion45)
	binary.LittleEndian.PutUint16(imgCDH[6:8], zipVersion45)
	binary.LittleEndian.PutUint16(imgCDH[10:12], methodStore)
	binary.LittleEndian.PutUint16(imgCDH[14:16], 33)
	binary.LittleEndian.PutUint32(imgCDH[16:20], imgCRC)
	binary.LittleEndian.PutUint32(imgCDH[20:24], uint32(len(imgData)))
	binary.LittleEndian.PutUint32(imgCDH[24:28], uint32(len(imgData)))
	binary.LittleEndian.PutUint16(imgCDH[28:30], uint16(len("1.jpg")))
	binary.LittleEndian.PutUint16(imgCDH[30:32], 12)
	binary.LittleEndian.PutUint32(imgCDH[38:42], 0o100644<<16)
	binary.LittleEndian.PutUint32(imgCDH[42:46], uint32(maxUint32)) // sentinel -> look in 0x0001
	copy(imgCDH[cdhFixedLen:], "1.jpg")
	ex := imgCDH[cdhFixedLen+len("1.jpg"):]
	binary.LittleEndian.PutUint16(ex[0:2], extraIDZip64)
	binary.LittleEndian.PutUint16(ex[2:4], 8)
	binary.LittleEndian.PutUint64(ex[4:12], 0) // real localHeaderOff = 0

	metaCDH, _ := encodeCDH(MetadataFilename, 0, 33, metaCRC, uint64(len(meta1)), metaOff)
	cdOff := metaOff + uint64(len(metaLFH)+len(meta1))
	cdBuf := append(imgCDH, metaCDH...)
	tail := appendEOCD(cdBuf, 2, uint64(len(cdBuf)), cdOff, true)
	_, _ = f.Write(tail)
	_ = f.Close()

	norm, err := OpenNormalizedCbz(path)
	if err != nil {
		t.Fatalf("OpenNormalizedCbz: %v", err)
	}
	if err := norm.WriteMetadata(meta2); err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	if ok, err := norm.IsNormalized(); err != nil || !ok {
		t.Fatalf("IsNormalized after write = (%v, %v)", ok, err)
	}
	stdMeta, cnt := readMetaViaStdlibZip(t, path)
	if cnt != 2 || !bytes.Equal(stdMeta, meta2) {
		t.Fatalf("stdlib mismatch: cnt=%d meta=%q", cnt, stdMeta)
	}
}

func TestZip64ExactSentinelsAndMismatched32BitEOCD(t *testing.T) {
	tmp := t.TempDir()

	// Exact lfhOff == 0xFFFFFFFF for ComicInfo.xml
	pExact := filepath.Join(tmp, "exact_lfh_sentinel.cbz")
	const img1Size uint64 = 2_000_000_000
	lfh1 := uint64(lfhFixedLen + len("001.jpg"))
	lfh2 := uint64(lfhFixedLen + len("002.jpg"))
	img2Size := maxUint32 - (lfh1 + img1Size) - lfh2 // metaOff == exactly 0xFFFFFFFF!
	meta := []byte("<ComicInfo><Title>ExactSentinel</Title></ComicInfo>")
	buildSparseNormalizedCbz(t, pExact, []sparseEntrySpec{
		{name: "001.jpg", size: img1Size},
		{name: "002.jpg", size: img2Size},
	}, meta)

	norm, err := OpenNormalizedCbz(pExact)
	if err != nil {
		t.Fatalf("OpenNormalizedCbz(lfhOff==0xFFFFFFFF): %v", err)
	}
	if got, err := norm.ReadMetadata(); err != nil || !bytes.Equal(got, meta) {
		t.Fatalf("ReadMetadata = (%q, %v)", got, err)
	}
	if stdMeta, _ := readMetaViaStdlibZip(t, pExact); !bytes.Equal(stdMeta, meta) {
		t.Fatalf("stdlib mismatch on exact sentinel")
	}

	// Corrupt 32-bit EOCD cdOffset (change 0xFFFFFFFF -> 0x12345678 while ZIP64 EOCD stays valid):
	// IsNormalized must reject it as not normalized!
	f, err := os.OpenFile(pExact, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := f.Stat()
	var bogus [4]byte
	binary.LittleEndian.PutUint32(bogus[:], 0x12345678)
	if _, err := f.WriteAt(bogus[:], st.Size()-eocdFixedLen+16); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	b, err := OpenCbz(pExact)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := b.IsNormalized(); err != nil || ok {
		t.Fatalf("mismatched 32-bit/ZIP64 EOCD IsNormalized = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestZip64SFXPrefixedTypeB(t *testing.T) {
	tmp := t.TempDir()
	// Build a small ZIP64 archive (65535 entries or image with 0x0001 extra) and prepend an SFX stub.
	rawPath := filepath.Join(tmp, "raw_z64.cbz")
	sfxPath := filepath.Join(tmp, "sfx_z64.cbz")
	imgData := fakeImageBytes(42, 64)
	meta := []byte("<ComicInfo><Series>SFX-ZIP64</Series></ComicInfo>")

	// Reuse a small ZIP64 archive with 0x0001 extra on image
	f, err := os.Create(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	imgCRC := crc32.ChecksumIEEE(imgData)
	imgLFH := encodeLFH("1.jpg", 0, 33, imgCRC, uint64(len(imgData)))
	_, _ = f.Write(imgLFH)
	_, _ = f.Write(imgData)
	metaOff := uint64(len(imgLFH) + len(imgData))
	metaCRC := crc32.ChecksumIEEE(meta)
	metaLFH := encodeLFH(MetadataFilename, 0, 33, metaCRC, uint64(len(meta)))
	_, _ = f.Write(metaLFH)
	_, _ = f.Write(meta)

	imgCDH := make([]byte, cdhFixedLen+len("1.jpg")+12)
	binary.LittleEndian.PutUint32(imgCDH[0:4], sigCDH)
	binary.LittleEndian.PutUint16(imgCDH[4:6], creatorUnix|zipVersion45)
	binary.LittleEndian.PutUint16(imgCDH[6:8], zipVersion45)
	binary.LittleEndian.PutUint16(imgCDH[10:12], methodStore)
	binary.LittleEndian.PutUint32(imgCDH[16:20], imgCRC)
	binary.LittleEndian.PutUint32(imgCDH[20:24], uint32(len(imgData)))
	binary.LittleEndian.PutUint32(imgCDH[24:28], uint32(len(imgData)))
	binary.LittleEndian.PutUint16(imgCDH[28:30], uint16(len("1.jpg")))
	binary.LittleEndian.PutUint16(imgCDH[30:32], 12)
	binary.LittleEndian.PutUint32(imgCDH[42:46], uint32(maxUint32))
	copy(imgCDH[cdhFixedLen:], "1.jpg")
	ex := imgCDH[cdhFixedLen+len("1.jpg"):]
	binary.LittleEndian.PutUint16(ex[0:2], extraIDZip64)
	binary.LittleEndian.PutUint16(ex[2:4], 8)
	binary.LittleEndian.PutUint64(ex[4:12], 0)

	metaCDH, _ := encodeCDH(MetadataFilename, 0, 33, metaCRC, uint64(len(meta)), metaOff)
	cdOff := metaOff + uint64(len(metaLFH)+len(meta))
	cdBuf := append(imgCDH, metaCDH...)
	tail := appendEOCD(cdBuf, 2, uint64(len(cdBuf)), cdOff, true)
	_, _ = f.Write(tail)
	_ = f.Close()

	rawBytes, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sfxPath, append([]byte("#!/bin/sh\n#SFX-STUB\n"), rawBytes...), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := OpenCbz(sfxPath)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := b.IsNormalized(); err != nil || ok {
		t.Fatalf("SFX ZIP64 IsNormalized = (%v, %v), want (false, nil)", ok, err)
	}
	gotMeta, err := b.ReadMetadata()
	if err != nil || !bytes.Equal(gotMeta, meta) {
		t.Fatalf("SFX ZIP64 ReadMetadata = (%q, %v), want %q", gotMeta, err, meta)
	}
}
