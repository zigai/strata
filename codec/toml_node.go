package codec

import (
	"encoding"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/zigai/strata/internal/duration"
)

var (
	tomlLeafTypes sync.Map // reflect.Type -> reflect.Type

	errTOMLTextString = errors.New("expected a string value")

	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	timeType            = reflect.TypeFor[time.Time]()
)

type tomlNode struct {
	value any
}

func (n tomlNode) kind() nodeKind {
	switch n.value.(type) {
	case map[string]any:
		return nodeMapping
	case []any:
		return nodeSequence
	default:
		return nodeScalar
	}
}

func (n tomlNode) line() int { return 0 }

func (n tomlNode) decodesItself(typ reflect.Type) bool {
	if typ.Kind() == reflect.Interface {
		return false
	}

	return typ.Implements(textUnmarshalerType) ||
		reflect.PointerTo(typ).Implements(textUnmarshalerType)
}

func (n tomlNode) items() []overlayNode {
	values, _ := n.value.([]any)

	items := make([]overlayNode, len(values))
	for index, value := range values {
		items[index] = tomlNode{value: value}
	}

	return items
}

func (n tomlNode) entries(_ *overlay, _ jsontext.Pointer) []overlayEntry {
	table, _ := n.value.(map[string]any)

	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, name)
	}

	slices.Sort(names)

	entries := make([]overlayEntry, len(names))
	for index, name := range names {
		value := tomlNode{value: table[name]}
		entries[index] = overlayEntry{
			name:  name,
			key:   textKey{name: name, parent: value},
			value: value,
		}
	}

	return entries
}

// decode converts one TOML value with go-toml by decoding a one-key document
// into a struct holding only the target's type.
func (n tomlNode) decode(target reflect.Value) error {
	typ := target.Type()

	if typ.Kind() == reflect.Interface &&
		(n.value == nil || reflect.TypeOf(n.value).AssignableTo(typ)) {
		if n.value == nil {
			target.SetZero()
		} else {
			target.Set(reflect.ValueOf(n.value))
		}

		return nil
	}

	if typ == reflect.TypeFor[time.Duration]() {
		raw, ok := n.value.(string)
		if !ok {
			return errDurationString
		}

		parsed, err := duration.Parse(raw)
		if err != nil {
			return fmt.Errorf("parse duration: %w", err)
		}

		target.SetInt(int64(parsed))

		return nil
	}

	if n.decodesText(typ) {
		return n.decodeText(target)
	}

	if n.decodeScalar(target) {
		return nil
	}

	encoded, err := toml.Marshal(map[string]any{"value": n.value})
	if err != nil {
		return fmt.Errorf("toml marshal: %w", err)
	}

	holder := reflect.New(tomlLeafType(typ))
	holder.Elem().Field(0).Set(target)

	if err := toml.Unmarshal(encoded, holder.Interface()); err != nil {
		return tomlLeafError(err, typ)
	}

	target.Set(holder.Elem().Field(0))

	return nil
}

// decodeScalar assigns standard TOML scalar values directly without
// re-marshaling and re-unmarshaling through go-toml. Mismatches and overflows
// return false so the go-toml holder produces its standard error.
func (n tomlNode) decodeScalar(target reflect.Value) bool {
	if n.value == nil {
		return false
	}

	//nolint:exhaustive // non-scalar kinds fall back to the go-toml holder
	switch target.Kind() {
	case reflect.String:
		s, ok := n.value.(string)
		if ok {
			target.SetString(s)
		}

		return ok
	case reflect.Bool:
		b, ok := n.value.(bool)
		if ok {
			target.SetBool(b)
		}

		return ok
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return assignTOMLInt(target, n.value)
	case reflect.Uint,
		reflect.Uint8,
		reflect.Uint16,
		reflect.Uint32,
		reflect.Uint64,
		reflect.Uintptr:
		return assignTOMLUint(target, n.value)
	case reflect.Float32, reflect.Float64:
		return assignTOMLFloat(target, n.value)
	case reflect.Struct:
		val := reflect.ValueOf(n.value)
		if val.Type() == target.Type() {
			target.Set(val)
			return true
		}

		return false
	default:
		return false
	}
}

