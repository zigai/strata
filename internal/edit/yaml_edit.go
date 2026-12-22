package edit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/zigai/strata/internal/keypath"

	"gopkg.in/yaml.v3"

	"github.com/zigai/strata/codec"
)

const (
	defaultYAMLIndent  = 2
	yamlMappingPairLen = 2

	quotedStyles = yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle
	blockStyles  = yaml.LiteralStyle | yaml.FoldedStyle
)

var ErrRootNotMapping = errors.New("root yaml node is not a mapping")

var ErrEmptyEncodedValue = errors.New("encoded value produced an empty document")

// sequenceOffsets holds where each block sequence of the source starts: one
// under a key, from the key's column, and one written on its parent item's
// dash line, from that dash.
type sequenceOffsets struct {
	underKeys map[*yaml.Node]int
	inItems   map[*yaml.Node]int
}

type sequenceLayout struct {
	offsets     sequenceOffsets
	fallback    int
	hasFallback bool
	lines       [][]byte
	shifts      []int
	inserts     map[int][]lineInsert
}

// lineInsert widens the gap before column of a line by spaces.
type lineInsert struct {
	column int
	spaces int
}

type textSpan struct {
	line       int
	start, end int
}

type scalarPosition struct {
	InFlow bool
	IsKey  bool
}

func UpdateYAML(data []byte, parts []string, value any) ([]byte, error) {
	if len(parts) == 0 {
		return nil, keypath.ErrEmpty
	}

	doc, err := parseSingleYAMLDocument(data)
	if err != nil {
		return nil, err
	}

	newValNode, err := yamlValueNode(value)
	if err != nil {
		return nil, err
	}

	if len(doc.Content) == 0 || isYAMLNull(doc.Content[0]) {
		return updateEmptyYAML(data, &doc, parts, newValNode)
	}

	rootMapping := doc.Content[0]
	if rootMapping.Kind != yaml.MappingNode {
		return nil, ErrRootNotMapping
	}

	indent := yamlSourceIndent(doc.Content, data)

	offsets := sequenceOffsets{
		underKeys: make(map[*yaml.Node]int),
		inItems:   make(map[*yaml.Node]int),
	}
	collectSequenceOffsets(&doc, bytes.SplitAfter(data, []byte("\n")), offsets)

	if replaced := replacedNode(rootMapping, parts); replaced != nil {
		detachReplacedMergeSources(rootMapping, replaced, newValNode.Kind)
	}

	if err := updateMappingNode(rootMapping, parts, newValNode); err != nil {
		return nil, err
	}

	hasStart, hasEnd := documentMarkers(data)

	head, foot := detachDocumentComments(&doc, data, hasStart, hasEnd)

	encoded, checked, err := encodeYAMLDocument(&doc, indent)
	if err != nil {
		return nil, err
	}

	encoded = restoreSequenceIndent(encoded, &doc, checked, offsets)
	encoded = wrapDocumentMarkers(encoded, head, foot, hasStart, hasEnd)

	return withLineEndings(encoded, data), nil
}

func DeleteYAML(data []byte, parts []string) ([]byte, error) {
	if len(parts) == 0 {
		return nil, keypath.ErrEmpty
	}

	doc, err := parseSingleYAMLDocument(data)
	if err != nil {
		return nil, err
	}

	if len(doc.Content) == 0 || isYAMLNull(doc.Content[0]) {
		return slices.Clone(data), nil
	}

	rootMapping := doc.Content[0]
	if rootMapping.Kind != yaml.MappingNode {
		return nil, ErrRootNotMapping
	}

	indent := yamlSourceIndent(doc.Content, data)

	offsets := sequenceOffsets{
		underKeys: make(map[*yaml.Node]int),
		inItems:   make(map[*yaml.Node]int),
	}
	collectSequenceOffsets(&doc, bytes.SplitAfter(data, []byte("\n")), offsets)

	changed, err := deleteMappingNode(rootMapping, parts)
	if err != nil {
		return nil, err
	}

	if !changed {
		return slices.Clone(data), nil
	}

	hasStart, hasEnd := documentMarkers(data)

	head, foot := detachDocumentComments(&doc, data, hasStart, hasEnd)

	encoded, checked, err := encodeYAMLDocument(&doc, indent)
	if err != nil {
		return nil, err
	}

	encoded = restoreSequenceIndent(encoded, &doc, checked, offsets)
	encoded = wrapDocumentMarkers(encoded, head, foot, hasStart, hasEnd)

	return withLineEndings(encoded, data), nil
}

func deleteMappingNode(mapping *yaml.Node, parts []string) (bool, error) {
	if len(parts) == 0 {
		return false, nil
	}

	matchIdx := findMatchingKeyIndex(mapping, parts[0])

	if len(parts) == 1 {
		return deleteMappingLeaf(mapping, matchIdx, parts[0]), nil
	}

	if matchIdx == -1 {
		return deleteMergedNestedYAMLEntry(mapping, parts)
	}

	changed, err := deleteNestedYAMLEntry(mapping, matchIdx, parts)
	if err != nil || !changed {
		return changed, err
	}

	if findMatchingKeyIndex(mapping, parts[0]) == -1 {
		if _, inherited := mergedValue(mapping, parts[0], map[*yaml.Node]bool{}); inherited {
			deleteMergedKey(mapping, parts[0])
		}
	}

	return true, nil
}

func deleteMappingLeaf(mapping *yaml.Node, matchIdx int, key string) bool {
	_, inherited := mergedValue(mapping, key, map[*yaml.Node]bool{})
	if matchIdx == -1 && !inherited {
		return false
	}

	if inherited {
		deleteMergedKey(mapping, key)
		return true
	}

	mapping.Content = slices.Delete(mapping.Content, matchIdx, matchIdx+yamlMappingPairLen)

	return true
}

