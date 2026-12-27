package info

import "encoding/xml"

// RawElement preserves an out-of-subset XML child element verbatim (including
// namespace URI, attributes, and inner XML bytes) for optional inspection or
// round-tripping via WithPreserveUnknown.
type RawElement struct {
	Space string     `json:"space,omitempty"`
	Local string     `json:"local"`
	Attrs []xml.Attr `json:"attrs,omitempty"`
	Inner []byte     `json:"inner,omitempty"`
}

// ComicInfo holds the static strict subset of Anansi ComicInfo v2.1 Draft.
type ComicInfo struct {
	Title       string `json:"title,omitempty"`
	Series      string `json:"series,omitempty"`
	Number      string `json:"number,omitempty"`
	Count       *int   `json:"count,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Year        *int   `json:"year,omitempty"`
	Month       *int   `json:"month,omitempty"`
	Day         *int   `json:"day,omitempty"`
	Writer      string `json:"writer,omitempty"`
	Penciller   string `json:"penciller,omitempty"`
	Translator  string `json:"translator,omitempty"`
	Publisher   string `json:"publisher,omitempty"`
	Genre       string `json:"genre,omitempty"`
	LanguageIso string `json:"languageIso,omitempty"`

	// Unknown stores any direct child elements outside the modeled subset
	// captured during Parse. Marshal drops them by default unless
	// WithPreserveUnknown is specified.
	Unknown []RawElement `json:"unknown,omitempty"`
}

// Int returns a pointer to v for populating optional integer fields.
func Int(v int) *int {
	return &v
}
