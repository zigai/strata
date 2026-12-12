package strata

import (
	"encoding/json/jsontext"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/zigai/strata/internal/keypath"
)

const (
	secretValue secretScope = iota + 1
	secretSubtree
)

// Metadata records which files were merged, and where each resolved key came
// from.
//
// A Metadata is safe for concurrent use, and its zero value is ready to record
// into. Origins are reachable only through its methods, so the mutex covers
// every access.
//
// All methods tolerate a nil receiver. A caller may therefore treat a missing
// Metadata as an empty one without a nil check.
type Metadata struct {
	origins     map[jsontext.Pointer]Origin
	order       []jsontext.Pointer
	children    map[jsontext.Pointer]map[jsontext.Pointer]struct{}
	secrets     map[jsontext.Pointer]secretScope
	secretKeys  *keyTree
	activeFiles []string
	unknown     []UnknownKey
	//exhaustruct:optional
	mu sync.RWMutex
}

type secretScope uint8

// NewMetadata returns an empty Metadata ready to record into. The zero value is
// equally usable.
func NewMetadata() *Metadata {
	return &Metadata{
		origins:     make(map[jsontext.Pointer]Origin),
		order:       nil,
		children:    nil,
		secrets:     nil,
		secretKeys:  nil,
		activeFiles: make([]string, 0),
		unknown:     nil,
	}
}

// Where returns the origin recorded for a dotted configuration key, such as
// "db.port". A literal dot or backslash inside one key is escaped as \. or
// \\, so `labels.a\.b` names the entry "a.b" under labels.
//
// An exactly recorded key matches first. Otherwise each token that names a
// declared field may differ in surrounding whitespace, letter case, and
// underscores, so "dbHost" finds "db_host"; a token that matches several
// fields that way matches none. Map and inline map entries match only
// exactly. The boolean reports whether the key is known; a malformed key
// is never known. A nil receiver returns false.
func (m *Metadata) Where(dotted string) (Origin, bool) {
	key, err := keypath.Parse(dotted)
	if m == nil || err != nil {
		return Origin{Key: "", Source: "", Path: "", Line: 0, RawValue: "", IsSecret: false}, false
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if origin, ok := m.origins[key]; ok {
		return origin, true
	}

	if origin, ok := m.origins[m.secretKeys.canonical(key)]; ok {
		return origin, true
	}

	return Origin{Key: "", Source: "", Path: "", Line: 0, RawValue: "", IsSecret: false}, false
}

// Record stores the origin for a configuration key.
//
// An existing entry for the same key is replaced, so a Metadata always
// describes the layer whose value won. Tokens that name declared fields are
// spelled as the target type declares them, as [Metadata.Where] matches them;
// map entries keep their exact spelling. An origin marked [Origin.IsSecret]
// marks the key secret, and its raw value is stored as "[REDACTED]". An origin
// whose key is malformed is ignored. A nil receiver is a no-op.
func (m *Metadata) Record(origin Origin) {
	key, err := keypath.Parse(origin.Key)
	if m == nil || err != nil {
		return
	}

	m.record(key, origin, true)
}

// RecordSecret marks a configuration key as secret, ensuring any origin recorded
// for that key or below it has its raw value redacted. A malformed key is
// ignored.
func (m *Metadata) RecordSecret(dotted string) {
	key, err := keypath.Parse(dotted)
	if m == nil || err != nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.initMapsLocked()
	m.markSecret(secretSubtree, key)

	for recordedKey, origin := range m.origins {
		if m.isSecretLocked(recordedKey) {
			origin.RawValue = "[REDACTED]"
			origin.IsSecret = true
			m.origins[recordedKey] = origin
		}
	}
}

// RecordActiveFile records a configuration file that contributed to the result.
//
// Paths are kept in first-seen order, and a repeated path is ignored. A nil
// receiver is a no-op.
func (m *Metadata) RecordActiveFile(path string) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if slices.Contains(m.activeFiles, path) {
		return
	}

	m.activeFiles = append(m.activeFiles, path)
}

// ActiveFiles returns the configuration files that contributed to the result, in
// first-seen order.
//
// The returned slice is a copy owned by the caller. Modifying it does not affect
// the Metadata. A nil receiver returns nil.
func (m *Metadata) ActiveFiles() []string {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return slices.Clone(m.activeFiles)
}

// Origins returns the origin of every resolved key in struct declaration order.
//
// It is the whole of what [Metadata.Where] answers one key at a time, for a
// caller that prints the effective configuration. The returned slice is a copy
// owned by the caller. A nil receiver returns nil.
func (m *Metadata) Origins() []Origin {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	origins := make([]Origin, 0, len(m.origins))
	for _, key := range m.order {
		origins = append(origins, m.origins[key])
	}

	return origins
}

// UnknownKeys returns the keys configuration files set that the target type
// does not declare, in the order they were read.
//
// These keys have no effect on the result, and are usually typos. Report them
// as warnings, or use [WithStrict] to fail the load instead. The returned slice
// is a copy owned by the caller. A nil receiver returns nil.
func (m *Metadata) UnknownKeys() []UnknownKey {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return slices.Clone(m.unknown)
}

