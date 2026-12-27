package info

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const rootElementName = "ComicInfo"

var utf8Bom = []byte{0xEF, 0xBB, 0xBF}

// Parse parses ComicInfo XML bytes using best-effort lenient rules.
//
// It returns ErrInvalidXml only when the XML syntax itself is malformed or the
// root element is not ComicInfo. Invalid individual field values are downgraded
// to unset with a corresponding Warning; out-of-subset elements are preserved
// in ComicInfo.Unknown.
func Parse(data []byte) (*ComicInfo, []Warning, error) {
	return ParseReader(bytes.NewReader(data))
}

// ParseReader parses ComicInfo XML from r using best-effort lenient rules.
func ParseReader(r io.Reader) (*ComicInfo, []Warning, error) {
	if r == nil {
		return nil, nil, fmt.Errorf("%w: nil reader", ErrInvalidXml)
	}
	br := bufio.NewReader(r)

	// Detect and normalize UTF-8 / UTF-16 BOMs before creating xml.Decoder.
	var reader io.Reader = br
	if head, err := br.Peek(3); err == nil && bytes.Equal(head, utf8Bom) {
		_, _ = br.Discard(3)
	} else if head2, err := br.Peek(2); err == nil {
		if head2[0] == 0xFF && head2[1] == 0xFE {
			_, _ = br.Discard(2)
			reader = newUtf16Reader(br, binary.LittleEndian)
		} else if head2[0] == 0xFE && head2[1] == 0xFF {
			_, _ = br.Discard(2)
			reader = newUtf16Reader(br, binary.BigEndian)
		}
	}

	dec := xml.NewDecoder(reader)
	dec.CharsetReader = charsetReader
	return parseDecoder(dec)
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "latin1", "latin-1", "windows-1252":
		return &latin1Reader{r: input}, nil
	case "utf-16", "utf-16le":
		// If BOM was already stripped in ParseReader, input is already UTF-8.
		return input, nil
	case "utf-16be":
		return input, nil
	default:
		return nil, fmt.Errorf("unsupported XML charset %q", charset)
	}
}

type latin1Reader struct {
	r   io.Reader
	buf []byte
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	if len(l.buf) == 0 {
		raw := make([]byte, max(len(p)/2, 64))
		n, err := l.r.Read(raw)
		if n > 0 {
			var out bytes.Buffer
			out.Grow(n * 2)
			for _, b := range raw[:n] {
				out.WriteRune(rune(b))
			}
			l.buf = out.Bytes()
		}
		if len(l.buf) == 0 {
			return 0, err
		}
	}
	n := copy(p, l.buf)
	l.buf = l.buf[n:]
	return n, nil
}

type utf16Reader struct {
	r     io.Reader
	order binary.ByteOrder
	rem   []byte
	out   []byte
	eof   bool
}

func newUtf16Reader(r io.Reader, order binary.ByteOrder) io.Reader {
	return &utf16Reader{r: r, order: order}
}

func (u *utf16Reader) Read(p []byte) (int, error) {
	for len(u.out) == 0 {
		if u.eof {
			if len(u.rem) != 0 {
				return 0, fmt.Errorf("odd trailing byte in UTF-16 stream")
			}
			return 0, io.EOF
		}
		tmp := make([]byte, max(len(p), 512))
		n, err := u.r.Read(tmp)
		if err == io.EOF {
			u.eof = true
		} else if err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		chunk := append(u.rem, tmp[:n]...)
		u.rem = nil
		if len(chunk)%2 != 0 {
			u.rem = append([]byte(nil), chunk[len(chunk)-1])
			chunk = chunk[:len(chunk)-1]
		}
		// Keep a trailing high surrogate until the next read provides its low surrogate.
		if !u.eof && len(chunk) >= 2 {
			last := u.order.Uint16(chunk[len(chunk)-2:])
			if utf16.IsSurrogate(rune(last)) && last >= 0xD800 && last <= 0xDBFF {
				u.rem = append([]byte(nil), chunk[len(chunk)-2:]...)
				chunk = chunk[:len(chunk)-2]
			}
		}
		if len(chunk) == 0 {
			continue
		}
		u16 := make([]uint16, len(chunk)/2)
		for i := range u16 {
			u16[i] = u.order.Uint16(chunk[2*i : 2*i+2])
		}
		var buf bytes.Buffer
		buf.Grow(len(u16))
		for _, rn := range utf16.Decode(u16) {
			buf.WriteRune(rn)
		}
		u.out = buf.Bytes()
	}
	n := copy(p, u.out)
	u.out = u.out[n:]
	return n, nil
}

