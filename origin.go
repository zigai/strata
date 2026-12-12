package strata

import (
	"fmt"
	"path/filepath"
)

const (
	// SourceDefault is the layer supplied by Go struct defaults or a [Defaulter].
	// It ranks below every other layer.
	SourceDefault SourceKind = "default"

	// SourceSystem is the system-wide configuration file layer. It is the
	// lowest-precedence file layer, discovered under /etc/xdg on Unix and
	// %ProgramData% on Windows.
	SourceSystem SourceKind = "system"

	// SourceUser is the user configuration file layer, discovered under
	// ~/.config on Unix and %APPDATA% on Windows.
	SourceUser SourceKind = "user"

	// SourceFile is the configuration file named by [WithPath] or
	// [WithOptionalPath]. It ranks above the system and user files.
	SourceFile SourceKind = "file"

	// SourceEnv is the environment variable layer. It ranks above every file.
	SourceEnv SourceKind = "env"

	// SourceStdin is the layer read from standard input, enabled by
	// [WithPath] with "-".
	SourceStdin SourceKind = "stdin"

	// SourceFlag is the layer applied by the CLI bridge packages. It ranks above
	// everything else.
	SourceFlag SourceKind = "flag"
)

// SourceKind identifies the configuration layer that supplied a value. Values
// appear in ascending precedence order.
type SourceKind string

// Origin records where one configuration key came from.
type Origin struct {
	// Key is the dotted configuration key, such as "db.port". A dot or
	// backslash inside one key is escaped, so `labels.a\.b` is the entry "a.b"
	// and "labels.a.b" a nested one. Tokens that name declared fields are
	// spelled as the target type declares them; map entries are spelled exactly
	// as the supplying layer wrote them.
	Key string

	// Source identifies the layer that supplied the value.
	Source SourceKind

	// Path names the file that carried the value, or the environment variable
	// name or flag name for those layers.
	Path string

	// Line is the 1-based line within Path that defined the key, or 0 when
	// unavailable (such as for defaults, environment variables, or flags).
	Line int

	// RawValue is diagnostic text, not necessarily valid configuration syntax.
	// Environment and flag values retain their input text. YAML and JSON retain
	// file literals; TOML and Go defaults use rendered values. Secrets are always
	// "[REDACTED]".
	RawValue string

	// IsSecret reports that the origin supplied a secret value. Its raw value is
	// stored as "[REDACTED]".
	IsSecret bool
}

// Location formats this origin as a layer and location, such as
// "user /path/config.toml:3", "env MYAPP_PORT", "flag --port", or "default".
func (o Origin) Location() string {
	if o.Line > 0 {
		return fmt.Sprintf("%s %s:%d", o.Source, o.Path, o.Line)
	}

	if o.Path != "" {
		return fmt.Sprintf("%s %s", o.Source, o.Path)
	}

	return string(o.Source)
}

// ResolvePath resolves path against the directory of the configuration file
// that supplied this origin. An empty or already-absolute path is returned
// unchanged, as is a path whose origin did not come from a file layer.
func (o Origin) ResolvePath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}

	switch o.Source {
	case SourceSystem, SourceUser, SourceFile:
		if o.Path == "" {
			return path
		}

		return filepath.Join(filepath.Dir(o.Path), path)
	case SourceDefault, SourceEnv, SourceStdin, SourceFlag:
		return path
	default:
		return path
	}
}
