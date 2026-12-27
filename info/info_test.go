package info

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestFullSubsetRoundTripAndSequenceOrder(t *testing.T) {
	orig := &ComicInfo{
		Title:       `Episode 1: "Fire & Ice" <Prologue>`,
		Series:      "勇者赫魯庫",
		Number:      "1.5",
		Count:       Int(12),
		Summary:     "Line one & <tag>\nLine two\nLine three",
		Notes:       "Scanned from personal copy\nSecond note line",
		Year:        Int(2024),
		Month:       Int(2),
		Day:         Int(29), // leap year
		Writer:      "七尾ナナキ",
		Penciller:   "七尾ナナキ, Assistant A",
		Translator:  "譯者甲, 譯者乙",
		Publisher:   "小學館",
		Genre:       "Fantasy, Adventure",
		LanguageIso: "zh-Hant",
	}

	out, err := Marshal(orig, nil)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	xmlStr := string(out)
	if !strings.HasPrefix(xmlStr, "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<ComicInfo>\n") {
		t.Fatalf("unexpected header:\n%s", xmlStr)
	}
	wantTags := []string{
		"<Title>", "<Series>", "<Number>", "<Count>", "<Summary>", "<Notes>",
		"<Year>", "<Month>", "<Day>", "<Writer>", "<Penciller>", "<Translator>",
		"<Publisher>", "<Genre>", "<LanguageISO>",
	}
	lastPos := -1
	for _, tag := range wantTags {
		pos := strings.Index(xmlStr, tag)
		if pos <= lastPos {
			t.Fatalf("tag %s out of sequence (pos=%d, prev=%d)\n%s", tag, pos, lastPos, xmlStr)
		}
		lastPos = pos
	}

	got, warnings, err := Parse(out)
	if err != nil {
		t.Fatalf("Parse round-trip: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings on canonical round-trip: %+v", warnings)
	}
	if !reflect.DeepEqual(got, orig) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, orig)
	}
}

