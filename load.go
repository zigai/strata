package strata

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/zigai/strata/codec"
	"github.com/zigai/strata/internal/cascade"
	"github.com/zigai/strata/internal/defaulter"
	"github.com/zigai/strata/internal/env"
	"github.com/zigai/strata/internal/keypath"
	"github.com/zigai/strata/internal/layout"
	"github.com/zigai/strata/internal/origins"
	"github.com/zigai/strata/internal/stream"
)

// Load reads every configured layer into a new T.
//
// Finding no system or user file is not an error; defaults and environment
// still apply and the call succeeds. A missing [WithPath] file, an unreadable,
// malformed, or over-sized file, and a validation failure are errors, and on
// error the zero T is returned.
//
// Use [LoadWithMetadata] to also learn where each value came from.
func Load[T any](opts ...Option) (T, error) {
	var target T

	if _, err := loadInto(&target, opts, false); err != nil {
		var zero T

		return zero, err
	}

	return target, nil
}

// LoadWithMetadata is [Load] that also returns the provenance of each resolved
// key, the files that contributed, and any unknown keys the files set.
func LoadWithMetadata[T any](opts ...Option) (T, *Metadata, error) {
	var target T

	meta, err := loadInto(&target, opts, true)
	if err != nil {
		var zero T

		return zero, nil, err
	}

	return target, meta, nil
}

// LoadInto merges every configured layer into the struct that target points at,
// and returns the provenance of each resolved key.
//
// Unlike [Load], the starting point is the value target already holds, so a
// caller can seed state before loading. A key that no layer mentions keeps the
// value it started with, which is what lets a documented default survive a
// sparse file.
//
// target MUST be a non-nil pointer to a struct; anything else returns
// [ErrInvalidTarget]. Validation runs at the end of the merge.
func LoadInto[T any](target *T, opts ...Option) (*Metadata, error) {
	return loadInto(target, opts, true)
}

func loadInto[T any](target *T, opts []Option, returnMeta bool) (*Metadata, error) {
	if !isStructTarget(target) {
		return nil, ErrInvalidTarget
	}

	options, err := loadOptionsFor(reflect.TypeFor[T](), opts)
	if err != nil {
		return nil, err
	}

	meta := newLoadMetadata(target, options, returnMeta)

	if err := applyDefaults(target, options, meta); err != nil {
		return nil, err
	}

	if err := discoverAndApplyLayers(target, options, meta); err != nil {
		return nil, err
	}

	if options.strict {
		if err := unknownKeysError(meta); err != nil {
			return nil, err
		}
	}

	if err := applyEnv(target, options.envPrefix, options.envLookup, meta); err != nil {
		return nil, err
	}

	if err := applyContributions(target, options.contributions, meta); err != nil {
		return nil, err
	}

	if meta != nil {
		meta.orderBy(options.keys.ranks)
	}

	if err := runValidation(target, meta); err != nil {
		return nil, err
	}

	return meta, nil
}

func newLoadMetadata(target any, options *loadOptions, returnMeta bool) *Metadata {
	_, needsMetaValidation := target.(MetadataValidator)
	if !returnMeta && !options.strict && len(options.contributions) == 0 && !needsMetaValidation {
		return nil
	}

	meta := newMetadata()
	meta.secretKeys = options.keys

	return meta
}

func applyContributions(target any, contributions []contributionFunc, meta *Metadata) error {
	rec := &Recorder{meta: meta}
	for _, contrib := range contributions {
		if err := contrib(target, rec); err != nil {
			return err
		}
	}

	return nil
}

