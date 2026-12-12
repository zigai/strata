package defaulter

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/zigai/strata/internal/keypath"
	"github.com/zigai/strata/internal/layout"
)

var (
	ErrInvalidTarget = errors.New("target must be a non-nil pointer to a struct")

	ErrSetDefaultsPanicked = errors.New("set defaults panicked")

	promotedDefaults sync.Map // reflect.Type -> bool
)

type Defaulter interface {
	SetDefaults()
}

type secretVisit struct {
	typ     reflect.Type
	pointer uintptr
	length  int
}

type pointerVisit struct {
	typ     reflect.Type
	pointer uintptr
}

// visitor walks a tree in one of three modes: apply calls SetDefaults, fill
// gives defaults to the structs a SetDefaults call allocated, and report, set
// when neither is, passes default leaves to report. defaulted holds the struct
// pointers apply and fill have reached.
type visitor struct {
	report    func(key jsontext.Pointer, rawVal string, secret bool)
	apply     bool
	fill      bool
	root      pointerVisit
	defaulted map[pointerVisit]bool
}

// scope is where a struct value sits: the key it is reached by, and the layout
// whose keys it contributes to, with the index path from that layout's struct.
// A promoted struct shares the scope of the struct that holds it.
type scope struct {
	key    jsontext.Pointer
	layout *layout.Struct
	index  []int
}

func (v *visitor) markDefaulted(visit pointerVisit) {
	if v.defaulted == nil {
		v.defaulted = map[pointerVisit]bool{v.root: true}
	}

	v.defaulted[visit] = true
}

func (v *visitor) isDefaulted(visit pointerVisit) bool {
	if visit == v.root {
		return true
	}

	return v.defaulted[visit]
}

// Apply calls SetDefaults on target and on every nested struct, innermost
// first, so an outer struct's defaults win over those of the structs it holds.
// A struct that an outer SetDefaults allocates gets its own defaults in the
// fields the outer one left zero.
func Apply(target any) error {
	if target == nil {
		return ErrInvalidTarget
	}

	val := reflect.ValueOf(target)
	if val.Kind() != reflect.Pointer || val.IsNil() {
		return ErrInvalidTarget
	}

	elem := val.Elem()
	if elem.Kind() != reflect.Struct {
		return ErrInvalidTarget
	}

	ensureEmbeddedPointers(elem)

	v := &visitor{
		report:    nil,
		apply:     true,
		fill:      false,
		root:      visitOf(val),
		defaulted: nil,
	}
	at := rootScope(elem.Type())

	if err := recurseDefaults(elem, at, v, false, nil, nil); err != nil {
		return err
	}

	return setDefaults(val, at, v, nil, nil)
}

// Report passes every default leaf to onDefault. A value that is secret, by
// declaration or because it holds a secret, is passed as "[REDACTED]".
func Report(target any, onDefault func(key jsontext.Pointer, rawVal string, secret bool)) error {
	if target == nil {
		return ErrInvalidTarget
	}

	val := reflect.ValueOf(target)
	if val.Kind() != reflect.Pointer || val.IsNil() || val.Elem().Kind() != reflect.Struct {
		return ErrInvalidTarget
	}

	return recurseDefaults(
		val.Elem(),
		rootScope(val.Elem().Type()),
		&visitor{
			report:    onDefault,
			apply:     false,
			fill:      false,
			root:      pointerVisit{typ: nil, pointer: 0},
			defaulted: nil,
		},
		false,
		nil,
		nil,
	)
}

func ContainsSecrets(src reflect.Value) bool {
	return containsSecrets(src, nil)
}

func containsSecrets(src reflect.Value, seen map[secretVisit]bool) bool {
	if layout.IsSecretType(src.Type()) {
		return true
	}

	switch src.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if src.IsNil() {
			return false
		}

		visit := secretVisit{typ: src.Type(), pointer: uintptr(src.UnsafePointer()), length: 0}
		if src.Kind() == reflect.Slice {
			visit.length = src.Len()
		}

		if seen == nil {
			seen = make(map[secretVisit]bool)
		} else if seen[visit] {
			return false
		}

		seen[visit] = true
	case reflect.Interface, reflect.Struct, reflect.Array:
	case reflect.Invalid,
		reflect.Bool,
		reflect.Int,
		reflect.Int8,
		reflect.Int16,
		reflect.Int32,
		reflect.Int64,
		reflect.Uint,
		reflect.Uint8,
		reflect.Uint16,
		reflect.Uint32,
		reflect.Uint64,
		reflect.Uintptr,
		reflect.Float32,
		reflect.Float64,
		reflect.Complex64,
		reflect.Complex128,
		reflect.Chan,
		reflect.Func,
		reflect.String,
		reflect.UnsafePointer:
		return false
	}

	return containsSecretValues(src, seen)
}

