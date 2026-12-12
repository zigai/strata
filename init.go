package strata

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"

	"github.com/zigai/strata/codec"
	"github.com/zigai/strata/internal/atomicfile"
	"github.com/zigai/strata/internal/defaulter"
	"github.com/zigai/strata/internal/layout"
)

const jsonSchemaProperty = "$schema"

// ErrFileExists is returned when [Init] targets an existing file and
// overwriting was not requested.
var ErrFileExists = errors.New("configuration file already exists")

type initOptions struct {
	schemaURL string
	overwrite bool
	load      []Option
}

// InitOption configures [Init].
type InitOption func(*initOptions)

// WithSchemaURL sets the schema URL that [Init] writes into the generated
// template for editors and language servers.
func WithSchemaURL(url string) InitOption {
	return func(opts *initOptions) {
		opts.schemaURL = url
	}
}

// WithOverwrite sets whether [Init] may replace an existing configuration file.
// The default is false, which reports an existing file as [ErrFileExists].
func WithOverwrite(overwrite bool) InitOption {
	return func(opts *initOptions) {
		opts.overwrite = overwrite
	}
}

// WithLoadOptions passes the options the file is loaded with to [Init], so
// the target's extension may name a [WithFormatAlias] alias of a built-in
// format. Other load options are ignored.
func WithLoadOptions(opts ...Option) InitOption {
	return func(options *initOptions) {
		options.load = append(options.load, opts...)
	}
}

// Init writes T's defaults as a configuration template at targetPath. The file
// extension selects a built-in format. Secret fields are omitted.
// [WithSchemaURL] adds a #:schema header in TOML, a yaml-language-server
// header in YAML, or a $schema property in JSON.
//
// Existing files remain untouched and return [ErrFileExists] unless
// [WithOverwrite] is set. Unsupported extensions return
// [ErrUnsupportedFormat]. A symlink is followed and the file it points to is
// written. A replaced file keeps its permission bits; a new file uses 0o644.
// [WithLoadOptions] lets the extension name a format alias.
// The write is staged beside the target and renamed atomically under the same
// writer lock as [SetAll]; a failure does not leave a partial template.
// Per-load codecs registered with [WithCodec] do not take part in writing.
func Init[T any](targetPath string, opts ...InitOption) (err error) {
	if err := layout.Validate(reflect.TypeFor[T]()); err != nil {
		return fmt.Errorf("write template file: %w", err)
	}

	options := &initOptions{
		schemaURL: "",
		overwrite: false,
		load:      nil,
	}
	for _, opt := range opts {
		opt(options)
	}

	load := defaultLoadOptions()
	for _, opt := range options.load {
		opt(load)
	}

	resolvedPath, err := atomicfile.Resolve(targetPath)
	if err != nil {
		return fmt.Errorf("write template file: %w", err)
	}

	if !options.overwrite {
		if err := checkFree(resolvedPath, targetPath); err != nil {
			return err
		}
	}

	var target T
	if err := defaulter.Apply(&target); err != nil {
		return fmt.Errorf("apply defaults for template: %w", err)
	}

	ext := load.fileFormat(resolvedPath)
	if ext == "" {
		ext = load.fileFormat(targetPath)
	}

	template, err := codec.OmitSecrets(target, formatName(ext))
	if err != nil {
		return fmt.Errorf("prepare configuration template: %w", err)
	}

	data, err := formatInitData(template, ext, options.schemaURL)
	if err != nil {
		return err
	}

	unlock, err := lockForWrite(resolvedPath)
	if err != nil {
		return fmt.Errorf("write template file %s: %w", targetPath, err)
	}

	defer func() { err = errors.Join(err, unlock()) }()

	return writeInitFile(resolvedPath, targetPath, data, options.overwrite)
}

func checkFree(resolvedPath string, targetPath string) error {
	// NB: any stat failure other than "not exist" means the path is there but
	// unreachable. It must not be taken for a free path.
	_, statErr := os.Stat(resolvedPath)

	switch {
	case statErr == nil:
		return fmt.Errorf("%w: %s", ErrFileExists, targetPath)
	case !errors.Is(statErr, fs.ErrNotExist):
		return fmt.Errorf("stat %s: %w", targetPath, statErr)
	default:
		return nil
	}
}

func writeInitFile(resolvedPath string, targetPath string, data []byte, overwrite bool) error {
	if overwrite {
		mode, err := existingMode(resolvedPath, 0o644)
		if err != nil {
			return fmt.Errorf("write template file %s: %w", targetPath, err)
		}

		if err := atomicfile.Write(resolvedPath, data, mode); err != nil {
			return fmt.Errorf("write template file %s: %w", targetPath, err)
		}

		return nil
	}

	if err := atomicfile.Create(resolvedPath, data, 0o644); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %s", ErrFileExists, targetPath)
		}

		return fmt.Errorf("write template file %s: %w", targetPath, err)
	}

	return nil
}

func formatInitData(target any, ext string, schemaURL string) ([]byte, error) {
	normalized := normalizeExt(ext)

	c, ok := builtinFormats.Get(normalized)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, normalized)
	}

	encoded, err := c.Encode(target)
	if err != nil {
		return nil, fmt.Errorf("encode %s template: %w", formatName(normalized), err)
	}

	switch normalized {
	case ".toml":
		if schemaURL != "" {
			header := fmt.Sprintf("#:schema %s\n\n", schemaURL)
			return append([]byte(header), encoded...), nil
		}
	case ".yaml", ".yml":
		if schemaURL != "" {
			header := fmt.Sprintf("# yaml-language-server: $schema=%s\n\n", schemaURL)
			return append([]byte(header), encoded...), nil
		}
	case ".json":
		if schemaURL != "" {
			return injectJSONSchema(encoded, schemaURL)
		}
	}

	return encoded, nil
}

func injectJSONSchema(data []byte, schemaURL string) ([]byte, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return data, nil
	}

	var object map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, fmt.Errorf("decode template object: %w", err)
	}

	delete(object, jsonSchemaProperty)

	remaining, err := json.Marshal(object, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("encode template object: %w", err)
	}

	// NB: writing the entry first keeps $schema the object's first key, and the
	// existing content follows it.
	schemaEntry, err := json.Marshal(schemaURL)
	if err != nil {
		return nil, fmt.Errorf("marshal schema url: %w", err)
	}

	var b bytes.Buffer
	b.WriteString("{\n  \"" + jsonSchemaProperty + "\": ")
	b.Write(schemaEntry)

	rest := bytes.TrimSpace(remaining[1:])
	if len(rest) > 1 && rest[0] != '}' {
		b.WriteString(",\n  ")
		b.Write(bytes.TrimLeft(rest, "\n "))
	} else {
		b.WriteString("\n}")
	}

	return b.Bytes(), nil
}