func deleteMergedNestedYAMLEntry(mapping *yaml.Node, parts []string) (bool, error) {
	inherited, found := mergedValue(mapping, parts[0], map[*yaml.Node]bool{})
	if !found || isYAMLNull(inherited) {
		return false, nil
	}

	if inherited.Kind != yaml.MappingNode {
		return false, fmt.Errorf("%w: %q", ErrPathNotMapping, parts[0])
	}

	copied := copyAliasedMapping(inherited)

	changed, err := deleteMappingNode(copied, parts[1:])
	if err != nil || !changed {
		return changed, err
	}

	if len(copied.Content) == 0 {
		deleteMergedKey(mapping, parts[0])
		return true, nil
	}

	mapping.Content = append(mapping.Content, yamlKeyNode(parts[0]), copied)

	return true, nil
}

func deleteMergedKey(mapping *yaml.Node, key string) {
	materializeMerge(mapping)

	if idx := findMatchingKeyIndex(mapping, key); idx != -1 {
		mapping.Content = slices.Delete(mapping.Content, idx, idx+yamlMappingPairLen)
	}
}

// materializeMerge returns the length of the inherited prefix of mapping.Content.
func materializeMerge(mapping *yaml.Node) int {
	var own []*yaml.Node

	seen := make(map[string]bool)

	for i := 0; i+1 < len(mapping.Content); i += yamlMappingPairLen {
		k, v := mapping.Content[i], mapping.Content[i+1]
		if k.ShortTag() == "!!merge" {
			continue
		}

		own = append(own, k, v)
		seen[k.Value] = true
	}

	merged := make([]*yaml.Node, 0, len(own))

	collectMergedEntries(mapping, seen, map[*yaml.Node]bool{}, &merged)
	mapping.Content = slices.Concat(merged, own)

	return len(merged)
}

// replacedNode returns the node an update of parts overwrites in place, or nil.
// Paths through aliases and merges edit copies and overwrite nothing.
func replacedNode(mapping *yaml.Node, parts []string) *yaml.Node {
	idx := findMatchingKeyIndex(mapping, parts[0])
	if idx == -1 {
		return nil
	}

	value := mapping.Content[idx+1]

	switch {
	case len(parts) == 1:
		return value
	case value.Kind == yaml.MappingNode:
		return replacedNode(value, parts[1:])
	default:
		return nil
	}
}

// A merge key must name a mapping, so merges of anchors that the replacement
// discards, or turns into another kind, are expanded first.
func detachReplacedMergeSources(root *yaml.Node, replaced *yaml.Node, newKind yaml.Kind) {
	discarded := make(map[*yaml.Node]bool)
	collectAnchoredNodes(replaced, discarded)

	// A replacing mapping takes over the anchor.
	if newKind == yaml.MappingNode {
		delete(discarded, replaced)
	}

	if len(discarded) == 0 {
		return
	}

	referenced := hasAliasOf(root, replaced, replaced)
	expandMergesOf(root, replaced, discarded)

	if newKind != yaml.MappingNode && referenced && !hasAliasOf(root, replaced, replaced) {
		replaced.Anchor = ""
	}
}

func collectAnchoredNodes(node *yaml.Node, anchored map[*yaml.Node]bool) {
	if node.Anchor != "" {
		anchored[node] = true
	}

	for _, child := range node.Content {
		collectAnchoredNodes(child, anchored)
	}
}

func hasAliasOf(node *yaml.Node, target *yaml.Node, skip *yaml.Node) bool {
	if node == skip {
		return false
	}

	if node.Kind == yaml.AliasNode {
		return node.Alias == target
	}

	return slices.ContainsFunc(node.Content, func(child *yaml.Node) bool {
		return hasAliasOf(child, target, skip)
	})
}

func expandMergesOf(node *yaml.Node, skip *yaml.Node, targets map[*yaml.Node]bool) {
	if node == skip {
		return
	}

	inherited := 0
	if node.Kind == yaml.MappingNode && mergesAny(node, targets) {
		inherited = materializeMerge(node)
	}

	for _, child := range node.Content {
		expandMergesOf(child, skip, targets)
	}

	// Copied values may still alias a discarded anchor.
	inlineAliasesOf(node.Content[:inherited], targets)
}

func mergesAny(mapping *yaml.Node, targets map[*yaml.Node]bool) bool {
	return slices.ContainsFunc(mergeSources(mapping), func(source *yaml.Node) bool {
		for source.Kind == yaml.AliasNode && source.Alias != nil {
			source = source.Alias
		}

		return targets[source]
	})
}

func inlineAliasesOf(nodes []*yaml.Node, targets map[*yaml.Node]bool) {
	for i, node := range nodes {
		if node.Kind == yaml.AliasNode && targets[node.Alias] {
			node = copyAliasedMapping(node.Alias)
			nodes[i] = node
		}

		inlineAliasesOf(node.Content, targets)
	}
}

func collectMergedEntries(
	mapping *yaml.Node,
	seen map[string]bool,
	active map[*yaml.Node]bool,
	out *[]*yaml.Node,
) {
	for _, source := range mergeSources(mapping) {
		collectMergeSource(source, seen, active, out)
	}
}

func collectMergeSource(
	source *yaml.Node,
	seen map[string]bool,
	active map[*yaml.Node]bool,
	out *[]*yaml.Node,
) {
	for source != nil && source.Kind == yaml.AliasNode {
		source = source.Alias
	}

	if source == nil || source.Kind != yaml.MappingNode || active[source] {
		return
	}

	active[source] = true

	for i := 0; i+1 < len(source.Content); i += yamlMappingPairLen {
		k, v := source.Content[i], source.Content[i+1]
		if k.ShortTag() == "!!merge" || seen[k.Value] {
			continue
		}

		seen[k.Value] = true
		*out = append(*out, copyAliasedMapping(k), copyAliasedMapping(v))
	}

	collectMergedEntries(source, seen, active, out)
}