func TestMinimalXmlAndEmptyComicInfo(t *testing.T) {
	minBytes := MinimalXml()
	want := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<ComicInfo/>\n"
	if string(minBytes) != want {
		t.Fatalf("MinimalXml() = %q, want %q", minBytes, want)
	}
	marshaled, err := Marshal(&ComicInfo{})
	if err != nil {
		t.Fatalf("Marshal empty: %v", err)
	}
	if !bytes.Equal(marshaled, minBytes) {
		t.Fatalf("Marshal(&ComicInfo{}) = %q, want %q", marshaled, minBytes)
	}
	got, warnings, err := Parse(minBytes)
	if err != nil {
		t.Fatalf("Parse MinimalXml: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}
	if !reflect.DeepEqual(got, &ComicInfo{}) {
		t.Fatalf("parsed empty = %+v, want zero struct", got)
	}
}

func TestLenientBestEffortParse(t *testing.T) {
	dirty := append([]byte{0xEF, 0xBB, 0xBF}, []byte(strings.ReplaceAll(`<?xml version="1.0"?>
<comicinfo xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:ty="urn:tachiyomi">
  <CommunityRating>4.8</CommunityRating>
  <languageiso>  zh  </languageiso>
  <Pages>
    <Page Image="0" ImageWidth="980" ImageHeight="1393" Type="FrontCover" />
  </Pages>
  <series>Old Name</series>
  <Series>  Real Series  </Series>
  <Series></Series>
  <Title>Line1
Line2</Title>
  <Count>12</Count>
  <Count>-1</Count>
  <PageCount>0</PageCount>
  <Year>abc</Year>
  <Month>2</Month>
  <Day>30</Day>
  <Manga>YesAndRightToLeft</Manga>
  <BlackAndWhite>No</BlackAndWhite>
  <Web>https://example.com/1</Web>
  <GTIN>9780000000000</GTIN>
  <AgeRating>MA15+</AgeRating>
  <LocalizedSeries>Localized Name</LocalizedSeries>
  <ty:PublishingStatusTachiyomi>Completed</ty:PublishingStatusTachiyomi>
  <Summary>  First line
Second line  </Summary>
</comicinfo>
`, "\n", "\r\n"))...)

	ci, warnings, err := Parse(dirty)
	if err != nil {
		t.Fatalf("Parse dirty XML should succeed best-effort, got error: %v", err)
	}

	// Empty duplicate <Series></Series> and sentinel <Count>-1</Count> must NOT clobber valid earlier values!
	if ci.Series != "Real Series" {
		t.Fatalf("Series = %q, want %q", ci.Series, "Real Series")
	}
	if ci.Count == nil || *ci.Count != 12 {
		t.Fatalf("Count = %v, want 12 (preserved despite trailing -1 duplicate)", ci.Count)
	}
	if ci.Title != "Line1 Line2" {
		t.Fatalf("Title = %q, want %q", ci.Title, "Line1 Line2")
	}
	if ci.LanguageIso != "zh" {
		t.Fatalf("LanguageIso = %q, want %q", ci.LanguageIso, "zh")
	}
	if ci.Summary != "First line\nSecond line" {
		t.Fatalf("Summary = %q", ci.Summary)
	}
	if ci.Year != nil || ci.Day != nil {
		t.Fatalf("expected Year/Day to degrade to nil, got %+v", ci)
	}
	if ci.Month == nil || *ci.Month != 2 {
		t.Fatalf("Month = %v, want 2", ci.Month)
	}
	if len(warnings) < 6 {
		t.Fatalf("expected >= 6 warnings, got %d: %+v", len(warnings), warnings)
	}

	wantUnknown := []string{
		"CommunityRating", "Pages", "PageCount", "Manga", "BlackAndWhite",
		"Web", "GTIN", "AgeRating", "LocalizedSeries", "PublishingStatusTachiyomi",
	}
	var gotUnknown []string
	for _, u := range ci.Unknown {
		gotUnknown = append(gotUnknown, u.Local)
	}
	if !reflect.DeepEqual(gotUnknown, wantUnknown) {
		t.Fatalf("Unknown locals = %v, want %v", gotUnknown, wantUnknown)
	}

	cleanOut, err := Marshal(ci)
	if err != nil {
		t.Fatalf("Marshal default: %v", err)
	}
	for _, excluded := range wantUnknown {
		if strings.Contains(string(cleanOut), "<"+excluded) {
			t.Fatalf("default Marshal should drop <%s>, got:\n%s", excluded, cleanOut)
		}
	}

	preservedOut, err := Marshal(ci, WithPreserveUnknown())
	if err != nil {
		t.Fatalf("Marshal WithPreserveUnknown: %v", err)
	}
	ps := string(preservedOut)
	idxWeb := strings.Index(ps, "<Web>")
	idxPageCount := strings.Index(ps, "<PageCount>")
	idxLang := strings.Index(ps, "<LanguageISO>")
	idxPages := strings.Index(ps, "<Pages>")
	idxRating := strings.Index(ps, "<CommunityRating>")
	idxGtin := strings.Index(ps, "<GTIN>")
	idxCustom := strings.Index(ps, "<LocalizedSeries>")
	if !(idxWeb < idxPageCount && idxPageCount < idxLang && idxLang < idxPages && idxPages < idxRating && idxRating < idxGtin && idxGtin < idxCustom) {
		t.Fatalf("WithPreserveUnknown ordering wrong (web=%d pageCount=%d lang=%d pages=%d rating=%d gtin=%d custom=%d):\n%s",
			idxWeb, idxPageCount, idxLang, idxPages, idxRating, idxGtin, idxCustom, ps)
	}
	// Verify namespaced <ty:PublishingStatusTachiyomi> keeps prefix & xmlns:ty cleanly.
	if !strings.Contains(ps, `xmlns:ty="urn:tachiyomi"`) || !strings.Contains(ps, "<ty:PublishingStatusTachiyomi") {
		t.Fatalf("expected preserved ty prefix and xmlns:ty, got:\n%s", ps)
	}
}

func TestParseAdversarialXmlEdgeCases(t *testing.T) {
	// 1. Default XML namespace on <ComicInfo xmlns="..."> must still parse all known fields!
	defaultNsXml := `<ComicInfo xmlns="http://example.com/comicinfo"><Series>Helck</Series><Year>2020</Year></ComicInfo>`
	ci, warnings, err := Parse([]byte(defaultNsXml))
	if err != nil {
		t.Fatalf("Parse default namespace: %v", err)
	}
	if ci.Series != "Helck" || ci.Year == nil || *ci.Year != 2020 || len(ci.Unknown) != 0 {
		t.Fatalf("default ns parsed wrong: ci=%+v", ci)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected warning for ignored root namespace")
	}

	// 2. Nested element & attributes inside scalar field + direct text inside <ComicInfo> -> warnings emitted!
	nestedXml := `<ComicInfo>stray text<Series lang="ja">Helck<bad/>!</Series><LanguageISO>zh TW</LanguageISO></ComicInfo>`
	ci2, w2, err := Parse([]byte(nestedXml))
	if err != nil {
		t.Fatalf("Parse nested scalar: %v", err)
	}
	if ci2.Series != "Helck!" || ci2.LanguageIso != "" {
		t.Fatalf("unexpected nested parse: %+v", ci2)
	}
	if len(w2) < 4 {
		t.Fatalf("expected >=4 warnings (stray text, attr, nested elem, LanguageISO space), got %+v", w2)
	}

	// 3. CDATA, comments, entities inside known elements
	cdataXml := `<ComicInfo><Summary><![CDATA[A & B <tag>]]> <!-- comment -->&#x2605;</Summary></ComicInfo>`
	ci3, w3, err := Parse([]byte(cdataXml))
	if err != nil || len(w3) != 0 {
		t.Fatalf("Parse CDATA: err=%v warnings=%+v", err, w3)
	}
	if ci3.Summary != "A & B <tag> ★" {
		t.Fatalf("Summary = %q, want %q", ci3.Summary, "A & B <tag> ★")
	}

	// 4. UTF-16LE BOM and ISO-8859-1 encodings
	utf16Str := `<?xml version="1.0" encoding="utf-16"?><ComicInfo><Series>UTF16 漫畫</Series></ComicInfo>`
	u16 := utf16.Encode([]rune(utf16Str))
	var utf16Buf bytes.Buffer
	utf16Buf.Write([]byte{0xFF, 0xFE}) // LE BOM
	for _, code := range u16 {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], code)
		utf16Buf.Write(b[:])
	}
	ci4, _, err := Parse(utf16Buf.Bytes())
	if err != nil || ci4.Series != "UTF16 漫畫" {
		t.Fatalf("Parse UTF-16LE: ci=%+v err=%v", ci4, err)
	}

	latin1Xml := append([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><ComicInfo><Title>Caf`), 0xE9)
	latin1Xml = append(latin1Xml, []byte(`</Title></ComicInfo>`)...)
	ci5, _, err := Parse(latin1Xml)
	if err != nil || ci5.Title != "Café" {
		t.Fatalf("Parse ISO-8859-1: ci=%+v err=%v", ci5, err)
	}

	// 5. ParseReader nil check and streaming
	if _, _, err := ParseReader(nil); !errors.Is(err, ErrInvalidXml) {
		t.Fatalf("ParseReader(nil) = %v, want ErrInvalidXml", err)
	}
	ci6, _, err := ParseReader(strings.NewReader("<ComicInfo><Series>Stream</Series></ComicInfo>"))
	if err != nil || ci6.Series != "Stream" {
		t.Fatalf("ParseReader stream: ci=%+v err=%v", ci6, err)
	}

	// 6. Century leap years (1900 not leap, 2000 leap, nil Year allows Feb 29)
	if err := (&ComicInfo{Year: Int(1900), Month: Int(2), Day: Int(29)}).Validate(); !errors.Is(err, ErrValidation) {
		t.Fatalf("1900-02-29 should fail validation, got %v", err)
	}
	if err := (&ComicInfo{Year: Int(2000), Month: Int(2), Day: Int(29)}).Validate(); err != nil {
		t.Fatalf("2000-02-29 should pass validation, got %v", err)
	}
	if err := (&ComicInfo{Month: Int(2), Day: Int(29)}).Validate(); err != nil {
		t.Fatalf("nil-year Feb 29 should pass validation, got %v", err)
	}
}

func TestParseHardErrorsAndSyntaxErrorUnwrap(t *testing.T) {
	cases := []struct {
		name string
		xml  string
	}{
		{"empty", ""},
		{"whitespace_only", "   \n\t  "},
		{"malformed_xml", "<ComicInfo><Series>unclosed"},
		{"wrong_root", "<Book><Series>Wrong</Series></Book>"},
		{"trailing_garbage", "<ComicInfo/>trailing"},
		{"second_root", "<ComicInfo/><ComicInfo/>"},
		{"leading_garbage", "junk<ComicInfo/>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Parse([]byte(tc.xml)); !errors.Is(err, ErrInvalidXml) {
				t.Fatalf("Parse(%s): got %v, want ErrInvalidXml", tc.name, err)
			}
		})
	}

	// Verify underlying *xml.SyntaxError is preserved via errors.As (%w).
	_, _, err := Parse([]byte("<ComicInfo><Series>unclosed"))
	var synErr *xml.SyntaxError
	if !errors.As(err, &synErr) {
		t.Fatalf("expected *xml.SyntaxError via errors.As, got %v", err)
	}
}

func TestStrictValidationErrorsAndRawElementSecurity(t *testing.T) {
	cases := []struct {
		name string
		ci   *ComicInfo
	}{
		{"nil_struct", nil},
		{"negative_count", &ComicInfo{Count: Int(-1)}},
		{"overflow_count", &ComicInfo{Count: Int(math.MaxInt32 + 1)}},
		{"year_zero", &ComicInfo{Year: Int(0)}},
		{"year_too_large", &ComicInfo{Year: Int(10000)}},
		{"month_zero", &ComicInfo{Month: Int(0)}},
		{"month_13", &ComicInfo{Month: Int(13)}},
		{"day_zero", &ComicInfo{Day: Int(0)}},
		{"day_32", &ComicInfo{Day: Int(32)}},
		{"non_leap_feb_29", &ComicInfo{Year: Int(2025), Month: Int(2), Day: Int(29)}},
		{"apr_31", &ComicInfo{Year: Int(2024), Month: Int(4), Day: Int(31)}},
		{"single_line_newline", &ComicInfo{Series: "Line1\nLine2"}},
		{"single_line_tab", &ComicInfo{Series: "A\tB"}},
		{"leading_space", &ComicInfo{Title: " Foo"}},
		{"whitespace_only", &ComicInfo{Title: "   "}},
		{"summary_cr", &ComicInfo{Summary: "Line1\r\nLine2"}},
		{"language_whitespace", &ComicInfo{LanguageIso: "zh TW"}},
		{"illegal_xml_ctrl_char", &ComicInfo{Summary: "bad\x00char"}},
		{"illegal_xml_ctrl_0x0b", &ComicInfo{Title: "bad\x0bchar"}},
		{"invalid_utf8", &ComicInfo{Title: "\xff\xfe"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.ci.Validate()
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("Validate(%s): got %v, want ErrValidation", tc.name, err)
			}
			var valErr *ValidationError
			if !errors.As(err, &valErr) || valErr.Error() == "" {
				t.Fatalf("expected *ValidationError, got %T", err)
			}
			if _, err := Marshal(tc.ci); !errors.Is(err, ErrValidation) {
				t.Fatalf("Marshal(%s): got %v, want ErrValidation", tc.name, err)
			}
		})
	}

	// Count=0 is valid and round-trips cleanly.
	out, err := Marshal(&ComicInfo{Count: Int(0)})
	if err != nil {
		t.Fatalf("Marshal Count=0: %v", err)
	}
	got0, w0, err := Parse(out)
	if err != nil || len(w0) != 0 || got0.Count == nil || *got0.Count != 0 {
		t.Fatalf("Count=0 round-trip failed: got=%+v w=%+v err=%v", got0, w0, err)
	}

	// RawElement validation under WithPreserveUnknown: injection, duplicate attrs, modeled field collision, duplicate official field
	badUnknowns := []struct {
		name    string
		unknown []RawElement
	}{
		{"invalid_tag", []RawElement{{Local: "123bad"}}},
		{"xml_injection_inner", []RawElement{{Local: "Pages", Inner: []byte("</Pages><Title>Injected</Title><Pages>")}}},
		{"unclosed_inner", []RawElement{{Local: "Pages", Inner: []byte("<Page>")}}},
		{"invalid_utf8_inner", []RawElement{{Local: "Pages", Inner: []byte{0xff}}}},
		{"modeled_field_in_unknown", []RawElement{{Local: "Year", Inner: []byte("bad")}}},
		{"dup_official_unknown", []RawElement{{Local: "Manga", Inner: []byte("Yes")}, {Local: "manga", Inner: []byte("No")}}},
		{"dup_attr", []RawElement{{Local: "Custom", Attrs: []xml.Attr{{Name: xml.Name{Local: "a"}, Value: "1"}, {Name: xml.Name{Local: "a"}, Value: "2"}}}}},
		{"illegal_xmlns_xml", []RawElement{{Local: "Custom", Attrs: []xml.Attr{{Name: xml.Name{Space: "xmlns", Local: "xml"}, Value: "urn:bad"}}}}},
	}
	for _, tc := range badUnknowns {
		t.Run("unknown_"+tc.name, func(t *testing.T) {
			_, err := Marshal(&ComicInfo{Unknown: tc.unknown}, WithPreserveUnknown())
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("Marshal unknown(%s): got %v, want ErrValidation", tc.name, err)
			}
		})
	}

	// Verify namespaced attributes (xml:lang + bare lang) emit distinct valid attributes without collision!
	nsAttrOut, err := Marshal(&ComicInfo{
		Unknown: []RawElement{{
			Space: "urn:ext",
			Local: "Note",
			Attrs: []xml.Attr{
				{Name: xml.Name{Local: "lang"}, Value: "en"},
				{Name: xml.Name{Space: xmlNamespace, Local: "lang"}, Value: "ja"},
			},
			Inner: []byte("<Child>ok</Child>"),
		}},
	}, WithPreserveUnknown())
	if err != nil {
		t.Fatalf("Marshal namespaced attr: %v", err)
	}
	s := string(nsAttrOut)
	if !strings.Contains(s, `lang="en"`) || !strings.Contains(s, `xml:lang="ja"`) || !strings.Contains(s, `<ns0:Note xmlns:ns0="urn:ext"`) {
		t.Fatalf("unexpected namespaced RawElement output:\n%s", s)
	}
	// Must re-parse cleanly!
	reParsed, _, err := Parse(nsAttrOut)
	if err != nil || len(reParsed.Unknown) != 1 || reParsed.Unknown[0].Space != "urn:ext" {
		t.Fatalf("re-parse namespaced RawElement failed: %+v err=%v", reParsed, err)
	}
}

func TestListHelpersAndWarningString(t *testing.T) {
	if got := SplitList(""); got != nil {
		t.Fatalf("SplitList empty = %v, want nil", got)
	}
	if got := SplitList(" , , "); got != nil {
		t.Fatalf("SplitList blanks = %v, want nil", got)
	}
	got := SplitList(" Author A , Author B,, Author C ")
	want := []string{"Author A", "Author B", "Author C"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SplitList = %v, want %v", got, want)
	}
	if joined := JoinList([]string{"  Author A ", "", "Author B", "   "}); joined != "Author A, Author B" {
		t.Fatalf("JoinList = %q, want %q", joined, "Author A, Author B")
	}
	if joined := JoinList(nil); joined != "" {
		t.Fatalf("JoinList(nil) = %q, want empty", joined)
	}
	if s := (Warning{Field: "Year", Raw: "abc", Message: "bad"}).String(); !strings.Contains(s, `"abc"`) {
		t.Fatalf("Warning.String with Raw = %q", s)
	}
	if s := (Warning{Field: "Year", Message: "dup"}).String(); s != "Year: dup" {
		t.Fatalf("Warning.String without Raw = %q", s)
	}
}
