package strataurfave

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"github.com/zigai/strata"
	"github.com/zigai/strata/internal/defaulter"
	"github.com/zigai/strata/internal/plan"
)

const (
	showColumnPadding = 2
	configSetArgCount = 2

	shellCompletionFlag = "--generate-shell-completion"

	skipLoadMetadataKey     = "github.com/zigai/strata/skip-load"
	skipSelfLoadMetadataKey = "github.com/zigai/strata/skip-self-load"
)

var (
	errSetArgs        = errors.New("set requires a key and value")
	errUnsetArgs      = errors.New("unset requires a key")
	errUnexpectedArgs = errors.New("command accepts no arguments")
)

type missingConfigError struct{ path string }

type boundFlag struct {
	target plan.Leaf
	flag   cli.Flag
}

// Binding connects urfave/cli flags to a configuration struct and records the
// metadata from its most recent successful load.
type Binding[T any] struct {
	cfg        *T
	opts       []strata.Option
	meta       *strata.Metadata
	flags      []boundFlag
	defaults   reflect.Value
	configPath string
	appName    string
}

func (e *missingConfigError) Error() string {
	return e.path + " does not exist; create it with config init"
}

func (e *missingConfigError) Unwrap() error { return fs.ErrNotExist }

// Bind prepares key-based flags for cfg. Set the root command's Before to
// [Binding.Before] and include [Binding.ConfigFlag] to enable --config.
// The root command name selects the default system and user config layers. Pass
// [strata.WithFormats] to enable file loading; without it, command execution
// returns [strata.ErrNoFormats].
func Bind[T any](cfg *T, opts ...strata.Option) *Binding[T] {
	if cfg == nil || reflect.TypeFor[T]().Kind() != reflect.Struct {
		panic("strataurfave.Bind requires a pointer to a struct")
	}

	var defaults T
	if err := defaulter.Apply(&defaults); err != nil {
		panic(err)
	}

	return &Binding[T]{
		cfg:        cfg,
		opts:       opts,
		meta:       nil,
		flags:      nil,
		defaults:   reflect.ValueOf(defaults),
		configPath: "",
		appName:    "",
	}
}

// SkipLoad marks commands whose execution must bypass configuration loading.
// A marked parent also skips loading for its descendants.
func SkipLoad(cmds ...*cli.Command) {
	for _, cmd := range cmds {
		if cmd == nil {
			continue
		}

		if cmd.Metadata == nil {
			cmd.Metadata = make(map[string]any)
		}

		cmd.Metadata[skipLoadMetadataKey] = true
	}
}

func hasSkipLoad(cmd *cli.Command) bool {
	if cmd == nil || cmd.Metadata == nil {
		return false
	}

	skip, _ := cmd.Metadata[skipLoadMetadataKey].(bool)

	return skip
}

func hasSkipSelfLoad(cmd *cli.Command) bool {
	if cmd == nil || cmd.Metadata == nil {
		return false
	}

	skip, _ := cmd.Metadata[skipSelfLoadMetadataKey].(bool)

	return skip
}

// Flag returns a typed cli.Flag for key, a dotted key such as "db.port",
// with its SetDefaults value. The flag name joins the key's tokens with
// hyphens, as in --db-port. Invalid, unsupported, or secret keys panic. All
// non-empty aliases are registered as flag aliases.
func (b *Binding[T]) Flag(key string, usage string, aliases ...string) cli.Flag {
	target, err := plan.LeafFor(reflect.TypeFor[T](), key)
	if err != nil {
		panic(err)
	}

	if target.IsSecret {
		panic(fmt.Sprintf(`secret key %q cannot be a flag`, key))
	}

	var flagAliases []string

	for _, alias := range aliases {
		if alias != "" {
			flagAliases = append(flagAliases, alias)
		}
	}

	target.Usage = usage

	storage := reflect.New(plan.StorageTypeFor(target.Kind, target.Type))
	if err := plan.SeedStorage(storage, b.defaults, &target); err != nil {
		panic(err)
	}

	flag, err := bindFlag(&pendingFlag{target: target, storage: storage, aliases: flagAliases})
	if err != nil {
		panic(err)
	}

	b.flags = append(b.flags, boundFlag{target: target, flag: flag})

	return flag
}