func deleteNestedYAMLEntry(mapping *yaml.Node, matchIdx int, parts []string) (bool, error) {
	vNode := mapping.Content[matchIdx+1]
	if vNode.Kind == yaml.MappingNode {
		changed, err := deleteMappingNode(vNode, parts[1:])
		if err != nil || !changed {
			return changed, err
		}

		if len(vNode.Content) == 0 && vNode.Anchor == "" {
			mapping.Content = slices.Delete(mapping.Content, matchIdx, matchIdx+yamlMappingPairLen)
		}

		return true, nil
	}

	if vNode.Kind == yaml.AliasNode && vNode.Alias != nil {
		return deleteAliasedYAMLEntry(mapping, matchIdx, vNode, parts)
	}

	if isYAMLNull(vNode) {
		return false, nil
	}

	return false, fmt.Errorf("%w: %q", ErrPathNotMapping, parts[0])
}

func deleteAliasedYAMLEntry(
	mapping *yaml.Node,
	matchIdx int,
	vNode *yaml.Node,
	parts []string,
) (bool, error) {
	target := vNode.Alias
	for target.Kind == yaml.AliasNode && target.Alias != nil {
		target = target.Alias
	}

	if isYAMLNull(target) {
		return false, nil
	}

	if target.Kind != yaml.MappingNode {
		return false, fmt.Errorf("%w: %q", ErrPathNotMapping, parts[0])
	}

	copied := copyAliasedMapping(target)

	changed, err := deleteMappingNode(copied, parts[1:])
	if err != nil || !changed {
		return changed, err
	}

	if len(copied.Content) == 0 {
		mapping.Content = slices.Delete(mapping.Content, matchIdx, matchIdx+yamlMappingPairLen)
		return true, nil
	}

	copied.HeadComment = vNode.HeadComment
	copied.LineComment = ""
	copied.FootComment = vNode.FootComment
	keyNode := mapping.Content[matchIdx]
	keyNode.LineComment = strings.TrimSpace(keyNode.LineComment + "\n" + vNode.LineComment)
	mapping.Content[matchIdx+1] = copied

	return true, nil
}

func encodeYAMLDocument(doc *yaml.Node, indent int) ([]byte, *yaml.Node, error) {
	detachMergeTags([]*yaml.Node{doc})
	settleScalarStyles(doc, indent)

	var buf bytes.Buffer

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)

	if err := enc.Encode(doc); err != nil {
		return nil, nil, fmt.Errorf("encode updated yaml: %w", err)
	}

	var checked yaml.Node
	if err := yaml.Unmarshal(buf.Bytes(), &checked); err != nil {
		return nil, nil, fmt.Errorf("%w: updated yaml: %w", codec.ErrMalformed, err)
	}

	// Parsing into nodes accepts invalid merge targets; decoding rejects them.
	var decoded any
	if err := yaml.Unmarshal(buf.Bytes(), &decoded); err != nil {
		return nil, nil, fmt.Errorf("%w: updated yaml: %w", codec.ErrMalformed, err)
	}

	return buf.Bytes(), &checked, nil
}

func isYAMLNull(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null"
}

func updateEmptyYAML(
	data []byte,
	doc *yaml.Node,
	parts []string,
	newVal *yaml.Node,
) ([]byte, error) {
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	if err := updateMappingNode(mapping, parts, newVal); err != nil {
		return nil, err
	}

	encoded, _, err := encodeYAMLDocument(
		&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{mapping}},
		defaultYAMLIndent,
	)
	if err != nil {
		return nil, err
	}

	// The parser drops the comments of a document without content, so the new
	// keys are appended to the original text instead.
	if prefix, ok := withoutNullRoot(data, doc); ok {
		updated := insertBeforeDocumentEnd(prefix, withLineEndings(encoded, data))
		if sameYAML(updated, encoded) {
			return updated, nil
		}
	}

	if len(doc.Content) == 0 {
		return withLineEndings(encoded, data), nil
	}

	null := doc.Content[0]
	mapping.HeadComment = joinComments(null.HeadComment, null.LineComment)
	mapping.FootComment = null.FootComment
	doc.Content[0] = mapping

	hasStart, hasEnd := documentMarkers(data)

	head, foot := detachDocumentComments(doc, data, hasStart, hasEnd)

	encoded, _, err = encodeYAMLDocument(doc, defaultYAMLIndent)
	if err != nil {
		return nil, err
	}

	encoded = wrapDocumentMarkers(encoded, head, foot, hasStart, hasEnd)

	return withLineEndings(encoded, data), nil
}

// The encoder writes neither marker; comments before "---" stay before it and
// a foot comment belongs after "...".
func detachDocumentComments(
	doc *yaml.Node,
	data []byte,
	hasStart bool,
	hasEnd bool,
) (string, string) {
	head := ""
	if hasStart {
		head = leadingCommentsBeforeStart(data)
		if head != "" {
			stripLeadingHeadComment(doc, head)
		}
	}

	foot := doc.FootComment
	if hasEnd {
		doc.FootComment = ""
	}

	return head, foot
}

func leadingCommentsBeforeStart(data []byte) string {
	var (
		kept  []string
		blank bool
	)

	for line := range bytes.SplitAfterSeq(data, []byte("\n")) {
		if isMarkerLine(line, "---") {
			break
		}

		trimmed := strings.TrimSpace(string(line))
		switch {
		case strings.HasPrefix(trimmed, "#"):
			if blank && len(kept) > 0 {
				kept = append(kept, "")
			}

			kept = append(kept, trimmed)
			blank = false
		case trimmed == "":
			blank = true
		}
	}

	return strings.Join(kept, "\n")
}

func stripLeadingHeadComment(doc *yaml.Node, leading string) {
	want := nonEmptyLines(leading)
	if len(want) == 0 {
		return
	}

	for _, node := range leadingHeadNodes(doc) {
		if node.HeadComment == "" {
			continue
		}

		if rest, ok := trimLeadingCommentLines(node.HeadComment, want); ok {
			node.HeadComment = rest
			return
		}
	}
}

