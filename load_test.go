package strata_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zigai/strata"
)

type yamlMergeConfig struct {
	Database struct {
		Host string `strata:"dbHost"`
	}
}

type panickyConfig struct {
	Port int `strata:"port"`
}

func (p *panickyConfig) SetDefaults() {
	panic("defaults exploded")
}

type nestedPanicky struct {
	Inner panickyConfig `strata:"inner"`
}

func FuzzLoadConfiguration(f *testing.F) {
	for _, seed := range []struct {
		format string
		body   string
	}{
		{yamlFormat, "connection: {<<, [x]}\n"},
		{yamlFormat, "connection: {host: localhost, port: 9001}\n"},
		{yamlFormat, "base: &base {port: 9001}\nconnection: *base\n"},
		{yamlFormat, "nodes: [{token: private-value}]\n"},
		{jsonFormat, `{"connection":{"host":"localhost","port":9001}}`},
		{jsonFormat, `{"connection.port":9001,"unknown":{}}`},
		{tomlFormat, "[connection]\nhost = 'localhost'\nport = 9001\n"},
		{tomlFormat, "[[endpoints]]\nprot = 9001\n"},
	} {
		f.Add(seed.format, []byte(seed.body))
	}

	f.Fuzz(func(t *testing.T, format string, data []byte) {
		type endpoint struct {
			Host string
			Port int
		}

		type config struct {
			Connection endpoint
			Endpoints  []endpoint
			Services   map[string]endpoint
			Nodes      []struct{ Token strata.Secret }
		}

		_, metadata, err := strata.LoadWithMetadata[config](
			strata.WithPath("-"),
			strata.WithStdin(bytes.NewReader(data)),
			strata.WithFormats(format),
		)
		if err == nil {
			for _, unknown := range metadata.UnknownKeys() {
				if unknown.RawValue != "" {
					t.Fatalf("unknown key retained a value: %+v", unknown)
				}
			}
		}
	})
}

func TestLoadInto(t *testing.T) {
	t.Parallel()

	filePath := writeFile(t, "load_into.yaml", "app_name: into-app\nmax_retries: 42\n")

	var target cascadingConfig

	meta, err := strata.LoadInto(&target, strata.WithPath(filePath), strata.WithFormats("yaml"))
	if err != nil {
		t.Fatalf("LoadInto error: %v", err)
	}

	if target.AppName != "into-app" || target.MaxRetries != 42 {
		t.Fatalf("target = %+v, want into-app and 42", target)
	}

	if len(meta.ActiveFiles()) != 1 {
		t.Fatalf("ActiveFiles = %v, want 1 file", meta.ActiveFiles())
	}
}

func TestLoadIntoWithDefaults(t *testing.T) {
	t.Parallel()

	type customDefaults struct {
		Host string `strata:"host"`
		Port int    `strata:"port"`
	}

	seed := customDefaults{
		Host: "custom-host",
		Port: 9999,
	}

	var target customDefaults

	_, err := strata.LoadInto(&target, strata.WithoutFileDiscovery(), strata.WithDefaults(seed))
	if err != nil {
		t.Fatalf("LoadInto error: %v", err)
	}

	if target.Host != "custom-host" || target.Port != 9999 {
		t.Fatalf("target = %+v, want custom-host:9999", target)
	}
}