type rawInnerXml struct {
	Inner []byte `xml:",innerxml"`
}

func parseDecoder(dec *xml.Decoder) (*ComicInfo, []Warning, error) {
	var warnings []Warning

	// Advance to the root StartElement.
	var root xml.StartElement
	foundRoot := false
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, nil, fmt.Errorf("%w: empty input", ErrInvalidXml)
			}
			return nil, nil, fmt.Errorf("%w: %w", ErrInvalidXml, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			root = t
			foundRoot = true
		case xml.ProcInst, xml.Comment, xml.Directive:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, nil, fmt.Errorf("%w: unexpected text outside root element", ErrInvalidXml)
			}
		}
		if foundRoot {
			break
		}
	}

	if !strings.EqualFold(root.Name.Local, rootElementName) {
		return nil, nil, fmt.Errorf("%w: root element is <%s>, want <ComicInfo>", ErrInvalidXml, root.Name.Local)
	}
	if root.Name.Local != rootElementName {
		warnings = append(warnings, Warning{
			Field:   rootElementName,
			Raw:     root.Name.Local,
			Message: "non-canonical root element casing normalized to ComicInfo",
		})
	}
	if root.Name.Space != "" {
		warnings = append(warnings, Warning{
			Field:   rootElementName,
			Raw:     root.Name.Space,
			Message: "unexpected root XML namespace ignored",
		})
	}

	// Capture xmlns:<prefix> declarations on <ComicInfo> so preserved Unknown
	// elements that reference root-declared prefixes (e.g. xsi:nil, ty:*) stay
	// namespace-valid when serialized back out.
	rootNs := make(map[string]string)
	for _, a := range root.Attr {
		if a.Name.Space == "xmlns" && a.Name.Local != "" {
			rootNs[a.Name.Local] = a.Value
		}
	}

	ci := &ComicInfo{}
	seenKnown := make(map[string]bool, 15)
	lastV21Rank := -1
	orderWarned := false

	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrInvalidXml, err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			goto done
		case xml.StartElement:
			// Treat elements inheriting the ignored root default namespace the
			// same as unnamespaced elements; route genuinely foreign namespaces
			// to Unknown.
			isForeignNs := t.Name.Space != "" && t.Name.Space != root.Name.Space
			if isForeignNs {
				raw, err := decodeRawElement(dec, t, rootNs)
				if err != nil {
					return nil, nil, fmt.Errorf("%w: %w", ErrInvalidXml, err)
				}
				ci.Unknown = append(ci.Unknown, raw)
				continue
			}

			// Track v2.1 xs:sequence ordering across all official elements.
			if r, ok := v21RankLower[strings.ToLower(t.Name.Local)]; ok {
				if r < lastV21Rank && !orderWarned {
					orderWarned = true
					warnings = append(warnings, Warning{
						Field:   t.Name.Local,
						Message: "elements are not in canonical ComicInfo v2.1 xs:sequence order",
					})
				}
				if r > lastV21Rank {
					lastV21Rank = r
				}
			}

			canon, isKnown := canonicalKnownField(t.Name.Local)
			if !isKnown {
				// Clear Space if it only came from the ignored root default namespace.
				if t.Name.Space == root.Name.Space {
					t.Name.Space = ""
				}
				raw, err := decodeRawElement(dec, t, rootNs)
				if err != nil {
					return nil, nil, fmt.Errorf("%w: %w", ErrInvalidXml, err)
				}
				ci.Unknown = append(ci.Unknown, raw)
				continue
			}

			if t.Name.Local != canon {
				warnings = append(warnings, Warning{
					Field:   canon,
					Raw:     t.Name.Local,
					Message: fmt.Sprintf("non-canonical element casing normalized to <%s>", canon),
				})
			}
			isDup := seenKnown[canon]
			if isDup {
				warnings = append(warnings, Warning{
					Field:   canon,
					Message: "duplicate element encountered",
				})
			}
			seenKnown[canon] = true

			text, err := decodeScalarElement(dec, t, canon, &warnings)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: %w", ErrInvalidXml, err)
			}
			assignKnownField(ci, canon, text, isDup, &warnings)

		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				warnings = append(warnings, Warning{
					Field:   rootElementName,
					Raw:     strings.TrimSpace(string(t)),
					Message: "unexpected text directly inside <ComicInfo> ignored",
				})
			}
		case xml.Comment, xml.ProcInst:
			continue
		}
	}