func nonEmptyLines(text string) []string {
	var out []string

	for line := range strings.SplitSeq(text, "\n") {
		if line != "" {
			out = append(out, line)
		}
	}

	return out
}

func trimLeadingCommentLines(comment string, want []string) (string, bool) {
	lines := strings.Split(comment, "\n")
	matched := 0
	pos := 0

	for pos < len(lines) && matched < len(want) {
		if lines[pos] == "" {
			pos++
			continue
		}

		if lines[pos] != want[matched] {
			return "", false
		}

		matched++
		pos++
	}

	if matched < len(want) {
		return "", false
	}

	for pos < len(lines) && lines[pos] == "" {
		pos++
	}

	return strings.Join(lines[pos:], "\n"), true
}

func leadingHeadNodes(doc *yaml.Node) []*yaml.Node {
	nodes := []*yaml.Node{doc}
	if len(doc.Content) == 0 {
		return nodes
	}

	root := doc.Content[0]
	nodes = append(nodes, root)

	if len(root.Content) > 0 {
		nodes = append(nodes, root.Content[0])
	}

	return nodes
}

func wrapDocumentMarkers(
	encoded []byte,
	head string,
	foot string,
	hasStart bool,
	hasEnd bool,
) []byte {
	if hasStart {
		prefix := []byte("---\n")
		if head != "" {
			prefix = []byte(head + "\n---\n")
		}

		encoded = slices.Concat(prefix, encoded)
	}

	if hasEnd {
		if len(encoded) > 0 && encoded[len(encoded)-1] != '\n' {
			encoded = append(encoded, '\n')
		}

		encoded = append(encoded, "...\n"...)
		if foot != "" {
			encoded = append(encoded, foot+"\n"...)
		}
	}

	return encoded
}

func documentMarkers(data []byte) (bool, bool) {
	start, end := false, false

	for line := range bytes.SplitAfterSeq(data, []byte("\n")) {
		start = start || isMarkerLine(line, "---")
		end = end || isMarkerLine(line, "...")
	}

	return start, end
}

func isMarkerLine(line []byte, marker string) bool {
	rest, ok := bytes.CutPrefix(line, []byte(marker))

	return ok && (len(rest) == 0 || strings.ContainsRune(" \t\r\n", rune(rest[0])))
}

// insertBeforeDocumentEnd places keys ahead of a "..." marker, which would
// otherwise end the document before them.
func insertBeforeDocumentEnd(text []byte, keys []byte) []byte {
	offset := 0

	for line := range bytes.SplitAfterSeq(text, []byte("\n")) {
		if isMarkerLine(line, "...") {
			return slices.Concat(text[:offset], keys, text[offset:])
		}

		offset += len(line)
	}

	return slices.Concat(text, keys)
}

func joinComments(comments ...string) string {
	var kept []string

	for _, comment := range comments {
		if comment != "" {
			kept = append(kept, comment)
		}
	}

	return strings.Join(kept, "\n")
}

func withoutNullRoot(data []byte, doc *yaml.Node) ([]byte, bool) {
	text := slices.Clone(data)

	if len(doc.Content) > 0 && hasText(doc.Content[0]) {
		var ok bool
		if text, ok = removeScalar(data, doc.Content[0]); !ok {
			return nil, false
		}
	}

	if len(bytes.TrimSpace(text)) == 0 {
		return nil, true
	}

	if !bytes.HasSuffix(text, []byte("\n")) {
		text = append(text, lineEnding(data)...)
	}

	return text, true
}

func hasText(scalar *yaml.Node) bool {
	return scalar.Value != "" || scalar.Anchor != "" || scalar.Style&yaml.TaggedStyle != 0
}

// removeScalar removes a scalar with its anchor and tag, which may sit on the
// lines before its value. Comments between them stay.
func removeScalar(data []byte, scalar *yaml.Node) ([]byte, bool) {
	lines := bytes.SplitAfter(data, []byte("\n"))
	if scalar.Line < 1 || scalar.Line > len(lines) ||
		scalar.Column < 1 || scalar.Column > len(lines[scalar.Line-1])+1 {
		return nil, false
	}

	at := textSpan{line: scalar.Line - 1, start: scalar.Column - 1, end: scalar.Column - 1}

	var spans []textSpan

	for at.end < len(lines[at.line]) && strings.IndexByte("&!", lines[at.line][at.end]) >= 0 {
		line := lines[at.line]

		length := bytes.IndexAny(line[at.end:], " \t\r\n")
		if length < 0 {
			length = len(line) - at.end
		}

		spans = append(spans, textSpan{line: at.line, start: at.end, end: at.end + length})

		at = skipSeparation(lines, at.line, at.end+length)
	}

	if !bytes.HasPrefix(lines[at.line][at.end:], []byte(scalar.Value)) {
		return nil, false
	}

	spans = append(spans, textSpan{line: at.line, start: at.end, end: at.end + len(scalar.Value)})

	for _, span := range slices.Backward(spans) {
		lines[span.line] = removeSpan(lines[span.line], span.start, span.end)
	}

	return bytes.Join(lines, nil), true
}

// skipSeparation moves past the blanks, line breaks, and comments that may
// separate a node's properties from its value.
func skipSeparation(lines [][]byte, line int, column int) textSpan {
	for line < len(lines) {
		text := lines[line]

		switch {
		case column >= len(text) || text[column] == '\r' || text[column] == '\n' ||
			text[column] == '#':
			line, column = line+1, 0
		case text[column] == ' ' || text[column] == '\t':
			column++
		default:
			return textSpan{line: line, start: column, end: column}
		}
	}

	last := len(lines) - 1

	return textSpan{line: last, start: len(lines[last]), end: len(lines[last])}
}

func removeSpan(line []byte, start int, end int) []byte {
	before := bytes.TrimRight(line[:start], " \t")
	after := bytes.TrimLeft(line[end:], " \t")

	joined := slices.Concat(before, after)
	if len(before) > 0 && len(bytes.TrimRight(after, "\r\n")) > 0 {
		joined = slices.Concat(before, []byte(" "), after)
	}

	if len(bytes.TrimSpace(joined)) == 0 {
		return nil
	}

	return joined
}