func TestPrecedenceCascading(t *testing.T) {
	isolateLayers(t)

	projectFile := writeFile(t, "precedence.toml", "app_name = \"project-app\"\nmax_retries = 10\n")

	t.Setenv("PREC_APP_NAME", "env-app")

	cfg, meta, err := strata.LoadWithMetadata[cascadingConfig](
		strata.WithPath(projectFile),
		strata.WithAppName("precedence"),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("PREC_"),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	if cfg.AppName != "env-app" {
		t.Errorf("AppName = %q, want env-app", cfg.AppName)
	}

	if cfg.MaxRetries != 10 {
		t.Errorf("MaxRetries = %d, want 10", cfg.MaxRetries)
	}

	if cfg.Timeout != 10*time.Second {
		t.Errorf("Timeout = %v, want 10s", cfg.Timeout)
	}

	if orig, ok := meta.Where("app_name"); !ok || orig.Source != strata.SourceEnv {
		t.Errorf("app_name origin = %+v, want SourceEnv", orig)
	}

	if orig, ok := meta.Where("max_retries"); !ok || orig.Source != strata.SourceFile {
		t.Errorf("max_retries origin = %+v, want SourceFile", orig)
	}

	if orig, ok := meta.Where("timeout"); !ok || orig.Source != strata.SourceDefault {
		t.Errorf("timeout origin = %+v, want SourceDefault", orig)
	}
}

func TestBooleanFalseOverwriteDefense(t *testing.T) {
	t.Parallel()

	filePath := writeFile(t, "sparse.toml", "app_name = \"sparse-app\"\nmax_retries = 5\n")

	cfg, meta, err := strata.LoadWithMetadata[cascadingConfig](
		strata.WithPath(filePath),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	if cfg.AppName != "sparse-app" {
		t.Errorf("AppName = %q, want sparse-app", cfg.AppName)
	}

	if cfg.MaxRetries != 5 {
		t.Errorf("MaxRetries = %d, want 5", cfg.MaxRetries)
	}

	if !cfg.AutoClean {
		t.Errorf("AutoClean = false, want true (Boolean false-overwrite defense failed!)")
	}

	if orig, ok := meta.Where("auto_clean"); !ok || orig.Source != strata.SourceDefault {
		t.Errorf("auto_clean origin = %+v, want SourceDefault", orig)
	}

	if orig, ok := meta.Where("max_retries"); !ok || orig.Source != strata.SourceFile {
		t.Errorf("max_retries origin = %+v, want SourceFile", orig)
	}
}

func TestSliceReplacementSemantics(t *testing.T) {
	t.Parallel()

	filePath := writeFile(t, "replace_slice.toml", "ignore_paths = [\"/custom/build\"]\n")

	cfg, err := strata.Load[cascadingConfig](
		strata.WithPath(filePath),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	wantPaths := []string{"/custom/build"}
	if !reflect.DeepEqual(cfg.IgnorePaths, wantPaths) {
		t.Fatalf(
			"IgnorePaths = %v, want %v (Slice replacement failed!)",
			cfg.IgnorePaths,
			wantPaths,
		)
	}
}

func TestExplicitPathOutranksWithoutFileDiscovery(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "cfg.toml", "small = 42\n")

	got, err := strata.Load[narrowConfig](
		strata.WithPath(path),
		strata.WithoutFileDiscovery(),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.Small != 42 {
		t.Fatalf("Small = %d, want 42", got.Small)
	}
}

func TestMaxFileSizeOption(t *testing.T) {
	t.Parallel()

	type Cfg struct {
		Data string `strata:"data"`
	}

	buf := bytes.NewBufferString(strings.Repeat("a", 200))

	_, err := strata.Load[Cfg](
		strata.WithPath("-"),
		strata.WithStdin(buf),
		strata.WithFormats("toml"),
		strata.WithMaxFileSize(100),
	)
	if err == nil {
		t.Fatalf("expected error for exceeding max file size, got nil")
	}
}

func TestMaxFileSizeAcceptsMaxInt64(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "cfg.toml", "small = 7\n")

	got, err := strata.Load[narrowConfig](
		strata.WithPath(path),
		strata.WithMaxFileSize(math.MaxInt64),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.Small != 7 {
		t.Fatalf("Small = %d, want 7", got.Small)
	}
}

func TestFileTooLargeIsClassifiable(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "cfg.toml", "small = 7\n")

	_, err := strata.Load[narrowConfig](
		strata.WithPath(path),
		strata.WithMaxFileSize(4),
		strata.WithFormats("toml"),
	)
	if !errors.Is(err, strata.ErrFileTooLarge) {
		t.Fatalf("err = %v, want it to wrap ErrFileTooLarge", err)
	}
}

func TestPanickingDefaultsIsReported(t *testing.T) {
	t.Parallel()

	_, err := strata.Load[panickyConfig](strata.WithoutFileDiscovery())
	if err == nil || !strings.Contains(err.Error(), "defaults exploded") {
		t.Fatalf("top-level err = %v, want the panic reported", err)
	}

	if _, err := strata.Load[nestedPanicky](strata.WithoutFileDiscovery()); err == nil {
		t.Fatal("nested panicking SetDefaults returned no error")
	} else if !strings.Contains(err.Error(), "defaults exploded") {
		t.Errorf("err = %v, want it to carry the panicking value", err)
	}
}

func TestUserLayerDotConfigEndToEnd(t *testing.T) {
	if filepath.Separator == '\\' {
		t.Skip("skipping Unix/macOS user layer test on Windows")
	}

	homeDir := t.TempDir()

	appConfigDir := filepath.Join(homeDir, ".config", "myapp")
	if err := os.MkdirAll(appConfigDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	configFile := filepath.Join(appConfigDir, "config.toml")
	if err := os.WriteFile(
		configFile,
		[]byte("port = 8181\nhost = \"dot-config-host\"\n"),
		0o600,
	); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	isolateLayers(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", homeDir)

	cfg, meta, err := strata.LoadWithMetadata[formatsTestConfig](
		strata.WithAppName("myapp"),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Port != 8181 {
		t.Errorf("cfg.Port = %d, want 8181", cfg.Port)
	}

	if cfg.Host != "dot-config-host" {
		t.Errorf("cfg.Host = %q, want dot-config-host", cfg.Host)
	}

	if orig, ok := meta.Where(portKey); !ok || orig.Source != strata.SourceUser {
		t.Errorf("port origin = %+v, want SourceUser", orig)
	}
}

func TestUntaggedStructResolution(t *testing.T) {
	type ServerConfig struct {
		Host string
		Port int
	}

	dir := t.TempDir()

	tomlPath := filepath.Join(dir, "config.toml")

	tomlContent := []byte("host = \"10.0.0.1\"\nport = 9000\n")
	if err := os.WriteFile(tomlPath, tomlContent, 0o600); err != nil {
		t.Fatal(err)
	}

	isolateLayers(t)
	t.Setenv("TESTUNTAGGED_PORT", "9999")

	cfg, meta, err := strata.LoadWithMetadata[ServerConfig](
		strata.WithPath(tomlPath),
		strata.WithAppName("myapp"),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("TESTUNTAGGED_"),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	if cfg.Host != "10.0.0.1" || cfg.Port != 9999 {
		t.Errorf("got Host=%q, Port=%d; want Host=10.0.0.1, Port=9999", cfg.Host, cfg.Port)
	}

	origin, ok := meta.Where(portKey)
	if !ok {
		t.Fatal("expected origin for port")
	}

	if origin.Source != strata.SourceEnv {
		t.Errorf("origin.Source = %v, want %v", origin.Source, strata.SourceEnv)
	}
}

func TestYAMLMergeLoadsValueAndOrigin(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{
			name: "alias",
			data: "base: &base\n  dbHost: merged.example\ndatabase:\n  <<: *base\n",
			want: "merged.example",
		},
		{name: "inline", data: "database: {<<: {dbHost: inline.example}}\n", want: "inline.example"},
		{
			name: "sequence",
			data: "first: &first {dbHost: first.example}\nsecond: &second {dbHost: second.example}\n" +
				"database:\n  <<: [*first, *second]\n",
			want: "first.example",
		},
		{
			name: "override",
			data: "base: &base {dbHost: merged.example}\ndatabase:\n  <<: *base\n  dbHost: explicit.example\n",
			want: "explicit.example",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg, meta, err := strata.LoadWithMetadata[yamlMergeConfig](
				strata.WithPath(path),
				strata.WithFormats("yaml"),
			)
			if err != nil {
				t.Fatal(err)
			}

			if cfg.Database.Host != tc.want {
				t.Fatalf("merged host = %q", cfg.Database.Host)
			}

			origin, ok := meta.Where("database.dbHost")
			if !ok || origin.Source != strata.SourceFile || origin.RawValue != tc.want {
				t.Fatalf("merged origin = %+v, %t", origin, ok)
			}
		})
	}
}

func TestOptionalPath(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "absent.toml")

	cfg, err := strata.Load[typoConfig](
		strata.WithOptionalPath(missing),
		strata.WithFormats("toml"),
	)
	if err != nil || cfg.Port != 8080 {
		t.Fatalf("optional missing file: cfg=%+v err=%v, want defaults", cfg, err)
	}

	if _, err := strata.Load[typoConfig](
		strata.WithPath(missing),
		strata.WithFormats("toml"),
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Fatalf("required missing file: err = %v, want os.ErrNotExist", err)
	}

	present := writeFile(t, "config.toml", "port = 9000\n")

	cfg, err = strata.Load[typoConfig](strata.WithOptionalPath(present), strata.WithFormats("toml"))
	if err != nil || cfg.Port != 9000 {
		t.Fatalf("optional present file: cfg=%+v err=%v, want port 9000", cfg, err)
	}

	broken := writeFile(t, "broken.toml", "port = = 1\n")
	if _, err := strata.Load[typoConfig](
		strata.WithOptionalPath(broken),
		strata.WithFormats("toml"),
	); !errors.Is(
		err,
		strata.ErrMalformed,
	) {
		t.Fatalf("optional malformed file: err = %v, want ErrMalformed", err)
	}
}

func TestWithDefaultsOverridesSetDefaults(t *testing.T) {
	t.Parallel()

	cfg, meta, err := strata.LoadWithMetadata[typoConfig](
		strata.WithDefaults(typoConfig{Host: "example", Port: 7000}),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Host != "example" || cfg.Port != 7000 {
		t.Fatalf("cfg = %+v, want WithDefaults to win over SetDefaults", cfg)
	}

	if origin, ok := meta.Where(
		portKey,
	); !ok || origin.Source != strata.SourceDefault ||
		origin.RawValue != "7000" {
		t.Fatalf("port origin = %+v, want default 7000", origin)
	}
}

func TestWithDefaultsTypeMismatch(t *testing.T) {
	t.Parallel()

	_, err := strata.Load[typoConfig](strata.WithDefaults(demoConfig{}))
	if !errors.Is(err, strata.ErrDefaultsTypeMismatch) {
		t.Fatalf("err = %v, want ErrDefaultsTypeMismatch", err)
	}
}

type layerConfig struct {
	Port int    `strata:"port"`
	Note string `strata:"note"`
}

func (c *layerConfig) SetDefaults() {
	c.Port = 1
	c.Note = "default"
}

func TestLayerPrecedenceAcrossEveryLayerSubset(t *testing.T) {
	type layers struct {
		system bool
		user   bool
		file   bool
		env    bool
	}

	for _, tc := range []struct {
		layers   layers
		wantPort int
		wantNote string
	}{
		{layers{}, 1, "default"},
		{layers{system: true}, 2, "system"},
		{layers{user: true}, 3, "default"},
		{layers{file: true}, 4, "default"},
		{layers{env: true}, 5, "default"},
		{layers{system: true, user: true}, 3, "system"},
		{layers{system: true, file: true}, 4, "system"},
		{layers{system: true, env: true}, 5, "system"},
		{layers{user: true, file: true}, 4, "default"},
		{layers{user: true, env: true}, 5, "default"},
		{layers{file: true, env: true}, 5, "default"},
		{layers{system: true, user: true, file: true}, 4, "system"},
		{layers{system: true, user: true, env: true}, 5, "system"},
		{layers{system: true, file: true, env: true}, 5, "system"},
		{layers{user: true, file: true, env: true}, 5, "default"},
		{layers{system: true, user: true, file: true, env: true}, 5, "system"},
	} {
		t.Run(fmt.Sprintf("%+v", tc.layers), func(t *testing.T) {
			systemBase, userBase := isolateLayers(t)

			opts := []strata.Option{
				strata.WithAppName("myapp"),
				strata.WithFormats("toml"),
				strata.WithEnvPrefix("MYAPP_"),
			}

			if tc.layers.system {
				writeLayerFile(t, systemBase, "port = 2\nnote = \"system\"\n")
			}

			if tc.layers.user {
				writeLayerFile(t, userBase, "port = 3\n")
			}

			if tc.layers.file {
				opts = append(opts, strata.WithPath(writeFile(t, "explicit.toml", "port = 4\n")))
			}

			if tc.layers.env {
				t.Setenv("MYAPP_PORT", "5")
			}

			got, err := strata.Load[layerConfig](opts...)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			want := layerConfig{Port: tc.wantPort, Note: tc.wantNote}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestLoadIntoKeepsSeededValues(t *testing.T) {
	t.Parallel()

	type seededConfig struct {
		Host  string   `strata:"host"`
		Port  int      `strata:"port"`
		Tags  []string `strata:"tags"`
		Debug bool     `strata:"debug"`
	}

	target := seededConfig{Host: "seeded.example", Port: 1111, Tags: []string{"a"}, Debug: true}

	path := writeFile(t, "sparse.toml", "port = 2222\n")
	if _, err := strata.LoadInto(
		&target,
		strata.WithPath(path),
		strata.WithFormats("toml"),
	); err != nil {
		t.Fatalf("LoadInto: %v", err)
	}

	want := seededConfig{Host: "seeded.example", Port: 2222, Tags: []string{"a"}, Debug: true}
	if !reflect.DeepEqual(target, want) {
		t.Fatalf("target = %+v, want %+v", target, want)
	}
}

func TestLoadWithoutOptionsReadsOnlyDefaults(t *testing.T) {
	systemBase, userBase := isolateLayers(t)
	program := filepath.Base(os.Args[0])

	for _, base := range []string{systemBase, userBase} {
		dir := filepath.Join(base, program)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(
			filepath.Join(dir, "config.toml"),
			[]byte("port = 9\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PORT", "7")
	t.Setenv("MYAPP_PORT", "8")

	got, meta, err := strata.LoadWithMetadata[layerConfig]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if want := (layerConfig{Port: 1, Note: "default"}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if files := meta.ActiveFiles(); len(files) != 0 {
		t.Fatalf("ActiveFiles = %v, want none", files)
	}
}

func TestBrokenLayerFilesFailTheLoad(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, systemBase, userBase string)
		want  error
	}{
		{"system malformed", func(t *testing.T, systemBase, _ string) {
			t.Helper()
			writeLayerFile(t, systemBase, "port = = 2\n")
		}, strata.ErrMalformed},
		{"user malformed", func(t *testing.T, _, userBase string) {
			t.Helper()
			writeLayerFile(t, userBase, "port = = 3\n")
		}, strata.ErrMalformed},
		{"user unreadable", func(t *testing.T, _, userBase string) {
			t.Helper()

			if os.Geteuid() == 0 {
				t.Skip("root reads mode 000 files")
			}

			path := writeLayerFile(t, userBase, "port = 3\n")
			if err := os.Chmod(path, 0o000); err != nil {
				t.Fatal(err)
			}
		}, fs.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			systemBase, userBase := isolateLayers(t)
			tc.setup(t, systemBase, userBase)

			got, err := strata.Load[layerConfig](
				strata.WithAppName("myapp"),
				strata.WithFormats("toml"),
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want it to wrap %v", err, tc.want)
			}

			if got != (layerConfig{}) {
				t.Fatalf("got %+v, want the zero value on error", got)
			}
		})
	}
}

func TestWithoutFileDiscoverySkipsPopulatedLayers(t *testing.T) {
	systemBase, userBase := isolateLayers(t)
	writeLayerFile(t, systemBase, "port = 2\nnote = \"system\"\n")
	writeLayerFile(t, userBase, "port = 3\nnote = \"user\"\n")
	path := writeFile(t, "explicit.toml", "port = 4\n")

	got, meta, err := strata.LoadWithMetadata[layerConfig](
		strata.WithAppName(
			"myapp",
		),
		strata.WithFormats("toml"),
		strata.WithoutFileDiscovery(),
		strata.WithPath(path),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if want := (layerConfig{Port: 4, Note: "default"}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if files := meta.ActiveFiles(); !reflect.DeepEqual(files, []string{path}) {
		t.Fatalf("ActiveFiles = %v, want [%s]", files, path)
	}
}

func TestLoadRejectsBadTargetsAndDirectoryPaths(t *testing.T) {
	t.Parallel()

	if _, err := strata.LoadInto[layerConfig](nil); !errors.Is(err, strata.ErrInvalidTarget) {
		t.Errorf("nil target: err = %v, want ErrInvalidTarget", err)
	}

	t.Run("non-struct target", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("LoadInto(*int) panicked: %v", r)
			}
		}()

		var notStruct int
		if _, err := strata.LoadInto(&notStruct); !errors.Is(err, strata.ErrInvalidTarget) {
			t.Errorf("err = %v, want ErrInvalidTarget", err)
		}
	})

	dir := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := strata.Load[layerConfig](
		strata.WithPath(dir),
		strata.WithFormats("toml"),
	); !errors.Is(
		err,
		strata.ErrPathIsDirectory,
	) {
		t.Errorf("directory path: err = %v, want ErrPathIsDirectory", err)
	}
}

func TestWithDefaultsRanksBelowFilesAndEnv(t *testing.T) {
	t.Setenv("WD_HOST", "env.example")

	path := writeFile(t, "config.toml", "port = 9000\n")

	got, meta, err := strata.LoadWithMetadata[typoConfig](
		strata.WithDefaults(
			typoConfig{Host: "defaults.example", Port: 7000, Database: typoDatabase{Port: 5432}},
		),
		strata.WithPath(path),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("WD_"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := typoConfig{Host: "env.example", Port: 9000, Database: typoDatabase{Port: 5432}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	for key, source := range map[string]strata.SourceKind{
		"host":          strata.SourceEnv,
		portKey:         strata.SourceFile,
		"database.port": strata.SourceDefault,
	} {
		if origin, ok := meta.Where(key); !ok || origin.Source != source {
			t.Errorf("%s origin = %+v, want %s", key, origin, source)
		}
	}
}

// PanickyEmbedded is exported so that its SetDefaults, reached through a nil
// embedded pointer, is one the loader calls.
type PanickyEmbedded struct {
	Port int `strata:"port"`
}

func (p *PanickyEmbedded) SetDefaults() {
	p.Port = 1

	panic("embedded defaults exploded")
}

type nilEmbeddedDefaults struct {
	*PanickyEmbedded
}

func TestPanickingDefaultsWrapTheSentinel(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		load func() error
	}{
		{"top level", func() error { _, err := strata.Load[panickyConfig](); return err }},
		{"nested field", func() error { _, err := strata.Load[nestedPanicky](); return err }},
		{"nil embedded pointer", func() error { _, err := strata.Load[nilEmbeddedDefaults](); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Load panicked: %v", r)
				}
			}()

			if err := tc.load(); !errors.Is(err, strata.ErrSetDefaultsPanicked) {
				t.Fatalf("err = %v, want ErrSetDefaultsPanicked", err)
			}
		})
	}
}

func TestStdinOriginIsStdin(t *testing.T) {
	t.Parallel()

	got, meta, err := strata.LoadWithMetadata[formatsTestConfig](
		strata.WithPath(
			"-",
		),
		strata.WithStdin(strings.NewReader("port: 9000\nhost: h\n")),
		strata.WithFormats("yaml", "toml"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got != (formatsTestConfig{Port: 9000, Host: "h"}) {
		t.Fatalf("got %+v", got)
	}

	want := strata.Origin{
		Key:      portKey,
		Source:   strata.SourceStdin,
		Path:     "-",
		Line:     1,
		RawValue: "9000",
	}
	if origin, _ := meta.Where(portKey); origin != want {
		t.Fatalf("port origin = %+v, want %+v", origin, want)
	}
}

func TestMaxFileSizeBoundary(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20

	sized := func(n int) string {
		const head = "host = '"
		return head + strings.Repeat("a", n-len(head)-2) + "'\n"
	}

	for _, tc := range []struct {
		name  string
		limit int64
		size  int
		want  error
	}{
		{"at the limit", 64, 64, nil},
		{"one over the limit", 64, 65, strata.ErrFileTooLarge},
		{"zero means 1 MiB, at it", 0, mib, nil},
		{"zero means 1 MiB, one over", 0, mib + 1, strata.ErrFileTooLarge},
		{"negative means 1 MiB, one over", -1, mib + 1, strata.ErrFileTooLarge},
	} {
		doc := sized(tc.size)

		for source, opts := range map[string]func(t *testing.T) []strata.Option{
			"file": func(t *testing.T) []strata.Option {
				t.Helper()

				return []strata.Option{strata.WithPath(writeFile(t, "c.toml", doc))}
			},
			"stdin": func(*testing.T) []strata.Option {
				return []strata.Option{strata.WithPath("-"), strata.WithStdin(strings.NewReader(doc))}
			},
		} {
			t.Run(tc.name+" "+source, func(t *testing.T) {
				t.Parallel()

				got, err := strata.Load[formatsTestConfig](
					append(
						opts(t),
						strata.WithFormats("toml"),
						strata.WithMaxFileSize(tc.limit),
					)...,
				)
				if !errors.Is(err, tc.want) || tc.want == nil && err != nil {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}

				if tc.want == nil && len(got.Host) != tc.size-len("host = ''\n") {
					t.Fatalf("host has %d bytes, want the whole document read", len(got.Host))
				}
			})
		}
	}
}

type embeddedDefaults struct {
	Port int `strata:"port"`
}

func (e *embeddedDefaults) SetDefaults() { e.Port = 4242 }

type outerWithUnexportedEmbed struct {
	embeddedDefaults

	Host string `strata:"host"`
}

type embeddedNestedDefaults struct {
	Timeout int `strata:"timeout"`
}

func (e *embeddedNestedDefaults) SetDefaults() { e.Timeout = 30 }

type embeddedWithNested struct {
	embeddedDefaults

	Nested embeddedNestedDefaults `strata:"nested"`
}

type outerWithOwnAndUnexportedDefaults struct {
	embeddedWithNested

	Host string `strata:"host"`
}

func (o *outerWithOwnAndUnexportedDefaults) SetDefaults() { o.Host = "override" }

func TestSetDefaultsRunsOnUnexportedEmbeddedStruct(t *testing.T) {
	t.Parallel()

	got, meta, err := strata.LoadWithMetadata[outerWithUnexportedEmbed]()
	if err != nil {
		t.Fatalf("LoadWithMetadata: %v", err)
	}

	if got.Port != 4242 {
		t.Fatalf("port = %d, want 4242 from the embedded SetDefaults", got.Port)
	}

	origin, ok := meta.Where("port")
	if !ok || origin.Source != strata.SourceDefault || origin.RawValue != "4242" {
		t.Fatalf("Where(port) = %+v, %t; want default 4242", origin, ok)
	}

	outer, outerMeta, err := strata.LoadWithMetadata[outerWithOwnAndUnexportedDefaults]()
	if err != nil {
		t.Fatalf("LoadWithMetadata(outer): %v", err)
	}

	if outer.Port != 4242 || outer.Nested.Timeout != 30 || outer.Host != "override" {
		t.Fatalf("outer = %+v, want port=4242 timeout=30 host=override", outer)
	}

	if o, ok := outerMeta.Where("nested.timeout"); !ok || o.RawValue != "30" {
		t.Fatalf("Where(nested.timeout) = %+v, %t; want 30", o, ok)
	}
}

type outerWithNilUnexportedEmbed struct {
	*embeddedDefaults

	Host string `strata:"host"`
}

func TestSetDefaultsSkipsNilUnexportedEmbeddedPointer(t *testing.T) {
	t.Parallel()

	got, err := strata.Load[outerWithNilUnexportedEmbed]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.embeddedDefaults != nil {
		t.Fatalf("embedded pointer = %+v, want it left nil", got.embeddedDefaults)
	}
}

type ExcludedEmbeddedDefaults struct {
	Value int `strata:"value"`
}

type outerWithExcludedEmbed struct {
	*ExcludedEmbeddedDefaults `strata:"-"`

	Host string `strata:"host"`
}

func TestLoadLeavesExcludedEmbeddedPointerNil(t *testing.T) {
	t.Parallel()

	got, err := strata.Load[outerWithExcludedEmbed]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.ExcludedEmbeddedDefaults != nil {
		t.Fatalf("excluded embedded pointer = %+v, want it left nil", got.ExcludedEmbeddedDefaults)
	}
}

type invalidLayoutLeft struct{ Port int }

func (l *invalidLayoutLeft) SetDefaults() {
	if l.Port == 0 {
		l.Port = 8080
	}
}

type invalidLayoutRight struct{ Port int }

func TestInvalidLayoutsAreRejected(t *testing.T) {
	t.Parallel()

	type twoInlineMaps struct {
		A map[string]int `strata:",inline"`
		B map[string]int `                 yaml:",inline"`
	}

	type inlineScalar struct {
		N int `strata:",inline"`
	}

	type inlineIntKeys struct {
		M map[int]string `strata:",inline"`
	}

	type sameDepthKeys struct {
		Left  invalidLayoutLeft  `strata:",inline"`
		Right invalidLayoutRight `strata:",inline"`
	}

	type inlineSelfEncoder struct {
		At time.Time `strata:",inline"`
	}

	type doublePointer struct {
		Inner **invalidLayoutLeft `strata:"inner"`
	}

	type inlineDoublePointer struct {
		Inner **invalidLayoutLeft `strata:",inline"`
	}

	for name, load := range map[string]func() error{
		"two inline maps":       func() error { _, err := strata.Load[twoInlineMaps](); return err },
		"inline scalar":         func() error { _, err := strata.Load[inlineScalar](); return err },
		"inline map int keys":   func() error { _, err := strata.Load[inlineIntKeys](); return err },
		"same depth duplicates": func() error { _, err := strata.Load[sameDepthKeys](); return err },
		"inline self encoder":   func() error { _, err := strata.Load[inlineSelfEncoder](); return err },
		"double pointer":        func() error { _, err := strata.Load[doublePointer](); return err },
		"init": func() error {
			return strata.Init[inlineDoublePointer](filepath.Join(t.TempDir(), "c.toml"))
		},
		"schema": func() error { _, err := strata.Schema[sameDepthKeys](); return err },
		"save": func() error {
			return strata.Save(filepath.Join(t.TempDir(), "c.json"), twoInlineMaps{})
		},
		"set": func() error {
			return strata.Set[inlineScalar](writeFile(t, "c.yaml", "n: 1\n"), "n", 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := load(); !errors.Is(err, strata.ErrInvalidLayout) {
				t.Fatalf("err = %v, want ErrInvalidLayout", err)
			}
		})
	}
}

type shadowingInner struct {
	Port int
	Host string
}

type shadowingConfig struct {
	shadowingInner `strata:",inline"`

	Port int
}

func (c *shadowingConfig) SetDefaults() {
	c.shadowingInner.Port = 1
	c.Port = 2
}

func TestShallowerFieldsOwnTheirKeys(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "config.yaml", "port: 9\nhost: h\n")

	got, err := strata.Load[shadowingConfig](
		strata.WithPath(path),
		strata.WithFormats(yamlFormat),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if got.Port != 9 || got.shadowingInner.Port != 1 || got.Host != "h" {
		t.Fatalf(
			"loaded %+v, want the outer port from the file and the shadowed one left at its default",
			got,
		)
	}
}

func TestWithDefaultsLoadLeavesTheDefaultsValueUnchanged(t *testing.T) {
	t.Parallel()

	type inner struct{ X int }

	type config struct {
		M  map[string]int
		P  *inner
		S  []int
		SP []*inner
		N  *big.Int
	}

	path := writeFile(
		t,
		"config.json",
		`{"m": {"y": 2}, "p": {"x": 5}, "s": [7], "sp": [{"x": 6}], "n": 2}`,
	)
	defaults := config{
		M:  map[string]int{"x": 1},
		P:  &inner{X: 1},
		S:  []int{1},
		SP: []*inner{{X: 1}},
		N:  big.NewInt(1),
	}
	option := strata.WithDefaults(defaults)

	for range 2 {
		cfg, err := strata.Load[config](strata.WithPath(path), strata.WithFormats("json"), option)
		if err != nil {
			t.Fatal(err)
		}

		if len(cfg.M) != 2 || cfg.P.X != 5 || cfg.S[0] != 7 || cfg.SP[0].X != 6 ||
			cfg.N.Int64() != 2 {
			t.Fatalf("cfg = %+v, want the file values over the defaults", cfg)
		}
	}

	if len(defaults.M) != 1 || defaults.P.X != 1 || defaults.S[0] != 1 ||
		defaults.SP[0].X != 1 || defaults.N.Int64() != 1 {
		t.Fatalf(
			"Load changed the defaults: M=%v P.X=%d S=%v SP[0].X=%d N=%v",
			defaults.M,
			defaults.P.X,
			defaults.S,
			defaults.SP[0].X,
			defaults.N,
		)
	}
}

func TestWithDefaultsEnvironmentLeavesTheDefaultsValueUnchanged(t *testing.T) {
	type config struct{ N *big.Int }

	defaults := config{N: big.NewInt(1)}

	t.Setenv("APP_N", "2")

	cfg, err := strata.Load[config](strata.WithEnvPrefix("APP_"), strata.WithDefaults(defaults))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.N.Int64() != 2 || defaults.N.Int64() != 1 {
		t.Fatalf("loaded N = %v, defaults N = %v; want 2 and 1", cfg.N, defaults.N)
	}
}

type privateCounter struct{ n *int }

func (c privateCounter) UnmarshalText(text []byte) error {
	n, err := strconv.Atoi(string(text))
	if err != nil {
		return fmt.Errorf("counter: %w", err)
	}

	*c.n = n

	return nil
}

func TestWithDefaultsDecoderCannotWriteThroughPrivatePointers(t *testing.T) {
	t.Parallel()

	type config struct{ C privateCounter }

	path := writeFile(t, "config.json", `{"c": "5"}`)
	n := 1
	defaults := config{C: privateCounter{n: &n}}

	cfg, err := strata.Load[config](
		strata.WithPath(path),
		strata.WithFormats("json"),
		strata.WithDefaults(defaults),
	)
	if err != nil {
		t.Fatal(err)
	}

	if *cfg.C.n != 5 || n != 1 {
		t.Fatalf("loaded %d, defaults %d; want 5 and 1", *cfg.C.n, n)
	}
}

func TestWithDefaultsKeptSliceIsNotSharedWithDefaults(t *testing.T) {
	t.Parallel()

	type config struct {
		S    []int
		Port int
	}

	path := writeFile(t, "config.json", `{"port": 2}`)
	defaults := config{S: []int{1}}
	option := strata.WithDefaults(defaults)

	for range 2 {
		cfg, err := strata.Load[config](strata.WithPath(path), strata.WithFormats("json"), option)
		if err != nil {
			t.Fatal(err)
		}

		if cfg.Port != 2 || len(cfg.S) != 1 || cfg.S[0] != 1 {
			t.Fatalf("cfg = %+v, want the default slice and the file port", cfg)
		}

		cfg.S[0] = 9
	}

	if defaults.S[0] != 1 {
		t.Fatalf("writing a loaded slice changed the defaults: %v", defaults.S)
	}
}

type nestedDefaultsDatabase struct{ Port int }

func (d *nestedDefaultsDatabase) SetDefaults() { d.Port = 5432 }

type nestedDefaultsParent struct {
	DB      nestedDefaultsDatabase
	Replica *nestedDefaultsDatabase
	Backup  *nestedDefaultsDatabase
}

func (c *nestedDefaultsParent) SetDefaults() {
	c.DB.Port = 6000
	c.Replica = &nestedDefaultsDatabase{Port: 7000}
}

func TestParentSetDefaultsWinsOverNestedSetDefaults(t *testing.T) {
	t.Parallel()

	cfg, meta, err := strata.LoadWithMetadata[nestedDefaultsParent]()
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DB.Port != 6000 || cfg.Replica.Port != 7000 || cfg.Backup.Port != 5432 {
		t.Fatalf("db = %d, replica = %d, backup = %d; want 6000, 7000, 5432",
			cfg.DB.Port, cfg.Replica.Port, cfg.Backup.Port)
	}

	if origin, _ := meta.Where("replica.port"); origin.RawValue != "7000" {
		t.Fatalf("replica.port origin = %+v, want 7000", origin)
	}
}

func TestJSONSchemaPropertyIsNotDecodedIntoInlineMap(t *testing.T) {
	t.Parallel()

	type config struct {
		Port   int            `json:"port"`
		Extras map[string]int `strata:",inline"`
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := strata.Init[config](
		path,
		strata.WithSchemaURL("https://example.test/schema.json"),
	); err != nil {
		t.Fatalf("Init: %v", err)
	}

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(path),
		strata.WithFormats("json"),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(cfg.Extras) != 0 {
		t.Fatalf("Extras = %v, want empty", cfg.Extras)
	}

	if origin, ok := meta.Where("$schema"); ok {
		t.Fatalf("Where($schema) = %+v, want none", origin)
	}
}

func TestWithStdinOsStdinIsNotCached(t *testing.T) {
	type config struct {
		Port int `toml:"port"`
	}

	origStdin := os.Stdin
	defer func() { os.Stdin = origStdin }()

	pipe := func(content string) *os.File {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe: %v", err)
		}

		t.Cleanup(func() { _ = r.Close() })

		if _, err := w.WriteString(content); err != nil {
			t.Fatalf("write: %v", err)
		}

		if err := w.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}

		return r
	}

	os.Stdin = pipe("port = 1111\n")

	first, err := strata.Load[config](
		strata.WithPath("-"),
		strata.WithFormats("toml"),
		strata.WithStdin(os.Stdin),
	)
	if err != nil {
		t.Fatalf("first Load: %v", err)
	}

	os.Stdin = pipe("port = 2222\n")

	second, err := strata.Load[config](
		strata.WithPath("-"),
		strata.WithFormats("toml"),
		strata.WithStdin(os.Stdin),
	)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}

	if first.Port != 1111 || second.Port != 2222 {
		t.Fatalf("ports = (%d, %d), want (1111, 2222)", first.Port, second.Port)
	}
}

func TestWithStdinWithoutDashPathReturnsError(t *testing.T) {
	t.Parallel()

	type config struct {
		Port int `toml:"port"`
	}

	_, err := strata.Load[config](
		strata.WithStdin(strings.NewReader("port = 8080\n")),
		strata.WithFormats("toml"),
		strata.WithoutFileDiscovery(),
	)
	if !errors.Is(err, strata.ErrStdinWithoutPath) {
		t.Fatalf("Load error = %v, want ErrStdinWithoutPath", err)
	}
}
