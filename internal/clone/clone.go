// Package clone copies values deeply, so a copy shares no map, slice, or
// pointed-to value with its source.
package clone

import (
	"reflect"
	"sync"
	"time"
	"unsafe"
)

// shared lists types whose values are identities rather than data: copying
// one would break comparisons such as a [time.Time]'s location check or
// [reflect.Type] equality.
//
//nolint:gochecknoglobals // a fixed lookup table
var shared = map[reflect.Type]bool{
	reflect.TypeFor[*time.Location]():      true,
	reflect.TypeOf(reflect.TypeFor[int]()): true,
	reflect.TypeFor[reflect.Value]():       true,
}

var copyableRefs sync.Map // reflect.Type -> bool

type reference struct {
	typ     reflect.Type
	pointer uintptr
}

type backing struct {
	start  uintptr
	copied reflect.Value
}

type cloner struct {
	seen     map[reference]reflect.Value
	backings map[reference][]backing
}

// Value returns a deep copy of v. Maps, slices, pointers, arrays, interfaces,
// and struct fields, unexported ones included, are copied recursively; a value
// reached twice is copied once, so shared references, overlapping slices, and
// cycles are preserved. Locations, reflect types and values, channels, and
// functions are shared with the source.
func Value[T any](v T) T {
	src := reflect.ValueOf(&v).Elem()
	dst := reflect.New(src.Type()).Elem()

	c := cloner{
		seen:     make(map[reference]reflect.Value),
		backings: nil,
	}
	c.copyInto(dst, src)

	copied, _ := reflect.TypeAssert[T](dst)

	return copied
}

func (c *cloner) copyInto(dst reflect.Value, src reflect.Value) {
	if shared[src.Type()] {
		dst.Set(src)
		return
	}

	//nolint:exhaustive // every other kind holds no references and is copied by Set
	switch src.Kind() {
	case reflect.Pointer:
		c.copyPointer(dst, src)
	case reflect.Map:
		c.copyMap(dst, src)
	case reflect.Slice:
		c.copySlice(dst, src)
	case reflect.Array:
		for i := range src.Len() {
			c.copyInto(dst.Index(i), src.Index(i))
		}
	case reflect.Interface:
		if src.IsNil() {
			dst.Set(src)
			return
		}

		elem := reflect.New(src.Elem().Type()).Elem()
		c.copyInto(elem, src.Elem())
		dst.Set(elem)
	case reflect.Struct:
		c.copyStruct(dst, src)
	default:
		dst.Set(src)
	}
}

func (c *cloner) copyStruct(dst reflect.Value, src reflect.Value) {
	dst.Set(src)

	for i := range src.NumField() {
		fieldType := src.Type().Field(i).Type
		if !hasCopyableRef(fieldType) {
			continue
		}

		field := settable(dst.Field(i))

		// The field already holds the source's value; copy it aside so it can
		// be read back while the field is overwritten.
		original := reflect.New(fieldType).Elem()
		original.Set(field)

		c.copyInto(field, original)
	}
}

func hasCopyableRef(typ reflect.Type) bool {
	if cached, ok := copyableRefs.Load(typ); ok {
		has, _ := cached.(bool)
		return has
	}

	has := computeCopyableRef(typ)
	copyableRefs.Store(typ, has)

	return has
}

func computeCopyableRef(typ reflect.Type) bool {
	if shared[typ] {
		return false
	}

	//nolint:exhaustive // scalar kinds contain no pointers, maps, slices, or interfaces
	switch typ.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	case reflect.Array:
		return hasCopyableRef(typ.Elem())
	case reflect.Struct:
		for field := range typ.Fields() {
			if hasCopyableRef(field.Type) {
				return true
			}
		}

		return false
	default:
		return false
	}
}

// settable makes a field of an addressable struct writable, including an
// unexported one, whose storage the copy owns.
func settable(field reflect.Value) reflect.Value {
	if field.CanSet() {
		return field
	}

	//nolint:gosec // the field belongs to a value this package allocated
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func (c *cloner) copyPointer(dst reflect.Value, src reflect.Value) {
	if src.IsNil() {
		return
	}

	key := reference{typ: src.Type(), pointer: src.Pointer()}
	if copied, ok := c.seen[key]; ok {
		dst.Set(copied)
		return
	}

	copied := reflect.New(src.Type().Elem())
	c.seen[key] = copied
	c.copyInto(copied.Elem(), src.Elem())
	dst.Set(copied)
}

func (c *cloner) copyMap(dst reflect.Value, src reflect.Value) {
	if src.IsNil() {
		return
	}

	key := reference{typ: src.Type(), pointer: src.Pointer()}
	if copied, ok := c.seen[key]; ok {
		dst.Set(copied)
		return
	}

	copied := reflect.MakeMapWithSize(src.Type(), src.Len())
	c.seen[key] = copied

	copyKey := hasCopyableRef(src.Type().Key())

	for iter := src.MapRange(); iter.Next(); {
		mapKey := iter.Key()
		if copyKey {
			copiedKey := reflect.New(src.Type().Key()).Elem()
			c.copyInto(copiedKey, mapKey)
			mapKey = copiedKey
		}

		value := reflect.New(src.Type().Elem()).Elem()
		c.copyInto(value, iter.Value())
		copied.SetMapIndex(mapKey, value)
	}

	dst.Set(copied)
}

// copySlice copies the whole capacity of src's backing array. Views of one
// array share where its capacity ends, so a later view whose start lies within
// an already copied array is re-sliced from that copy.
func (c *cloner) copySlice(dst reflect.Value, src reflect.Value) {
	if src.IsNil() {
		return
	}

	size := src.Type().Elem().Size()
	if size == 0 || src.Cap() == 0 {
		dst.Set(reflect.MakeSlice(src.Type(), src.Len(), src.Cap()))
		return
	}

	start := src.Pointer()
	key := reference{typ: src.Type(), pointer: start + uintptr(src.Cap())*size}

	for _, b := range c.backings[key] {
		if start >= b.start {
			offset := int((start - b.start) / size)
			dst.Set(b.copied.Slice3(offset, offset+src.Len(), offset+src.Cap()))

			return
		}
	}

	copied := reflect.MakeSlice(src.Type(), src.Cap(), src.Cap())

	if c.backings == nil {
		c.backings = make(map[reference][]backing)
	}

	c.backings[key] = append(c.backings[key], backing{start: start, copied: copied})

	whole := src.Slice3(0, src.Cap(), src.Cap())
	for i := range whole.Len() {
		c.copyInto(copied.Index(i), whole.Index(i))
	}

	dst.Set(copied.Slice3(0, src.Len(), src.Cap()))
}
