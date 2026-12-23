package strata

import (
	"errors"

	"github.com/zigai/strata/codec"
	"github.com/zigai/strata/internal/cascade"
	"github.com/zigai/strata/internal/defaulter"
	"github.com/zigai/strata/internal/edit"
	"github.com/zigai/strata/internal/env"
	"github.com/zigai/strata/internal/keypath"
	"github.com/zigai/strata/internal/plan"
	"github.com/zigai/strata/internal/stream"
)

var (
	// ErrNoFormats is returned when file input is configured without enabling
	// any formats through [WithFormats].
	ErrNoFormats = errors.New("no configuration formats selected; use WithFormats")

	// ErrUnsupportedFormat is returned when a format or file extension is not
	// available for the requested operation.
	ErrUnsupportedFormat = errors.New("unsupported configuration format")

	// ErrCodecTargetMismatch is returned when a typed decoder receives a target
	// value whose type does not match the decoder's expected type parameter.
	ErrCodecTargetMismatch = errors.New("codec target type mismatch")

	// ErrInvalidTarget is returned when [Load], [LoadWithMetadata], [LoadInto],
	// [Set], [SetAll], [Unset], or [UnsetAll] is given a non-struct type or a
	// nil pointer.
	ErrInvalidTarget = defaulter.ErrInvalidTarget

	// ErrSetDefaultsPanicked is returned when a [Defaulter]'s SetDefaults panics.
	// The panicking value is included in the message.
	ErrSetDefaultsPanicked = defaulter.ErrSetDefaultsPanicked

	// ErrFileTooLarge is returned when one configuration file or stream exceeds
	// the byte limit set by [WithMaxFileSize]. Input is never truncated.
	ErrFileTooLarge = stream.ErrFileTooLarge

	// ErrPathIsDirectory is returned when a configuration path that must name a
	// file names a directory.
	ErrPathIsDirectory = cascade.ErrPathIsDirectory

	// ErrPathNotRegular is returned when a configuration path that must name a
	// regular file names a device, socket, FIFO, or other non-regular file.
	ErrPathNotRegular = cascade.ErrPathNotRegular

	// ErrNoEditPath is returned by [EditPath] when no editable file is
	// selected, such as when discovery is disabled, no app name is configured,
	// or the explicit path is standard input ("-").
	ErrNoEditPath = errors.New("no configuration file is selected for editing")

	// ErrStdinWithoutPath is returned when [WithStdin] is supplied without
	// selecting standard input via [WithPath]("-").
	ErrStdinWithoutPath = errors.New(`WithStdin requires WithPath("-")`)

	// ErrInvalidEnvValue is returned when a bound environment variable cannot be
	// decoded into its field. It covers a value too wide for the field's type,
	// and a field type that cannot be bound from the environment at all.
	ErrInvalidEnvValue = env.ErrInvalidValue

	// ErrMalformed is returned when a configuration file cannot be parsed into
	// the target. It covers every format, so a caller can tell a broken file
	// from a missing one without knowing which codec ran.
	//
	// Parser errors are reachable with [errors.As] only for targets without secrets.
	ErrMalformed = codec.ErrMalformed

	// ErrMultipleDocuments is returned for a YAML stream carrying more than one
	// document. A configuration layer is a single document.
	//
	// Both [Load] and [SetBytes] report it, and both report the same value, so
	// one check covers a document that cannot be read and one that cannot be
	// rewritten.
	ErrMultipleDocuments = codec.ErrMultipleDocuments

	// ErrPathNotMapping is returned when [SetBytes] or [UnsetBytes] must
	// traverse a value that is not a mapping, such as a list, an array of TOML
	// tables, or a string, to reach the requested key. In [SetBytes], a null on
	// the path becomes a mapping.
	ErrPathNotMapping = edit.ErrPathNotMapping

	// ErrRootNotMapping is returned when [SetBytes] or [UnsetBytes] is given a
	// document whose root is not a mapping, so there is no key to address.
	ErrRootNotMapping = edit.ErrRootNotMapping

	// ErrEmptyEncodedValue is returned when the value passed to [SetBytes]
	// encodes to an empty document, leaving the key with nothing to hold.
	ErrEmptyEncodedValue = edit.ErrEmptyEncodedValue

	// ErrEmptyKey is returned when a key is the empty string, which names no
	// key at all.
	ErrEmptyKey = keypath.ErrEmpty

	// ErrInvalidKey is returned when a dotted key has a backslash that does not
	// start one of the two escapes, \. or \\, or is not valid UTF-8.
	ErrInvalidKey = keypath.ErrInvalid

	// ErrInvalidLayout is returned when a configuration type declares keys that
	// cannot be laid out: an inline field that is neither a struct nor a map
	// with string keys, more than one inline map, or two fields that claim the
	// same key at the same depth.
	ErrInvalidLayout = codec.ErrInvalidLayout

	// ErrDefaultsTypeMismatch is returned when the type given to [WithDefaults]
	// differs from the type being loaded.
	ErrDefaultsTypeMismatch = errors.New("defaults type does not match the loaded type")

	// ErrContributionTypeMismatch is returned when the type given to
	// [WithContribution] differs from the type being loaded.
	ErrContributionTypeMismatch = errors.New("contribution type does not match the loaded type")

	// ErrUnknownKey is returned under [WithStrict] when a configuration file
	// names a key the target type does not declare, or by [Set], [SetAll],
	// [Unset], and [UnsetAll] when targeting an undeclared or non-leaf key.
	// Under [WithStrict], each unknown key is reported as a [*ConfigError]
	// wrapping this error, naming the file and, where one is close, the key
	// that was probably meant.
	ErrUnknownKey = plan.ErrUnknownKey
)