func containsSecretValues(src reflect.Value, seen map[secretVisit]bool) bool {
	switch src.Kind() {
	case reflect.Interface, reflect.Pointer:
		return !src.IsNil() && containsSecrets(src.Elem(), seen)
	case reflect.Struct:
		return containsSecretFields(src, seen)
	case reflect.Slice, reflect.Array:
		for index := range src.Len() {
			if containsSecrets(src.Index(index), seen) {
				return true
			}
		}
	case reflect.Map:
		for iter := src.MapRange(); iter.Next(); {
			if containsSecrets(iter.Key(), seen) || containsSecrets(iter.Value(), seen) {
				return true
			}
		}
	case reflect.Invalid,
		reflect.Bool,
		reflect.Int,
		reflect.Int8,
		reflect.Int16,
		reflect.Int32,
		reflect.Int64,
		reflect.Uint,
		reflect.Uint8,
		reflect.Uint16,
		reflect.Uint32,
		reflect.Uint64,
		reflect.Uintptr,
		reflect.Float32,
		reflect.Float64,
		reflect.Complex64,
		reflect.Complex128,
		reflect.Chan,
		reflect.Func,
		reflect.String,
		reflect.UnsafePointer:
		return false
	}

	return false
}

func containsSecretFields(src reflect.Value, seen map[secretVisit]bool) bool {
	for field := range src.Type().Fields() {
		if (field.IsExported() || field.Anonymous) &&
			(layout.IsSecret(field) || containsSecrets(src.Field(field.Index[0]), seen)) {
			return true
		}
	}

	return false
}

func ensureEmbeddedPointers(val reflect.Value) {
	ensureEmbeddedPointersVisited(val, nil)
}

func ensureEmbeddedPointersVisited(val reflect.Value, visited map[reflect.Type]bool) {
	if val.Kind() != reflect.Struct {
		return
	}

	typ := val.Type()
	if visited[typ] {
		return
	}

	pushed := false
	defer func() {
		if pushed {
			delete(visited, typ)
		}
	}()

	for i := range val.NumField() {
		sf := typ.Field(i)
		if !sf.Anonymous {
			continue
		}

		field := val.Field(i)

		elemType, ok := embeddedPointerElem(field, sf)
		if !ok || visited[elemType] {
			continue
		}

		if !pushed {
			if visited == nil {
				visited = make(map[reflect.Type]bool)
			}

			visited[typ] = true
			pushed = true
		}

		if field.IsNil() {
			field.Set(reflect.New(elemType))
		}

		ensureEmbeddedPointersVisited(field.Elem(), visited)
	}
}

// embeddedPointerElem reports the struct type an anonymous pointer field points
// at when defaults should allocate it. A field excluded from configuration
// contributes no keys, so allocating it would change the loaded value for no
// purpose.
func embeddedPointerElem(field reflect.Value, sf reflect.StructField) (reflect.Type, bool) {
	if !sf.Anonymous || !field.CanSet() || field.Kind() != reflect.Pointer ||
		field.Type().Elem().Kind() != reflect.Struct {
		return nil, false
	}

	if layout.FieldKey(sf) == "-" && !layout.IsInline(sf) {
		return nil, false
	}

	return field.Type().Elem(), true
}

func callSetDefaults(d Defaulter) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrSetDefaultsPanicked, r)
		}
	}()

	d.SetDefaults()

	return nil
}

func rootScope(typ reflect.Type) scope {
	return scope{key: "", layout: layout.Of(typ), index: nil}
}

func (at scope) promoted(member layout.Member) scope {
	return scope{
		key:    at.key,
		layout: at.layout,
		index:  append(slices.Clone(at.index), member.Field.Index...),
	}
}

func (at scope) nested(key string, typ reflect.Type) scope {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	return scope{key: at.key.AppendToken(key), layout: layout.Of(typ), index: nil}
}

// owns reports whether member holds key in this scope; a field that a
// shallower field shadows contributes nothing.
func (at scope) owns(member layout.Member) bool {
	field, ok := at.layout.Field(member.Key)

	return ok && indexEquals(at.index, member.Field.Index, field.Index)
}

