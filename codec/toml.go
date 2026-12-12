package codec

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"

	"github.com/pelletier/go-toml/v2"
)

var errTOMLNilValue = errors.New("cannot encode a nil value")

// TOML implements [Codec] for TOML documents using go-toml/v2.
//
// TOML is stateless and safe for concurrent use.
type TOML struct{}

type tomlTextValue struct {
	value encoding.TextMarshaler
}

func (v tomlTextValue) MarshalText() ([]byte, error) {
	text, err := v.value.MarshalText()
	if err != nil {
		return nil, fmt.Errorf("marshal text: %w", err)
	}

	return text, nil
}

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

	return decodeOverlay("toml", tomlNode{value: doc}, target)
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
	keyed, err := keyedTOMLValue(value)
	if err != nil {
		return nil, fmt.Errorf("toml marshal: %w", err)
	}

	if err := validateTOMLValue(keyed); err != nil {
		return nil, fmt.Errorf("toml marshal: %w", err)
	}

	data, err := toml.Marshal(keyed)
	if err != nil {
		return nil, fmt.Errorf("toml marshal: %w", err)
	}

	return data, nil
}

func validateTOMLValue(value any) error {
	if value == nil {
		return errTOMLNilValue
	}

	return validateTOMLElement(reflect.ValueOf(value), nil)
}

func validateTOMLElement(v reflect.Value, active map[keyedVisit]bool) error {
	if !v.IsValid() {
		return errTOMLNilValue
	}

	if v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		return validateTOMLIndirect(v, active)
	}

	if describesItself(v.Type()) {
		return nil
	}

	//nolint:exhaustive // scalars cannot contain nil elements
	switch v.Kind() {
	case reflect.Map:
		return validateTOMLMap(v, active)
	case reflect.Slice, reflect.Array:
		return validateTOMLSequence(v, active)
	case reflect.Struct:
		return validateTOMLStruct(v, active)
	}

	return nil
}

func validateTOMLIndirect(v reflect.Value, active map[keyedVisit]bool) error {
	if v.IsNil() {
		return errTOMLNilValue
	}

	if v.Kind() == reflect.Pointer {
		visit := keyedVisit{typ: v.Type(), pointer: uintptr(v.UnsafePointer()), length: 0}
		if active == nil {
			active = make(map[keyedVisit]bool)
		} else if active[visit] {
			return errCyclicConfigurationValue
		}

		active[visit] = true
		defer delete(active, visit)
	}

	return validateTOMLElement(v.Elem(), active)
}

func validateTOMLMap(v reflect.Value, active map[keyedVisit]bool) error {
	if v.IsNil() {
		return nil
	}

	visit := keyedVisit{typ: v.Type(), pointer: uintptr(v.UnsafePointer()), length: 0}
	if active == nil {
		active = make(map[keyedVisit]bool)
	} else if active[visit] {
		return errCyclicConfigurationValue
	}

	active[visit] = true
	defer delete(active, visit)

	for iter := v.MapRange(); iter.Next(); {
		if err := validateTOMLElement(iter.Value(), active); err != nil {
			return err
		}
	}

	return nil
}

func validateTOMLSequence(v reflect.Value, active map[keyedVisit]bool) error {
	if v.Kind() == reflect.Slice {
		if v.IsNil() {
			return nil
		}

		visit := keyedVisit{typ: v.Type(), pointer: uintptr(v.UnsafePointer()), length: v.Len()}
		if active == nil {
			active = make(map[keyedVisit]bool)
		} else if active[visit] {
			return errCyclicConfigurationValue
		}

		active[visit] = true
		defer delete(active, visit)
	}

	for i := range v.Len() {
		if err := validateTOMLElement(v.Index(i), active); err != nil {
			return err
		}
	}

	return nil
}

func validateTOMLStruct(v reflect.Value, active map[keyedVisit]bool) error {
	typ := v.Type()
	for i := range typ.NumField() {
		sf := typ.Field(i)
		if !sf.IsExported() || sf.Tag.Get("toml") == "-" {
			continue
		}

		field := v.Field(i)
		if (field.Kind() == reflect.Pointer || field.Kind() == reflect.Interface) &&
			field.IsNil() {
			continue
		}

		if err := validateTOMLElement(field, active); err != nil {
			return err
		}
	}

	return nil
}