func applyEnv(
	target any,
	prefix string,
	lookup func(string) (string, bool),
	meta *Metadata,
) error {
	var onBind func(key jsontext.Pointer, envVar, rawVal string, isSecret bool)
	if meta != nil {
		onBind = func(key jsontext.Pointer, envVar, rawVal string, isSecret bool) {
			meta.record(key, Origin{
				Key:      "",
				Source:   SourceEnv,
				Path:     envVar,
				Line:     0,
				RawValue: rawVal,
				IsSecret: isSecret,
			}, true)
		}
	}

	if err := env.Apply(target, env.Options{
		Prefix: prefix,
		Lookup: lookup,
		OnBind: onBind,
	}); err != nil {
		return fmt.Errorf("bind environment variables: %w", err)
	}

	return nil
}

func applyDefaults(target any, opts *loadOptions, meta *Metadata) error {
	if err := defaulter.Apply(target); err != nil {
		return fmt.Errorf("apply defaults: %w", err)
	}

	if opts.defaultsFunc != nil {
		if err := opts.defaultsFunc(target); err != nil {
			return err
		}
	}

	if meta == nil {
		return nil
	}

	collapsed := make(map[jsontext.Pointer]bool)
	recordDefault := func(key jsontext.Pointer, rawVal string, isSecret bool) {
		if meta.secretKeys.repeatsSecretMap(key, collapsed) {
			return
		}

		meta.record(key, Origin{
			Key:      "",
			Source:   SourceDefault,
			Path:     "",
			Line:     0,
			RawValue: rawVal,
			IsSecret: isSecret,
		}, true)
	}

	if err := defaulter.Report(target, recordDefault); err != nil {
		return fmt.Errorf("apply defaults: %w", err)
	}

	return nil
}

func runValidation(target any, meta *Metadata) error {
	if v, ok := target.(MetadataValidator); ok {
		return validateWithMetadata(v, meta)
	}

	if v, ok := target.(Validator); ok {
		if err := v.Validate(); err != nil {
			return meta.NewConfigError("", fmt.Errorf("validation failed: %w", err))
		}
	}

	return nil
}

func validateWithMetadata(v MetadataValidator, meta *Metadata) error {
	err := v.ValidateWith(meta)
	if err == nil {
		return nil
	}

	if _, ok := errors.AsType[*ConfigError](err); ok {
		//nolint:wrapcheck // already a ConfigError carrying its own origin; wrapping would nest it
		return err
	}

	return meta.NewConfigError("", fmt.Errorf("validation failed: %w", err))
}

func readLayerData(layer cascade.Layer, maxFileSize int64) ([]byte, error) {
	if layer.Data != nil {
		return layer.Data, nil
	}

	f, openErr := os.Open(layer.Path)
	if openErr != nil {
		return nil, fmt.Errorf("open file %s: %w", layer.Path, openErr)
	}

	var closed bool

	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	data, readErr := stream.ReadBounded(f, maxFileSize)
	if readErr != nil {
		return nil, fmt.Errorf("read file %s: %w", layer.Path, readErr)
	}

	closed = true

	if closeErr := f.Close(); closeErr != nil {
		return nil, fmt.Errorf("close file %s: %w", layer.Path, closeErr)
	}

	return data, nil
}

func resolveLayerCodec(layer cascade.Layer, opts *loadOptions) (Codec, string, error) {
	ext := normalizeExt(filepath.Ext(layer.Path))
	if layer.Source == cascade.SourceStdin {
		ext = opts.stdinExt
	}

	codecInstance, ok := opts.codecs.Get(ext)
	if !ok {
		return nil, "", fmt.Errorf("%w for layer %s", ErrUnsupportedFormat, layer.Path)
	}

	return codecInstance, ext, nil
}

func applyLayer(target any, layer cascade.Layer, opts *loadOptions, meta *Metadata) error {
	codecInstance, syntaxExt, err := resolveLayerCodec(layer, opts)
	if err != nil {
		return err
	}

	data, err := readLayerData(layer, opts.maxFileSize)
	if err != nil {
		return err
	}

	if err := codecInstance.Decode(data, target); err != nil {
		if opts.keys.secret("") {
			err = redactDecodeError(err, opts.keys)
		}

		return fmt.Errorf("decode layer %s: %w", layer.Path, err)
	}

	if meta == nil {
		return nil
	}

	meta.recordActiveFile(layer.Path)

	if aliasTarget, ok := opts.formatAliases[syntaxExt]; ok {
		syntaxExt = aliasTarget
	}

	recordLayerOrigins(data, layer, syntaxExt, opts.keys, meta)

	return nil
}