func (at scope) ownsRest(member layout.Member) bool {
	return at.layout.Rest != nil &&
		indexEquals(at.index, member.Field.Index, at.layout.Rest.Index)
}

func indexEquals(prefix []int, tail []int, target []int) bool {
	if len(prefix)+len(tail) != len(target) {
		return false
	}

	return slices.Equal(prefix, target[:len(prefix)]) && slices.Equal(tail, target[len(prefix):])
}

func recurseMember(
	field reflect.Value,
	member layout.Member,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	// An unexported embedded struct is left to the promoted SetDefaults of the
	// struct that holds it.
	if !member.Field.IsExported() {
		return nil
	}

	fieldSecret := inheritedSecret || member.Secret

	switch {
	case member.Promoted:
		return recurseStruct(field, at.promoted(member), v, fieldSecret, activeTypes, activePtrs)
	case member.Rest:
		if at.ownsRest(member) {
			recordRestDefaults(field, at.key, v, fieldSecret)
		}

		return nil
	case !at.owns(member):
		return nil
	case layout.IsNestedStructType(field.Type()):
		return recurseStruct(
			field,
			at.nested(member.Key, field.Type()),
			v,
			fieldSecret,
			activeTypes,
			activePtrs,
		)
	}

	recordDefaultLeaf(field, at.key.AppendToken(member.Key), v, fieldSecret)

	return nil
}

func recurseStruct(
	field reflect.Value,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	if field.Kind() == reflect.Pointer {
		return handlePointerStructField(field, at, v, inheritedSecret, activeTypes, activePtrs)
	}

	return handleStructField(field, at, v, inheritedSecret, activeTypes, activePtrs)
}

func recurseDefaults(
	val reflect.Value,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	typ := val.Type()
	if slices.Contains(activeTypes, typ) {
		return nil
	}

	activeTypes = append(activeTypes, typ)
	defer func() { activeTypes = activeTypes[:len(activeTypes)-1] }()

	for _, member := range layout.MembersOf(typ) {
		if err := recurseMember(
			val.FieldByIndex(member.Field.Index),
			member,
			at,
			v,
			inheritedSecret,
			activeTypes,
			activePtrs,
		); err != nil {
			return err
		}
	}

	return nil
}

func recordRestDefaults(field reflect.Value, key jsontext.Pointer, v *visitor, isSecret bool) {
	if v.report == nil || field.Len() == 0 {
		return
	}

	entries := field.MapKeys()
	slices.SortFunc(
		entries,
		func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) },
	)

	for _, entry := range entries {
		recordDefaultLeaf(field.MapIndex(entry), key.AppendToken(entry.String()), v, isSecret)
	}
}

func scopeError(key jsontext.Pointer, err error) error {
	if key == "" {
		return err
	}

	return fmt.Errorf("%s: %w", keypath.Format(key), err)
}

func recordDefaultLeaf(field reflect.Value, fullKey jsontext.Pointer, v *visitor, isSecret bool) {
	if v.report == nil {
		return
	}

	if isSecret || ContainsSecrets(field) {
		v.report(fullKey, "[REDACTED]", true)
		return
	}

	v.report(fullKey, rawValueOf(field), false)
}

func rawValueOf(field reflect.Value) string {
	if field.Kind() == reflect.Pointer {
		if field.IsNil() {
			return ""
		}

		return formatLeafValue(field.Elem())
	}

	return formatLeafValue(field)
}

