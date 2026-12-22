package strata

import (
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/zigai/strata/internal/layout"
)

const (
	suggestionLengthPerEdit = 5
	redactedToken           = "[REDACTED]"
)

const (
	plainToken tokenRole = iota
	secretMapKey
	secretInlineKey
)

var (
	keyTrees sync.Map // reflect.Type -> *keyTree

	formatTagNames = [...]string{"toml", "yaml", "json"}
	jsonKeyFolder  = strings.NewReplacer("_", "", "-", "")
)

// UnknownKey is a key a configuration file set that the target type does not
// declare, usually a typo.
//
// Origin locates it; Origin.Key is the key as the file wrote it. The value is
// never kept, because a misspelled key may well hold a secret. Suggestion is the
// declared key it most resembles, or empty when none is close.
type UnknownKey struct {
	Origin

	Suggestion string
}

type tokenRole uint8

// A nil children map accepts any key below this node. rest receives the keys
// of an inline map: every token no child claims.
type keyNode struct {
	children     map[string]*keyNode
	excluded     map[string]map[string]bool
	jsonFolded   map[string]string
	restExcluded map[string]bool
	element      *keyNode
	rest         *keyNode
	secret       bool
	// secretKey marks a map keyed by secrets, secretRest an inline map that is.
	secretKey  bool
	secretRest bool
}

type keyTree struct {
	root  *keyNode
	names []jsontext.Pointer
	ranks map[jsontext.Pointer]int
}

// String formats the unknown key and its did-you-mean suggestion, when present.
func (k UnknownKey) String() string {
	if k.Suggestion != "" {
		return fmt.Sprintf(`unknown key %q (did you mean %q?)`, k.Key, k.Suggestion)
	}

	return fmt.Sprintf(`unknown key %q`, k.Key)
}

// KeyName returns a field's strata key token for validator tag-name hooks.
// It returns an empty string for a field excluded with a "-" tag.
func KeyName(field reflect.StructField) string {
	name := layout.FieldKey(field)
	if name == "-" {
		return ""
	}

	return name
}

func keyTreeFor(typ reflect.Type) *keyTree {
	if cached, ok := keyTrees.Load(typ); ok {
		tree, _ := cached.(*keyTree)
		return tree
	}

	tree := &keyTree{root: keyNodeFor(typ, make(map[reflect.Type]*keyNode)), names: nil, ranks: nil}
	tree.collectNames(typ, "", nil)

	tree.ranks = make(map[jsontext.Pointer]int, len(tree.names))
	for i, name := range tree.names {
		tree.ranks[name] = i
	}

	keyTrees.Store(typ, tree)

	return tree
}

func keyNodeFor(typ reflect.Type, nodes map[reflect.Type]*keyNode) *keyNode {
	typ = derefFieldType(typ)
	if node, exists := nodes[typ]; exists {
		return node
	}

	node := &keyNode{
		children:     nil,
		excluded:     nil,
		jsonFolded:   nil,
		restExcluded: nil,
		element:      nil,
		rest:         nil,
		secret:       false,
		secretKey:    false,
		secretRest:   false,
	}
	nodes[typ] = node

	if typ.Kind() == reflect.Map || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
		node.element = keyNodeFor(typ.Elem(), nodes)
		if typ.Kind() == reflect.Map && layout.IsSecretType(typ.Key()) {
			node.secret = true
			node.secretKey = true
		}
	} else if layout.IsNestedStructType(typ) {
		populateStructKeyNode(node, typ, nodes)
	}

	return node
}

func populateStructKeyNode(node *keyNode, typ reflect.Type, nodes map[reflect.Type]*keyNode) {
	structLayout := layout.Of(typ)

	node.children = make(map[string]*keyNode, len(structLayout.Fields))
	for _, field := range structLayout.Fields {
		node.children[field.Key] = withSecret(
			keyNodeFor(field.Member.Field.Type, nodes),
			field.Secret,
		)
		recordFieldFormatRules(node, field)
	}

	if rest := structLayout.Rest; rest != nil {
		node.rest = withSecret(keyNodeFor(rest.Member.Field.Type.Elem(), nodes), rest.Secret)
		node.secretRest = layout.IsSecretType(rest.Member.Field.Type.Key())
		recordRestFormatRules(node, rest.Member.Field)
	}
}

func recordFieldFormatRules(node *keyNode, field layout.Field) {
	tag := field.Member.Field.Tag
	for _, format := range formatTagNames {
		raw := tag.Get(format)
		if raw == "-" {
			if node.excluded == nil {
				node.excluded = make(map[string]map[string]bool)
			}

			if node.excluded[format] == nil {
				node.excluded[format] = make(map[string]bool)
			}

			node.excluded[format][field.Key] = true

			continue
		}

		if format == "json" {
			_, options, _ := strings.Cut(raw, ",")
			if slices.Contains(strings.Split(options, ","), "case:ignore") {
				if node.jsonFolded == nil {
					node.jsonFolded = make(map[string]string)
				}

				node.jsonFolded[foldJSONKey(field.Key)] = field.Key
			}
		}
	}
}

