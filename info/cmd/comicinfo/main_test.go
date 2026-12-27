package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComicInfoCli(t *testing.T) {
	dirty := []byte(`<?xml version="1.0"?>
<ComicInfo xmlns:ty="urn:ty">
  <CommunityRating>4.8</CommunityRating>
  <LanguageISO>zh</LanguageISO>
  <Series>測試漫畫</Series>
  <Year>bad</Year>
  <Pages><Page Image="0" Type="FrontCover"/></Pages>
  <ty:Status>Ongoing</ty:Status>
</ComicInfo>`)

	// 1. fmt via stdin (drops unknown by default, writes warnings to stderr)
	var out, errBuf bytes.Buffer
	if code := run([]string{"fmt"}, bytes.NewReader(dirty), &out, &errBuf); code != 0 {
		t.Fatalf("fmt failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "<Series>測試漫畫</Series>") || !strings.Contains(out.String(), "<LanguageISO>zh</LanguageISO>") {
		t.Fatalf("fmt output missing expected fields:\n%s", out.String())
	}
	if strings.Contains(out.String(), "<Pages>") || strings.Contains(out.String(), "<CommunityRating>") {
		t.Fatalf("fmt default should drop unknown elements:\n%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "warning: Year") {
		t.Fatalf("expected Year warning on stderr, got: %q", errBuf.String())
	}

	// 2. fmt -preserve-unknown keeps Pages before CommunityRating (explicit '-' stdin arg)
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"fmt", "-preserve-unknown", "-"}, bytes.NewReader(dirty), &out, &errBuf); code != 0 {
		t.Fatalf("fmt -preserve-unknown failed (%d): %s", code, errBuf.String())
	}
	pIdx := strings.Index(out.String(), "<Pages>")
	rIdx := strings.Index(out.String(), "<CommunityRating>")
	if pIdx < 0 || rIdx < 0 || pIdx >= rIdx {
		t.Fatalf("expected <Pages> before <CommunityRating>, got:\n%s", out.String())
	}

	// 3. validate passes leniently, fails under -strict-warnings
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"validate"}, bytes.NewReader(dirty), &out, &errBuf); code != 0 {
		t.Fatalf("validate lenient = %d, want 0 (%s)", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"validate", "-strict-warnings"}, bytes.NewReader(dirty), &out, &errBuf); code != 1 {
		t.Fatalf("validate -strict-warnings = %d, want 1", code)
	}

	// 4. inspect emits JSON with fields, unknown list (including {urn:ty}Status), and warnings
	tmpFile := filepath.Join(t.TempDir(), "ComicInfo.xml")
	if err := os.WriteFile(tmpFile, dirty, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"inspect", tmpFile}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("inspect failed (%d): %s", code, errBuf.String())
	}
	var parsed inspectOutput
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("inspect JSON decode: %v\n%s", err, out.String())
	}
	if parsed.Info.Series != "測試漫畫" || len(parsed.Unknown) != 3 || len(parsed.Warnings) < 2 {
		t.Fatalf("unexpected inspect output: %+v", parsed)
	}
	if parsed.Unknown[2] != "{urn:ty}Status" {
		t.Fatalf("expected {urn:ty}Status, got %v", parsed.Unknown)
	}

	// 5. Usage/help/error exit codes
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"fmt", "-h"}, nil, &out, &errBuf); code != 0 || errBuf.Len() != 0 || out.Len() == 0 {
		t.Fatalf("fmt -h: code=%d stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	if code := run([]string{"help"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("help = %d, want 0", code)
	}
	if code := run(nil, nil, &out, &errBuf); code != 2 {
		t.Fatalf("no args = %d, want 2", code)
	}
	if code := run([]string{"bogus"}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("unknown cmd = %d, want 2", code)
	}
	if code := run([]string{"fmt", "-badflag"}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("bad flag = %d, want 2", code)
	}
	if code := run([]string{"fmt", "a", "b"}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("extra args = %d, want 2", code)
	}
	if code := run([]string{"fmt", ""}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("empty path = %d, want 2", code)
	}
	if code := run([]string{"fmt", filepath.Join(t.TempDir(), "missing.xml")}, nil, &out, &errBuf); code != 1 {
		t.Fatalf("missing file = %d, want 1", code)
	}
	if code := run([]string{"fmt"}, nil, &out, &errBuf); code != 1 {
		t.Fatalf("nil stdin = %d, want 1", code)
	}
	if code := run([]string{"validate"}, bytes.NewReader([]byte("<Broken>")), &out, &errBuf); code != 1 {
		t.Fatalf("validate broken XML = %d, want 1", code)
	}
	if code := run([]string{"inspect"}, bytes.NewReader([]byte("<Broken>")), &out, &errBuf); code != 1 {
		t.Fatalf("inspect broken XML = %d, want 1", code)
	}
}