func sameYAML(updated []byte, want []byte) bool {
	if ensureSingleYAMLDocument(updated) != nil {
		return false
	}

	var got, expected any
	if yaml.Unmarshal(updated, &got) != nil || yaml.Unmarshal(want, &expected) != nil {
		return false
	}

	return reflect.DeepEqual(got, expected)
}

func lineEnding(data []byte) []byte {
	if bytes.Contains(data, []byte("\r\n")) {
		return []byte("\r\n")
	}

	return []byte("\n")
}

func withLineEndings(encoded []byte, source []byte) []byte {
	if !bytes.Contains(source, []byte("\r\n")) {
		return encoded
	}

	// No scalar value depends on the line break style.
	return bytes.ReplaceAll(encoded, []byte("\n"), []byte("\r\n"))
}

func restoreSequenceIndent(
	encoded []byte,
	doc *yaml.Node,
	out *yaml.Node,
	offsets sequenceOffsets,
) []byte {
	if len(offsets.underKeys) == 0 && len(offsets.inItems) == 0 {
		return encoded
	}

	// The encoder indents every block sequence under a key by the mapping step,
	// and one on an item's dash line by a single space. Each one moves back to
	// its offset in the source, and a new one under a key to the offset most of
	// the source uses.
	if out == nil {
		return encoded
	}

	counts := make(map[int]int)
	for _, offset := range offsets.underKeys {
		counts[offset]++
	}

	fallback, hasFallback := mostCommon(counts)
	lines := bytes.SplitAfter(encoded, []byte("\n"))
	layout := sequenceLayout{
		offsets:     offsets,
		fallback:    fallback,
		hasFallback: hasFallback,
		lines:       lines,
		shifts:      make([]int, len(lines)+1),
		inserts:     make(map[int][]lineInsert),
	}
	layout.walk(doc, out, len(layout.lines))

	restored, ok := layout.apply()
	if !ok {
		return encoded
	}

	if bytes.Equal(restored, encoded) {
		return encoded
	}

	if !sameYAML(restored, encoded) {
		return encoded
	}

	return restored
}

func collectSequenceOffsets(node *yaml.Node, source [][]byte, offsets sequenceOffsets) {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			// A sequence's own position is its first dash; its first item may be
			// an inner sequence that starts further right.
			if isBlockSequence(value) && value.Line > key.Line {
				offsets.underKeys[value] = value.Column - key.Column
			}
		}
	}

	if isBlockSequence(node) {
		for _, item := range node.Content {
			if isBlockSequence(item) && onDashLine(source, item, node.Column) {
				offsets.inItems[item] = item.Column - node.Column
			}
		}
	}

	for _, child := range node.Content {
		collectSequenceOffsets(child, source, offsets)
	}
}

// onDashLine reports whether item starts on the line of the dash, at column,
// that introduces it.
func onDashLine(source [][]byte, item *yaml.Node, column int) bool {
	if item.Line < 1 || item.Line > len(source) {
		return false
	}

	line := source[item.Line-1]

	return column < item.Column && column <= len(line) && line[column-1] == '-' &&
		len(bytes.Trim(line[column:item.Column-1], " ")) == 0
}

func isBlockSequence(node *yaml.Node) bool {
	return node.Kind == yaml.SequenceNode && node.Style&yaml.FlowStyle == 0 && len(node.Content) > 0
}

func mostCommon(counts map[int]int) (int, bool) {
	best, bestCount := 0, 0

	for value, count := range counts {
		if count > bestCount || count == bestCount && value < best {
			best, bestCount = value, count
		}
	}

	return best, bestCount > 0
}

func (l *sequenceLayout) walk(node *yaml.Node, out *yaml.Node, end int) {
	if node.Kind != out.Kind || len(node.Content) != len(out.Content) {
		return
	}

	step := 1
	if node.Kind == yaml.MappingNode {
		step = 2
	}

	for i := 0; i < len(node.Content); i += step {
		childEnd := end
		if i+step < len(out.Content) {
			childEnd = out.Content[i+step].Line - 1
		}

		if node.Kind == yaml.MappingNode {
			l.entry(node.Content[i+1], out.Content[i], out.Content[i+1], childEnd)
			l.walk(node.Content[i+1], out.Content[i+1], childEnd)
		} else {
			l.item(node, node.Content[i], out, out.Content[i], childEnd)
			l.walk(node.Content[i], out.Content[i], childEnd)
		}
	}
}

func (l *sequenceLayout) item(
	sequence *yaml.Node,
	item *yaml.Node,
	outSequence *yaml.Node,
	outItem *yaml.Node,
	end int,
) {
	want, ok := l.offsets.inItems[item]
	if !ok || !isBlockSequence(sequence) || !isBlockSequence(outItem) ||
		!onDashLine(l.lines, outItem, outSequence.Column) {
		return
	}

	// The encoder writes the narrowest gap, so the source's is never narrower.
	shift := want - (outItem.Column - outSequence.Column)
	if shift <= 0 {
		return
	}

	l.inserts[outItem.Line] = append(
		l.inserts[outItem.Line],
		lineInsert{column: outItem.Column, spaces: shift},
	)

	// The item's further lines are indented past the dash that introduces it.
	for line := outItem.Line + 1; line <= end && line <= len(l.lines); line++ {
		if leadingSpaces(l.lines[line-1]) > outSequence.Column-1 {
			l.shifts[line] += shift
		}
	}
}

