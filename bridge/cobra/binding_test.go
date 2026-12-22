package stratacobra_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/zigai/strata"
	stratacobra "github.com/zigai/strata/bridge/cobra"
	"github.com/zigai/strata/internal/bridgetest"
)

type cobraApp struct {
	*stratacobra.Binding[bridgetest.Config]

	root   *cobra.Command
	stderr bytes.Buffer
}

func newCobraApp(_ *testing.T, cfg *bridgetest.Config, app bridgetest.App) bridgetest.Instance {
	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}

	options := append([]strata.Option{strata.WithFormats("toml")}, app.Options...)
	b := stratacobra.Bind(root, cfg, options...)

	for _, name := range slices.Sorted(maps.Keys(app.Commands)) {
		cmd := &cobra.Command{Use: name, RunE: noop}
		for _, flag := range app.Commands[name] {
			b.FlagP(cmd.Flags(), flag.Key, flag.Short, flag.Key)
		}

		root.AddCommand(cmd)
	}

	ping := &cobra.Command{Use: "ping", RunE: noop}
	ping.Flags().String("port", "", "remote port")
	root.AddCommand(ping, b.ConfigCommand())

	return &cobraApp{Binding: b, root: root}
}

func (a *cobraApp) Run(args ...string) (string, error) {
	var out bytes.Buffer

	a.stderr.Reset()
	a.root.SetOut(&out)
	a.root.SetErr(&a.stderr)
	a.root.SetArgs(args)
	err := a.root.Execute()

	return out.String(), err
}

func (a *cobraApp) Stderr() string { return a.stderr.String() }

func noop(*cobra.Command, []string) error { return nil }

func TestCobraSharedBehavior(t *testing.T) {
	bridgetest.Run(t, newCobraApp)
}

type showSecretNode struct {
	Token strata.Secret
	Next  *showSecretNode
}

func TestCobraShowRedactsSecretCollections(t *testing.T) {
	t.Parallel()

	type config struct {
		Credentials map[string]string `strata:"credentials,secret"`
		Tokens      []strata.Secret
		Node        *showSecretNode
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(
		path,
		[]byte(
			"tokens = ['private-value']\n[credentials]\nservice = 'private-value'\n"+
				"[node.next]\ntoken = 'private-value'\n",
		),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	var (
		cfg    config
		output bytes.Buffer
	)

	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	binding := stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))
	root.AddCommand(binding.ConfigCommand())
	root.SetOut(&output)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"config", "show"})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if cfg.Node == nil || cfg.Node.Next == nil || cfg.Node.Next.Token.Value() != "private-value" {
		t.Fatalf("secret did not load: %+v", cfg)
	}

	if text := output.String(); strings.Contains(text, "private-value") ||
		!strings.Contains(text, "credentials.service") ||
		!strings.Contains(text, "node.next.token") ||
		!strings.Contains(text, "[REDACTED]") {
		t.Fatalf("show output = %q", text)
	}
}

func TestCobraSecretCollectionFlagPanics(t *testing.T) {
	t.Parallel()

	type config struct {
		Tokens []strata.Secret `strata:"tokens"`
	}

	cfg := config{Tokens: []strata.Secret{"private-value"}}
	root := &cobra.Command{Use: bridgetest.AppName}
	binding := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))

	defer func() {
		if recover() == nil {
			t.Fatal("binding a secret collection flag did not panic")
		}
	}()

	binding.Flag(root.Flags(), "tokens", "Tokens")
}

func TestCobraRequiresFormatsOnExecute(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          noop,
	}
	stratacobra.Bind(root, &cfg)
	root.SetArgs(nil)

	if err := root.Execute(); !errors.Is(err, strata.ErrNoFormats) {
		t.Fatalf("Execute error = %v, want ErrNoFormats", err)
	}
}

func TestCobraHelpShowsDefaultsAndTypes(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	b.Flag(root.Flags(), "db.port", "database port")
	b.Flag(root.Flags(), "timeout", "timeout")

	if got := root.Flags().Lookup("db-port").DefValue; got != "5432" {
		t.Fatalf("db default = %q", got)
	}

	if got := root.Flags().Lookup("timeout").Value.Type(); got != "duration" {
		t.Fatalf("timeout type = %q", got)
	}
}

func TestCobraRootHookRunsForSkippedCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	hooks := 0
	root.PersistentPreRunE = func(*cobra.Command, []string) error { hooks++; return nil }
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	root.AddCommand(b.ConfigCommand())
	root.SetOut(io.Discard)
	root.SetArgs([]string{"--config", path, "config", "set", "port", "9000"})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if hooks != 1 {
		t.Fatalf("hook count = %d", hooks)
	}
}

// Cobra runs only the nearest PersistentPreRunE, so a child with its own hook
// loads by calling Load.
func TestCobraLoadFromChildHook(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"), strata.WithEnvPrefix("CHILD_"))
	child := &cobra.Command{
		Use:               "child",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return b.Load(cmd) },
		RunE:              noop,
	}
	b.Flag(child.Flags(), "port", "port")
	root.AddCommand(child)
	t.Setenv("CHILD_PORT", "8100")
	root.SetArgs([]string{"child", "--port", "8300"})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if cfg.Port != 8300 {
		t.Fatalf("port = %d", cfg.Port)
	}
}

type bindNumber int

type bindKinds struct {
	Name     string
	Enabled  bool
	Narrow   int8
	Unsigned uint16
	Ratio    float32
	Tags     []string
	Numbers  []bindNumber
	Timeout  strata.Duration
}

func TestCobraFlagKinds(t *testing.T) {
	var cfg bindKinds

	root := &cobra.Command{Use: bridgetest.AppName, RunE: noop}

	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	for _, key := range []string{"name", "enabled", "narrow", "unsigned", "ratio", "tags", "numbers", "timeout"} {
		b.Flag(root.Flags(), key, key)
	}

	root.SetArgs(
		[]string{
			"--name",
			"demo",
			"--enabled",
			"--narrow",
			"100",
			"--unsigned",
			"65000",
			"--ratio",
			"1.25",
			"--tags",
			"a,b",
			"--numbers",
			"3,4",
			"--timeout",
			"2d",
		},
	)

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if cfg.Name != "demo" || !cfg.Enabled || cfg.Narrow != 100 || cfg.Unsigned != 65000 ||
		cfg.Ratio != 1.25 ||
		len(cfg.Tags) != 2 ||
		len(cfg.Numbers) != 2 ||
		cfg.Numbers[1] != 4 ||
		time.Duration(cfg.Timeout) != 48*time.Hour {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestCobraPersistentFlagOnChild(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	b.Flag(root.PersistentFlags(), "port", "port")

	child := &cobra.Command{Use: "child", RunE: noop}
	root.AddCommand(child)
	root.SetArgs([]string{"child", "--port", "9100"})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if cfg.Port != 9100 {
		t.Fatalf("port = %d", cfg.Port)
	}
}

// Bind keeps both kinds of root hook, which Cobra would otherwise let the
// error-returning one shadow.
func TestCobraChainsBothRootHooks(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName, RunE: noop}

	var calls []string

	root.PersistentPreRun = func(*cobra.Command, []string) { calls = append(calls, "plain") }
	root.PersistentPreRunE = func(*cobra.Command, []string) error { calls = append(calls, "error"); return nil }
	stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	root.SetArgs(nil)

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if strings.Join(calls, ",") != "plain,error" || cfg.Port != 8080 {
		t.Fatalf("calls = %v, port = %d", calls, cfg.Port)
	}
}

func TestCobraSkipsShellCompletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd} {
		t.Run(name, func(t *testing.T) {
			var cfg bridgetest.Config

			root := &cobra.Command{Use: bridgetest.AppName}
			stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))
			root.AddCommand(&cobra.Command{Use: "serve", RunE: noop})
			root.SetOut(io.Discard)
			root.SetArgs([]string{name, "serve", "--p"})

			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCobraSkipsOnlyRootLevelBuiltIns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = 9000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))

	docs := &cobra.Command{Use: "docs"}
	docs.AddCommand(&cobra.Command{Use: "help", RunE: noop})
	root.AddCommand(docs)

	root.SetArgs([]string{"docs", "help"})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if cfg.Port != 9000 {
		t.Errorf("docs help ran with port %d, want 9000 from the config file", cfg.Port)
	}
}

