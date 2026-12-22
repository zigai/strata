package stratacobra

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/zigai/strata"
	"github.com/zigai/strata/internal/defaulter"
	"github.com/zigai/strata/internal/plan"
)

const (
	showColumnPadding      = 2
	configSetArgCount      = 2
	skipLoadAnnotation     = "github.com/zigai/strata/skip-load"
	skipSelfLoadAnnotation = "github.com/zigai/strata/skip-self-load"
)

var (
	// ErrSubcommandRequired is returned when a group command such as config is
	// invoked without a subcommand.
	ErrSubcommandRequired = errors.New("subcommand required")

	// ErrConflictingConfigFlags is returned when both --config and --no-config
	// are set.
	ErrConflictingConfigFlags = errors.New("--config and --no-config cannot be used together")
)

type boundFlag struct {
	target plan.Leaf
	flag   *pflag.Flag
}

type missingConfigError struct {
	path string
	init string
}

// Binding connects Cobra flags to a configuration struct and keeps the metadata
// from its most recent successful load.
type Binding[T any] struct {
	root         *cobra.Command
	cfg          *T
	opts         []strata.Option
	configPath   string
	configEnvVar string
	noConfig     bool
	meta         *strata.Metadata
	flags        []boundFlag
	defaults     reflect.Value
}

type showJSONHistoryEntry struct {
	Value    string `json:"value"`
	Source   string `json:"source"`
	Location string `json:"location"`
}

type showJSONSetting struct {
	Key      string                 `json:"key"`
	Value    string                 `json:"value"`
	Source   string                 `json:"source"`
	Location string                 `json:"location"`
	History  []showJSONHistoryEntry `json:"history,omitempty"`
}

