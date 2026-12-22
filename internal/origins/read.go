package origins

import (
	"encoding/json/jsontext"
	"strings"
)

type Record struct {
	Key jsontext.Pointer

	// Line is the 1-based line number where the key was defined, or 0 when unavailable.
	Line int

	RawValue string

	// IsMapping reports that the key holds an empty mapping, which merges with
	// existing children rather than replacing them.
	IsMapping bool

	// IsNull reports that the key holds an explicit null value, which resets a
	// nested mapping or pointer to its zero value until a higher layer populates
	// children beneath it.
	IsNull bool

	// IsTemplate reports that the key sits under a YAML anchor the document
	// reuses through an alias, as in a `base: &b {...}` entry that exists to be
	// merged elsewhere. Only the YAML reader sets it.
	IsTemplate bool
}

func Read(data []byte, ext string, emit func(Record)) {
	// Provenance describes a document the codec already accepted, so an unreadable
	// document reports nothing rather than failing the load.
	ext = strings.ToLower(strings.TrimSpace(ext))
	if !strings.HasPrefix(ext, ".") && ext != "" {
		ext = "." + ext
	}

	switch ext {
	case ".yaml", ".yml":
		readYAML(data, emit)
	case ".toml":
		readTOML(data, emit)
	case ".json":
		readJSON(data, emit)
	default:
		if !readTOML(data, emit) && !readJSON(data, emit) {
			readYAML(data, emit)
		}
	}
}