func (l *sequenceLayout) entry(value *yaml.Node, outKey *yaml.Node, outValue *yaml.Node, end int) {
	want, ok := l.offsets.underKeys[value]
	if !ok {
		want, ok = l.fallback, l.hasFallback
	}

	if !ok || !isBlockSequence(outValue) || outValue.Line <= outKey.Line {
		return
	}

	shift := want - (outValue.Column - outKey.Column)

	if shift == 0 {
		return
	}

	// Only lines indented past the key belong to its value; a comment at the
	// key's column heads the next key.
	for line := outValue.Line; line <= end && line <= len(l.lines); line++ {
		if leadingSpaces(l.lines[line-1]) > outKey.Column-1 {
			l.shifts[line] += shift
		}
	}
}

func (l *sequenceLayout) apply() ([]byte, bool) {
	shifted := make([][]byte, len(l.lines))

	for index, line := range l.lines {
		line, ok := insertSpaces(line, l.inserts[index+1])
		if !ok {
			return nil, false
		}

		shift := l.shifts[index+1]

		switch {
		case shift == 0 || len(bytes.TrimSpace(line)) == 0:
			shifted[index] = line
		case shift > 0:
			shifted[index] = slices.Concat(bytes.Repeat([]byte(" "), shift), line)
		case leadingSpaces(line) >= -shift:
			shifted[index] = line[-shift:]
		default:
			return nil, false
		}
	}

	return bytes.Join(shifted, nil), true
}

// insertSpaces applies inserts from the rightmost column, so each column still
// refers to the line as encoded.
func insertSpaces(line []byte, inserts []lineInsert) ([]byte, bool) {
	sorted := slices.SortedFunc(slices.Values(inserts), func(a, b lineInsert) int {
		return b.column - a.column
	})

	for _, insert := range sorted {
		at := insert.column - 1
		if at > len(line) {
			return nil, false
		}

		line = slices.Concat(line[:at], bytes.Repeat([]byte(" "), insert.spaces), line[at:])
	}

	return line, true
}

func leadingSpaces(line []byte) int {
	return len(line) - len(bytes.TrimLeft(line, " "))
}

func yamlSourceIndent(content []*yaml.Node, data []byte) int {
	counts := make(map[int]int)
	collectMappingColumns(content, 1, counts)
	// A step of one is a tab, which the encoder cannot emit as indentation, and a
	// step wider than the document is not an indentation at all. Map iteration is
	// unordered, so a tie is broken toward the narrower step.
	best, bestCount := 0, 0

	for step, count := range counts {
		if step <= 1 || step > len(data) {
			continue
		}

		if count > bestCount || (count == bestCount && best != 0 && step < best) {
			best, bestCount = step, count
		}
	}

	if best == 0 {
		return defaultYAMLIndent
	}

	return best
}

// yaml.v3 writes an explicit merge tag back out as "!!merge <<". Only merge
// keys lose the tag; a quoted "<<" is an ordinary string key and keeps its type.
func detachMergeTags(nodes []*yaml.Node) {
	for _, node := range nodes {
		if node == nil {
			continue
		}

		if node.Tag == "!!merge" {
			node.Tag = ""
			node.Style = 0
		}

		detachMergeTags(node.Content)
	}
}

func collectMappingColumns(nodes []*yaml.Node, parentCol int, counts map[int]int) {
	for _, node := range nodes {
		if node == nil {
			continue
		}

		if node.Kind != yaml.MappingNode {
			collectMappingColumns(node.Content, parentCol, counts)

			continue
		}

		// A block mapping's position is that of its anchor or tag when it has
		// one, so its first key gives the indentation. A flow mapping sets none.
		if node.Style&yaml.FlowStyle != 0 || len(node.Content) == 0 {
			collectMappingColumns(node.Content, parentCol, counts)

			continue
		}

		column := node.Content[0].Column
		if parentCol > 0 && column > parentCol {
			counts[column-parentCol]++
		}

		collectMappingColumns(node.Content, column, counts)
	}
}

func ensureSingleYAMLDocument(data []byte) error {
	_, err := parseSingleYAMLDocument(data)
	return err
}

func parseSingleYAMLDocument(data []byte) (yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))

	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return yaml.Node{}, nil
		}

		return yaml.Node{}, fmt.Errorf("parse yaml ast: %w", err)
	}

	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return yaml.Node{}, codec.ErrMultipleDocuments
	}

	if err := checkYAMLDuplicateKeys(&doc); err != nil {
		return yaml.Node{}, err
	}

	return doc, nil
}

func checkYAMLDuplicateKeys(node *yaml.Node) error {
	if node == nil {
		return nil
	}

	if node.Kind == yaml.MappingNode {
		seen := make(map[string]int, len(node.Content)/yamlMappingPairLen)

		for i := 0; i+1 < len(node.Content); i += yamlMappingPairLen {
			key := node.Content[i]
			for key.Kind == yaml.AliasNode && key.Alias != nil {
				key = key.Alias
			}

			if key.Kind != yaml.ScalarNode || key.ShortTag() == "!!merge" {
				continue
			}

			if prevLine, dup := seen[key.Value]; dup {
				return fmt.Errorf(
					"%w: duplicate key %q at line %d (already defined at line %d)",
					codec.ErrMalformed,
					key.Value,
					key.Line,
					prevLine,
				)
			}

			seen[key.Value] = key.Line
		}
	}

	for _, child := range node.Content {
		if err := checkYAMLDuplicateKeys(child); err != nil {
			return err
		}
	}

	return nil
}

func updateMappingNode(mapping *yaml.Node, parts []string, newVal *yaml.Node) error {
	if len(parts) == 0 {
		return nil
	}

	currentKey := parts[0]
	isLeaf := len(parts) == 1

	if matchIdx := findMatchingKeyIndex(mapping, currentKey); matchIdx != -1 {
		return updateExistingEntry(mapping, matchIdx, parts, newVal)
	}

	// yaml.v3 rejects a mapping holding both a merge key and a literal "<<" key,
	// so expand merges first before adding the literal key.
	if currentKey == "<<" && len(mergeSources(mapping)) > 0 {
		materializeMerge(mapping)
	}

	kNode := yamlKeyNode(currentKey)

	if isLeaf {
		mapping.Content = append(mapping.Content, kNode, newVal)
		return nil
	}

	// A mapping inherited through a merge key is copied in whole, so the edit
	// overrides one key and the inherited siblings survive.
	subMap := &yaml.Node{Kind: yaml.MappingNode}

	inherited, found := mergedValue(mapping, currentKey, map[*yaml.Node]bool{})

	switch {
	case !found || inherited.Kind == yaml.ScalarNode && inherited.ShortTag() == "!!null":
	case inherited.Kind == yaml.MappingNode:
		subMap = copyAliasedMapping(inherited)
	default:
		return fmt.Errorf("%w: %q", ErrPathNotMapping, currentKey)
	}

	mapping.Content = append(mapping.Content, kNode, subMap)

	return updateMappingNode(subMap, parts[1:], newVal)
}