type showJSONUnknownKey struct {
	Key        string `json:"key"`
	Source     string `json:"source,omitempty"`
	Path       string `json:"path,omitempty"`
	Line       int    `json:"line,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
}

type showJSONOutput struct {
	Settings    []showJSONSetting    `json:"settings"`
	UnknownKeys []showJSONUnknownKey `json:"unknown_keys,omitempty"`
}

func (e *missingConfigError) Error() string {
	return fmt.Sprintf("%s does not exist; create it with `%s config init`", e.path, e.init)
}

func (e *missingConfigError) Unwrap() error { return fs.ErrNotExist }

// Bind installs configuration loading on root. Cobra runs only the nearest
// PersistentPreRunE hook: a child that defines its own must call [Binding.Load].
// Hooks already on root run before loading. Set root hooks before Bind:
// replacing PersistentPreRunE afterward removes this load step, and a later
// PersistentPreRun is ignored while PersistentPreRunE is set.
//
// Bind adds persistent --config and --no-config flags. It uses root's name for
// system and user file discovery unless a later WithAppName option overrides
// it. It panics if root or cfg is nil, or cfg does not point to a struct. Pass
// [strata.WithFormats] to enable file loading; without it, command execution
// returns [strata.ErrNoFormats].
func Bind[T any](root *cobra.Command, cfg *T, opts ...strata.Option) *Binding[T] {
	if root == nil || cfg == nil || reflect.TypeFor[T]().Kind() != reflect.Struct {
		panic("stratacobra.Bind requires a command and a pointer to a struct")
	}

	var defaults T
	if err := defaulter.Apply(&defaults); err != nil {
		panic(err)
	}

	resolvedOpts := append([]strata.Option{strata.WithAppName(root.Name())}, opts...)
	configEnvVar := ""

	if prefix := strings.TrimSpace(strata.EnvPrefix(resolvedOpts...)); prefix != "" {
		configEnvVar = prefix + "CONFIG"
	}

	b := &Binding[T]{
		root:         root,
		cfg:          cfg,
		opts:         resolvedOpts,
		configPath:   "",
		configEnvVar: configEnvVar,
		noConfig:     false,
		meta:         nil,
		flags:        nil,
		defaults:     reflect.ValueOf(defaults),
	}
	root.PersistentFlags().
		StringVar(&b.configPath, "config", "", "Config file to load on top of the user config")
	_ = root.MarkPersistentFlagFilename("config")
	root.PersistentFlags().
		BoolVar(&b.noConfig, "no-config", false, "Bypass loading configuration files from disk")
	root.MarkFlagsMutuallyExclusive("config", "no-config")
	previous := root.PersistentPreRun
	previousE := root.PersistentPreRunE
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if ctx := cmd.Context(); ctx != nil {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("load configuration: %w", err)
			}
		}

		if previous != nil {
			previous(cmd, args)
		}

		if previousE != nil {
			if err := previousE(cmd, args); err != nil {
				return err
			}
		}

		if skipCommand(cmd) {
			return nil
		}

		return b.Load(cmd)
	}

	return b
}

// SkipLoad marks commands whose execution must bypass configuration loading.
// A marked parent also skips loading for its descendants.
func SkipLoad(cmds ...*cobra.Command) {
	for _, cmd := range cmds {
		if cmd != nil {
			if cmd.Annotations == nil {
				cmd.Annotations = make(map[string]string)
			}

			cmd.Annotations[skipLoadAnnotation] = "true"
		}
	}
}

func skipCommand(cmd *cobra.Command) bool {
	if cmd != nil && cmd.Annotations[skipSelfLoadAnnotation] == "true" {
		return true
	}

	for current := cmd; current != nil; current = current.Parent() {
		if current.Annotations[skipLoadAnnotation] == "true" || isBuiltIn(current) {
			return true
		}
	}

	return false
}

func isBuiltIn(cmd *cobra.Command) bool {
	parent := cmd.Parent()
	if parent == nil || parent.HasParent() {
		return false
	}

	switch cmd.Name() {
	case "help", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return !cmd.HasSubCommands()
	case "completion":
		return isDefaultCompletionCommand(cmd)
	default:
		return false
	}
}

// Cobra's default completion command is the one that disables file completion.
// A program's own command with that name loads configuration.
func isDefaultCompletionCommand(cmd *cobra.Command) bool {
	return cmd.ValidArgsFunction != nil &&
		reflect.ValueOf(cmd.ValidArgsFunction).Pointer() ==
			reflect.ValueOf(cobra.NoFileCompletions).Pointer()
}

// Flag adds a flag for key, a dotted key such as "db.port", to flagSet,
// using the field's type and SetDefaults value. The flag name joins the key's
// tokens with hyphens, as in --db-port. Invalid, unsupported, or secret keys
// panic, as do duplicate flag names in the same flag set.
func (b *Binding[T]) Flag(flagSet *pflag.FlagSet, key string, usage string) *pflag.Flag {
	return b.FlagP(flagSet, key, "", usage)
}

// FlagP is Flag with a shorthand flag name.
func (b *Binding[T]) FlagP(
	flagSet *pflag.FlagSet,
	key string,
	shorthand string,
	usage string,
) *pflag.Flag {
	if flagSet == nil {
		panic("stratacobra.Flag requires a flag set")
	}

	target, err := plan.LeafFor(reflect.TypeFor[T](), key)
	if err != nil {
		panic(err)
	}

	if target.IsSecret {
		panic(fmt.Sprintf(`secret key %q cannot be a flag`, key))
	}

	target.Usage = usage
	target.Shorthand = shorthand

	storage := reflect.New(plan.StorageTypeFor(target.Kind, target.Type))
	if err := plan.SeedStorage(storage, b.defaults, &target); err != nil {
		panic(err)
	}

	if err := bindFlag(flagSet, &pendingFlag{target: target, storage: storage}); err != nil {
		panic(err)
	}

	flag := flagSet.Lookup(target.FlagName)
	b.flags = append(b.flags, boundFlag{target: target, flag: flag})

	return flag
}

// Load merges defaults, files, environment, and changed flags into the bound
// struct. Call it from a child PersistentPreRunE that overrides root's hook.
func (b *Binding[T]) Load(cmd *cobra.Command) error {
	if ctx := cmd.Context(); ctx != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("load configuration: %w", err)
		}
	}

	if b.noConfig && b.configPath != "" {
		return ErrConflictingConfigFlags
	}

	if cmd != nil {
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return fmt.Errorf("validate required flags: %w", err)
		}

		if err := cmd.ValidateFlagGroups(); err != nil {
			return fmt.Errorf("validate flag groups: %w", err)
		}
	}

	cmd.SilenceUsage = true

	opts := append([]strata.Option(nil), b.opts...)
	if b.noConfig {
		opts = append(opts, strata.WithOptionalPath(""), strata.WithoutFileDiscovery())
	} else if effPath, _ := b.effectiveConfigPath(); effPath != "" {
		opts = append(opts, strata.WithPath(effPath))
	}

	opts = append(opts, strata.WithContribution(func(target *T, rec *strata.Recorder) error {
		root, err := plan.StructTarget(target)
		if err != nil {
			return err
		}

		for _, bound := range b.flags {
			if err := syncTarget(cmd, root, &bound, rec); err != nil {
				return err
			}
		}

		return nil
	}))

	var loaded T

	meta, err := strata.LoadInto(&loaded, opts...)
	if err != nil {
		//nolint:wrapcheck // LoadInto already returns a contextual configuration error.
		return err
	}

	*b.cfg = loaded
	b.meta = meta

	return nil
}

// Metadata returns provenance from the latest successful load, or nil before
// the first load.
func (b *Binding[T]) Metadata() *strata.Metadata { return b.meta }

// ConfigPath returns the explicit configuration path set via --config or the
// <PREFIX>CONFIG environment variable.
func (b *Binding[T]) ConfigPath() string {
	path, _ := b.effectiveConfigPath()
	return path
}

// ConfigPathSource returns "--config", the <PREFIX>CONFIG environment variable
// name, or "" when no explicit override is active.
func (b *Binding[T]) ConfigPathSource() string {
	_, source := b.effectiveConfigPath()
	return source
}

// ConfigEnvVar returns the derived <PREFIX>CONFIG environment variable name,
// or "" when no environment prefix was configured.
func (b *Binding[T]) ConfigEnvVar() string { return b.configEnvVar }

func (b *Binding[T]) effectiveConfigPath() (string, string) {
	if b.configPath != "" {
		return b.configPath, "--config"
	}

	if b.configEnvVar != "" {
		if val := strings.TrimSpace(os.Getenv(b.configEnvVar)); val != "" {
			return val, b.configEnvVar
		}
	}

	return "", ""
}

// NoConfig reports whether --no-config was set.
func (b *Binding[T]) NoConfig() bool { return b.noConfig }

// Options returns a copy of the base strata options registered on this binding.
func (b *Binding[T]) Options() []strata.Option { return slices.Clone(b.opts) }

// Root returns the root Cobra command passed to [Bind].
func (b *Binding[T]) Root() *cobra.Command { return b.root }

// IsUnsetSecret reports whether key names a secret field whose current value
// is zero.
func (b *Binding[T]) IsUnsetSecret(key string) bool {
	if b == nil || b.cfg == nil {
		return false
	}

	return plan.IsUnsetSecret(reflect.ValueOf(*b.cfg), key)
}

// EditPath returns the file used for edits: --config, <PREFIX>CONFIG, or
// WithPath when set, otherwise the user-layer file selected by the loading options.
func (b *Binding[T]) EditPath() (string, error) {
	opts := append([]strata.Option(nil), b.opts...)
	if effPath, _ := b.effectiveConfigPath(); effPath != "" {
		opts = append(opts, strata.WithPath(effPath))
	}

	path, err := strata.EditPath(opts...)
	if err != nil {
		return "", fmt.Errorf("find user configuration file: %w", err)
	}

	return path, nil
}

// Set checks key, a dotted key such as "db.port", and value against T, then
// edits EditPath's file. A missing file reports that config init should be run
// first. It does not run ValidateWith.
func (b *Binding[T]) Set(key string, value any) (string, error) {
	path, err := b.EditPath()
	if err != nil {
		return "", err
	}

	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "", &missingConfigError{path: path, init: b.root.Name()}
	} else if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}

	if err := strata.Set[T](path, key, value, b.opts...); err != nil {
		return "", err
	}

	return path, nil
}

// Unset checks key, a dotted key such as "db.port", against T, then removes it
// from EditPath's file. A missing file reports that config init should be run
// first.
func (b *Binding[T]) Unset(key string) (string, error) {
	path, err := b.EditPath()
	if err != nil {
		return "", err
	}

	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "", &missingConfigError{path: path, init: b.root.Name()}
	} else if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}

	if err := strata.Unset[T](path, key, b.opts...); err != nil {
		return "", err
	}

	return path, nil
}

// Init writes a new user config file at EditPath, creating its parent directory.
// Secrets are omitted from the template. Additional options such as
// [strata.WithSchemaURL], [strata.WithOverwrite], or [strata.WithFileMode] may
// be passed and take precedence over options registered on Bind.
func (b *Binding[T]) Init(opts ...strata.Option) (string, error) {
	path, err := b.EditPath()
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", fmt.Errorf("create configuration directory: %w", err)
	}

	initOpts := append(slices.Clone(b.opts), opts...)
	if err := strata.Init[T](path, initOpts...); err != nil {
		return "", err
	}

	return path, nil
}

// ConfigCommand builds config show, set, unset, init, and path from this
// binding. Set, unset, init, and path run even when an existing configuration
// file is invalid.
func (b *Binding[T]) ConfigCommand() *cobra.Command {
	config := &cobra.Command{
		Use:         "config",
		Short:       "Show and edit the configuration",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{skipSelfLoadAnnotation: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			_ = cmd.Help()

			return ErrSubcommandRequired
		},
	}
	set := b.configSetCommand()
	unset := b.configUnsetCommand()
	init := b.configInitCommand()
	path := b.configPathCommand()
	SkipLoad(set, unset, init, path)
	config.AddCommand(b.configShowCommand(), set, unset, init, path)

	return config
}

func (b *Binding[T]) configShowCommand() *cobra.Command {
	var (
		showHistory bool
		jsonOutput  bool
	)

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show every setting and where its value came from",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if jsonOutput {
				return b.writeConfigShowJSON(cmd, showHistory)
			}

			return b.writeConfigShow(cmd, showHistory)
		},
	}
	cmd.Flags().BoolVar(&showHistory, "history", false, "Show overridden values from lower layers")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit configuration as JSON")

	return cmd
}

func (b *Binding[T]) writeConfigShowJSON(cmd *cobra.Command, showHistory bool) error {
	origins := b.meta.Origins()
	settings := make([]showJSONSetting, 0, len(origins))

	for _, origin := range origins {
		value := origin.RawValue
		if b.IsUnsetSecret(origin.Key) {
			value = "(unset)"
		}

		entry := showJSONSetting{
			Key:      origin.Key,
			Value:    value,
			Source:   string(origin.Source),
			Location: origin.Location(),
			History:  nil,
		}

		if showHistory {
			history := b.meta.History(origin.Key)
			if len(history) > 1 {
				entry.History = make([]showJSONHistoryEntry, 0, len(history)-1)
				for _, prior := range slices.Backward(history[:len(history)-1]) {
					entry.History = append(entry.History, showJSONHistoryEntry{
						Value:    prior.RawValue,
						Source:   string(prior.Source),
						Location: prior.Location(),
					})
				}
			}
		}

		settings = append(settings, entry)
	}

	unknown := b.meta.UnknownKeys()

	var unknownEntries []showJSONUnknownKey
	if len(unknown) > 0 {
		unknownEntries = make([]showJSONUnknownKey, 0, len(unknown))
		for _, item := range unknown {
			unknownEntries = append(unknownEntries, showJSONUnknownKey{
				Key:        item.Key,
				Source:     string(item.Source),
				Path:       item.Path,
				Line:       item.Line,
				Suggestion: item.Suggestion,
			})
		}
	}

	payload := showJSONOutput{
		Settings:    settings,
		UnknownKeys: unknownEntries,
	}

	data, err := json.Marshal(payload, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("encode configuration JSON: %w", err)
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\n", data); err != nil {
		return fmt.Errorf("write configuration JSON: %w", err)
	}

	return nil
}

func (b *Binding[T]) writeConfigShow(cmd *cobra.Command, showHistory bool) error {
	for _, unknown := range b.meta.UnknownKeys() {
		if _, err := fmt.Fprintf(
			cmd.ErrOrStderr(),
			"warning: %s: %s\n",
			unknown.Path,
			unknown.String(),
		); err != nil {
			return fmt.Errorf("write warning: %w", err)
		}
	}

	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, showColumnPadding, ' ', 0)
	if _, err := fmt.Fprintln(w, "KEY\tVALUE\tSOURCE"); err != nil {
		return fmt.Errorf("write heading: %w", err)
	}

	for _, origin := range b.meta.Origins() {
		value := origin.RawValue
		if plan.IsUnsetSecret(reflect.ValueOf(*b.cfg), origin.Key) {
			value = "(unset)"
		}

		if _, err := fmt.Fprintf(
			w,
			"%s\t%s\t%s\n",
			origin.Key,
			value,
			origin.Location(),
		); err != nil {
			return fmt.Errorf("write setting: %w", err)
		}

		if !showHistory {
			continue
		}

		history := b.meta.History(origin.Key)
		if len(history) <= 1 {
			continue
		}

		for _, prior := range slices.Backward(history[:len(history)-1]) {
			if _, err := fmt.Fprintf(
				w,
				"  (overrode)\t%s\t%s\n",
				prior.RawValue,
				prior.Location(),
			); err != nil {
				return fmt.Errorf("write setting history: %w", err)
			}
		}
	}

	if err := w.Flush(); err != nil {
		return fmt.Errorf("flush settings: %w", err)
	}

	return nil
}

func (b *Binding[T]) configUnsetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "unset <key>",
		Short: "Remove one setting from the config file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			path, err := b.Unset(args[0])
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.ErrOrStderr(), "%s: unset %s\n", path, args[0])
			if err != nil {
				return fmt.Errorf("write unset result: %w", err)
			}

			return nil
		},
	}
}

func (b *Binding[T]) configSetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Change one setting in the config file",
		Args:  cobra.ExactArgs(configSetArgCount),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			path, err := b.Set(args[0], args[1])
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.ErrOrStderr(), "%s: set %s\n", path, args[0])
			if err != nil {
				return fmt.Errorf("write set result: %w", err)
			}

			return nil
		},
	}
}

func (b *Binding[T]) configInitCommand() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a config file with every default filled in",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true

			var initOpts []strata.Option
			if force {
				initOpts = append(initOpts, strata.WithOverwrite())
			}

			path, err := b.Init(initOpts...)
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s\n", path)
			if err != nil {
				return fmt.Errorf("write init result: %w", err)
			}

			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Overwrite an existing configuration file")

	return cmd
}

func (b *Binding[T]) configPathCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Show the config file path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true

			resolved, err := b.EditPath()
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintln(cmd.OutOrStdout(), resolved); err != nil {
				return fmt.Errorf("write configuration path: %w", err)
			}

			return nil
		},
	}
}