// Types with value methods use fmt so Stringer and Formatter still apply.
func formatLeafValue(field reflect.Value) string {
	if field.Type().NumMethod() != 0 {
		return fmt.Sprintf("%v", field.Interface())
	}

	//nolint:exhaustive // kinds not listed here are rendered by the default branch, which is exact
	switch field.Kind() {
	case reflect.String:
		return field.String()
	case reflect.Bool:
		return strconv.FormatBool(field.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(field.Int(), 10)
	case reflect.Uint,
		reflect.Uint8,
		reflect.Uint16,
		reflect.Uint32,
		reflect.Uint64,
		reflect.Uintptr:
		return strconv.FormatUint(field.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		// NB: Bits, not 64. Float widens to float64, and formatting a float32
		// with bitSize 64 renders 3.3 as 3.299999952316284.
		return strconv.FormatFloat(field.Float(), 'g', -1, field.Type().Bits())
	default:
		return fmt.Sprintf("%v", field.Interface())
	}
}

func handleStructField(
	field reflect.Value,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	if !field.CanAddr() || !v.apply {
		return recurseDefaults(field, at, v, inheritedSecret, activeTypes, activePtrs)
	}

	ensureEmbeddedPointers(field)

	if err := recurseDefaults(field, at, v, inheritedSecret, activeTypes, activePtrs); err != nil {
		return err
	}

	return setDefaults(field.Addr(), at, v, activeTypes, activePtrs)
}

func setDefaults(
	ptr reflect.Value,
	at scope,
	v *visitor,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	d, ok := reflect.TypeAssert[Defaulter](ptr)
	if !ok || isPromotedSetDefaults(ptr.Interface()) {
		return nil
	}

	if err := callSetDefaults(d); err != nil {
		return scopeError(at.key, err)
	}

	elem := ptr.Elem()
	if !hasNestedStruct(elem.Type()) {
		return nil
	}

	fill := &visitor{report: nil, apply: false, fill: true, root: v.root, defaulted: v.defaulted}

	err := recurseDefaults(elem, at, fill, false, activeTypes, activePtrs)
	v.defaulted = fill.defaulted

	return err
}

func hasNestedStruct(typ reflect.Type) bool {
	for _, member := range layout.MembersOf(typ) {
		if member.Promoted || layout.IsNestedStructType(member.Field.Type) {
			return true
		}
	}

	return false
}

// adopt runs the defaults of a struct that a SetDefaults call allocated on
// that struct itself, then puts back every field the allocating call set, so
// those win while the fields it left zero, unexported ones included, keep the
// nested defaults.
func adopt(
	field reflect.Value,
	at scope,
	v *visitor,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	before := make(map[pointerVisit]reflect.Value)
	snapshot(field, before)

	v.markDefaulted(visitOf(field))
	apply := &visitor{report: nil, apply: true, fill: false, root: v.root, defaulted: v.defaulted}

	ensureEmbeddedPointers(field.Elem())

	if err := recurseDefaults(field.Elem(), at, apply, false, activeTypes, activePtrs); err != nil {
		return err
	}

	if err := setDefaults(field, at, apply, activeTypes, activePtrs); err != nil {
		return err
	}

	v.defaulted = apply.defaulted

	restored := map[pointerVisit]bool{visitOf(field): true}
	restoreSetFields(field.Elem(), before[visitOf(field)], before, restored)

	return nil
}

// snapshot records a shallow copy of the struct ptr points to and of every
// nested struct reachable from it through pointers.
func snapshot(ptr reflect.Value, before map[pointerVisit]reflect.Value) {
	if ptr.IsNil() {
		return
	}

	if _, ok := before[visitOf(ptr)]; ok {
		return
	}

	copied := reflect.New(ptr.Type().Elem()).Elem()
	copied.Set(ptr.Elem())
	before[visitOf(ptr)] = copied
	snapshotFields(copied, before)
}

func snapshotFields(src reflect.Value, before map[pointerVisit]reflect.Value) {
	for _, field := range src.Fields() {
		field = settable(field)

		switch {
		case !layout.IsNestedStructType(field.Type()):
		case field.Kind() == reflect.Struct:
			snapshotFields(field, before)
		case field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.Struct:
			snapshot(field, before)
		}
	}
}

func restoreSetFields(
	dst reflect.Value,
	src reflect.Value,
	before map[pointerVisit]reflect.Value,
	restored map[pointerVisit]bool,
) {
	for i := range dst.NumField() {
		field := settable(dst.Field(i))
		from := settable(src.Field(i))

		switch {
		case from.IsZero():
		case !layout.IsNestedStructType(field.Type()):
			field.Set(from)
		case field.Kind() == reflect.Struct:
			restoreSetFields(field, from, before, restored)
		case field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.Struct:
			field.Set(from)

			if key := visitOf(from); !restored[key] {
				restored[key] = true
				restoreSetFields(from.Elem(), before[key], before, restored)
			}
		default:
			field.Set(from)
		}
	}
}

// settable makes a field of an addressable struct writable, including an
// unexported one.
func settable(field reflect.Value) reflect.Value {
	if field.CanSet() {
		return field
	}

	//nolint:gosec // the struct is addressable, so its fields are writable memory
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func visitOf(ptr reflect.Value) pointerVisit {
	return pointerVisit{typ: ptr.Type(), pointer: ptr.Pointer()}
}

func handlePointerStructField(
	field reflect.Value,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	elemType := field.Type().Elem()
	if slices.Contains(activeTypes, elemType) {
		return nil
	}

	if field.IsNil() {
		if err := initNilStructPointer(
			field,
			at,
			v,
			inheritedSecret,
			activeTypes,
			activePtrs,
		); err != nil {
			return err
		}

		if field.IsNil() && v.report != nil {
			return recurseDefaults(
				reflect.New(elemType).Elem(),
				at,
				&visitor{
					report:    v.report,
					apply:     false,
					fill:      false,
					root:      pointerVisit{typ: nil, pointer: 0},
					defaulted: nil,
				},
				inheritedSecret,
				activeTypes,
				activePtrs,
			)
		}

		return nil
	}

	ptr := field.Pointer()
	if slices.Contains(activePtrs, ptr) {
		return nil
	}

	activePtrs = append(activePtrs, ptr)
	defer func() { activePtrs = activePtrs[:len(activePtrs)-1] }()

	if v.fill && !v.isDefaulted(visitOf(field)) {
		return adopt(field, at, v, activeTypes, activePtrs)
	}

	if !v.apply {
		return recurseDefaults(field.Elem(), at, v, inheritedSecret, activeTypes, activePtrs)
	}

	if v.isDefaulted(visitOf(field)) {
		return nil
	}

	v.markDefaulted(visitOf(field))
	ensureEmbeddedPointers(field.Elem())

	if err := recurseDefaults(
		field.Elem(),
		at,
		v,
		inheritedSecret,
		activeTypes,
		activePtrs,
	); err != nil {
		return err
	}

	return setDefaults(field, at, v, activeTypes, activePtrs)
}

func initNilStructPointer(
	field reflect.Value,
	at scope,
	v *visitor,
	inheritedSecret bool,
	activeTypes []reflect.Type,
	activePtrs []uintptr,
) error {
	elemType := field.Type().Elem()
	ptrType := field.Type()

	if !v.apply || slices.Contains(activeTypes, elemType) {
		return nil
	}

	if !ptrType.Implements(reflect.TypeFor[Defaulter]()) &&
		!elemType.Implements(reflect.TypeFor[Defaulter]()) {
		return nil
	}

	newVal := reflect.New(elemType)
	ensureEmbeddedPointers(newVal.Elem())
	field.Set(newVal)
	v.markDefaulted(visitOf(newVal))

	if err := recurseDefaults(
		newVal.Elem(),
		at,
		v,
		inheritedSecret,
		activeTypes,
		activePtrs,
	); err != nil {
		return err
	}

	return setDefaults(newVal, at, v, activeTypes, activePtrs)
}

// A promoted SetDefaults must not run twice: the field walk calls the embedded
// struct itself. Unexported embedded fields are skipped, so their promoted
// method runs on target unless the embedded pointer is nil.
func isPromotedSetDefaults(target any) bool {
	val := reflect.ValueOf(target)
	t := val.Type()

	elem := t
	if elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}

	if !declaresPromotedSetDefaults(t, elem) {
		return false
	}

	if elem.Kind() == reflect.Struct {
		if callable, ok := unexportedSetDefaults(reflect.Indirect(val)); ok {
			return !callable
		}
	}

	return true
}

func declaresPromotedSetDefaults(t reflect.Type, elem reflect.Type) bool {
	if cached, ok := promotedDefaults.Load(t); ok {
		promoted, _ := cached.(bool)
		return promoted
	}

	promoted := computePromotedSetDefaults(t, elem)
	promotedDefaults.Store(t, promoted)

	return promoted
}

func computePromotedSetDefaults(t reflect.Type, elem reflect.Type) bool {
	if elem.Kind() == reflect.Struct && elem.Name() == "" {
		return true
	}

	m, ok := t.MethodByName("SetDefaults")
	if !ok {
		return false
	}

	fn := runtime.FuncForPC(m.Func.Pointer())
	if fn == nil {
		return false
	}

	file, _ := fn.FileLine(fn.Entry())

	return strings.Contains(file, "<autogenerated>")
}

// The results report whether the method has a non-nil receiver, then whether
// an unexported embedded field declaring SetDefaults exists.
func unexportedSetDefaults(val reflect.Value) (bool, bool) {
	defaulterType := reflect.TypeFor[Defaulter]()

	for f := range val.Type().Fields() {
		if !f.Anonymous || f.IsExported() {
			continue
		}

		if f.Type.Implements(defaulterType) || reflect.PointerTo(f.Type).Implements(defaulterType) {
			field := val.FieldByIndex(f.Index)

			return field.Kind() != reflect.Pointer || !field.IsNil(), true
		}
	}

	return false, false
}
