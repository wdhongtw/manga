package box

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func fakeImageBytes(seed byte, size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte((int(seed)*31 + i*17 + i/251) & 0xff)
	}
	return b
}

func sha256FileRange(t *testing.T, path string, off, length int64) [32]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	buf := make([]byte, length)
	if _, err := f.ReadAt(buf, off); err != nil {
		t.Fatalf("readAt %s: %v", path, err)
	}
	return sha256.Sum256(buf)
}

func verifyStdlibZip(t *testing.T, path string, wantMeta []byte, wantImages map[string][]byte) {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("stdlib zip.OpenReader(%s): %v", path, err)
	}
	defer r.Close()

	if len(r.File) != len(wantImages)+1 {
		t.Fatalf("entry count = %d, want %d", len(r.File), len(wantImages)+1)
	}
	last := r.File[len(r.File)-1]
	if last.Name != MetadataFilename {
		t.Fatalf("last entry = %q, want %q", last.Name, MetadataFilename)
	}
	rc, err := last.Open()
	if err != nil {
		t.Fatalf("open last entry: %v", err)
	}
	gotMeta, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("read last entry: %v", err)
	}
	if !bytes.Equal(gotMeta, wantMeta) {
		t.Fatalf("stdlib meta = %q, want %q", gotMeta, wantMeta)
	}

	for _, f := range r.File[:len(r.File)-1] {
		want, ok := wantImages[f.Name]
		if !ok {
			t.Fatalf("unexpected image entry %q", f.Name)
		}
		if f.Method != zip.Store {
			t.Fatalf("image %q method = %d, want Store", f.Name, f.Method)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %q: %v", f.Name, err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %q: %v", f.Name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("image %q bytes mismatch", f.Name)
		}
	}
}

func verifyExternalTools(t *testing.T, path string) {
	t.Helper()
	if unzipBin, err := exec.LookPath("unzip"); err == nil {
		out, err := exec.Command(unzipBin, "-t", path).CombinedOutput()
		if err != nil {
			t.Fatalf("unzip -t %s failed: %v\n%s", path, err, out)
		}
	}
	if pyBin, err := exec.LookPath("python3"); err == nil {
		out, err := exec.Command(pyBin, "-c",
			"import sys, zipfile; z=zipfile.ZipFile(sys.argv[1]); r=z.testzip(); assert r is None, r",
			path,
		).CombinedOutput()
		if err != nil {
			t.Fatalf("python3 zipfile.testzip %s failed: %v\n%s", path, err, out)
		}
	}
}

func TestFolderToNormalizedToExtractRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "raw_book")

	wantImages := map[string][]byte{
		"ch2/2.jpg":   fakeImageBytes(1, 1024),
		"ch2/10.jpg":  fakeImageBytes(2, 2048),
		"ch10/1.png":  fakeImageBytes(3, 1536),
		"001.webp":    fakeImageBytes(4, 512),
	}
	for rel, data := range wantImages {
		writeTestFile(t, filepath.Join(srcDir, filepath.FromSlash(rel)), data)
	}
	// OS junk & non-image files that should be filtered out by default.
	writeTestFile(t, filepath.Join(srcDir, ".DS_Store"), []byte("junk"))
	writeTestFile(t, filepath.Join(srcDir, "Thumbs.db"), []byte("junk"))
	writeTestFile(t, filepath.Join(srcDir, "._001.webp"), []byte("appledouble"))
	writeTestFile(t, filepath.Join(srcDir, "__MACOSX", "001.webp"), []byte("macosjunk"))
	writeTestFile(t, filepath.Join(srcDir, "notes.txt"), []byte("ignore me"))

	folder, err := OpenRawFolder(srcDir)
	if err != nil {
		t.Fatalf("OpenRawFolder: %v", err)
	}

	// Missing metadata on RawFolder -> ErrMetadataNotFound
	if _, err := folder.ReadMetadata(); !errors.Is(err, ErrMetadataNotFound) {
		t.Fatalf("ReadMetadata missing: got %v, want ErrMetadataNotFound", err)
	}

	// Strict mode rejects notes.txt
	dstStrict := filepath.Join(tmp, "strict.cbz")
	if _, err := folder.Normalize(dstStrict, []byte("<ComicInfo/>"), WithStrictImages()); !errors.Is(err, ErrUnsupportedFile) {
		t.Fatalf("Normalize strict: got %v, want ErrUnsupportedFile", err)
	}

	// Default RawFolder.Normalize uses fallbackMetadata and skips notes.txt + OS junk
	fallback := []byte("<ComicInfo><Series>Fallback</Series></ComicInfo>")
	dstPath := filepath.Join(tmp, "book.cbz")
	norm, err := folder.Normalize(dstPath, fallback)
	if err != nil {
		t.Fatalf("RawFolder.Normalize: %v", err)
	}

	ok, err := norm.IsNormalized()
	if err != nil || !ok {
		t.Fatalf("IsNormalized = (%v, %v), want (true, nil)", ok, err)
	}
	gotMeta, err := norm.ReadMetadata()
	if err != nil {
		t.Fatalf("NormalizedCbz.ReadMetadata: %v", err)
	}
	if !bytes.Equal(gotMeta, fallback) {
		t.Fatalf("ReadMetadata = %q, want %q", gotMeta, fallback)
	}

	// Verify exact natural sort order inside archive
	r, err := zip.OpenReader(dstPath)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	wantOrder := []string{"001.webp", "ch2/2.jpg", "ch2/10.jpg", "ch10/1.png", "ComicInfo.xml"}
	var gotOrder []string
	for _, f := range r.File {
		gotOrder = append(gotOrder, f.Name)
	}
	r.Close()
	if fmt.Sprint(gotOrder) != fmt.Sprint(wantOrder) {
		t.Fatalf("entry order = %v, want %v", gotOrder, wantOrder)
	}

	verifyStdlibZip(t, dstPath, fallback, wantImages)
	verifyExternalTools(t, dstPath)

	// Extract fails if target directory already exists (even if empty!)
	emptyExisting := filepath.Join(tmp, "existing_empty")
	if err := os.MkdirAll(emptyExisting, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := norm.Extract(emptyExisting); !errors.Is(err, ErrDirExists) {
		t.Fatalf("Extract existing empty dir: got %v, want ErrDirExists", err)
	}
	// WithOverwriteExtract succeeds on existing dir
	extracted, err := norm.Extract(emptyExisting, WithOverwriteExtract())
	if err != nil {
		t.Fatalf("Extract with overwrite: %v", err)
	}
	gotExtractedMeta, err := extracted.ReadMetadata()
	if err != nil || !bytes.Equal(gotExtractedMeta, fallback) {
		t.Fatalf("extracted ReadMetadata = (%q, %v), want %q", gotExtractedMeta, err, fallback)
	}

	// Extract to brand-new directory succeeds and matches every file byte-for-byte
	newDir := filepath.Join(tmp, "extracted_clean")
	extracted2, err := norm.Extract(newDir)
	if err != nil {
		t.Fatalf("Extract new dir: %v", err)
	}
	for rel, want := range wantImages {
		got, err := os.ReadFile(filepath.Join(extracted2.Path(), filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read extracted %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("extracted %s mismatch", rel)
		}
	}
}

func TestFallbackAndOverrideMetadataSemantics(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "book")
	origMeta := []byte("<ComicInfo><Title>Original</Title></ComicInfo>")
	fallback := []byte("<ComicInfo><Title>Injected</Title></ComicInfo>")

	writeTestFile(t, filepath.Join(srcDir, "1.jpg"), fakeImageBytes(9, 256))
	// Lowercase filename in RawFolder should still be found and canonicalized to ComicInfo.xml in NormalizedCbz.
	writeTestFile(t, filepath.Join(srcDir, "comicinfo.xml"), origMeta)

	folder, err := OpenRawFolder(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	gotFolderMeta, err := folder.ReadMetadata()
	if err != nil || !bytes.Equal(gotFolderMeta, origMeta) {
		t.Fatalf("folder.ReadMetadata = (%q, %v), want %q", gotFolderMeta, err, origMeta)
	}

	// Without WithOverrideMetadata: keeps original
	keepPath := filepath.Join(tmp, "keep.cbz")
	keepNorm, err := folder.Normalize(keepPath, fallback)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := keepNorm.ReadMetadata(); err != nil || !bytes.Equal(m, origMeta) {
		t.Fatalf("keep meta = (%q, %v), want %q", m, err, origMeta)
	}

	// With WithOverrideMetadata: replaces with injected bytes
	overridePath := filepath.Join(tmp, "override.cbz")
	overrideNorm, err := folder.Normalize(overridePath, fallback, WithOverrideMetadata())
	if err != nil {
		t.Fatal(err)
	}
	if m, err := overrideNorm.ReadMetadata(); err != nil || !bytes.Equal(m, fallback) {
		t.Fatalf("override meta = (%q, %v), want %q", m, err, fallback)
	}

	// Also verify Cbz.Normalize keeps existing vs overrides
	cbzHandle, err := OpenCbz(keepPath)
	if err != nil {
		t.Fatal(err)
	}
	// In-place fast-path no-op when already normalized and no override
	beforeInfo, err := os.Stat(keepPath)
	if err != nil {
		t.Fatal(err)
	}
	sameNorm, err := cbzHandle.Normalize(keepPath, fallback)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(keepPath)
	if err != nil {
		t.Fatal(err)
	}
	if !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatalf("expected in-place Normalize of already-normalized CBZ to be a no-op")
	}
	if m, err := sameNorm.ReadMetadata(); err != nil || !bytes.Equal(m, origMeta) {
		t.Fatalf("no-op meta = (%q, %v), want %q", m, err, origMeta)
	}

	// In-place Cbz.Normalize WITH WithOverrideMetadata rewrites metadata
	if _, err := cbzHandle.Normalize(keepPath, fallback, WithOverrideMetadata()); err != nil {
		t.Fatal(err)
	}
	if m, err := sameNorm.ReadMetadata(); err != nil || !bytes.Equal(m, fallback) {
		t.Fatalf("override Cbz.Normalize meta = (%q, %v), want %q", m, err, fallback)
	}
}