func recordRestFormatRules(node *keyNode, field reflect.StructField) {
	for _, format := range formatTagNames {
		if field.Tag.Get(format) == "-" {
			if node.restExcluded == nil {
				node.restExcluded = make(map[string]bool)
			}

			node.restExcluded[format] = true
		}
	}
}

func foldJSONKey(name string) string {
	return strings.ToLower(jsonKeyFolder.Replace(name))
}

func withSecret(node *keyNode, secret bool) *keyNode {
	if !secret {
		return node
	}

	return &keyNode{
		children:     node.children,
		excluded:     node.excluded,
		jsonFolded:   node.jsonFolded,
		restExcluded: node.restExcluded,
		element:      node.element,
		rest:         node.rest,
		secret:       true,
		secretKey:    node.secretKey,
		secretRest:   node.secretRest,
	}
}

func (t *keyTree) collectNames(typ reflect.Type, prefix jsontext.Pointer, active []reflect.Type) {
	typ = derefFieldType(typ)
	if slices.Contains(active, typ) || !layout.IsNestedStructType(typ) {
		return
	}

	active = append(active, typ)

	for _, field := range layout.Of(typ).Fields {
		key := prefix.AppendToken(field.Key)
		t.names = append(t.names, key)
		t.collectNames(field.Member.Field.Type, key, active)
	}
}

func derefFieldType(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	return typ
}

// step follows one token: a declared key, an inline map entry, or an element
// of a map or sequence. A node that accepts any key returns itself.
func (node *keyNode) step(token string) (*keyNode, bool) {
	if node.element != nil {
		return node.element, true
	}

	if node.children == nil {
		return node, true
	}

	if child, ok := node.children[token]; ok {
		return child, true
	}

	if node.rest != nil {
		return node.rest, true
	}

	return nil, false
}

// follow steps through one token as loosely as any format or query matches it,
// so that no spelling of a field hides the secret keys below it.
func (node *keyNode) follow(token string) (*keyNode, tokenRole) {
	switch {
	case node == nil:
		return nil, plainToken
	case node.element != nil:
		if node.secretKey {
			return node.element, secretMapKey
		}

		return node.element, plainToken
	case node.children == nil:
		return node, plainToken
	}

	if child, ok := node.children[token]; ok {
		return child, plainToken
	}

	if declared, ok := node.jsonFolded[foldJSONKey(token)]; ok {
		return node.children[declared], plainToken
	}

	if _, child := node.namedChild(token); child != nil {
		return child, plainToken
	}

	if node.secretRest {
		return node.rest, secretInlineKey
	}

	return node.rest, plainToken
}

func (t *keyTree) roles(key jsontext.Pointer) iter.Seq2[string, tokenRole] {
	return func(yield func(string, tokenRole) bool) {
		var node *keyNode
		if t != nil {
			node = t.root
		}

		for token := range key.Tokens() {
			next, role := node.follow(token)
			if !yield(token, role) {
				return
			}

			node = next
		}
	}
}

// redactKey replaces every token of key that is itself a secret.
func (t *keyTree) redactKey(key jsontext.Pointer) jsontext.Pointer {
	var redacted jsontext.Pointer

	for token, role := range t.roles(key) {
		if role != plainToken {
			token = redactedToken
		}

		redacted = redacted.AppendToken(token)
	}

	return redacted
}

// secretMapPrefix returns the key that stands for every entry of the outermost
// secret-keyed map key runs through: the map itself, or for an inline map,
// which has no key of its own, a redacted entry.
func (t *keyTree) secretMapPrefix(key jsontext.Pointer) (jsontext.Pointer, bool) {
	var prefix jsontext.Pointer

	for token, role := range t.roles(key) {
		switch role {
		case secretMapKey:
			return prefix, true
		case secretInlineKey:
			return prefix.AppendToken(redactedToken), true
		case plainToken:
			prefix = prefix.AppendToken(token)
		}
	}

	return "", false
}

// repeatsSecretMap reports whether key collapses to a secret-keyed map that
// seen already holds, and adds the map to seen.
func (t *keyTree) repeatsSecretMap(key jsontext.Pointer, seen map[jsontext.Pointer]bool) bool {
	prefix, ok := t.secretMapPrefix(key)
	if !ok {
		return false
	}

	repeated := seen[prefix]
	seen[prefix] = true

	return repeated
}

func (node *keyNode) stepForFormat(token string, format string) (*keyNode, string, bool, bool) {
	if node.element != nil {
		return node.element, token, true, false
	}

	if node.children == nil {
		return node, token, true, false
	}

	restAllowed := node.rest != nil && !node.restExcluded[format]

	if child, ok := node.children[token]; ok {
		if node.excluded[format][token] {
			if restAllowed {
				return node.rest, token, true, false
			}

			return nil, "", false, true
		}

		return child, token, true, false
	}

	if format == "json" && node.jsonFolded != nil {
		if declared, ok := node.jsonFolded[foldJSONKey(token)]; ok {
			return node.children[declared], declared, true, false
		}
	}

	if restAllowed {
		return node.rest, token, true, false
	}

	return nil, "", false, false
}

