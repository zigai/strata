package codec

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"

	"github.com/pelletier/go-toml/v2"

	"github.com/zigai/strata/internal/keyed"
	"github.com/zigai/strata/internal/keypath"
	"github.com/zigai/strata/internal/origins"
)

// TOML implements [Codec] for TOML documents using go-toml/v2.
//
// TOML is stateless and safe for concurrent use.
type TOML struct{}

// NewTOML returns a codec that decodes and encodes TOML documents.
func NewTOML() *TOML {
	return &TOML{}
}

// Decode overlays a TOML document onto target.
//
// A field the document omits keeps the value it already holds. A struct field
// is named by its configuration key, spelled exactly; any other key is ignored
// rather than reported.
//
// It returns [ErrNilTarget] if target is nil. A malformed document returns an
// error wrapping [ErrMalformed] and the go-toml/v2 failure or a [KeyError] for
// each value that does not fit its field.
func (c *TOML) Decode(data []byte, target any) error {
	if isNilTarget(target) {
		return ErrNilTarget
	}

	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%w: toml unmarshal: %w", ErrMalformed, err)
	}

	err := decodeOverlay("toml", tomlNode{value: doc}, target)
	if err != nil {
		attachTOMLLines(err, data)
	}

	return err
}

// Encode encodes value as TOML bytes.
//
// Struct fields are written under their configuration keys, so the document
// uses the same keys as every other layer. Plain [time.Duration] values are
// written as strings, such as "30s". The document ends with a newline.
//
// It returns an error wrapping the go-toml/v2 failure if value cannot be
// represented in TOML.
func (c *TOML) Encode(value any) ([]byte, error) {
	encoded, err := keyed.TOMLValue(value)
	if err != nil {
		return nil, fmt.Errorf("toml marshal: %w", err)
	}

	data, err := toml.Marshal(encoded)
	if err != nil {
		return nil, fmt.Errorf("toml marshal: %w", err)
	}

	return data, nil
}

func attachTOMLLines(err error, data []byte) {
	lines := origins.TOMLLines(data)
	if len(lines) == 0 {
		return
	}

	applyKeyErrorLines(err, lines)
}

func applyKeyErrorLines(err error, lines map[jsontext.Pointer]int) {
	if err == nil {
		return
	}

	//nolint:errorlint // inspect each node in the error tree directly so every joined KeyError is updated
	if keyErr, ok := err.(*KeyError); ok {
		if keyErr.Line == 0 && keyErr.Key != "" {
			if ptr, parseErr := keypath.Parse(keyErr.Key); parseErr == nil {
				keyErr.Line = lines[ptr]
			}
		}

		return
	}

	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			applyKeyErrorLines(child, lines)
		}

		return
	}

	if inner := errors.Unwrap(err); inner != nil {
		applyKeyErrorLines(inner, lines)
	}
}