func resolveFormats(formats []string, reg *codec.Registry) ([]string, error) {
	var resolved []string

	seen := make(map[string]struct{}, len(formats))
	add := func(ext, raw string) error {
		if _, ok := reg.Get(ext); !ok {
			return fmt.Errorf("%w: unknown format %q", ErrUnsupportedFormat, raw)
		}

		if _, ok := seen[ext]; !ok {
			seen[ext] = struct{}{}
			resolved = append(resolved, ext)
		}

		return nil
	}

	for _, f := range formats {
		trimmed := strings.TrimSpace(f)
		if trimmed == "" {
			continue
		}

		if strings.EqualFold(trimmed, "yaml") {
			if err := add(".yaml", f); err != nil {
				return nil, err
			}

			if _, ok := reg.Get(".yml"); ok {
				_ = add(".yml", f)
			}

			continue
		}

		if err := add(normalizeExt(trimmed), f); err != nil {
			return nil, err
		}
	}

	return resolved, nil
}

func resolveFormatAliases(opts *loadOptions) error {
	aliases := slices.Sorted(maps.Keys(opts.formatAliases))
	resolvedTargets := make(map[string]string, len(aliases))
	resolvedCodecs := make(map[string]Codec, len(aliases))

	for _, alias := range aliases {
		target := opts.formatAliases[alias]
		resolvedTarget := target
		visited := map[string]bool{alias: true}

		for {
			if visited[resolvedTarget] {
				return fmt.Errorf("%w: cyclic format alias %q", ErrUnsupportedFormat, alias)
			}

			visited[resolvedTarget] = true

			next, ok := opts.formatAliases[resolvedTarget]
			if !ok {
				break
			}

			resolvedTarget = next
		}

		targetCodec, ok := opts.codecs.Get(resolvedTarget)
		if !ok {
			return fmt.Errorf("%w for format alias target %q", ErrUnsupportedFormat, target)
		}

		resolvedTargets[alias] = resolvedTarget
		resolvedCodecs[alias] = targetCodec
	}

	for _, alias := range aliases {
		opts.codecs.Register(alias, resolvedCodecs[alias])
		opts.formatAliases[alias] = resolvedTargets[alias]
	}

	return nil
}

func loadOptionsFor(typ reflect.Type, opts []Option) (*loadOptions, error) {
	if err := layout.Validate(typ); err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}

	options := defaultLoadOptions()
	for _, opt := range opts {
		opt(options)
	}

	if err := prepareLoadOptions(options); err != nil {
		return nil, err
	}

	options.keys = keyTreeFor(typ)

	return options, nil
}

func prepareLoadOptions(opts *loadOptions) error {
	if opts.stdinReader != nil && opts.explicitPath != "-" {
		return ErrStdinWithoutPath
	}

	readsFiles := opts.explicitPath != "" || (opts.appName != "" && !opts.withoutFileDiscovery)
	if !readsFiles && len(opts.formatAliases) == 0 && len(opts.formats) == 0 {
		return nil
	}

	if opts.codecs == nil {
		opts.codecs = codec.NewRegistry()
	}

	if len(opts.formatAliases) > 0 {
		if err := resolveFormatAliases(opts); err != nil {
			return err
		}
	}

	resolvedExts, err := resolveFormats(opts.formats, opts.codecs)
	if err != nil {
		return err
	}

	if readsFiles && len(resolvedExts) == 0 {
		return ErrNoFormats
	}

	opts.codecs.Restrict(resolvedExts...)

	return prepareExplicitPath(opts, resolvedExts)
}