// ConfigFlag returns the -c/--config flag used by this binding.
func (b *Binding[T]) ConfigFlag() cli.Flag {
	return &cli.StringFlag{
		Name:        "config",
		Aliases:     []string{"c"},
		Usage:       "config file to load on top of the user config",
		Destination: &b.configPath,
	}
}

// Before loads the selected command's configuration before its action. Assign
// it to the root command's Before hook. Commands marked with [SkipLoad] and
// commands created by ConfigCommand for set, unset, init, and path skip
// loading so they can run without a valid configuration file.
func (b *Binding[T]) Before(ctx context.Context, cmd *cli.Command) (context.Context, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ctx, fmt.Errorf("load configuration: %w", err)
		}
	}

	root := cmd.Root()
	b.appName = root.Name

	selected, skip := resolveCommand(root)
	if skip || hasSkipSelfLoad(selected) || isBuiltIn(selected) || completionRequested(root) {
		return ctx, nil
	}

	return ctx, b.Load(selected)
}

func resolveCommand(root *cli.Command) (*cli.Command, bool) {
	selected := root
	skip := hasSkipLoad(selected)

	for {
		next := selected.Command(selected.Args().First())
		if next == nil && selected.DefaultCommand != "" {
			next = selected.Command(selected.DefaultCommand)
		}

		if next == nil || next == selected {
			break
		}

		selected = next
		skip = skip || hasSkipLoad(selected)
	}

	return selected, skip
}

func isBuiltIn(cmd *cli.Command) bool {
	for _, current := range cmd.Lineage() {
		lineage := current.Lineage()

		switch {
		case current.Name == "help" && len(lineage) == 2:
			return true
		case current.Name == "completion" && len(lineage) == 2:
			return true
		}
	}

	return false
}

// urfave/cli removes its completion flag before Before runs and keeps
// that state private, so process arguments are the only public signal.
func completionRequested(root *cli.Command) bool {
	return root.EnableShellCompletion && len(os.Args) > 1 &&
		os.Args[len(os.Args)-1] == shellCompletionFlag
}