func updateExistingEntry(
	mapping *yaml.Node,
	matchIdx int,
	parts []string,
	newVal *yaml.Node,
) error {
	currentKey := parts[0]
	isLeaf := len(parts) == 1

	vNode := mapping.Content[matchIdx+1]

	if isLeaf {
		newVal.HeadComment = vNode.HeadComment
		newVal.LineComment = vNode.LineComment
		newVal.FootComment = vNode.FootComment
		newVal.Anchor = vNode.Anchor
		mapping.Content[matchIdx+1] = newVal

		return nil
	}

	if vNode.Kind == yaml.MappingNode {
		return updateMappingNode(vNode, parts[1:], newVal)
	}

	// NB: an aliased mapping's entries are copied into a new mapping and an
	// aliased null becomes a fresh mapping, leaving the anchor target untouched.
	if vNode.Kind == yaml.AliasNode && vNode.Alias != nil {
		target := vNode.Alias
		for target.Kind == yaml.AliasNode && target.Alias != nil {
			target = target.Alias
		}

		var newMap *yaml.Node

		switch {
		case target.Kind == yaml.MappingNode:
			newMap = copyAliasedMapping(target)
		case isYAMLNull(target):
			newMap = &yaml.Node{Kind: yaml.MappingNode}
		}

		if newMap != nil {
			newMap.HeadComment = vNode.HeadComment
			newMap.LineComment = ""
			newMap.FootComment = vNode.FootComment
			keyNode := mapping.Content[matchIdx]
			keyNode.LineComment = strings.TrimSpace(keyNode.LineComment + "\n" + vNode.LineComment)
			mapping.Content[matchIdx+1] = newMap

			return updateMappingNode(newMap, parts[1:], newVal)
		}
	}

	if vNode.Kind != yaml.ScalarNode || vNode.ShortTag() != "!!null" {
		return fmt.Errorf("%w: %q", ErrPathNotMapping, currentKey)
	}

	// A null becomes a mapping that keeps its anchor, as a replaced leaf
	// does, so an alias of it still names a node.
	newMap := &yaml.Node{Kind: yaml.MappingNode, Anchor: vNode.Anchor}
	mapping.Content[matchIdx+1] = newMap

	return updateMappingNode(newMap, parts[1:], newVal)
}

// Merge precedence is own keys before merges, then earlier sequence entries
// before later ones.
func mergedValue(mapping *yaml.Node, key string, seen map[*yaml.Node]bool) (*yaml.Node, bool) {
	for _, source := range mergeSources(mapping) {
		found, ok := inheritedValue(source, key, seen)
		if !ok {
			continue
		}

		for found.Kind == yaml.AliasNode && found.Alias != nil {
			found = found.Alias
		}

		return found, true
	}

	return nil, false
}

func inheritedValue(source *yaml.Node, key string, seen map[*yaml.Node]bool) (*yaml.Node, bool) {
	if source.Kind == yaml.AliasNode {
		source = source.Alias
	}

	if source == nil || source.Kind != yaml.MappingNode || seen[source] {
		return nil, false
	}

	seen[source] = true

	if idx := findMatchingKeyIndex(source, key); idx != -1 {
		return source.Content[idx+1], true
	}

	for _, next := range mergeSources(source) {
		if found, ok := inheritedValue(next, key, seen); ok {
			return found, true
		}
	}

	return nil, false
}

func mergeSources(mapping *yaml.Node) []*yaml.Node {
	var sources []*yaml.Node

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].ShortTag() != "!!merge" {
			continue
		}

		if value := mapping.Content[i+1]; value.Kind == yaml.SequenceNode {
			sources = append(sources, value.Content...)
		} else {
			sources = append(sources, value)
		}
	}

	return sources
}

// The copy defines no anchors: re-declaring one would redirect later aliases
// to the edited copy. Its aliases still name the original anchors.
func copyAliasedMapping(mapping *yaml.Node) *yaml.Node {
	clone := cloneYAMLNode(mapping)
	dropAnchors(clone)

	return clone
}

func dropAnchors(node *yaml.Node) {
	node.Anchor = ""
	for _, child := range node.Content {
		dropAnchors(child)
	}
}

func yamlKeyNode(key string) *yaml.Node {
	node := &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: key,
	}
	if key == "<<" {
		node.Style = yaml.DoubleQuotedStyle
	}

	return node
}

func findMatchingKeyIndex(mapping *yaml.Node, key string) int {
	for i := 0; i < len(mapping.Content)-1; i += 2 {
		if mapping.Content[i].ShortTag() == "!!merge" {
			continue
		}

		if mapping.Content[i].Value == key {
			return i
		}
	}

	return -1
}

func cloneYAMLNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}

	clone := &yaml.Node{
		Kind:        node.Kind,
		Style:       node.Style,
		Tag:         node.Tag,
		Value:       node.Value,
		Anchor:      node.Anchor,
		Alias:       node.Alias,
		HeadComment: node.HeadComment,
		LineComment: node.LineComment,
		FootComment: node.FootComment,
	}

	if len(node.Content) > 0 {
		clone.Content = make([]*yaml.Node, len(node.Content))
		for i, child := range node.Content {
			clone.Content[i] = cloneYAMLNode(child)
		}
	}

	return clone
}

