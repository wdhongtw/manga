package info

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	xmlHeader      = "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n"
	xmlNamespace   = "http://www.w3.org/XML/1998/namespace"
	xsiNamespace   = "http://www.w3.org/2001/XMLSchema-instance"
	xmlnsNamespace = "xmlns"
)

type marshalConfig struct {
	preserveUnknown bool
}

// MarshalOption configures Marshal output behavior.
type MarshalOption func(*marshalConfig)

// WithPreserveUnknown emits elements retained in ComicInfo.Unknown.
// Recognized official ComicInfo v2.1 elements (such as Pages, Manga,
// BlackAndWhite, Web, or CommunityRating) are placed in their canonical v2.1
// xs:sequence position; non-standard or namespaced elements are appended at the
// end.
func WithPreserveUnknown() MarshalOption {
	return func(c *marshalConfig) {
		c.preserveUnknown = true
	}
}

// MinimalXml returns the minimal XSD-valid ComicInfo.xml document bytes,
// suitable for injecting as fallback metadata in github.com/wdhongtw/manga/box.
func MinimalXml() []byte {
	return []byte(xmlHeader + "<ComicInfo/>\n")
}

// Validate strictly checks all populated fields of c before serialization.
func (c *ComicInfo) Validate() error {
	if c == nil {
		return validationErr("", "ComicInfo must not be nil")
	}

	singleLineFields := []struct {
		name string
		val  string
	}{
		{"Title", c.Title},
		{"Series", c.Series},
		{"Number", c.Number},
		{"Writer", c.Writer},
		{"Penciller", c.Penciller},
		{"Translator", c.Translator},
		{"Publisher", c.Publisher},
		{"Genre", c.Genre},
		{"LanguageISO", c.LanguageIso},
	}
	for _, f := range singleLineFields {
		if err := validateXmlString(f.name, f.val, false, true); err != nil {
			return err
		}
	}
	if err := validateXmlString("Summary", c.Summary, true, true); err != nil {
		return err
	}
	if err := validateXmlString("Notes", c.Notes, true, true); err != nil {
		return err
	}
	if c.LanguageIso != "" && containsWhitespace(c.LanguageIso) {
		return validationErr("LanguageISO", "must not contain whitespace")
	}

	if c.Count != nil && (*c.Count < 0 || *c.Count > math.MaxInt32) {
		return validationErr("Count", fmt.Sprintf("must be in range 0..%d (got %d)", math.MaxInt32, *c.Count))
	}
	if c.Year != nil && (*c.Year < 1 || *c.Year > 9999) {
		return validationErr("Year", fmt.Sprintf("must be in range 1..9999 (got %d)", *c.Year))
	}
	if c.Month != nil && (*c.Month < 1 || *c.Month > 12) {
		return validationErr("Month", fmt.Sprintf("must be in range 1..12 (got %d)", *c.Month))
	}
	if c.Day != nil {
		if *c.Day < 1 || *c.Day > 31 {
			return validationErr("Day", fmt.Sprintf("must be in range 1..31 (got %d)", *c.Day))
		}
		if c.Month != nil {
			maxDay := daysInMonth(c.Year, *c.Month)
			if *c.Day > maxDay {
				return validationErr("Day", fmt.Sprintf("day %d is invalid for month %d (max %d)", *c.Day, *c.Month, maxDay))
			}
		}
	}
	return nil
}