// Load merges defaults, files, environment, and changed bound flags into cfg.
func (b *Binding[T]) Load(cmd *cli.Command) error {
	opts := append([]strata.Option{strata.WithAppName(cmd.Root().Name)}, b.opts...)
	if b.configPath != "" {
		opts = append(opts, strata.WithPath(b.configPath))
	}

	opts = append(opts, strata.WithContribution(func(target *T, rec *strata.Recorder) error {
		root, err := plan.StructTarget(target)
		if err != nil {
			return err
		}

		for _, bound := range b.flags {
			if !sameFlag(activeFlag(cmd, bound.target.FlagName), bound.flag) {
				continue
			}

			t := bound.target
			if err := syncTarget(cmd, root, &t, rec); err != nil {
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

func activeFlag(cmd *cli.Command, name string) cli.Flag {
	for _, current := range cmd.Lineage() {
		for _, flag := range current.Flags {
			if slices.Contains(flag.Names(), name) {
				return flag
			}
		}

		for _, group := range current.MutuallyExclusiveFlags {
			for _, flags := range group.Flags {
				for _, flag := range flags {
					if slices.Contains(flag.Names(), name) {
						return flag
					}
				}
			}
		}
	}

	return nil
}

func sameFlag(left cli.Flag, right cli.Flag) bool {
	a := reflect.ValueOf(left)
	b := reflect.ValueOf(right)

	return a.IsValid() && b.IsValid() && a.Kind() == reflect.Pointer &&
		b.Kind() == reflect.Pointer &&
		a.Pointer() == b.Pointer()
}

// Metadata returns provenance from the latest successful load, or nil before
// the first load.
func (b *Binding[T]) Metadata() *strata.Metadata { return b.meta }

// EditPath returns the file used for edits: --config or WithPath when set,
// otherwise the user-layer file selected by the loading options. Before
// [Binding.Before] has observed the root command's name, pass
// [strata.WithAppName] or [strata.WithPath] to [Bind].
func (b *Binding[T]) EditPath() (string, error) {
	var opts []strata.Option
	if b.appName != "" {
		opts = append(opts, strata.WithAppName(b.appName))
	}

	opts = append(opts, b.opts...)
	if b.configPath != "" {
		opts = append(opts, strata.WithPath(b.configPath))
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
		return "", &missingConfigError{path: path}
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
		return "", &missingConfigError{path: path}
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
func (b *Binding[T]) ConfigCommand() *cli.Command {
	set := b.configSetCommand()
	unset := b.configUnsetCommand()
	init := b.configInitCommand()
	path := b.configPathCommand()
	SkipLoad(set, unset, init, path)
	config := &cli.Command{
		Name:     "config",
		Usage:    "Show and edit the configuration",
		Metadata: map[string]any{skipSelfLoadMetadataKey: true},
		Commands: []*cli.Command{b.configShowCommand(), set, unset, init, path},
	}

	return config
}

func (b *Binding[T]) configShowCommand() *cli.Command {
	return &cli.Command{
		Name:  "show",
		Usage: "Show every setting and where its value came from",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "history",
				Usage: "show overridden values from lower layers",
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 0 {
				return fmt.Errorf("%w: %s", errUnexpectedArgs, cmd.Args().First())
			}

			return b.writeConfigShow(cmd, cmd.Bool("history"))
		},
	}
}

func (b *Binding[T]) writeConfigShow(cmd *cli.Command, showHistory bool) error {
	for _, unknown := range b.meta.UnknownKeys() {
		if _, err := fmt.Fprintf(
			cmd.ErrWriter,
			"warning: %s: %s\n",
			unknown.Path,
			unknown.String(),
		); err != nil {
			return fmt.Errorf("write warning: %w", err)
		}
	}

	w := tabwriter.NewWriter(cmd.Writer, 0, 0, showColumnPadding, ' ', 0)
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

func (b *Binding[T]) configUnsetCommand() *cli.Command {
	return &cli.Command{
		Name:      "unset",
		Usage:     "Remove one setting from the config file",
		ArgsUsage: "<key>",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errUnsetArgs
			}

			path, err := b.Unset(cmd.Args().First())
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintf(
				cmd.Writer,
				"%s: unset %s\n",
				path,
				cmd.Args().First(),
			); err != nil {
				return fmt.Errorf("write unset result: %w", err)
			}

			return nil
		},
	}
}

func (b *Binding[T]) configSetCommand() *cli.Command {
	return &cli.Command{
		Name:      "set",
		Usage:     "Change one setting in the config file",
		ArgsUsage: "<key> <value>",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != configSetArgCount {
				return errSetArgs
			}

			path, err := b.Set(cmd.Args().Get(0), cmd.Args().Get(1))
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintf(
				cmd.Writer,
				"%s: set %s\n",
				path,
				cmd.Args().Get(0),
			); err != nil {
				return fmt.Errorf("write set result: %w", err)
			}

			return nil
		},
	}
}

func (b *Binding[T]) configInitCommand() *cli.Command {
	return &cli.Command{
		Name:  "init",
		Usage: "Write a config file with every default filled in",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 0 {
				return fmt.Errorf("%w: %s", errUnexpectedArgs, cmd.Args().First())
			}

			path, err := b.Init()
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintln(cmd.Writer, "wrote", path); err != nil {
				return fmt.Errorf("write init result: %w", err)
			}

			return nil
		},
	}
}

func (b *Binding[T]) configPathCommand() *cli.Command {
	return &cli.Command{
		Name:  "path",
		Usage: "Show the config file path",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 0 {
				return fmt.Errorf("%w: %s", errUnexpectedArgs, cmd.Args().First())
			}

			resolved, err := b.EditPath()
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintln(cmd.Writer, resolved); err != nil {
				return fmt.Errorf("write configuration path: %w", err)
			}

			return nil
		},
	}
}
