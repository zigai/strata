package origins

import (
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

type tomlLineIndexer struct {
	parser      *unstable.Parser
	lines       map[jsontext.Pointer]int
	arrayCounts map[jsontext.Pointer]int
}

// TOMLLines maps each key path in a TOML document to its 1-based line number.
func TOMLLines(data []byte) map[jsontext.Pointer]int {
	var parser unstable.Parser
	parser.Reset(data)

	indexer := &tomlLineIndexer{
		parser:      &parser,
		lines:       make(map[jsontext.Pointer]int),
		arrayCounts: make(map[jsontext.Pointer]int),
	}

	var currentPrefix jsontext.Pointer

	for parser.NextExpression() {
		expr := parser.Expression()
		//nolint:exhaustive // top-level TOML expressions are Table, ArrayTable, and KeyValue
		switch expr.Kind {
		case unstable.Table:
			currentPrefix = indexer.indexTable(expr)
		case unstable.ArrayTable:
			currentPrefix = indexer.indexArrayTable(expr)
		case unstable.KeyValue:
			indexer.indexKeyValue(expr, currentPrefix)
		}
	}

	if parser.Error() != nil {
		return nil
	}

	return indexer.lines
}

func (t *tomlLineIndexer) indexTable(expr *unstable.Node) jsontext.Pointer {
	line := t.nodeLine(expr.Child())
	prefix := t.resolveTableKey(expr.Key(), false, line)

	if line > 0 {
		t.lines[prefix] = line
	}

	return prefix
}

func (t *tomlLineIndexer) indexArrayTable(expr *unstable.Node) jsontext.Pointer {
	line := t.nodeLine(expr.Child())
	arrayKey := t.resolveTableKey(expr.Key(), true, line)
	index := t.arrayCounts[arrayKey]
	t.arrayCounts[arrayKey] = index + 1

	elemKey := arrayKey.AppendToken(strconv.Itoa(index))
	if line > 0 {
		if _, exists := t.lines[arrayKey]; !exists {
			t.lines[arrayKey] = line
		}

		t.lines[elemKey] = line
	}

	return elemKey
}

func (t *tomlLineIndexer) resolveTableKey(
	iter unstable.Iterator,
	isArrayTable bool,
	line int,
) jsontext.Pointer {
	var prefix jsontext.Pointer

	for iter.Next() {
		prefix = prefix.AppendToken(string(iter.Node().Data))
		if line > 0 {
			if _, exists := t.lines[prefix]; !exists {
				t.lines[prefix] = line
			}
		}

		if iter.IsLast() && isArrayTable {
			break
		}

		if count, ok := t.arrayCounts[prefix]; ok && count > 0 {
			prefix = prefix.AppendToken(strconv.Itoa(count - 1))
		}
	}

	return prefix
}

func (t *tomlLineIndexer) indexKeyValue(expr *unstable.Node, prefix jsontext.Pointer) {
	key := prefix
	keyIter := expr.Key()

	var (
		firstKey *unstable.Node
		parts    []string
	)

	for keyIter.Next() {
		node := keyIter.Node()
		if firstKey == nil {
			firstKey = node
		}

		parts = append(parts, string(node.Data))
	}

	line := t.nodeLine(firstKey)
	if line == 0 {
		line = t.nodeLine(expr)
	}

	for index, part := range parts {
		key = key.AppendToken(part)

		if line <= 0 {
			continue
		}

		if index == len(parts)-1 {
			t.lines[key] = line
		} else if _, exists := t.lines[key]; !exists {
			t.lines[key] = line
		}
	}

	t.indexValue(expr.Value(), key)
}

func (t *tomlLineIndexer) indexValue(node *unstable.Node, key jsontext.Pointer) {
	if !node.Valid() {
		return
	}

	//nolint:exhaustive // only inline tables and arrays hold nested keyed/indexed positions
	switch node.Kind {
	case unstable.InlineTable:
		children := node.Children()
		for children.Next() {
			child := children.Node()
			if child.Kind == unstable.KeyValue {
				t.indexKeyValue(child, key)
			}
		}
	case unstable.Array:
		children := node.Children()
		for index := 0; children.Next(); {
			child := children.Node()
			if child.Kind == unstable.Comment {
				continue
			}

			elemKey := key.AppendToken(strconv.Itoa(index))
			if line := t.nodeLine(child); line > 0 {
				t.lines[elemKey] = line
			}

			t.indexValue(child, elemKey)

			index++
		}
	}
}

func (t *tomlLineIndexer) nodeLine(node *unstable.Node) int {
	if !node.Valid() || node.Raw.Length == 0 {
		return 0
	}

	return t.parser.Shape(node.Raw).Start.Line
}

// TOML values are rendered from decoded values, rather than the original text.
func readTOML(data []byte, emit func(Record)) bool {
	var document map[string]any

	if err := toml.Unmarshal(data, &document); err != nil || len(document) == 0 {
		return false
	}

	walkTOMLValue(document, "", TOMLLines(data), emit)

	return true
}

func walkTOMLValue(
	value any,
	key jsontext.Pointer,
	lines map[jsontext.Pointer]int,
	emit func(Record),
) {
	if document, ok := value.(map[string]any); ok && len(document) > 0 {
		for _, name := range slices.Sorted(maps.Keys(document)) {
			walkTOMLValue(document[name], key.AppendToken(name), lines, emit)
		}

		return
	}

	_, isMapping := value.(map[string]any)
	emit(
		Record{
			Key:        key,
			Line:       lines[key],
			RawValue:   formatTOMLRawValue(value),
			IsMapping:  isMapping,
			IsNull:     false,
			IsTemplate: false,
		},
	)

	items, ok := value.([]any)
	if !ok {
		return
	}

	for index, item := range items {
		switch item.(type) {
		case map[string]any, []any:
			walkTOMLValue(item, key.AppendToken(strconv.Itoa(index)), lines, emit)
		}
	}
}

func formatTOMLRawValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", value)
	}
}