func TestWriteMetadataInPlacePreservesImageBytes(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "raw")
	wantImages := map[string][]byte{
		"01.jpg": fakeImageBytes(10, 8192),
		"02.jpg": fakeImageBytes(20, 12288),
		"03.jpg": fakeImageBytes(30, 4096),
	}
	for name, data := range wantImages {
		writeTestFile(t, filepath.Join(srcDir, name), data)
	}

	folder, err := OpenRawFolder(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(tmp, "work.cbz")
	initMeta := []byte("<ComicInfo><Series>V1</Series></ComicInfo>")
	norm, err := folder.Normalize(cbzPath, initMeta)
	if err != nil {
		t.Fatal(err)
	}

	// Record image region end (the offset of ComicInfo.xml LFH) and SHA-256 of entire image region.
	f, err := os.Open(cbzPath)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := f.Stat()
	layout0, err := inspectArchive(f, st.Size(), true)
	f.Close()
	if err != nil {
		t.Fatalf("inspectArchive initial: %v", err)
	}
	imgRegionLen := int64(layout0.metaEntry.localHeaderOff)
	imgRegionHash0 := sha256FileRange(t, cbzPath, 0, imgRegionLen)

	// Grow, shrink, empty, and regrow metadata
	updates := [][]byte{
		bytes.Repeat([]byte("<Tag>LongMetadataPayload</Tag>"), 300), // ~9 KB
		[]byte("<ComicInfo><Title>Short</Title></ComicInfo>"),
		[]byte{}, // empty []byte verbatim
		[]byte("<ComicInfo><Title>Final Version</Title><Number>42</Number></ComicInfo>"),
	}

	for i, payload := range updates {
		if err := norm.WriteMetadata(payload); err != nil {
			t.Fatalf("WriteMetadata[%d]: %v", i, err)
		}
		if ok, err := norm.IsNormalized(); err != nil || !ok {
			t.Fatalf("IsNormalized after WriteMetadata[%d] = (%v, %v)", i, ok, err)
		}
		got, err := norm.ReadMetadata()
		if err != nil {
			t.Fatalf("ReadMetadata after WriteMetadata[%d]: %v", i, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("WriteMetadata[%d] roundtrip mismatch: got len %d, want %d", i, len(got), len(payload))
		}
		imgRegionHash := sha256FileRange(t, cbzPath, 0, imgRegionLen)
		if imgRegionHash != imgRegionHash0 {
			t.Fatalf("WriteMetadata[%d] modified image region bytes!", i)
		}
		verifyStdlibZip(t, cbzPath, payload, wantImages)
	}

	verifyExternalTools(t, cbzPath)

	// Verify no sidecar / temp files were left behind in directory
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "raw" && e.Name() != "work.cbz" {
			t.Fatalf("unexpected leftover file in dir: %q", e.Name())
		}
	}
}

