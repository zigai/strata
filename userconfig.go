package strata

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/zigai/strata/internal/cascade"
)

var errNoEditPath = errors.New("no configuration file is selected for editing")

// EditPath returns the file configuration edits should target. An
// explicit WithPath or WithOptionalPath wins; otherwise it selects the user
// file using the same format order and home-directory rules as loading. It
// returns an error when file loading is disabled, no app name is configured, or
// the selected file uses a format [Set] and [Init] cannot write, such as a
// custom codec.
func EditPath(opts ...Option) (string, error) {
	options := defaultLoadOptions()
	for _, opt := range opts {
		opt(options)
	}

	if options.explicitPath == "-" {
		return "", fmt.Errorf("%w: standard input cannot be edited", errNoEditPath)
	}

	if err := prepareLoadOptions(options); err != nil {
		return "", err
	}

	if options.explicitPath != "" {
		if err := editableFormatError(options, options.explicitPath); err != nil {
			return "", err
		}

		return options.explicitPath, nil
	}

	if options.withoutFileDiscovery || options.appName == "" {
		return "", errNoEditPath
	}

	path, err := cascade.UserConfigFileForExtensions(options.appName, options.codecs.Extensions())
	if err != nil {
		return "", err
	}

	if err := editableFormatError(options, path); err != nil {
		return "", err
	}

	return path, nil
}

// editableFormatError rejects a path whose format no writer implements. Loading
// accepts custom codecs; Init and Set write the built-in formats and aliases of
// them only.
func editableFormatError(options *loadOptions, path string) error {
	if _, ok := builtinFormats.Get(options.fileFormat(path)); ok {
		return nil
	}

	ext := normalizeExt(filepath.Ext(path))

	return fmt.Errorf(
		"%w: %s: configuration edits write only toml, yaml, and json",
		ErrUnsupportedFormat,
		ext,
	)
}
