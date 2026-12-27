package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	rawDir := filepath.Join(tmp, "raw")
	if err := os.MkdirAll(filepath.Join(rawDir, "ch1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "ch1", "01.jpg"), []byte("img1-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "ch1", "02.jpg"), []byte("img2-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	metaFile := filepath.Join(tmp, "init.xml")
	initMeta := []byte("<ComicInfo><Series>CLI Test</Series></ComicInfo>")
	if err := os.WriteFile(metaFile, initMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. cbz pack (RawFolder -> NormalizedCbz)
	cbzPath := filepath.Join(tmp, "out.cbz")
	var out, errBuf bytes.Buffer
	if code := run([]string{"pack", "-meta", metaFile, rawDir, cbzPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("pack failed (%d): %s", code, errBuf.String())
	}

	// 2. cbz check -> exit 0
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"check", cbzPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("check normalized failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "normalized") {
		t.Fatalf("check stdout = %q", out.String())
	}

	// 3. cbz meta read on NormalizedCbz
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"meta", "read", cbzPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("meta read failed (%d): %s", code, errBuf.String())
	}
	if !bytes.Equal(out.Bytes(), initMeta) {
		t.Fatalf("meta read = %q, want %q", out.Bytes(), initMeta)
	}

	// 4. cbz meta write via stdin on NormalizedCbz
	updatedMeta := []byte("<ComicInfo><Series>CLI Updated</Series></ComicInfo>")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"meta", "write", cbzPath}, bytes.NewReader(updatedMeta), &out, &errBuf); code != 0 {
		t.Fatalf("meta write failed (%d): %s", code, errBuf.String())
	}

	// Verify meta read reflects update
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"meta", "read", cbzPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("meta read after write failed (%d): %s", code, errBuf.String())
	}
	if !bytes.Equal(out.Bytes(), updatedMeta) {
		t.Fatalf("meta read after write = %q, want %q", out.Bytes(), updatedMeta)
	}

	// 5. cbz extract (NormalizedCbz -> RawFolder) + meta read on folder + ErrDirExists without -overwrite
	extractDir := filepath.Join(tmp, "extracted")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"extract", cbzPath, extractDir}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("extract failed (%d): %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"meta", "read", extractDir}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("meta read folder failed (%d): %s", code, errBuf.String())
	}
	if !bytes.Equal(out.Bytes(), updatedMeta) {
		t.Fatalf("folder meta read = %q, want %q", out.Bytes(), updatedMeta)
	}
	// Extracting again without -overwrite fails
	if code := run([]string{"extract", cbzPath, extractDir}, nil, &out, &errBuf); code == 0 {
		t.Fatalf("expected extract into existing dir to fail")
	}
	// Extracting with -overwrite succeeds
	if code := run([]string{"extract", "-overwrite", cbzPath, extractDir}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("extract -overwrite failed (%d): %s", code, errBuf.String())
	}

	// 6. Ordinary CBZ -> check returns 1 -> normalize in place -> check returns 0
	ordPath := filepath.Join(tmp, "ordinary.cbz")
	f, err := os.Create(ordPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("1.jpg")
	_, _ = w.Write([]byte("deflated-image"))
	_ = zw.Close()
	_ = f.Close()

	if code := run([]string{"check", ordPath}, nil, &out, &errBuf); code != 1 {
		t.Fatalf("check ordinary = %d, want 1", code)
	}
	if code := run([]string{"normalize", "-meta", "-", ordPath}, bytes.NewReader(initMeta), &out, &errBuf); code != 0 {
		t.Fatalf("normalize failed (%d): %s", code, errBuf.String())
	}
	if code := run([]string{"check", ordPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("check after normalize = %d, want 0 (%s)", code, errBuf.String())
	}

	// 7. CLI help returns 0, and empty path arg on meta write returns 2 without wiping metadata
	if code := run([]string{"check", "-h"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("check -h = %d, want 0", code)
	}
	if code := run([]string{"meta", "write", ordPath, ""}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("meta write empty path = %d, want 2", code)
	}
	out.Reset()
	if code := run([]string{"meta", "read", ordPath}, nil, &out, &errBuf); code != 0 || !bytes.Equal(out.Bytes(), initMeta) {
		t.Fatalf("metadata was wiped or unreadable after empty path error: code=%d got=%q", code, out.Bytes())
	}
	// meta write from explicit file
	fileMeta := filepath.Join(tmp, "next.xml")
	_ = os.WriteFile(fileMeta, []byte("<ComicInfo><Number>7</Number></ComicInfo>"), 0o644)
	if code := run([]string{"meta", "write", ordPath, fileMeta}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("meta write from file = %d, want 0 (%s)", code, errBuf.String())
	}
}