func TestCobraLoadsForUserGroupsNamedLikeBuiltIns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = 9000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"help", "completion"} {
		t.Run(name, func(t *testing.T) {
			var cfg bridgetest.Config

			root := &cobra.Command{Use: bridgetest.AppName}
			stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))

			group := &cobra.Command{Use: name}
			group.AddCommand(&cobra.Command{Use: "report", RunE: noop})
			root.AddCommand(group)

			root.SetArgs([]string{name, "report"})

			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}

			if cfg.Port != 9000 {
				t.Errorf(
					"%s report ran with port %d, want 9000 from the config file",
					name,
					cfg.Port,
				)
			}
		})
	}
}

func TestCobraDuplicateFlagNamePanics(t *testing.T) {
	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName}
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	b.Flag(root.Flags(), "port", "port")

	defer func() {
		if recover() == nil {
			t.Fatal("binding port twice on one flag set did not panic")
		}
	}()

	b.Flag(root.Flags(), "port", "port again")
}

func TestSecretFlagPanicQuotesKey(t *testing.T) {
	t.Parallel()

	type config struct {
		Token string `strata:"api\"key,secret"`
	}

	defer func() {
		if got, want := recover(), `secret key "api\"key" cannot be a flag`; got != want {
			t.Errorf("panic = %v, want %s", got, want)
		}
	}()

	var cfg config

	root := &cobra.Command{Use: "test"}
	binding := stratacobra.Bind(root, &cfg)
	binding.Flag(root.Flags(), `api"key`, "secret")
}

func TestCobraCanceledContextSkipsLoadAndAction(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cfg bridgetest.Config

	contributionRan := false
	actionRan := false

	root := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(*cobra.Command, []string) error {
			actionRan = true
			return nil
		},
	}
	stratacobra.Bind(
		root,
		&cfg,
		strata.WithPath(path),
		strata.WithFormats("toml"),
		strata.WithContribution(func(*bridgetest.Config, *strata.Recorder) error {
			contributionRan = true
			return nil
		}),
	)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := root.ExecuteContext(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ExecuteContext = %v, want context.Canceled", err)
	}

	if contributionRan || actionRan || cfg.Port != 0 {
		t.Fatalf(
			"ran with canceled context: contribution=%t action=%t port=%d",
			contributionRan,
			actionRan,
			cfg.Port,
		)
	}
}

func TestCobraConfigCommandRejectsUnknownSubcommand(t *testing.T) {
	t.Parallel()

	var cfg bridgetest.Config

	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"))
	root.AddCommand(b.ConfigCommand())

	root.SetArgs([]string{"config", "bogus"})

	if err := root.Execute(); err == nil {
		t.Fatal("config bogus returned nil, want unknown command error")
	}

	root.SetArgs([]string{"config"})

	if err := root.Execute(); !errors.Is(err, stratacobra.ErrSubcommandRequired) {
		t.Fatalf("bare config returned %v, want ErrSubcommandRequired", err)
	}
}

type validatedLevel string

func (l *validatedLevel) UnmarshalText(text []byte) error {
	switch string(text) {
	case "info", "debug":
		*l = validatedLevel(text)
		return nil
	default:
		return errors.New("unknown level")
	}
}

func TestCobraFlagsDecodeDurationSlicesAndTextUnmarshaler(t *testing.T) {
	t.Parallel()

	type config struct {
		Timeouts []time.Duration  `strata:"timeouts"`
		Level    validatedLevel   `strata:"level"`
		Levels   []validatedLevel `strata:"levels"`
		RawKey   []byte           `strata:"raw_key,secret"`
	}

	var (
		cfg config
		out bytes.Buffer
	)

	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(io.Discard)

	b := stratacobra.Bind(root, &cfg, strata.WithoutFileDiscovery())
	b.Flag(root.PersistentFlags(), "timeouts", "timeouts")
	b.Flag(root.PersistentFlags(), "level", "level")
	b.Flag(root.PersistentFlags(), "levels", "levels")
	root.AddCommand(b.ConfigCommand())

	root.SetArgs([]string{
		"--timeouts", "5s,7d",
		"--level", "debug",
		"--levels", "info,debug",
		"config", "show",
	})

	if err := root.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	wantTimeouts := []time.Duration{5 * time.Second, 7 * 24 * time.Hour}
	if !slices.Equal(cfg.Timeouts, wantTimeouts) {
		t.Errorf("Timeouts = %v, want %v", cfg.Timeouts, wantTimeouts)
	}

	if cfg.Level != "debug" || !slices.Equal(cfg.Levels, []validatedLevel{"info", "debug"}) {
		t.Errorf("Level=%q Levels=%v, want debug [info debug]", cfg.Level, cfg.Levels)
	}

	if !strings.Contains(out.String(), "raw_key") || !strings.Contains(out.String(), "(unset)") {
		t.Errorf("config show output = %q, want raw_key shown as (unset)", out.String())
	}

	var badCfg config

	badRoot := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          noop,
	}
	badBind := stratacobra.Bind(badRoot, &badCfg, strata.WithoutFileDiscovery())
	badBind.Flag(badRoot.Flags(), "level", "level")
	badRoot.SetArgs([]string{"--level", "bogus"})

	if err := badRoot.Execute(); err == nil {
		t.Fatal("invalid text-only flag value succeeded, want error")
	}
}