// Marshal strictly validates c and serializes it to canonical ComicInfo v2.1
// XML in exact xs:sequence order, omitting all unset fields.
func Marshal(c *ComicInfo, opts ...MarshalOption) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var cfg marshalConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	type emittedItem struct {
		rank int
		line []byte
	}
	var items []emittedItem

	addText := func(tag, val string) {
		if val == "" {
			return
		}
		var b bytes.Buffer
		b.WriteString("  <")
		b.WriteString(tag)
		b.WriteByte('>')
		writeXmlText(&b, val)
		b.WriteString("</")
		b.WriteString(tag)
		b.WriteString(">\n")
		items = append(items, emittedItem{rank: v21Rank[tag], line: b.Bytes()})
	}
	addInt := func(tag string, val *int) {
		if val == nil {
			return
		}
		addText(tag, strconv.Itoa(*val))
	}

	addText("Title", c.Title)
	addText("Series", c.Series)
	addText("Number", c.Number)
	addInt("Count", c.Count)
	addText("Summary", c.Summary)
	addText("Notes", c.Notes)
	addInt("Year", c.Year)
	addInt("Month", c.Month)
	addInt("Day", c.Day)
	addText("Writer", c.Writer)
	addText("Penciller", c.Penciller)
	addText("Translator", c.Translator)
	addText("Publisher", c.Publisher)
	addText("Genre", c.Genre)
	addText("LanguageISO", c.LanguageIso)

	var trailingUnknown []RawElement
	if cfg.preserveUnknown {
		seenOfficialUnknown := make(map[string]bool)
		for _, u := range c.Unknown {
			if err := validateRawElement(u); err != nil {
				return nil, err
			}
			if u.Space == "" {
				if canonKnown, ok := canonicalKnownField(u.Local); ok {
					return nil, validationErr("Unknown", fmt.Sprintf("modeled field <%s> must not be placed in Unknown", canonKnown))
				}
				lower := strings.ToLower(u.Local)
				if rank, ok := v21RankLower[lower]; ok {
					if seenOfficialUnknown[lower] {
						return nil, validationErr("Unknown", fmt.Sprintf("duplicate official ComicInfo element <%s>", u.Local))
					}
					seenOfficialUnknown[lower] = true
					var b bytes.Buffer
					writeRawElement(&b, u)
					items = append(items, emittedItem{rank: rank, line: b.Bytes()})
					continue
				}
			}
			trailingUnknown = append(trailingUnknown, u)
		}
	}

	if len(items) == 0 && len(trailingUnknown) == 0 {
		return MinimalXml(), nil
	}

	// Stable insertion sort by v2.1 xs:sequence rank (at most ~45 items).
	for i := 1; i < len(items); i++ {
		cur := items[i]
		j := i - 1
		for j >= 0 && items[j].rank > cur.rank {
			items[j+1] = items[j]
			j--
		}
		items[j+1] = cur
	}

	var out bytes.Buffer
	out.WriteString(xmlHeader)
	out.WriteString("<ComicInfo>\n")
	for _, it := range items {
		out.Write(it.line)
	}
	for _, u := range trailingUnknown {
		writeRawElement(&out, u)
	}
	out.WriteString("</ComicInfo>\n")
	return out.Bytes(), nil
}

// Complete official ComicInfo v2.1 Draft <xs:sequence> element order (0..43).
var v21Rank = map[string]int{
	"Title":               0,
	"Series":              1,
	"Number":              2,
	"Count":               3,
	"Volume":              4,
	"AlternateSeries":     5,
	"AlternateNumber":     6,
	"AlternateCount":      7,
	"Summary":             8,
	"Notes":               9,
	"Year":                10,
	"Month":               11,
	"Day":                 12,
	"Writer":              13,
	"Penciller":           14,
	"Inker":               15,
	"Colorist":            16,
	"Letterer":            17,
	"CoverArtist":         18,
	"Editor":              19,
	"Translator":          20,
	"Publisher":           21,
	"Imprint":             22,
	"Genre":               23,
	"Tags":                24,
	"Web":                 25,
	"PageCount":           26,
	"LanguageISO":         27,
	"Format":              28,
	"BlackAndWhite":       29,
	"Manga":               30,
	"Characters":          31,
	"Teams":               32,
	"Locations":           33,
	"ScanInformation":     34,
	"StoryArc":            35,
	"StoryArcNumber":      36,
	"SeriesGroup":         37,
	"AgeRating":           38,
	"Pages":               39,
	"CommunityRating":     40,
	"MainCharacterOrTeam": 41,
	"Review":              42,
	"GTIN":                43,
}

var v21RankLower = func() map[string]int {
	m := make(map[string]int, len(v21Rank))
	for k, v := range v21Rank {
		m[strings.ToLower(k)] = v
	}
	return m
}()