// NewConfigError builds a [ConfigError] for a key that failed validation,
// attaching the origin already recorded for that key when there is one.
//
// The raw input and the responsible layer come from the recorded origin, so a
// validator states which key failed and nothing else. Reporting a value the
// configuration never supplied is not expressible, and the diagnostic cannot
// disagree with the provenance it describes.
//
// The returned error unwraps to err, so callers keep working with [errors.Is].
// A nil receiver still produces a usable error, without origin context.
func (m *Metadata) NewConfigError(key string, err error) *ConfigError {
	var origin Origin

	if m != nil {
		origin, _ = m.Where(key)
	}

	return &ConfigError{
		Key:    key,
		Err:    err,
		Origin: origin,
	}
}

func (m *Metadata) record(key jsontext.Pointer, origin Origin, replace bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.initMapsLocked()

	key = m.secretKeys.canonical(key)
	origin.Key = keypath.Format(key)

	if origin.IsSecret {
		m.markSecret(secretValue, key)
	}

	if m.isSecretLocked(key) {
		origin.RawValue = "[REDACTED]"
		origin.IsSecret = true
	}

	if replace {
		m.removeDescendantsLocked(key)
	}

	if _, exists := m.origins[key]; !exists {
		m.order = append(m.order, key)
		m.indexAncestorsLocked(key)
	}

	m.origins[key] = origin
}

func (m *Metadata) indexAncestorsLocked(key jsontext.Pointer) {
	for child := key; child != ""; {
		parent := child.Parent()
		if parent == "" {
			return
		}

		if m.children == nil {
			m.children = make(map[jsontext.Pointer]map[jsontext.Pointer]struct{})
		}

		direct, hadParent := m.children[parent]
		if !hadParent {
			direct = make(map[jsontext.Pointer]struct{})
			m.children[parent] = direct
		}

		direct[child] = struct{}{}

		if hadParent {
			return
		}

		child = parent
	}
}

func (m *Metadata) removeDescendantsLocked(key jsontext.Pointer) {
	if len(m.children) == 0 {
		return
	}

	if !m.deleteSubtreeLocked(key) {
		return
	}

	m.order = slices.DeleteFunc(m.order, func(recorded jsontext.Pointer) bool {
		_, exists := m.origins[recorded]
		return !exists
	})
}

func (m *Metadata) deleteSubtreeLocked(parent jsontext.Pointer) bool {
	direct := m.children[parent]
	if len(direct) == 0 {
		return false
	}

	delete(m.children, parent)

	removed := false

	for child := range direct {
		if _, exists := m.origins[child]; exists {
			delete(m.origins, child)

			removed = true
		}

		if m.deleteSubtreeLocked(child) {
			removed = true
		}
	}

	return removed
}

// orderBy sorts origins by the declaration order of ranks; a key below a
// declared key, such as a map entry, ranks with its nearest declared parent.
func (m *Metadata) orderBy(ranks map[jsontext.Pointer]int) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.order) <= 1 {
		return
	}

	fallback := len(ranks)
	rankOf := func(key jsontext.Pointer) int {
		for current := key; current != ""; current = current.Parent() {
			if rank, ok := ranks[current]; ok {
				return rank
			}
		}

		return fallback
	}

	sorted := true
	prev := rankOf(m.order[0])

	for i := 1; i < len(m.order); i++ {
		next := rankOf(m.order[i])
		if next < prev {
			sorted = false
			break
		}

		prev = next
	}

	if sorted {
		return
	}

	orderRanks := make(map[jsontext.Pointer]int, len(m.order))
	for _, key := range m.order {
		orderRanks[key] = rankOf(key)
	}

	sort.SliceStable(
		m.order,
		func(i, j int) bool { return orderRanks[m.order[i]] < orderRanks[m.order[j]] },
	)
}

func (m *Metadata) initMapsLocked() {
	if m.origins == nil {
		m.origins = make(map[jsontext.Pointer]Origin)
	}
}

func (m *Metadata) isSecretLocked(key jsontext.Pointer) bool {
	if m.secretKeys.secret(key) {
		return true
	}

	if len(m.secrets) == 0 {
		return false
	}

	if m.secrets[key] != 0 {
		return true
	}

	for current := key; current != ""; {
		current = current.Parent()
		if m.secrets[current] == secretSubtree {
			return true
		}
	}

	return false
}

func (m *Metadata) markSecret(scope secretScope, key jsontext.Pointer) {
	if m.secrets == nil {
		m.secrets = make(map[jsontext.Pointer]secretScope)
	}

	key = m.secretKeys.canonical(key)
	m.secrets[key] = max(m.secrets[key], scope)
}

func foldKey(token string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(token), "_", ""))
}

func (m *Metadata) recordUnknown(unknown UnknownKey) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.unknown = append(m.unknown, unknown)
}
