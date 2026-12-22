package strata

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/zigai/strata/internal/atomicfile"
	"github.com/zigai/strata/internal/edit"
	"github.com/zigai/strata/internal/keypath"
	"github.com/zigai/strata/internal/layout"
)

type fileUnset struct {
	key    jsontext.Pointer
	secret bool
}

// UnsetBytes removes one key from raw configuration bytes and returns the
// result. If key is absent, data is returned unchanged.
//
// key follows the same dotted escaping rules as [SetBytes]. Comments and
// formatting outside the removed key survive, and parent tables or objects
// emptied by the removal are pruned. A key whose path runs through a
// non-mapping returns [ErrPathNotMapping], and unsupported formats wrap
// [ErrUnsupportedFormat].
func UnsetBytes(format string, data []byte, key string) ([]byte, error) {
	parsed, err := keypath.Parse(key)
	if err != nil {
		return nil, fmt.Errorf("unset configuration: %w", err)
	}

	return unsetBytes(format, data, parsed)
}

// Unset removes one key from the file at targetPath after checking that T
// declares the key. It is [UnsetAll] with one key.
func Unset[T any](targetPath string, key string, opts ...Option) error {
	return UnsetAll[T](targetPath, []string{key}, opts...)
}

// UnsetAll removes keys in order from the file at targetPath as one atomic
// edit under the same writer lock as [SetAll]. Every key must be declared by
// T; unknown keys return an error wrapping [ErrUnknownKey] with a close-match
// suggestion. Removing a key that is absent from the file succeeds without
// error.
func UnsetAll[T any](targetPath string, keys []string, opts ...Option) error {
	typ := reflect.TypeFor[T]()
	if typ.Kind() != reflect.Struct {
		return fmt.Errorf("%w: %s", ErrInvalidTarget, typ)
	}

	if err := layout.Validate(typ); err != nil {
		return fmt.Errorf("unset configuration: %w", err)
	}

	tree := keyTreeFor(typ)

	parsed := make([]fileUnset, len(keys))
	for index, rawKey := range keys {
		key, err := keypath.Parse(rawKey)
		if err != nil {
			return fmt.Errorf("unset configuration: %w", err)
		}

		if !tree.known(key) {
			return &unknownSetKeyError{path: targetPath, unknown: UnknownKey{
				Origin: Origin{
					Key:      keypath.Format(tree.redactKey(key)),
					Source:   "",
					Path:     "",
					Line:     0,
					RawValue: "",
					IsSecret: false,
				},
				Suggestion: keypath.Format(tree.suggest(key)),
			}}
		}

		parsed[index] = fileUnset{key: key, secret: tree.secret(key)}
	}

	if len(parsed) == 0 {
		return nil
	}

	resolvedPath, err := atomicfile.Resolve(targetPath)
	if err != nil {
		return fmt.Errorf("unset configuration: %w", err)
	}

	options := defaultLoadOptions()
	for _, opt := range opts {
		opt(options)
	}

	return unsetFile(resolvedPath, editFormat(options, resolvedPath, targetPath), parsed, options)
}

func unsetBytes(format string, data []byte, key jsontext.Pointer) ([]byte, error) {
	ext := normalizeExt(format)
	tokens := slices.Collect(key.Tokens())

	switch ext {
	case ".yaml", ".yml":
		updated, err := edit.DeleteYAML(data, tokens)
		if err != nil {
			return nil, fmt.Errorf("delete yaml: %w", err)
		}

		return updated, nil
	case ".toml":
		updated, err := edit.DeleteTOML(data, tokens)
		if err != nil {
			return nil, fmt.Errorf("delete toml: %w", err)
		}

		return updated, nil
	case ".json":
		updated, err := edit.DeleteJSON(data, tokens)
		if err != nil {
			return nil, fmt.Errorf("delete json: %w", err)
		}

		return updated, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, ext)
	}
}

func unsetFile(
	targetPath string,
	ext string,
	keys []fileUnset,
	opts *loadOptions,
) (err error) {
	if err := ensureRegularTarget(targetPath); err != nil {
		return err
	}

	lock, err := atomicfile.Acquire(targetPath)
	if err != nil {
		return fmt.Errorf("edit configuration %s: %w", targetPath, err)
	}

	defer func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("edit configuration %s: %w", targetPath, releaseErr))
		}
	}()

	data, mode, err := readTarget(targetPath, opts.maxFileSize)
	if err != nil {
		return err
	}

	for _, entry := range keys {
		data, err = unsetBytes(ext, data, entry.key)
		if err != nil {
			if entry.secret {
				return &secretValueError{cause: err}
			}

			return fmt.Errorf("unset %s in %s: %w", keypath.Format(entry.key), targetPath, err)
		}
	}

	if err := atomicfile.Write(targetPath, data, mode); err != nil {
		return fmt.Errorf("write updated configuration to %s: %w", targetPath, err)
	}

	return nil
}