// yaml.v3 drops a leading line break when it round-trips a multi-line string,
// so strings never pass through the encoder text. settleScalarStyles picks
// a style that preserves the value.
func yamlValueNode(value any) (*yaml.Node, error) {
	if node := scalarYAMLNode(value); node != nil {
		return node, nil
	}

	valBytes, err := codec.NewYAML().Encode(value)
	if err != nil {
		return nil, fmt.Errorf("marshal value to yaml: %w", err)
	}

	var newValDoc yaml.Node

	if err := yaml.Unmarshal(valBytes, &newValDoc); err != nil {
		return nil, fmt.Errorf("parse encoded value: %w", err)
	}

	if len(newValDoc.Content) == 0 {
		return nil, fmt.Errorf(
			"%w: encoding %T produced an empty document",
			ErrEmptyEncodedValue,
			value,
		)
	}

	return newValDoc.Content[0], nil
}

func scalarYAMLNode(value any) *yaml.Node {
	switch v := value.(type) {
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(v)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(v, 10)}
	case int32:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatInt(int64(v), 10),
		}
	case int16:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatInt(int64(v), 10),
		}
	case int8:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatInt(int64(v), 10),
		}
	default:
		return unsignedOrFloatYAMLNode(value)
	}
}

func unsignedOrFloatYAMLNode(value any) *yaml.Node {
	switch v := value.(type) {
	case uint:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatUint(uint64(v), 10),
		}
	case uint64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatUint(v, 10)}
	case uint32:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatUint(uint64(v), 10),
		}
	case uint16:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatUint(uint64(v), 10),
		}
	case uint8:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!int",
			Value: strconv.FormatUint(uint64(v), 10),
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return &yaml.Node{
				Kind:  yaml.ScalarNode,
				Tag:   "!!float",
				Value: strconv.FormatFloat(v, 'g', -1, 64),
			}
		}
	case float32:
		f := float64(v)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			return &yaml.Node{
				Kind:  yaml.ScalarNode,
				Tag:   "!!float",
				Value: strconv.FormatFloat(f, 'g', -1, 32),
			}
		}
	}

	return nil
}

// yaml.v3 changes empty nulls in flow collections or keys into empty strings.
// Some block scalars also gain or lose line breaks. Rewrite those scalars into
// a style that preserves their value, probing the whole document in batches.
func settleScalarStyles(doc *yaml.Node, indent int) {
	var blocks []*yaml.Node

	collectBlockScalars(doc, scalarPosition{InFlow: false, IsKey: false}, &blocks)

	changed := changedBlockScalars(blocks, false, indent)
	if len(changed) == 0 {
		return
	}

	stillChanged := make(map[*yaml.Node]bool)
	for _, node := range changedBlockScalars(changed, true, indent) {
		stillChanged[node] = true
	}

	for _, node := range changed {
		style := yaml.LiteralStyle
		if stillChanged[node] {
			style = yaml.DoubleQuotedStyle
		}

		node.Style = node.Style&^blockStyles | style
	}
}

func collectBlockScalars(node *yaml.Node, position scalarPosition, blocks *[]*yaml.Node) {
	switch node.Kind {
	case yaml.ScalarNode:
		if collectBlockScalar(node, position) {
			*blocks = append(*blocks, node)
		}
	case yaml.MappingNode:
		position.InFlow = position.InFlow || node.Style&yaml.FlowStyle != 0
		for i, child := range node.Content {
			collectBlockScalars(
				child,
				scalarPosition{InFlow: position.InFlow, IsKey: i%2 == 0},
				blocks,
			)
		}
	case yaml.DocumentNode, yaml.SequenceNode:
		position.InFlow = position.InFlow || node.Style&yaml.FlowStyle != 0
		for _, child := range node.Content {
			collectBlockScalars(
				child,
				scalarPosition{InFlow: position.InFlow, IsKey: false},
				blocks,
			)
		}
	case yaml.AliasNode:
	}
}

func collectBlockScalar(node *yaml.Node, position scalarPosition) bool {
	if node.Value == "" && node.Style&quotedStyles == 0 && node.ShortTag() == "!!null" {
		if position.InFlow || position.IsKey {
			node.Value = "null"
		}

		return false
	}

	// The encoder writes a multi-line scalar with no style as a literal block.
	block := node.Style&blockStyles != 0 ||
		node.Style&quotedStyles == 0 && strings.Contains(node.Value, "\n")

	return !position.InFlow && block
}

func changedBlockScalars(nodes []*yaml.Node, literal bool, indent int) []*yaml.Node {
	if len(nodes) == 0 {
		return nil
	}

	probe := &yaml.Node{Kind: yaml.MappingNode}

	for i, node := range nodes {
		style := node.Style
		if literal {
			style = yaml.LiteralStyle
		}

		probe.Content = append(probe.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(i)},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: node.Tag, Style: style, Value: node.Value},
		)
	}

	back, ok := roundTripYAML(probe, indent)
	if !ok || len(back.Content) != len(probe.Content) {
		if len(nodes) == 1 {
			return nodes
		}

		var changed []*yaml.Node
		for _, node := range nodes {
			changed = append(changed, changedBlockScalars([]*yaml.Node{node}, literal, indent)...)
		}

		return changed
	}

	var changed []*yaml.Node

	for i, node := range nodes {
		if back.Content[2*i+1].Value != node.Value {
			changed = append(changed, node)
		}
	}

	return changed
}

func roundTripYAML(mapping *yaml.Node, indent int) (*yaml.Node, bool) {
	var buf bytes.Buffer

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)

	if enc.Encode(mapping) != nil || enc.Close() != nil {
		return nil, false
	}

	var back yaml.Node
	if yaml.Unmarshal(buf.Bytes(), &back) != nil || len(back.Content) != 1 ||
		back.Content[0].Kind != yaml.MappingNode {
		return nil, false
	}

	return back.Content[0], true
}