func (t *keyTree) resolveForFormat(
	key jsontext.Pointer,
	format string,
) (jsontext.Pointer, bool, bool) {
	if !key.IsValid() {
		return "", false, false
	}

	node := t.root

	var resolved jsontext.Pointer

	free := false
	for token := range key.Tokens() {
		if free {
			resolved = resolved.AppendToken(token)
			continue
		}

		next, spelled, ok, excluded := node.stepForFormat(token, format)
		if excluded {
			return "", false, true
		}

		if !ok {
			return "", false, false
		}

		resolved = resolved.AppendToken(spelled)

		if next == node && node.children == nil {
			free = true
			continue
		}

		node = next
	}

	return resolved, true, false
}

func (t *keyTree) known(key jsontext.Pointer) bool {
	if !key.IsValid() {
		return false
	}

	node := t.root
	for token := range key.Tokens() {
		next, ok := node.step(token)
		if !ok {
			return false
		}

		if next == node && node.children == nil {
			return true
		}

		node = next
	}

	return true
}

func (t *keyTree) secret(key jsontext.Pointer) bool {
	if t == nil || !key.IsValid() {
		return false
	}

	node := t.root
	for token := range key.Tokens() {
		if node.secret {
			return true
		}

		next, ok := node.step(token)
		if !ok {
			return false
		}

		if next == node && node.children == nil {
			break
		}

		node = next
	}

	return node.containsSecret(make(map[*keyNode]bool))
}

func (t *keyTree) declared(key jsontext.Pointer) bool {
	if t == nil {
		return false
	}

	node := t.root
	for token := range key.Tokens() {
		if node.children == nil {
			return false
		}

		next, ok := node.children[token]
		if !ok {
			return false
		}

		node = next
	}

	return true
}

// namedChild matches token against the declared keys exactly first, then
// ignoring surrounding whitespace, case, and underscores, and returns the
// declared spelling. A token that loosely matches several keys matches none.
// Under an inline map only exact matches count, since any other token is a key
// of that map.
func (node *keyNode) namedChild(token string) (string, *keyNode) {
	if child, found := node.children[token]; found {
		return token, child
	}

	if node.rest != nil {
		return "", nil
	}

	var (
		matchName  string
		matchChild *keyNode
	)

	folded := foldKey(token)
	for name, child := range node.children {
		if foldKey(name) != folded {
			continue
		}

		if matchChild != nil {
			return "", nil
		}

		matchName, matchChild = name, child
	}

	return matchName, matchChild
}

// canonical spells the declared struct keys in key the way the target type
// declares them. Map keys, inline map entries, sequence indexes, and anything
// the type does not declare keep their exact spelling.
func (t *keyTree) canonical(key jsontext.Pointer) jsontext.Pointer {
	var node *keyNode
	if t != nil {
		node = t.root
	}

	var canonical jsontext.Pointer

	for token := range key.Tokens() {
		spelled := token

		switch {
		case node == nil:
		case node.element != nil:
			node = node.element
		case node.children == nil:
			node = nil
		default:
			name, child := node.namedChild(token)
			if child != nil {
				spelled = name
				node = child
			} else {
				node = node.rest
			}
		}

		canonical = canonical.AppendToken(spelled)
	}

	return canonical
}

func (node *keyNode) containsSecret(visited map[*keyNode]bool) bool {
	if node == nil || visited[node] {
		return false
	}

	if node.secret {
		return true
	}

	visited[node] = true
	if node.element.containsSecret(visited) || node.rest.containsSecret(visited) {
		return true
	}

	for _, child := range node.children {
		if child.containsSecret(visited) {
			return true
		}
	}

	return false
}

func (t *keyTree) suggest(key jsontext.Pointer) jsontext.Pointer {
	target := strings.ToLower(string(key))
	limit := 1 + len(target)/suggestionLengthPerEdit

	var best jsontext.Pointer

	bestDistance := limit + 1

	for _, name := range t.names {
		if d := editDistance(target, strings.ToLower(string(name))); d < bestDistance {
			best, bestDistance = name, d
		}
	}

	return best
}

// editDistance is the optimal string alignment distance between a and b: the
// number of insertions, deletions, substitutions, and adjacent transpositions
// that turn one into the other. A transposition counts once, so "prot" is one
// edit from "port".
func editDistance(a string, b string) int {
	ra, rb := []rune(a), []rune(b)

	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)

	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(ra); i++ {
		cur[0] = i

		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}

			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)

			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}

		prev2, prev, cur = prev, cur, prev2
	}

	return prev[len(rb)]
}
