package origins

import (
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/pelletier/go-toml/v2"
)

// TOML values are rendered from decoded values, rather than the original text.
func readTOML(data []byte, emit func(Record)) bool {
	var document map[string]any

	if err := toml.Unmarshal(data, &document); err != nil || len(document) == 0 {
		return false
	}

	walkTOMLValue(document, "", emit)

	return true
}

func walkTOMLValue(value any, key jsontext.Pointer, emit func(Record)) {
	if document, ok := value.(map[string]any); ok && len(document) > 0 {
		for _, name := range slices.Sorted(maps.Keys(document)) {
			walkTOMLValue(document[name], key.AppendToken(name), emit)
		}

		return
	}

	_, isMapping := value.(map[string]any)
	emit(
		Record{
			Key:        key,
			Line:       0,
			RawValue:   formatTOMLRawValue(value),
			IsMapping:  isMapping,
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
			walkTOMLValue(item, key.AppendToken(strconv.Itoa(index)), emit)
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
