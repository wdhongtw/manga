package info

import (
	"errors"
	"fmt"
)

var (
	// ErrInvalidXml indicates malformed XML syntax or a root element other
	// than ComicInfo.
	ErrInvalidXml = errors.New("info: invalid ComicInfo XML")

	// ErrValidation indicates one or more populated ComicInfo fields failed
	// strict validation during Validate or Marshal.
	ErrValidation = errors.New("info: invalid ComicInfo field")
)

// ValidationError describes a specific field validation failure and wraps
// ErrValidation so callers can check with errors.Is.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s: %s: %s", ErrValidation.Error(), e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", ErrValidation.Error(), e.Message)
}

func (e *ValidationError) Unwrap() error {
	return ErrValidation
}

func validationErr(field, msg string) error {
	return &ValidationError{Field: field, Message: msg}
}

// Warning records a non-fatal normalization or downgrade performed during
// best-effort Parse.
type Warning struct {
	Field   string `json:"field"`
	Raw     string `json:"raw,omitempty"`
	Message string `json:"message"`
}

func (w Warning) String() string {
	if w.Raw != "" {
		return fmt.Sprintf("%s (%q): %s", w.Field, w.Raw, w.Message)
	}
	return fmt.Sprintf("%s: %s", w.Field, w.Message)
}