func validateRawElement(u RawElement) error {
	if !isValidXmlNCName(u.Local) {
		return validationErr("Unknown", fmt.Sprintf("invalid XML element name %q", u.Local))
	}
	if u.Space != "" {
		if err := validateXmlString("Unknown@xmlns", u.Space, false, false); err != nil {
			return err
		}
	}

	type attrKey struct{ space, local string }
	seenAttrs := make(map[attrKey]bool, len(u.Attrs))
	for _, a := range u.Attrs {
		if !isValidXmlNCName(a.Name.Local) {
			return validationErr("Unknown", fmt.Sprintf("invalid XML attribute name %q on <%s>", a.Name.Local, u.Local))
		}
		if a.Name.Space == xmlnsNamespace {
			if a.Name.Local == "xml" || a.Name.Local == "xmlns" {
				return validationErr("Unknown", fmt.Sprintf("illegal xmlns prefix binding %q on <%s>", a.Name.Local, u.Local))
			}
		} else if a.Name.Space != "" {
			if err := validateXmlString(u.Local+"@ns", a.Name.Space, false, false); err != nil {
				return err
			}
		}
		key := attrKey{space: a.Name.Space, local: a.Name.Local}
		if seenAttrs[key] {
			return validationErr("Unknown", fmt.Sprintf("duplicate attribute %q on <%s>", a.Name.Local, u.Local))
		}
		seenAttrs[key] = true
		if err := validateXmlString(u.Local+"@"+a.Name.Local, a.Value, true, false); err != nil {
			return err
		}
	}

	// Validate RawElement.Inner by parsing it inside a wrapper carrying any
	// xmlns declarations from u.Attrs to prevent malformed XML or injection.
	if len(u.Inner) > 0 {
		if !utf8.Valid(u.Inner) {
			return validationErr("Unknown", fmt.Sprintf("inner XML of <%s> contains invalid UTF-8", u.Local))
		}
		var wrapped bytes.Buffer
		wrapped.WriteString("<_")
		for _, a := range u.Attrs {
			if a.Name.Space == xmlnsNamespace {
				wrapped.WriteString(" xmlns:")
				wrapped.WriteString(a.Name.Local)
				wrapped.WriteString(`="`)
				_ = xml.EscapeText(&wrapped, []byte(a.Value))
				wrapped.WriteByte('"')
			} else if a.Name.Space == "" && a.Name.Local == "xmlns" {
				wrapped.WriteString(` xmlns="`)
				_ = xml.EscapeText(&wrapped, []byte(a.Value))
				wrapped.WriteByte('"')
			}
		}
		wrapped.WriteByte('>')
		wrapped.Write(u.Inner)
		wrapped.WriteString("</_>")

		dec := xml.NewDecoder(bytes.NewReader(wrapped.Bytes()))
		depth := 0
		closedRoot := false
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return validationErr("Unknown", fmt.Sprintf("malformed inner XML in <%s>: %v", u.Local, err))
			}
			if closedRoot {
				return validationErr("Unknown", fmt.Sprintf("unbalanced inner XML in <%s>", u.Local))
			}
			switch tok.(type) {
			case xml.StartElement:
				depth++
			case xml.EndElement:
				depth--
				if depth == 0 {
					closedRoot = true
				}
			}
		}
		if !closedRoot || depth != 0 {
			return validationErr("Unknown", fmt.Sprintf("unbalanced inner XML in <%s>", u.Local))
		}
	}
	return nil
}

