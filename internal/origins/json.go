package origins

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
)

type jsonEntry struct {
	name   string
	line   int
	offset int64
	raw    jsontext.Value
}

// Decoding a number into any routes it through float64 and loses digits.
// Read the original JSON text directly to preserve values such as 9007199254740993.
func readJSON(data []byte, emit func(Record)) bool {
	var root jsontext.Value
	if err := json.Unmarshal(data, &root); err != nil || root.Kind() != '{' {
		return false
	}

	start := int64(len(data) - len(bytes.TrimLeft(data, " \t\r\n")))
	walkJSONObject(data, start, root, "", emit)

	return true
}

func walkJSONObject(
	document []byte,
	baseOffset int64,
	raw jsontext.Value,
	prefix jsontext.Pointer,
	emit func(Record),
) {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.ReadToken(); err != nil {
		return
	}

	var entries []jsonEntry

	for decoder.PeekKind() != jsontext.KindEndObject {
		token, err := decoder.ReadToken()
		if err != nil {
			return
		}

		name := token.String()
		keyLine := lineAtOffset(document, baseOffset+decoder.InputOffset())

		value, err := decoder.ReadValue()
		if err != nil {
			return
		}

		end := decoder.InputOffset()
		start := end - int64(len(value))
		entries = append(entries, jsonEntry{
			name:   name,
			line:   keyLine,
			offset: baseOffset + start,
			raw:    raw[start:end],
		})
	}

	slices.SortFunc(entries, func(a, b jsonEntry) int {
		return cmp.Compare(a.name, b.name)
	})

	for _, entry := range entries {
		walkJSONValue(
			document,
			entry.offset,
			entry.line,
			entry.raw,
			prefix.AppendToken(entry.name),
			emit,
		)
	}
}

func walkJSONValue(
	document []byte,
	offset int64,
	line int,
	raw jsontext.Value,
	key jsontext.Pointer,
	emit func(Record),
) {
	if isJSONObject(raw) && hasJSONMembers(raw) {
		walkJSONObject(document, offset, raw, key, emit)
		return
	}

	trimmed := bytes.TrimSpace(raw)
	emit(Record{
		Key:        key,
		Line:       line,
		RawValue:   renderJSONValue(raw),
		IsMapping:  isJSONObject(raw),
		IsNull:     raw.Kind() == 'n',
		IsTemplate: false,
	})

	if len(trimmed) == 0 || trimmed[0] != '[' {
		return
	}

	walkJSONArray(document, offset, raw, key, emit)
}

func walkJSONArray(
	document []byte,
	baseOffset int64,
	raw jsontext.Value,
	prefix jsontext.Pointer,
	emit func(Record),
) {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.ReadToken(); err != nil {
		return
	}

	for index := 0; decoder.PeekKind() != jsontext.KindEndArray; index++ {
		item, err := decoder.ReadValue()
		if err != nil {
			return
		}

		end := decoder.InputOffset()
		start := end - int64(len(item))
		slice := raw[start:end]
		trimmed := bytes.TrimSpace(slice)

		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			itemOffset := baseOffset + start
			itemLine := lineAtOffset(document, itemOffset)
			walkJSONValue(
				document,
				itemOffset,
				itemLine,
				slice,
				prefix.AppendToken(strconv.Itoa(index)),
				emit,
			)
		}
	}
}

func hasJSONMembers(raw jsontext.Value) bool {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.ReadToken(); err != nil {
		return false
	}

	return decoder.PeekKind() != jsontext.KindEndObject
}

func lineAtOffset(document []byte, offset int64) int {
	if offset < 0 {
		offset = 0
	}

	if offset > int64(len(document)) {
		offset = int64(len(document))
	}

	return 1 + bytes.Count(document[:offset], []byte("\n"))
}

func renderJSONValue(raw jsontext.Value) string {
	trimmed := bytes.TrimSpace(raw)

	if len(trimmed) > 0 && trimmed[0] == '"' {
		var value string

		if err := json.Unmarshal(trimmed, &value); err == nil {
			return value
		}
	}

	return string(trimmed)
}

func isJSONObject(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)

	return len(trimmed) > 0 && trimmed[0] == '{'
}
