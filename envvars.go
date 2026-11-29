package strata

import (
	"reflect"

	"github.com/zigai/strata/internal/env"
	"github.com/zigai/strata/internal/keypath"
)

// EnvVar is one environment variable a configuration type reads.
type EnvVar struct {
	// Key is the dotted configuration key the variable sets.
	Key string

	// Name is the variable to document: the env tag when the field declares
	// one, and otherwise the prefix followed by the upper-snake key, such as
	// MYAPP_DATABASE_PORT. Characters other than letters, digits, and
	// underscores become underscores, so "log-level" reads MYAPP_LOG_LEVEL.
	Name string

	// Names lists every variable the load tries for the key, in order. The
	// first one set wins. A nested key is also read with "__" between its
	// tokens, as in MYAPP_DATABASE__PORT, which is tried first. No derived
	// variable sets two keys: a name that several keys derive is kept by the
	// env tag that names it, then by the key spelled exactly as the name, then
	// by the key whose primary name it is, and otherwise read for none.
	Names []string

	// IsSecret reports whether the field is tagged secret.
	IsSecret bool
}

// EnvVars lists the environment variables that [WithEnvPrefix] with prefix
// would bind for T, in field declaration order.
//
// Use it to document the variables a program accepts, for example in --help
// output. Without a prefix, only fields with an env tag are listed, since those
// are the only ones bound.
func EnvVars[T any](prefix string) []EnvVar {
	described := env.Describe(reflect.TypeFor[T](), prefix)

	vars := make([]EnvVar, len(described))
	for i, v := range described {
		vars[i] = EnvVar{
			Key:      keypath.Format(v.Key),
			Name:     v.Name,
			Names:    v.Names,
			IsSecret: v.IsSecret,
		}
	}

	return vars
}