func makeOrdinaryZip(t *testing.T, path string, setup func(zw *zip.Writer)) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	zw := zip.NewWriter(f)
	setup(zw)
	if err := zw.Close(); err != nil {
		f.Close()
		t.Fatalf("close zip %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file %s: %v", path, err)
	}
}

func addZipEntry(t *testing.T, zw *zip.Writer, name string, method uint16, data []byte) {
	t.Helper()
	hdr := &zip.FileHeader{Name: name, Method: method}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("CreateHeader(%s): %v", name, err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatalf("Write(%s): %v", name, err)
	}
}

func TestOrdinaryCbzNormalizeAndNegativeMatrix(t *testing.T) {
	tmp := t.TempDir()
	img1 := fakeImageBytes(1, 512)
	img2 := fakeImageBytes(2, 768)
	meta := []byte("<ComicInfo><Series>Ordinary</Series></ComicInfo>")

	// 1. Ordinary CBZ with DEFLATE images, ComicInfo at start, unsorted, junk, comment -> Normalize fixes all!
	ordPath := filepath.Join(tmp, "ordinary.cbz")
	makeOrdinaryZip(t, ordPath, func(zw *zip.Writer) {
		_ = zw.SetComment("legacy comment")
		addZipEntry(t, zw, "comicinfo.xml", zip.Deflate, meta)
		addZipEntry(t, zw, "10.jpg", zip.Deflate, img2)
		addZipEntry(t, zw, "2.jpg", zip.Deflate, img1)
		addZipEntry(t, zw, ".DS_Store", zip.Store, []byte("junk"))
		addZipEntry(t, zw, "extra.txt", zip.Deflate, []byte("skip"))
	})

	ord, err := OpenCbz(ordPath)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := ord.IsNormalized(); err != nil || ok {
		t.Fatalf("ordinary cbz IsNormalized = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := ord.AsNormalized(); !errors.Is(err, ErrNotNormalized) {
		t.Fatalf("AsNormalized on ordinary: got %v, want ErrNotNormalized", err)
	}
	if _, err := OpenNormalizedCbz(ordPath); !errors.Is(err, ErrNotNormalized) {
		t.Fatalf("OpenNormalizedCbz on ordinary: got %v, want ErrNotNormalized", err)
	}

	gotMeta, err := ord.ReadMetadata()
	if err != nil || !bytes.Equal(gotMeta, meta) {
		t.Fatalf("Cbz.ReadMetadata = (%q, %v), want %q", gotMeta, err, meta)
	}

	// Normalize ordinary CBZ in place!
	norm, err := ord.Normalize(ordPath, []byte("<Unused/>"))
	if err != nil {
		t.Fatalf("Cbz.Normalize in place: %v", err)
	}
	if ok, err := norm.IsNormalized(); err != nil || !ok {
		t.Fatalf("after Normalize IsNormalized = (%v, %v)", ok, err)
	}
	verifyStdlibZip(t, ordPath, meta, map[string][]byte{"2.jpg": img1, "10.jpg": img2})
	verifyExternalTools(t, ordPath)

	// Negative matrix: test each individual violation causes ErrNotNormalized
	cases := []struct {
		name  string
		build func(p string)
	}{
		{
			name: "deflate_image",
			build: func(p string) {
				makeOrdinaryZip(t, p, func(zw *zip.Writer) {
					addZipEntry(t, zw, "1.jpg", zip.Deflate, img1)
					addZipEntry(t, zw, "ComicInfo.xml", zip.Store, meta)
				})
			},
		},
		{
			name: "data_descriptor",
			build: func(p string) {
				// Go zip.Writer sets data descriptor bit 3 on CreateHeader when writing streamed entries!
				makeOrdinaryZip(t, p, func(zw *zip.Writer) {
					addZipEntry(t, zw, "1.jpg", zip.Store, img1)
					addZipEntry(t, zw, "ComicInfo.xml", zip.Store, meta)
				})
			},
		},
		{
			name: "archive_comment",
			build: func(p string) {
				buildCleanNormalized(t, p, map[string][]byte{"1.jpg": img1}, meta)
				// Append a 5-byte comment by patching EOCD commentLen and appending 5 bytes.
				raw, _ := os.ReadFile(p)
				binary.LittleEndian.PutUint16(raw[len(raw)-2:], 5)
				raw = append(raw, []byte("hello")...)
				_ = os.WriteFile(p, raw, 0o644)
			},
		},
		{
			name: "trailing_bytes",
			build: func(p string) {
				buildCleanNormalized(t, p, map[string][]byte{"1.jpg": img1}, meta)
				raw, _ := os.ReadFile(p)
				raw = append(raw, []byte("GARBAGE")...)
				_ = os.WriteFile(p, raw, 0o644)
			},
		},
		{
			name: "sfx_prefix",
			build: func(p string) {
				buildCleanNormalized(t, p, map[string][]byte{"1.jpg": img1}, meta)
				raw, _ := os.ReadFile(p)
				prefixed := append([]byte("#!/bin/sh\n"), raw...)
				_ = os.WriteFile(p, prefixed, 0o644)
			},
		},
		{
			name: "metadata_not_last",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "wrong_metadata_case",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("comicinfo.xml", 0, 33, meta)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "duplicate_metadata",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("comicinfo.xml", 0, 33, meta)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "missing_metadata",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "unsorted_images",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("10.jpg", 0, 33, img2)
				_ = w.writeBytesEntry("2.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "contains_junk",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry(".DS_Store", 0, 33, []byte("x"))
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "contains_non_image",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("readme.txt", 0, 33, []byte("hi"))
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "gap_before_cd",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				// Inject 4 gap bytes before CD.
				_, _ = w.bw.Write([]byte{0, 0, 0, 0})
				w.offset += 4
				_ = w.finish()
				_ = f.Close()
			},
		},
		{
			name: "redundant_zip64_eocd_below_threshold",
			build: func(p string) {
				f, _ := os.Create(p)
				w := newNormalizedWriter(f)
				_ = w.writeBytesEntry("1.jpg", 0, 33, img1)
				_ = w.writeBytesEntry("ComicInfo.xml", 0, 33, meta)
				w.anyEntryZip64 = true // force ZIP64 EOCD even though no entry actually has 0x0001
				_ = w.finish()
				_ = f.Close()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(tmp, tc.name+".cbz")
			tc.build(p)
			c, err := OpenCbz(p)
			if err != nil {
				t.Fatalf("OpenCbz: %v", err)
			}
			ok, err := c.IsNormalized()
			if err != nil {
				t.Fatalf("IsNormalized unexpected error: %v", err)
			}
			if ok {
				t.Fatalf("case %s unexpectedly reported normalized=true", tc.name)
			}
			valErr := c.ValidateNormalized()
			if !errors.Is(valErr, ErrNotNormalized) {
				t.Fatalf("ValidateNormalized = %v, want ErrNotNormalized", valErr)
			}
		})
	}

	// Verify WriteMetadata refuses to write if file was externally mutated out of normalized state
	mutPath := filepath.Join(tmp, "mutated.cbz")
	buildCleanNormalized(t, mutPath, map[string][]byte{"1.jpg": img1}, meta)
	normHandle, err := OpenNormalizedCbz(mutPath)
	if err != nil {
		t.Fatal(err)
	}
	// Externally append a comment to break normalized invariant
	raw, _ := os.ReadFile(mutPath)
	binary.LittleEndian.PutUint16(raw[len(raw)-2:], 3)
	raw = append(raw, []byte("bad")...)
	_ = os.WriteFile(mutPath, raw, 0o644)

	if err := normHandle.WriteMetadata([]byte("<New/>")); !errors.Is(err, ErrNotNormalized) {
		t.Fatalf("WriteMetadata on mutated archive: got %v, want ErrNotNormalized", err)
	}
}

func buildCleanNormalized(t *testing.T, dst string, images map[string][]byte, meta []byte) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range images {
		writeTestFile(t, filepath.Join(dir, filepath.FromSlash(name)), data)
	}
	f, err := OpenRawFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Normalize(dst, meta); err != nil {
		t.Fatal(err)
	}
}