func prepareExplicitPath(opts *loadOptions, resolvedExts []string) error {
	if opts.explicitPath == "" {
		return nil
	}

	if opts.explicitPath == "-" {
		opts.stdinExt = resolvedExts[0]
		return nil
	}

	if _, ok := opts.codecs.Get(filepath.Ext(opts.explicitPath)); !ok {
		return fmt.Errorf("%w for path %s", ErrUnsupportedFormat, opts.explicitPath)
	}

	return nil
}

func discoverAndApplyLayers(target any, opts *loadOptions, meta *Metadata) error {
	if opts.explicitPath == "" && (opts.withoutFileDiscovery || opts.appName == "") {
		return nil
	}

	var exts []string
	if opts.codecs != nil {
		exts = opts.codecs.Extensions()
	}

	layers, err := cascade.Discover(cascade.DiscoverOptions{
		AppName:       opts.appName,
		ExplicitPath:  opts.explicitPath,
		OptionalPath:  opts.optionalPath,
		SkipDiscovery: opts.withoutFileDiscovery,
		StdinReader:   opts.stdinReader,
		MaxFileSize:   opts.maxFileSize,
		Extensions:    exts,
	})
	if err != nil {
		return fmt.Errorf("discover configuration layers: %w", err)
	}

	for _, layer := range layers {
		if err := applyLayer(target, layer, opts, meta); err != nil {
			return fmt.Errorf(
				"apply configuration layer %s (%s): %w",
				layer.Path,
				layer.Source,
				err,
			)
		}
	}

	return nil
}

func recordLayerOrigins(
	data []byte,
	layer cascade.Layer,
	ext string,
	keys *keyTree,
	meta *Metadata,
) {
	format := formatName(ext)
	collapsed := make(map[jsontext.Pointer]bool)

	origins.Read(data, ext, func(record origins.Record) {
		origin := Origin{
			Key:      keypath.Format(record.Key),
			Source:   SourceKind(layer.Source),
			Path:     layer.Path,
			Line:     record.Line,
			RawValue: record.RawValue,
			IsSecret: false,
		}

		// A JSON file names its schema, as [Init] writes it, in a top-level
		// $schema property. Editors read it; it configures nothing unless the
		// target type declares a field with that key.
		if ext == ".json" && record.Key == "/"+jsonSchemaProperty && !keys.declared(record.Key) {
			return
		}

		resolved, known, excluded := keys.resolveForFormat(record.Key, format)
		if excluded {
			return
		}

		if known {
			if keys.repeatsSecretMap(resolved, collapsed) {
				return
			}

			origin.IsSecret = keys.secret(resolved)

			meta.recordEntry(resolved, origin, !record.IsMapping, record.IsNull)

			return
		}

		// A key under a reused YAML anchor is a template that other keys merge
		// or alias; it sets nothing by itself, so it is not a typo either.
		if record.IsTemplate {
			return
		}

		origin.RawValue = ""
		origin.Key = keypath.Format(keys.redactKey(record.Key))
		meta.recordUnknown(
			UnknownKey{Origin: origin, Suggestion: keypath.Format(keys.suggest(record.Key))},
		)
	})
}

func unknownKeysError(meta *Metadata) error {
	unknown := meta.UnknownKeys()
	if len(unknown) == 0 {
		return nil
	}

	errs := make([]error, 0, len(unknown))

	for _, key := range unknown {
		cause := fmt.Errorf(`%w "%s"`, ErrUnknownKey, key.Key)
		if key.Suggestion != "" {
			cause = fmt.Errorf(
				`%w "%s" (did you mean "%s"?)`,
				ErrUnknownKey,
				key.Key,
				key.Suggestion,
			)
		}

		errs = append(errs, &ConfigError{Key: key.Key, Err: cause, Origin: key.Origin})
	}

	return errors.Join(errs...)
}

func isStructTarget[T any](target *T) bool {
	return target != nil && reflect.TypeFor[T]().Kind() == reflect.Struct
}