func assignTOMLInt(target reflect.Value, raw any) bool {
	i, ok := raw.(int64)
	if ok && !target.OverflowInt(i) {
		target.SetInt(i)
		return true
	}

	return false
}

func assignTOMLUint(target reflect.Value, raw any) bool {
	switch v := raw.(type) {
	case int64:
		if v >= 0 && !target.OverflowUint(uint64(v)) {
			target.SetUint(uint64(v))
			return true
		}
	case uint64:
		if !target.OverflowUint(v) {
			target.SetUint(v)
			return true
		}
	}

	return false
}

func assignTOMLFloat(target reflect.Value, raw any) bool {
	var f float64

	switch v := raw.(type) {
	case float64:
		f = v
	case int64:
		f = float64(v)
	default:
		return false
	}

	if target.Kind() == reflect.Float32 && !math.IsInf(f, 0) && !math.IsNaN(f) &&
		math.Abs(f) > math.MaxFloat32 {
		return false
	}

	target.SetFloat(f)

	return true
}

func (n tomlNode) decodesText(typ reflect.Type) bool {
	if !n.decodesItself(typ) {
		return false
	}

	base := derefType(typ)
	switch base {
	case timeType,
		reflect.TypeFor[toml.LocalDateTime](),
		reflect.TypeFor[toml.LocalDate](),
		reflect.TypeFor[toml.LocalTime]():
		return false
	default:
		return true
	}
}

func (n tomlNode) decodeText(target reflect.Value) error {
	typ := target.Type()

	raw, ok := n.value.(string)
	if !ok {
		return fmt.Errorf("%w for %s, got %T", errTOMLTextString, typ, n.value)
	}

	if typ.Kind() == reflect.Pointer && typ.Implements(textUnmarshalerType) {
		candidate := reflect.New(typ.Elem())
		if !target.IsNil() {
			candidate.Elem().Set(target.Elem())
		}

		if candidate.Type() != typ {
			candidate = candidate.Convert(typ)
		}

		unmarshaler, ok := reflect.TypeAssert[encoding.TextUnmarshaler](candidate)
		if !ok {
			return fmt.Errorf("%w for %s, got %T", errTOMLTextString, typ, n.value)
		}

		if err := unmarshaler.UnmarshalText([]byte(raw)); err != nil {
			return err //nolint:wrapcheck // the overlay attributes it to a key
		}

		target.Set(candidate)

		return nil
	}

	candidate := reflect.New(typ)
	candidate.Elem().Set(target)

	unmarshaler, ok := reflect.TypeAssert[encoding.TextUnmarshaler](candidate)
	if !ok {
		return fmt.Errorf("%w for %s, got %T", errTOMLTextString, typ, n.value)
	}

	if err := unmarshaler.UnmarshalText([]byte(raw)); err != nil {
		return err //nolint:wrapcheck // the overlay attributes it to a key
	}

	target.Set(candidate.Elem())

	return nil
}

func tomlLeafType(typ reflect.Type) reflect.Type {
	if cached, ok := tomlLeafTypes.Load(typ); ok {
		holder, _ := cached.(reflect.Type)
		return holder
	}

	holder := reflect.StructOf([]reflect.StructField{{
		Name:      "Value",
		PkgPath:   "",
		Type:      typ,
		Tag:       `toml:"value"`,
		Offset:    0,
		Index:     nil,
		Anonymous: false,
	}})
	tomlLeafTypes.Store(typ, holder)

	return holder
}

// go-toml names the holder struct's field in its type errors; the overlay
// names the configuration key instead.
func tomlLeafError(err error, typ reflect.Type) error {
	var decodeErr *toml.DecodeError
	if !errors.As(err, &decodeErr) {
		return err
	}

	message := strings.TrimPrefix(decodeErr.Error(), "toml: ")
	if before, _, found := strings.Cut(message, " into struct field "); found {
		message = before + " into " + typ.String()
	}

	return errors.New(message) //nolint:err113 // go-toml reports failures as text
}