func TestCobraConfigFlagIsLongOnly(t *testing.T) {
	t.Parallel()

	var cfg bridgetest.Config

	root := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          noop,
	}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	stratacobra.Bind(root, &cfg, strata.WithoutFileDiscovery())

	if f := root.PersistentFlags().Lookup("config"); f == nil || f.Shorthand != "" {
		t.Fatalf("--config flag = %+v, want long-only", f)
	}

	root.SetArgs([]string{"-c", "other.toml"})

	if err := root.Execute(); err == nil ||
		!strings.Contains(err.Error(), "unknown shorthand flag") {
		t.Fatalf("-c execution error = %v, want unknown shorthand flag", err)
	}
}

func TestCobraNoConfigBypassesFilesAndConflictsWithConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())
	t.Setenv("APP_PORT", "8200")

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = 9999\ndb = { port = 7777 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cfg bridgetest.Config

	root := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          noop,
	}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	b := stratacobra.Bind(
		root,
		&cfg,
		strata.WithPath(path),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("APP_"),
	)
	b.Flag(root.Flags(), "db.port", "Database port")
	root.SetArgs([]string{"--no-config", "--db-port", "6100"})

	if err := root.Execute(); err != nil {
		t.Fatalf("Execute with --no-config: %v", err)
	}

	if !b.NoConfig() {
		t.Fatal("NoConfig() = false, want true")
	}

	if cfg.Port != 8200 || cfg.DB.Port != 6100 {
		t.Fatalf("config = %+v, want Port=8200 (env) and DB.Port=6100 (flag)", cfg)
	}

	if files := b.Metadata().ActiveFiles(); len(files) != 0 {
		t.Fatalf("ActiveFiles = %v, want empty under --no-config", files)
	}

	var conflictCfg bridgetest.Config

	conflictRoot := &cobra.Command{
		Use:           bridgetest.AppName,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          noop,
	}
	conflictRoot.SetOut(io.Discard)
	conflictRoot.SetErr(io.Discard)
	conflictBind := stratacobra.Bind(conflictRoot, &conflictCfg, strata.WithFormats("toml"))
	conflictRoot.SetArgs([]string{"--config", path, "--no-config"})

	if err := conflictRoot.Execute(); err == nil {
		t.Fatal("--config + --no-config succeeded, want error")
	}

	if err := conflictBind.Load(
		conflictRoot,
	); !errors.Is(
		err,
		stratacobra.ErrConflictingConfigFlags,
	) {
		t.Fatalf("direct Load error = %v, want ErrConflictingConfigFlags", err)
	}
}

