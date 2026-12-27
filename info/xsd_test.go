package info

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func validateWithXmllint(t *testing.T, schemaPath string, doc []byte) {
	t.Helper()
	xmllint, err := exec.LookPath("xmllint")
	if err != nil {
		t.Skip("xmllint not installed; skipping XSD validation")
	}
	tmpFile := filepath.Join(t.TempDir(), "ComicInfo.xml")
	if err := os.WriteFile(tmpFile, doc, 0o644); err != nil {
		t.Fatalf("write temp xml: %v", err)
	}
	out, err := exec.Command(xmllint, "--noout", "--schema", schemaPath, tmpFile).CombinedOutput()
	if err != nil {
		t.Fatalf("xmllint against %s failed: %v\noutput:\n%s\ndoc:\n%s", schemaPath, err, out, doc)
	}
}

func TestMarshalValidatesAgainstOfficialXsds(t *testing.T) {
	xsdV20 := filepath.Join("resource", "v2.0", "ComicInfo.xsd")
	xsdV21 := filepath.Join("resource", "v2.1", "ComicInfo.xsd")

	// 1. MinimalXml validates against BOTH v2.0 and v2.1 Draft XSDs.
	validateWithXmllint(t, xsdV20, MinimalXml())
	validateWithXmllint(t, xsdV21, MinimalXml())

	// 2. Full modeled strict subset validates against v2.1 Draft XSD.
	full := &ComicInfo{
		Title:       "Vol 1",
		Series:      "Sample Series",
		Number:      "1",
		Count:       Int(10),
		Summary:     "Line 1\nLine 2",
		Notes:       "Clean note",
		Year:        Int(2026),
		Month:       Int(12),
		Day:         Int(26),
		Writer:      "Author A",
		Penciller:   "Artist B",
		Translator:  "Translator C",
		Publisher:   "Publisher D",
		Genre:       "Action, Sci-Fi",
		LanguageIso: "zh-Hant",
	}
	fullXml, err := Marshal(full)
	if err != nil {
		t.Fatalf("Marshal full: %v", err)
	}
	validateWithXmllint(t, xsdV21, fullXml)

	// 3. When the sole v2.1-only field (Translator) is unset, validates against BOTH v2.0 and v2.1!
	v20Subset := *full
	v20Subset.Translator = ""
	v20Xml, err := Marshal(&v20Subset)
	if err != nil {
		t.Fatalf("Marshal v2.0 subset: %v", err)
	}
	validateWithXmllint(t, xsdV20, v20Xml)
	validateWithXmllint(t, xsdV21, v20Xml)

	// 4. Out-of-order input with Pages (including root-declared xsi:nil="true"!),
	//    CommunityRating, Tags, Web, GTIN, Manga, BlackAndWhite:
	//    - Default Marshal drops out-of-subset fields and validates against v2.0 & v2.1.
	//    - WithPreserveUnknown re-slots official elements into exact v2.1 <xs:sequence>
	//      and propagates xmlns:xsi so preserved output STILL validates cleanly against v2.1 XSD!
	outOfOrder := []byte(`<?xml version="1.0" encoding="utf-8"?>
<ComicInfo xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <CommunityRating>4.8</CommunityRating>
  <GTIN>9780000000000</GTIN>
  <Pages>
    <Page Image="0" Type="FrontCover" ImageWidth="980" ImageHeight="1393"/>
    <Page Image="1" xsi:nil="true"/>
  </Pages>
  <Series>Reordered</Series>
  <Tags>mecha, space</Tags>
  <Manga>YesAndRightToLeft</Manga>
  <BlackAndWhite>No</BlackAndWhite>
  <Web>https://example.com</Web>
  <PageCount>192</PageCount>
  <LanguageISO>zh</LanguageISO>
</ComicInfo>`)

	parsed, _, err := Parse(outOfOrder)
	if err != nil {
		t.Fatalf("Parse outOfOrder: %v", err)
	}
	strictClean, err := Marshal(parsed)
	if err != nil {
		t.Fatalf("Marshal clean: %v", err)
	}
	validateWithXmllint(t, xsdV20, strictClean)
	validateWithXmllint(t, xsdV21, strictClean)

	strictPreserved, err := Marshal(parsed, WithPreserveUnknown())
	if err != nil {
		t.Fatalf("Marshal preserved: %v", err)
	}
	validateWithXmllint(t, xsdV21, strictPreserved)
}