func TestEdgeCasesPermissionsUTF8SingleEntryCollisionsAndSymlinks(t *testing.T) {
	tmp := t.TempDir()

	// 1. Non-ASCII UTF-8 filenames + file mode check (must not be 0600!)
	utfDir := filepath.Join(tmp, "utf8_raw")
	utfImages := map[string][]byte{
		"第1話/頁01.jpg":  fakeImageBytes(11, 300),
		"第1話/頁02.png":  fakeImageBytes(12, 300),
		"第10話/頁01.jpg": fakeImageBytes(13, 300),
	}
	for rel, data := range utfImages {
		writeTestFile(t, filepath.Join(utfDir, filepath.FromSlash(rel)), data)
	}
	utfCbzPath := filepath.Join(tmp, "utf8.cbz")
	utfMeta := []byte("<ComicInfo><Series>中文漫畫</Series></ComicInfo>")
	rf, err := OpenRawFolder(utfDir)
	if err != nil {
		t.Fatal(err)
	}
	utfNorm, err := rf.Normalize(utfCbzPath, utfMeta)
	if err != nil {
		t.Fatalf("Normalize UTF-8: %v", err)
	}
	st, err := os.Stat(utfCbzPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() == 0o600 {
		t.Fatalf("normalized cbz mode = %o, should not remain 0600 from CreateTemp", st.Mode().Perm())
	}
	verifyStdlibZip(t, utfCbzPath, utfMeta, utfImages)
	verifyExternalTools(t, utfCbzPath)

	// 2. Single-entry archive (0 images, only ComicInfo.xml)
	emptyRawDir := filepath.Join(tmp, "only_meta_raw")
	if err := os.MkdirAll(emptyRawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	singlePath := filepath.Join(tmp, "single.cbz")
	rfEmpty, err := OpenRawFolder(emptyRawDir)
	if err != nil {
		t.Fatal(err)
	}
	singleNorm, err := rfEmpty.Normalize(singlePath, []byte("<ComicInfo/>"))
	if err != nil {
		t.Fatalf("Normalize 0-image folder: %v", err)
	}
	if ok, err := singleNorm.IsNormalized(); err != nil || !ok {
		t.Fatalf("0-image IsNormalized = (%v, %v)", ok, err)
	}
	if err := singleNorm.WriteMetadata([]byte("<ComicInfo><Title>OnlyMeta</Title></ComicInfo>")); err != nil {
		t.Fatalf("0-image WriteMetadata: %v", err)
	}
	if _, err := singleNorm.Extract(filepath.Join(tmp, "single_out")); err != nil {
		t.Fatalf("0-image Extract: %v", err)
	}

	// 3. 0-entry ordinary CBZ -> ReadMetadata ErrMetadataNotFound, Normalize succeeds
	zeroPath := filepath.Join(tmp, "zero.cbz")
	makeOrdinaryZip(t, zeroPath, func(zw *zip.Writer) {})
	zeroCbz, err := OpenCbz(zeroPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zeroCbz.ReadMetadata(); !errors.Is(err, ErrMetadataNotFound) {
		t.Fatalf("0-entry ReadMetadata = %v, want ErrMetadataNotFound", err)
	}
	if ok, err := zeroCbz.IsNormalized(); err != nil || ok {
		t.Fatalf("0-entry IsNormalized = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := zeroCbz.Normalize(filepath.Join(tmp, "zero_norm.cbz"), []byte("<ComicInfo/>")); err != nil {
		t.Fatalf("0-entry Normalize: %v", err)
	}

	// 4. File-vs-directory collision in ordinary CBZ rejected with ErrDuplicateEntry
	collidePath := filepath.Join(tmp, "collide.cbz")
	makeOrdinaryZip(t, collidePath, func(zw *zip.Writer) {
		addZipEntry(t, zw, "ch1.jpg", zip.Store, []byte("a"))
		addZipEntry(t, zw, "ch1.jpg/01.jpg", zip.Store, []byte("b"))
	})
	collideB, err := OpenCbz(collidePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collideB.Normalize(filepath.Join(tmp, "collide_out.cbz"), []byte("<ComicInfo/>")); !errors.Is(err, ErrDuplicateEntry) {
		t.Fatalf("file-vs-dir collision Normalize = %v, want ErrDuplicateEntry", err)
	}

	// 5. Extract dangling symlink at dstDir -> ErrDirExists (not bypassed by os.Stat)
	danglingDst := filepath.Join(tmp, "dangling_link")
	if err := os.Symlink(filepath.Join(tmp, "does_not_exist_target"), danglingDst); err != nil {
		t.Fatal(err)
	}
	if _, err := utfNorm.Extract(danglingDst); !errors.Is(err, ErrDirExists) {
		t.Fatalf("Extract dangling symlink: got %v, want ErrDirExists", err)
	}

	// 6. Extract with WithOverwriteExtract blocks pre-existing symlink escape inside dstDir!
	outsideFile := filepath.Join(tmp, "outside_secret.txt")
	writeTestFile(t, outsideFile, []byte("DO_NOT_OVERWRITE"))
	escapeDir := filepath.Join(tmp, "escape_dir")
	if err := os.MkdirAll(filepath.Join(escapeDir, "第1話"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(escapeDir, "第1話", "頁01.jpg")); err != nil {
		t.Fatal(err)
	}
	if _, err := utfNorm.Extract(escapeDir, WithOverwriteExtract()); err == nil {
		t.Fatalf("expected Extract with pre-existing escaping symlink to fail")
	}
	gotSecret, err := os.ReadFile(outsideFile)
	if err != nil || string(gotSecret) != "DO_NOT_OVERWRITE" {
		t.Fatalf("outside file was modified via symlink escape! got=%q err=%v", gotSecret, err)
	}

	// 7. Gap between two image entries rejected by ValidateNormalized
	gapImgPath := filepath.Join(tmp, "gap_between_imgs.cbz")
	{
		f, _ := os.Create(gapImgPath)
		w := newNormalizedWriter(f)
		_ = w.writeBytesEntry("1.jpg", 0, 33, []byte("a"))
		_, _ = w.bw.Write([]byte{0, 0, 0, 0})
		w.offset += 4
		_ = w.writeBytesEntry("2.jpg", 0, 33, []byte("b"))
		_ = w.writeBytesEntry(MetadataFilename, 0, 33, []byte("<ComicInfo/>"))
		_ = w.finish()
		_ = f.Close()
		c, _ := OpenCbz(gapImgPath)
		if ok, err := c.IsNormalized(); err != nil || ok {
			t.Fatalf("gap between images IsNormalized = (%v, %v), want (false, nil)", ok, err)
		}
	}
}