func TestCobraInitForceAndStderrStatus(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("port = 9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		cfg    bridgetest.Config
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	b := stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))
	root.AddCommand(b.ConfigCommand())

	root.SetArgs([]string{"config", "init"})

	if err := root.Execute(); !errors.Is(err, strata.ErrFileExists) {
		t.Fatalf("config init without --force error = %v, want ErrFileExists", err)
	}

	stdout.Reset()
	stderr.Reset()
	root.SetArgs([]string{"config", "init", "-f"})

	if err := root.Execute(); err != nil {
		t.Fatalf("config init -f error = %v", err)
	}

	if stdout.Len() != 0 || stderr.String() != "wrote "+path+"\n" {
		t.Fatalf("init stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	root.SetArgs([]string{"config", "set", "port", "9001"})

	if err := root.Execute(); err != nil {
		t.Fatalf("config set error = %v", err)
	}

	if stdout.Len() != 0 || stderr.String() != path+": set port\n" {
		t.Fatalf("set stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	root.SetArgs([]string{"config", "unset", "port"})

	if err := root.Execute(); err != nil {
		t.Fatalf("config unset error = %v", err)
	}

	if stdout.Len() != 0 || stderr.String() != path+": unset port\n" {
		t.Fatalf("unset stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestCobraConfigShowJSON(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(
		path,
		[]byte("prot = 1\nport = 8100\ntoken = 'hunter2-secret'\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	var (
		cfg    bridgetest.Config
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	root := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	b := stratacobra.Bind(root, &cfg, strata.WithPath(path), strata.WithFormats("toml"))
	root.AddCommand(b.ConfigCommand())

	root.SetArgs([]string{"config", "show", "--json", "--history"})

	if err := root.Execute(); err != nil {
		t.Fatalf("config show --json error = %v", err)
	}

	if stderr.Len() != 0 {
		t.Fatalf("config show --json stderr = %q, want empty", stderr.String())
	}

	var parsed struct {
		Settings []struct {
			Key      string `json:"key"`
			Value    string `json:"value"`
			Source   string `json:"source"`
			Location string `json:"location"`
			History  []struct {
				Value string `json:"value"`
			} `json:"history"`
		} `json:"settings"`
		UnknownKeys []struct {
			Key        string `json:"key"`
			Path       string `json:"path"`
			Line       int    `json:"line"`
			Suggestion string `json:"suggestion"`
		} `json:"unknown_keys"`
	}

	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}

	if strings.Contains(stdout.String(), "hunter2-secret") {
		t.Fatalf("JSON leaked secret:\n%s", stdout.String())
	}

	if len(parsed.UnknownKeys) != 1 || parsed.UnknownKeys[0].Key != "prot" ||
		parsed.UnknownKeys[0].Suggestion != "port" {
		t.Fatalf("unknown_keys = %+v", parsed.UnknownKeys)
	}

	foundPort := false

	for _, s := range parsed.Settings {
		if s.Key == "port" {
			foundPort = true

			if s.Value != "8100" || len(s.History) == 0 || s.History[0].Value != "8080" {
				t.Fatalf("port setting = %+v", s)
			}
		}
	}

	if !foundPort {
		t.Fatalf("port missing from settings: %+v", parsed.Settings)
	}

	// Empty / nil metadata emits "settings": [] rather than null.
	var (
		emptyCfg    bridgetest.Config
		emptyStdout bytes.Buffer
		emptyStderr bytes.Buffer
	)

	emptyRoot := &cobra.Command{Use: bridgetest.AppName, SilenceErrors: true, SilenceUsage: true}
	emptyRoot.SetOut(&emptyStdout)
	emptyRoot.SetErr(&emptyStderr)
	emptyBind := stratacobra.Bind(emptyRoot, &emptyCfg, strata.WithoutFileDiscovery())
	cfgCmd := emptyBind.ConfigCommand()
	stratacobra.SkipLoad(cfgCmd)
	emptyRoot.AddCommand(cfgCmd)
	emptyRoot.SetArgs([]string{"config", "show", "--json"})

	if err := emptyRoot.Execute(); err != nil {
		t.Fatalf("config show --json with nil meta error = %v", err)
	}

	if !strings.Contains(emptyStdout.String(), `"settings": []`) {
		t.Fatalf("nil metadata JSON = %q, want \"settings\": []", emptyStdout.String())
	}
}

func TestCobraBindingGetters(t *testing.T) {
	t.Parallel()

	var cfg bridgetest.Config

	path := filepath.Join(t.TempDir(), "example.toml")
	if err := os.WriteFile(path, []byte("port = 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := &cobra.Command{Use: bridgetest.AppName, RunE: noop}
	b := stratacobra.Bind(root, &cfg, strata.WithFormats("toml"), strata.WithoutFileDiscovery())
	root.SetArgs([]string{"--config", path})

	if err := root.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if b.Root() != root {
		t.Fatal("Root() did not return root command")
	}

	if b.ConfigPath() != path {
		t.Fatalf("ConfigPath() = %q, want %q", b.ConfigPath(), path)
	}

	if len(b.Options()) == 0 {
		t.Fatal("Options() returned empty slice")
	}

	if !b.IsUnsetSecret("token") {
		t.Fatal("IsUnsetSecret(token) = false, want true")
	}

	if b.IsUnsetSecret("port") {
		t.Fatal("IsUnsetSecret(port) = true, want false")
	}
}