func writeRawElement(b *bytes.Buffer, u RawElement) {
	// Collect existing xmlns:<prefix> bindings so we preserve prefixes and never
	// inject a default xmlns that hijacks unprefixed child elements.
	usedPrefixes := map[string]bool{"xml": true, "xmlns": true}
	uriToPrefix := map[string]string{
		xmlNamespace: "xml",
	}
	var extraXmlns []xml.Attr

	for _, a := range u.Attrs {
		if a.Name.Space == xmlnsNamespace {
			usedPrefixes[a.Name.Local] = true
			if _, exists := uriToPrefix[a.Value]; !exists {
				uriToPrefix[a.Value] = a.Name.Local
			}
		}
	}

	nextPrefixIdx := 0
	resolvePrefix := func(uri string) string {
		if p, ok := uriToPrefix[uri]; ok {
			return p
		}
		if uri == xsiNamespace && !usedPrefixes["xsi"] {
			usedPrefixes["xsi"] = true
			uriToPrefix[uri] = "xsi"
			extraXmlns = append(extraXmlns, xml.Attr{Name: xml.Name{Space: xmlnsNamespace, Local: "xsi"}, Value: uri})
			return "xsi"
		}
		for {
			cand := fmt.Sprintf("ns%d", nextPrefixIdx)
			nextPrefixIdx++
			if !usedPrefixes[cand] {
				usedPrefixes[cand] = true
				uriToPrefix[uri] = cand
				extraXmlns = append(extraXmlns, xml.Attr{Name: xml.Name{Space: xmlnsNamespace, Local: cand}, Value: uri})
				return cand
			}
		}
	}

	elemName := u.Local
	if u.Space != "" {
		prefix := resolvePrefix(u.Space)
		elemName = prefix + ":" + u.Local
	}

	// Pre-resolve attribute prefixes so any synthesized xmlns:<prefix> attrs are ready.
	type renderedAttr struct {
		name  string
		value string
	}
	var rendered []renderedAttr
	var xmlnsDecls []renderedAttr

	for _, a := range u.Attrs {
		if a.Name.Space == xmlnsNamespace {
			xmlnsDecls = append(xmlnsDecls, renderedAttr{name: "xmlns:" + a.Name.Local, value: a.Value})
			continue
		}
		if a.Name.Space == "" {
			rendered = append(rendered, renderedAttr{name: a.Name.Local, value: a.Value})
			continue
		}
		prefix := resolvePrefix(a.Name.Space)
		rendered = append(rendered, renderedAttr{name: prefix + ":" + a.Name.Local, value: a.Value})
	}
	for _, a := range extraXmlns {
		xmlnsDecls = append(xmlnsDecls, renderedAttr{name: "xmlns:" + a.Name.Local, value: a.Value})
	}
	sort.Slice(xmlnsDecls, func(i, j int) bool { return xmlnsDecls[i].name < xmlnsDecls[j].name })

	b.WriteString("  <")
	b.WriteString(elemName)
	for _, a := range xmlnsDecls {
		b.WriteByte(' ')
		b.WriteString(a.name)
		b.WriteString(`="`)
		_ = xml.EscapeText(b, []byte(a.value))
		b.WriteByte('"')
	}
	for _, a := range rendered {
		b.WriteByte(' ')
		b.WriteString(a.name)
		b.WriteString(`="`)
		_ = xml.EscapeText(b, []byte(a.value))
		b.WriteByte('"')
	}
	if len(u.Inner) == 0 {
		b.WriteString("/>\n")
		return
	}
	b.WriteByte('>')
	b.Write(u.Inner)
	b.WriteString("</")
	b.WriteString(elemName)
	b.WriteString(">\n")
}

func writeXmlText(b *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteByte(s[i])
		}
	}
}

func validateXmlString(field, s string, allowNewline, strictCanonical bool) error {
	if s == "" {
		return nil
	}
	if !utf8.ValidString(s) {
		return validationErr(field, "contains invalid UTF-8")
	}
	if strictCanonical && strings.TrimSpace(s) != s {
		return validationErr(field, "must not have leading or trailing whitespace")
	}
	for _, r := range s {
		if !isValidXmlChar(r) {
			return validationErr(field, fmt.Sprintf("contains illegal XML 1.0 character U+%04X", r))
		}
		if r == '\r' && strictCanonical {
			return validationErr(field, "must use LF (\\n) rather than CR (\\r)")
		}
		if !allowNewline && (r == '\n' || r == '\r' || r == '\t') {
			return validationErr(field, "must not contain line breaks or tabs")
		}
	}
	return nil
}

func isValidXmlChar(r rune) bool {
	return r == 0x09 ||
		r == 0x0A ||
		r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

// isValidXmlNCName validates a BMP XML 1.0 NCName (aligned with Go's
// encoding/xml name tables, excluding ':').
func isValidXmlNCName(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	for i, r := range s {
		if r > 0xFFFF || r == ':' {
			return false
		}
		if i == 0 {
			if !(r == '_' || unicode.IsLetter(r)) {
				return false
			}
		} else {
			if !(r == '_' || r == '-' || r == '.' || r == 0x00B7 ||
				unicode.IsLetter(r) || unicode.IsDigit(r) ||
				unicode.In(r, unicode.Mn, unicode.Mc)) {
				return false
			}
		}
	}
	return true
}

func containsWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func daysInMonth(year *int, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if year == nil {
			return 29
		}
		y := *year
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	default:
		return 0
	}
}