done:
	// Ensure no trailing malformed tokens after </ComicInfo>.
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: trailing content: %w", ErrInvalidXml, err)
		}
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, nil, fmt.Errorf("%w: unexpected trailing text after </ComicInfo>", ErrInvalidXml)
			}
		default:
			return nil, nil, fmt.Errorf("%w: unexpected trailing token after </ComicInfo>", ErrInvalidXml)
		}
	}

	// Cross-validate calendar date: if Day is invalid for Month(/Year),
	// downgrade Day to nil with a warning.
	if ci.Month != nil && ci.Day != nil {
		maxDay := daysInMonth(ci.Year, *ci.Month)
		if *ci.Day > maxDay {
			warnings = append(warnings, Warning{
				Field:   "Day",
				Raw:     strconv.Itoa(*ci.Day),
				Message: fmt.Sprintf("day exceeds maximum (%d) for month %d; downgraded to unset", maxDay, *ci.Month),
			})
			ci.Day = nil
		}
	}

	return ci, warnings, nil
}

// decodeScalarElement reads text inside a known scalar field until its matching
// EndElement, emitting warnings if unexpected attributes or nested child
// elements are encountered instead of silently discarding them.
func decodeScalarElement(dec *xml.Decoder, start xml.StartElement, canon string, warnings *[]Warning) (string, error) {
	if len(start.Attr) > 0 {
		*warnings = append(*warnings, Warning{
			Field:   canon,
			Message: "unexpected attributes on scalar element ignored",
		})
	}
	var text strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return text.String(), nil
		case xml.CharData:
			text.Write(t)
		case xml.StartElement:
			*warnings = append(*warnings, Warning{
				Field:   canon,
				Raw:     t.Name.Local,
				Message: fmt.Sprintf("unexpected nested element <%s> inside scalar field ignored", t.Name.Local),
			})
			if err := dec.Skip(); err != nil {
				return "", err
			}
		case xml.Comment, xml.ProcInst:
			continue
		}
	}
}

func decodeRawElement(dec *xml.Decoder, start xml.StartElement, rootNs map[string]string) (RawElement, error) {
	var body rawInnerXml
	if err := dec.DecodeElement(&body, &start); err != nil {
		return RawElement{}, err
	}
	var attrs []xml.Attr
	declaredPrefixes := make(map[string]bool)
	if len(start.Attr) > 0 {
		attrs = make([]xml.Attr, len(start.Attr))
		copy(attrs, start.Attr)
		for _, a := range start.Attr {
			if a.Name.Space == "xmlns" {
				declaredPrefixes[a.Name.Local] = true
			}
		}
	}

	var inner []byte
	if len(body.Inner) > 0 {
		inner = bytes.ReplaceAll(body.Inner, []byte("\r\n"), []byte("\n"))
		inner = bytes.ReplaceAll(inner, []byte("\r"), []byte("\n"))
	}

	// Propagate any root-declared xmlns:<prefix> bindings referenced by this
	// element, its attributes, or its raw inner XML so the element remains
	// self-contained and namespace-valid when emitted via WithPreserveUnknown.
	if len(rootNs) > 0 {
		neededPrefixes := make(map[string]bool)
		for prefix, uri := range rootNs {
			if declaredPrefixes[prefix] {
				continue
			}
			if start.Name.Space == uri {
				neededPrefixes[prefix] = true
				continue
			}
			for _, a := range start.Attr {
				if a.Name.Space == uri {
					neededPrefixes[prefix] = true
					break
				}
			}
			if !neededPrefixes[prefix] && len(inner) > 0 {
				if bytes.Contains(inner, []byte(prefix+":")) {
					neededPrefixes[prefix] = true
				}
			}
		}
		for prefix := range neededPrefixes {
			attrs = append(attrs, xml.Attr{
				Name:  xml.Name{Space: "xmlns", Local: prefix},
				Value: rootNs[prefix],
			})
		}
	}

	return RawElement{
		Space: start.Name.Space,
		Local: start.Name.Local,
		Attrs: attrs,
		Inner: inner,
	}, nil
}

