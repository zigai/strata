package clone_test

import (
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/zigai/strata/internal/clone"
)

type node struct {
	Next   *node
	Shared *int
	Other  *int
	Items  []int
	Any    any
}

func TestValueSharesNoReferences(t *testing.T) {
	t.Parallel()

	shared := 1
	src := &node{Shared: &shared, Other: &shared, Items: []int{1}, Any: map[string]int{"a": 1}}
	src.Next = src

	got := clone.Value(src)

	gotAny, ok := got.Any.(map[string]int)
	if !ok {
		t.Fatalf("copied Any = %T, want map[string]int", got.Any)
	}

	*got.Shared = 2
	got.Items[0] = 2
	gotAny["a"] = 2

	if srcAny, _ := src.Any.(map[string]int); shared != 1 || src.Items[0] != 1 || srcAny["a"] != 1 {
		t.Fatalf("writing the copy changed the source: %d %v %v", shared, src.Items, src.Any)
	}

	if got == src || got.Next != got {
		t.Fatal("the cycle does not point back at the copy")
	}

	if got.Shared != got.Other {
		t.Fatal("two pointers to one value became two values")
	}
}

func TestValueCopiesValuesBehindUnexportedFields(t *testing.T) {
	t.Parallel()

	type holder struct {
		ptr *int
		any any
	}

	hidden := 1
	boxed := 1
	got := clone.Value(holder{ptr: &hidden, any: &boxed})

	*got.ptr = 2

	gotBoxed, ok := got.any.(*int)
	if !ok {
		t.Fatalf("copied any = %T, want *int", got.any)
	}

	*gotBoxed = 2

	if hidden != 1 || boxed != 1 {
		t.Fatalf("writing the copy changed the source: ptr=%d any=%d", hidden, boxed)
	}
}

func TestValueKeepsSharedIdentities(t *testing.T) {
	t.Parallel()

	type config struct {
		At   time.Time
		Kind reflect.Type
		at   time.Time
		kind any
	}

	loc := time.FixedZone("test", 3600)
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, loc)
	kind := reflect.TypeFor[int]()

	got := clone.Value(config{At: at, Kind: kind, at: at, kind: kind})

	if got.At.Location() != loc || got.at.Location() != loc || !got.At.Equal(at) {
		t.Fatalf("time location was copied: %v %v", got.At, got.at)
	}

	if got.Kind != kind || got.kind != kind {
		t.Fatalf("reflect.Type identity lost: %v %v", got.Kind, got.kind)
	}
}

func TestValueKeepsOverlappingSliceViewsShared(t *testing.T) {
	t.Parallel()

	type views struct{ Short, Long, Tail []int }

	backing := []int{1, 2, 3}
	got := clone.Value(views{Short: backing[:1], Long: backing[:2], Tail: backing[1:]})

	got.Short[0] = 10
	got.Long[1] = 20

	if got.Long[0] != 10 || got.Tail[0] != 20 {
		t.Fatalf("views became independent: %+v", got)
	}

	if len(got.Short) != 1 || len(got.Long) != 2 || len(got.Tail) != 2 ||
		cap(got.Short) != 3 || cap(got.Tail) != 2 {
		t.Fatalf("view bounds changed: %+v", got)
	}

	if backing[0] != 1 || backing[1] != 2 {
		t.Fatalf("writing the copy changed the source: %v", backing)
	}
}

func TestValueCopiesSliceCycles(t *testing.T) {
	t.Parallel()

	src := make([]any, 1)
	src[0] = src

	got := clone.Value(src)

	inner, ok := got[0].([]any)
	if !ok || &inner[0] != &got[0] {
		t.Fatal("the slice cycle does not point back at the copy")
	}

	if &got[0] == &src[0] {
		t.Fatal("the copy shares the source's backing array")
	}
}

func TestValueKeepsSharedSlicesShared(t *testing.T) {
	t.Parallel()

	type pair struct{ A, B []int }

	items := []int{1}
	got := clone.Value(pair{A: items, B: items})

	got.A[0] = 2

	if got.B[0] != 2 || items[0] != 1 {
		t.Fatalf(
			"got.B = %v, source = %v; want one copied slice shared by both fields",
			got.B,
			items,
		)
	}
}

type encapsulated struct {
	items []int
	byKey map[string]int
}

func TestValueCopiesStorageHeldByUnexportedFields(t *testing.T) {
	t.Parallel()

	type config struct {
		N    *big.Int
		Held encapsulated
	}

	src := config{
		N:    big.NewInt(1),
		Held: encapsulated{items: []int{1}, byKey: map[string]int{"a": 1}},
	}
	got := clone.Value(src)

	if _, ok := got.N.SetString("2", 10); !ok {
		t.Fatal("SetString failed")
	}

	got.Held.items[0] = 2
	got.Held.byKey["a"] = 2

	if src.N.Int64() != 1 || src.Held.items[0] != 1 || src.Held.byKey["a"] != 1 {
		t.Fatalf("writing the copy changed the source: N=%v held=%+v", src.N, src.Held)
	}
}

func TestValueKeepsZeroSizedElementSliceBounds(t *testing.T) {
	t.Parallel()

	tests := map[string][]struct{}{
		"spare capacity":      make([]struct{}, 2, 5),
		"empty with capacity": make([]struct{}, 0, 3),
		"empty":               {},
		"nil":                 nil,
	}

	for name, src := range tests {
		got := clone.Value(src)

		if (got == nil) != (src == nil) || len(got) != len(src) || cap(got) != cap(src) {
			t.Errorf("%s: got nil=%t len=%d cap=%d, want nil=%t len=%d cap=%d",
				name, got == nil, len(got), cap(got), src == nil, len(src), cap(src))
		}
	}

	arrays := clone.Value(make([][0]int, 0, 4))
	if arrays == nil || len(arrays) != 0 || cap(arrays) != 4 {
		t.Errorf("zero-length arrays: got nil=%t len=%d cap=%d, want nil=false len=0 cap=4",
			arrays == nil, len(arrays), cap(arrays))
	}
}

func TestValueCopiesPointerMapKeys(t *testing.T) {
	t.Parallel()

	k := 10
	src := map[*int]string{&k: "v"}
	got := clone.Value(src)

	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}

	for ck, v := range got {
		if ck == &k {
			t.Fatalf("cloned map shares pointer key %p with source", ck)
		}

		if *ck != 10 || v != "v" {
			t.Fatalf("cloned map entry = (%d, %q), want (10, \"v\")", *ck, v)
		}
	}
}
