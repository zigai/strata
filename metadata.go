package strata

import (
	"encoding/json/jsontext"
	"path/filepath"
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

// Metadata holds read-only provenance from a load: which files were merged,
// where each resolved key came from, and any unknown file keys.
//
// A Metadata is safe for concurrent use, and all methods tolerate a nil
// receiver so a caller may treat a missing Metadata as an empty one without a
// nil check. Use [Recorder] (received by [WithContribution] or created with
// [NewRecorder]) to record origins.
type Metadata struct {
	origins     map[jsontext.Pointer]Origin
	history     map[jsontext.Pointer][]Origin
	order       []jsontext.Pointer
	children    map[jsontext.Pointer]map[jsontext.Pointer]struct{}
	nulls       map[jsontext.Pointer]bool
	secrets     map[jsontext.Pointer]secretScope
	secretKeys  *keyTree
	activeFiles []string
	unknown     []UnknownKey
	//exhaustruct:optional
	mu sync.RWMutex
}

type secretScope uint8

// Recorder records configuration provenance into a [Metadata].
//
// A Recorder is passed to [WithContribution] callbacks and can be constructed
// directly with [NewRecorder] in tests. It is safe for concurrent use, and all
// methods tolerate a nil receiver.
type Recorder struct {
	meta *Metadata
}

// NewRecorder returns a Recorder backed by an empty [Metadata].
func NewRecorder() *Recorder {
	return &Recorder{meta: newMetadata()}
}

// Metadata returns the read-only [Metadata] backing this Recorder, or nil for
// a nil receiver.
func (r *Recorder) Metadata() *Metadata {
	if r == nil {
		return nil
	}

	return r.meta
}

// Record stores the origin for a configuration key.
//
// An existing entry for the same key is replaced, preserving the prior origin
// in [Metadata.History]. Tokens that name declared fields are spelled as the
// target type declares them, as [Metadata.Where] matches them; map entries keep
// their exact spelling. An origin marked [Origin.IsSecret] marks the key
// secret, and its raw value is stored as "[REDACTED]". An entry of a map keyed
// by [Secret] is recorded under the map's own key. An origin whose key is
// malformed is ignored. A nil receiver is a no-op.
func (r *Recorder) Record(origin Origin) {
	if r == nil || r.meta == nil {
		return
	}

	key, err := keypath.Parse(origin.Key)
	if err != nil {
		return
	}

	r.meta.record(key, origin, true)
}

// RecordSecret marks a configuration key as secret, ensuring any origin
// recorded for that key or below it has its raw value redacted. A malformed key
// is ignored. A nil receiver is a no-op.
func (r *Recorder) RecordSecret(dotted string) {
	if r == nil || r.meta == nil {
		return
	}

	r.meta.recordSecret(dotted)
}

// RecordActiveFile records a configuration file that contributed to the result.
//
// Paths are kept in first-seen order, and a repeated path is ignored. A nil
// receiver is a no-op.
func (r *Recorder) RecordActiveFile(path string) {
	if r == nil || r.meta == nil {
		return
	}

	r.meta.recordActiveFile(path)
}

func newMetadata() *Metadata {
	return &Metadata{
		origins:     make(map[jsontext.Pointer]Origin),
		history:     nil,
		order:       nil,
		children:    nil,
		nulls:       nil,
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

// History returns every origin recorded for a dotted key in ascending
// precedence order, ending with the winning origin returned by
// [Metadata.Where]. Keys match with the same rules as [Metadata.Where].
// The returned slice is a copy owned by the caller, or nil when the key has
// no recorded origin or the receiver is nil.
func (m *Metadata) History(dotted string) []Origin {
	key, err := keypath.Parse(dotted)
	if m == nil || err != nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	matched := key

	origin, ok := m.origins[key]
	if !ok {
		matched = m.secretKeys.canonical(key)

		origin, ok = m.origins[matched]
		if !ok {
			return nil
		}
	}

	prior := m.history[matched]
	out := make([]Origin, 0, len(prior)+1)
	out = append(out, prior...)
	out = append(out, origin)

	return out
}

// ResolvePath resolves path against the directory of the configuration file
// that supplied key, using [Metadata.Where] and [Origin.ResolvePath]. An
// empty, absolute, or non-file-sourced path is returned unchanged. A nil
// receiver returns path unchanged.
func (m *Metadata) ResolvePath(key string, path string) string {
	if m == nil || path == "" || filepath.IsAbs(path) {
		return path
	}

	origin, ok := m.Where(key)
	if !ok {
		return path
	}

	return origin.ResolvePath(path)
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

func (m *Metadata) recordSecret(dotted string) {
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
			m.redactHistoryLocked(recordedKey)
		}
	}
}

func (m *Metadata) recordActiveFile(path string) {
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

func (m *Metadata) record(key jsontext.Pointer, origin Origin, replace bool) {
	m.recordEntry(key, origin, replace, false)
}

func (m *Metadata) recordEntry(key jsontext.Pointer, origin Origin, replace bool, isNull bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.initMapsLocked()

	key = m.secretKeys.canonical(key)
	if prefix, ok := m.secretKeys.secretMapPrefix(key); ok {
		// A null entry does not null the map that stands for it.
		key, isNull = prefix, false
		origin.IsSecret = true
	}

	origin.Key = keypath.Format(key)

	if origin.IsSecret {
		m.markSecret(secretValue, key)
	}

	if m.isSecretLocked(key) {
		origin.RawValue = "[REDACTED]"
		origin.IsSecret = true
	}

	m.removeNullAncestorsLocked(key)

	if replace {
		m.removeDescendantsLocked(key)
	}

	if isNull {
		if m.nulls == nil {
			m.nulls = make(map[jsontext.Pointer]bool)
		}

		m.nulls[key] = true
	} else {
		delete(m.nulls, key)
	}

	if prev, exists := m.origins[key]; !exists {
		m.order = append(m.order, key)
		m.indexAncestorsLocked(key)
	} else {
		if origin.IsSecret {
			prev.RawValue = "[REDACTED]"
			prev.IsSecret = true

			m.redactHistoryLocked(key)
		}

		if m.history == nil {
			m.history = make(map[jsontext.Pointer][]Origin)
		}

		m.history[key] = append(m.history[key], prev)
	}

	m.origins[key] = origin
}

func (m *Metadata) removeNullAncestorsLocked(key jsontext.Pointer) {
	if len(m.nulls) == 0 {
		return
	}

	removed := false

	for parent := key.Parent(); parent != ""; parent = parent.Parent() {
		if !m.nulls[parent] {
			continue
		}

		delete(m.nulls, parent)
		delete(m.origins, parent)
		delete(m.history, parent)

		removed = true
	}

	if removed {
		m.order = slices.DeleteFunc(m.order, func(recorded jsontext.Pointer) bool {
			_, exists := m.origins[recorded]
			return !exists
		})
	}
}

func (m *Metadata) redactHistoryLocked(key jsontext.Pointer) {
	entries := m.history[key]
	for i := range entries {
		entries[i].RawValue = "[REDACTED]"
		entries[i].IsSecret = true
	}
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
			delete(m.history, child)
			delete(m.nulls, child)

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