var knownFieldByLower = map[string]string{
	"title":       "Title",
	"series":      "Series",
	"number":      "Number",
	"count":       "Count",
	"summary":     "Summary",
	"notes":       "Notes",
	"year":        "Year",
	"month":       "Month",
	"day":         "Day",
	"writer":      "Writer",
	"penciller":   "Penciller",
	"translator":  "Translator",
	"publisher":   "Publisher",
	"genre":       "Genre",
	"languageiso": "LanguageISO",
}

func canonicalKnownField(local string) (string, bool) {
	c, ok := knownFieldByLower[strings.ToLower(local)]
	return c, ok
}

func assignKnownField(ci *ComicInfo, canon, rawText string, isDup bool, warnings *[]Warning) {
	setStr := func(dst *string, val string) {
		if isDup && val == "" && *dst != "" {
			return // do not clobber a valid earlier value with an empty duplicate
		}
		*dst = val
	}
	setInt := func(dst **int, val *int) {
		if isDup && val == nil && *dst != nil {
			return // do not clobber a valid earlier value with an empty/invalid duplicate
		}
		*dst = val
	}

	switch canon {
	case "Title":
		setStr(&ci.Title, cleanSingleLine(canon, rawText, warnings))
	case "Series":
		setStr(&ci.Series, cleanSingleLine(canon, rawText, warnings))
	case "Number":
		setStr(&ci.Number, cleanSingleLine(canon, rawText, warnings))
	case "Count":
		setInt(&ci.Count, parseOptionalInt(canon, rawText, 0, math.MaxInt32, true, warnings))
	case "Summary":
		setStr(&ci.Summary, cleanMultiLine(rawText))
	case "Notes":
		setStr(&ci.Notes, cleanMultiLine(rawText))
	case "Year":
		setInt(&ci.Year, parseOptionalInt(canon, rawText, 1, 9999, true, warnings))
	case "Month":
		setInt(&ci.Month, parseOptionalInt(canon, rawText, 1, 12, true, warnings))
	case "Day":
		setInt(&ci.Day, parseOptionalInt(canon, rawText, 1, 31, true, warnings))
	case "Writer":
		setStr(&ci.Writer, cleanSingleLine(canon, rawText, warnings))
	case "Penciller":
		setStr(&ci.Penciller, cleanSingleLine(canon, rawText, warnings))
	case "Translator":
		setStr(&ci.Translator, cleanSingleLine(canon, rawText, warnings))
	case "Publisher":
		setStr(&ci.Publisher, cleanSingleLine(canon, rawText, warnings))
	case "Genre":
		setStr(&ci.Genre, cleanSingleLine(canon, rawText, warnings))
	case "LanguageISO":
		val := cleanSingleLine(canon, rawText, warnings)
		if val != "" && containsWhitespace(val) {
			*warnings = append(*warnings, Warning{
				Field:   canon,
				Raw:     val,
				Message: "LanguageISO contains internal whitespace; downgraded to unset",
			})
			if !isDup || ci.LanguageIso == "" {
				ci.LanguageIso = ""
			}
			return
		}
		setStr(&ci.LanguageIso, val)
	}
}

func cleanSingleLine(field, raw string, warnings *[]Warning) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if strings.ContainsAny(s, "\r\n\t") {
		*warnings = append(*warnings, Warning{
			Field:   field,
			Raw:     s,
			Message: "line breaks or tabs collapsed to spaces in single-line field",
		})
		s = strings.Join(strings.Fields(s), " ")
	}
	if !utf8.ValidString(s) {
		*warnings = append(*warnings, Warning{
			Field:   field,
			Message: "invalid UTF-8 sequences replaced",
		})
		s = strings.ToValidUTF8(s, string(utf8.RuneError))
	}
	return s
}

func cleanMultiLine(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, string(utf8.RuneError))
	}
	return s
}

func parseOptionalInt(field, raw string, minVal, maxVal int, minusOneIsSentinel bool, warnings *[]Warning) *int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		*warnings = append(*warnings, Warning{
			Field:   field,
			Raw:     s,
			Message: "invalid integer; downgraded to unset",
		})
		return nil
	}
	if minusOneIsSentinel && v == -1 {
		return nil
	}
	if v < minVal || v > maxVal {
		*warnings = append(*warnings, Warning{
			Field:   field,
			Raw:     s,
			Message: fmt.Sprintf("integer out of range [%d..%d]; downgraded to unset", minVal, maxVal),
		})
		return nil
	}
	return &v
}
