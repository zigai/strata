package strata_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zigai/strata"
)

type nestedPrimitiveConfig struct {
	Nested *struct {
		Enabled bool
		Token   string `strata:",secret"`
	}
}

type mixedCaseConfig struct {
	Alpha    int
	MaxConns int `strata:"maxConns"`
	Zeta     int
}

type stdinFormatConfig struct {
	Alpha int `strata:"alpha"`
}

type customKeyFileConfig struct {
	APIKey string `strata:"apiKey" json:"apiKey"`
}

func (c *customKeyFileConfig) SetDefaults() {
	c.APIKey = "default"
}

func TestProvenanceMetadata(t *testing.T) {
	t.Parallel()

	rec := strata.NewRecorder()

	rec.Record(strata.Origin{
		Key:      "database.port",
		Source:   strata.SourceDefault,
		Path:     "",
		Line:     0,
		RawValue: "5432",
	})

	rec.Record(strata.Origin{
		Key:      "database.port",
		Source:   strata.SourceUser,
		Path:     "/home/user/.config/myapp/config.toml",
		Line:     12,
		RawValue: "5433",
	})

	rec.Record(strata.Origin{
		Key:      "database.port",
		Source:   strata.SourceEnv,
		Path:     "MYAPP_DATABASE__PORT",
		Line:     0,
		RawValue: "9999",
	})

	meta := rec.Metadata()

	latest, ok := meta.Where("database.port")
	if !ok {
		t.Fatalf("Where(database.port) not found")
	}

	if latest.Source != strata.SourceEnv || latest.RawValue != "9999" {
		t.Errorf("latest origin = %+v, want SourceEnv 9999", latest)
	}

	rec.RecordActiveFile("/home/user/.config/myapp/config.toml")

	if len(meta.ActiveFiles()) != 1 {
		t.Errorf("ActiveFiles len = %d, want 1", len(meta.ActiveFiles()))
	}
}

func TestWhereFoldsDeclaredUnicodeKeys(t *testing.T) {
	t.Parallel()

	type config struct {
		Shelf string `strata:"ÉTAGÈRE"`
		Delta string `strata:"ǅelta"`
	}

	_, meta, err := strata.LoadWithMetadata[config]()
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"étagère", "ǆelta"} {
		if _, ok := meta.Where(key); !ok {
			t.Errorf("Where(%q) did not find the declared key it folds to", key)
		}
	}
}

func TestWhereMatchesUndeclaredKeysExactly(t *testing.T) {
	t.Parallel()

	rec := strata.NewRecorder()
	rec.Record(
		strata.Origin{Key: "ÉTAGÈRE", Source: strata.SourceEnv, Path: "ETAGERE", RawValue: "val"},
	)
	meta := rec.Metadata()

	if _, ok := meta.Where("ÉTAGÈRE"); !ok {
		t.Error("Where missed the exactly recorded key")
	}

	if origin, ok := meta.Where("étagère"); ok {
		t.Errorf("Where(/étagère) = %+v, want no match for a key no type declares", origin)
	}
}

func TestChainedJSONAliasPreservesSchemaAndProvenance(t *testing.T) {
	t.Parallel()

	cfg, meta, err := strata.LoadWithMetadata[stdinFormatConfig](
		strata.WithPath(
			"-",
		),
		strata.WithStdin(
			strings.NewReader(`{"$schema":"https://example.invalid/config.json","alpha":17}`),
		),
		strata.WithFormats(
			"settings",
		),
		strata.WithFormatAlias("settings", "intermediate"),
		strata.WithFormatAlias("intermediate", "json"),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatal(err)
	}

	origin, found := meta.Where("alpha")
	if cfg.Alpha != 17 || !found || origin.Source != strata.SourceStdin || origin.Line != 1 ||
		origin.RawValue != "17" {
		t.Fatalf("config = %+v, origin = %+v, found = %t", cfg, origin, found)
	}
}

func TestArrayReplacementRemovesDescendantOrigins(t *testing.T) {
	type endpoint struct {
		Port int
	}

	type config struct {
		Endpoints []endpoint
		Label     string
	}

	for _, test := range []struct {
		format  string
		lower   string
		empty   string
		shorter string
	}{
		{
			"json",
			`{"label":"retained","endpoints":[{"port":9000},{"port":9001}]}`,
			`{"endpoints":[]}`,
			`{"endpoints":[{"port":8000}]}`,
		},
		{
			"yaml",
			"label: retained\nendpoints: [{port: 9000}, {port: 9001}]\n",
			"endpoints: []\n",
			"endpoints: [{port: 8000}]\n",
		},
		{
			"toml",
			"label = 'retained'\nendpoints = [{port = 9000}, {port = 9001}]\n",
			"endpoints = []\n",
			"endpoints = [{port = 8000}]\n",
		},
	} {
		t.Run(test.format, func(t *testing.T) {
			systemBase, userBase := isolateLayers(t)
			t.Setenv("APPDATA", userBase)
			t.Setenv("ProgramData", systemBase)

			directory := filepath.Join(userBase, "sample")
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}

			lowerPath := filepath.Join(directory, "config."+test.format)
			if err := os.WriteFile(lowerPath, []byte(test.lower), 0o600); err != nil {
				t.Fatal(err)
			}

			for _, replacement := range []struct {
				name  string
				body  string
				ports []int
			}{
				{"empty", test.empty, nil},
				{"shorter", test.shorter, []int{8000}},
			} {
				t.Run(replacement.name, func(t *testing.T) {
					upperPath := writeFile(t, "override."+test.format, replacement.body)

					got, meta, err := strata.LoadWithMetadata[config](
						strata.WithAppName("sample"),
						strata.WithFormats(test.format),
						strata.WithPath(upperPath),
					)
					if err != nil {
						t.Fatal(err)
					}

					if len(got.Endpoints) != len(replacement.ports) || got.Label != "retained" {
						t.Fatalf("config = %+v", got)
					}

					if origin, found := meta.Where("endpoints.1.port"); found {
						t.Errorf("removed endpoint retained origin: %+v", origin)
					}

					if len(replacement.ports) == 0 {
						if origin, found := meta.Where("endpoints.0.port"); found {
							t.Errorf("empty array retained origin: %+v", origin)
						}
					} else if origin, found := meta.Where("endpoints.0.port"); got.Endpoints[0].Port != 8000 ||
						!found || origin.Path != upperPath || origin.RawValue != "8000" {
						t.Errorf("replacement origin = %+v, %t; config = %+v", origin, found, got)
					}

					for _, origin := range meta.Origins() {
						if strings.HasPrefix(origin.Key, "endpoints.") &&
							(len(replacement.ports) == 0 || origin.Key != "endpoints.0.port") {
							t.Errorf("Origins retained removed endpoint: %+v", origin)
						}
					}

					if origin, found := meta.Where(
						"label",
					); !found || origin.Path != lowerPath ||
						origin.RawValue != "retained" {
						t.Errorf("unrelated origin = %+v, %t", origin, found)
					}
				})
			}
		})
	}
}

func TestYAMLExplicitArrayOverridesMergedOrigins(t *testing.T) {
	t.Parallel()

	type config struct {
		Endpoints []struct{ Port int }
	}

	got, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath("-"),
		strata.WithFormats("yaml"),
		strata.WithStdin(
			strings.NewReader(
				"base: &base\n  endpoints: [{port: 9000}]\n<<: *base\nendpoints: []\n",
			),
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Endpoints) != 0 {
		t.Fatalf("endpoints = %+v, want empty", got.Endpoints)
	}

	if origin, found := meta.Where("endpoints.0.port"); found {
		t.Fatalf("overridden endpoint retained origin: %+v", origin)
	}
}

func TestYAMLAliasAndSequenceProvenance(t *testing.T) {
	t.Parallel()

	type config struct {
		Database struct{ Port int } `strata:"database"`
		Ports    []int              `strata:"ports"`
	}

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath("-"),
		strata.WithStdin(
			strings.NewReader("base: &base\n  port: 9001\ndatabase: *base\nports: [81, 444]\n"),
		),
		strata.WithFormats("yaml"),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatal(err)
	}

	origin, found := meta.Where("database.port")
	if cfg.Database.Port != 9001 || !found || origin.Source != strata.SourceStdin ||
		origin.RawValue != "9001" {
		t.Fatalf("config = %+v, alias origin = %+v, %t", cfg, origin, found)
	}

	ports, found := meta.Where("ports")
	if !found || !strings.Contains(ports.RawValue, "444") {
		t.Fatalf("ports origin = %+v, %t", ports, found)
	}
}

func TestConfigErrorDiagnostics(t *testing.T) {
	t.Parallel()

	rec := strata.NewRecorder()

	rec.Record(strata.Origin{
		Key:      "tracker.interval",
		Source:   strata.SourceEnv,
		Path:     "AHT_TRACKER_INTERVAL",
		Line:     0,
		RawValue: "invalid",
	})

	rootErr := errors.New("invalid duration")
	cfgErr := rec.Metadata().NewConfigError("tracker.interval", rootErr)

	if !errors.Is(cfgErr, rootErr) {
		t.Errorf("errors.Is(cfgErr, rootErr) = false, want true")
	}

	errStr := cfgErr.Error()

	wantLines := []string{
		"config error: invalid duration for tracker.interval: \"invalid\"",
		"--> set by environment variable: AHT_TRACKER_INTERVAL",
	}

	for _, wantLine := range wantLines {
		if !strings.Contains(errStr, wantLine) {
			t.Errorf("Error string %q does not contain %q", errStr, wantLine)
		}
	}
}

func TestMetadataZeroValueAndNilRecorderAreSafe(t *testing.T) {
	t.Parallel()

	var zero strata.Metadata
	if _, ok := zero.Where(portKey); ok {
		t.Fatal("zero Metadata.Where(port) = true, want false")
	}

	if got := zero.ActiveFiles(); len(got) != 0 {
		t.Fatalf("zero Metadata.ActiveFiles() = %v, want empty", got)
	}

	var nilRec *strata.Recorder
	nilRec.Record(strata.Origin{Key: portKey, Source: strata.SourceEnv, RawValue: "9090"})
	nilRec.RecordSecret(portKey)
	nilRec.RecordActiveFile("/etc/app/config.toml")

	if nilRec.Metadata() != nil {
		t.Fatalf("nil Recorder.Metadata() = %v, want nil", nilRec.Metadata())
	}
}

func TestMetadataActiveFilesIsACopy(t *testing.T) {
	t.Parallel()

	rec := strata.NewRecorder()
	rec.RecordActiveFile("/original.toml")
	meta := rec.Metadata()

	files := meta.ActiveFiles()
	files[0] = "/mutated.toml"

	if got := meta.ActiveFiles(); got[0] != "/original.toml" {
		t.Fatalf("ActiveFiles() = %v, want the returned slice to be a copy", got)
	}
}

// Regression: float64 conversion rounded 9007199254740993.
func TestProvenancePreservesExactIntegers(t *testing.T) {
	t.Parallel()

	type wideConfig struct {
		Small int64 `strata:"small" json:"small" toml:"small" yaml:"small"`
	}

	for _, tc := range []struct {
		ext  string
		body string
	}{
		{".json", `{"small": 9007199254740993}`},
		{".toml", "small = 9007199254740993\n"},
		{".yaml", "small: 9007199254740993\n"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "cfg"+tc.ext)
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("seed: %v", err)
			}

			_, meta, err := strata.LoadWithMetadata[wideConfig](
				strata.WithPath(path),
				strata.WithFormats(tc.ext),
			)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			origin, ok := meta.Where("small")
			if !ok {
				t.Fatal("no origin recorded")
			}

			if origin.RawValue != "9007199254740993" {
				t.Errorf("RawValue = %q, want the literal 9007199254740993", origin.RawValue)
			}
		})
	}
}

// Regression: format auto-detection attributed JSON stdin to the YAML reader.
func TestProvenanceFollowsStdinFormat(t *testing.T) {
	t.Parallel()

	t.Run("json", func(t *testing.T) {
		t.Parallel()

		_, meta, err := strata.LoadWithMetadata[stdinFormatConfig](
			strata.WithPath("-"),
			strata.WithStdin(strings.NewReader(`{"alpha": 7}`)),
			strata.WithFormats("json"),
		)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}

		origin, ok := meta.Where("alpha")
		if !ok {
			t.Fatal("Where(alpha) not found")
		}

		if origin.Line != 1 {
			t.Errorf("origin.Line = %d, want 1: the JSON reader reports the line", origin.Line)
		}
	})

	t.Run("yaml", func(t *testing.T) {
		t.Parallel()

		_, meta, err := strata.LoadWithMetadata[stdinFormatConfig](
			strata.WithPath("-"),
			strata.WithStdin(strings.NewReader("alpha: 7\n")),
			strata.WithFormats("yaml"),
		)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}

		origin, ok := meta.Where("alpha")
		if !ok {
			t.Fatal("Where(alpha) not found")
		}

		if origin.Line != 1 {
			t.Errorf("origin.Line = %d, want 1: the YAML reader reports the line", origin.Line)
		}
	})
}

func TestCustomKeyFileProvenance(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	filePath := filepath.Join(tmpDir, "config.json")
	if err := os.WriteFile(filePath, []byte(`{"apiKey":"file-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, meta, err := strata.LoadWithMetadata[customKeyFileConfig](
		strata.WithPath(filePath),
		strata.WithFormats("json"),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	o, ok := meta.Where("apiKey")
	if !ok {
		t.Fatal("missing origin")
	}

	if o.Source != strata.SourceFile || o.RawValue != "file-value" {
		t.Errorf("file override provenance stays stale: %+v", o)
	}
}

func TestNestedZeroDefaultsHaveOrigins(t *testing.T) {
	_, meta, err := strata.LoadWithMetadata[nestedPrimitiveConfig]()
	if err != nil {
		t.Fatal(err)
	}

	if origin, ok := meta.Where("nested.enabled"); !ok || origin.RawValue != "false" {
		t.Fatalf("enabled origin = %+v, %t", origin, ok)
	}
}

func TestMixedCaseOriginsFollowDeclarationOrder(t *testing.T) {
	_, meta, err := strata.LoadWithMetadata[mixedCaseConfig]()
	if err != nil {
		t.Fatal(err)
	}

	origins := meta.Origins()
	keys := make([]string, 0, len(origins))

	for _, origin := range origins {
		keys = append(keys, origin.Key)
	}

	if !reflect.DeepEqual(keys, []string{"alpha", "maxConns", "zeta"}) {
		t.Fatalf("origin order = %v", keys)
	}
}

func TestOriginsListsEveryResolvedKey(t *testing.T) {
	t.Setenv("ORIGINS_HOST", "from-env")

	path := writeFile(t, "config.toml", "[database]\nport = 5432\n")

	_, meta, err := strata.LoadWithMetadata[typoConfig](
		strata.WithPath(path),
		strata.WithEnvPrefix("ORIGINS_"),
		strata.WithFormats("toml"),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	origins := meta.Origins()
	sources := make(map[string]strata.SourceKind, len(origins))
	keys := make([]string, 0, len(origins))

	for _, origin := range origins {
		keys = append(keys, origin.Key)
		sources[origin.Key] = origin.Source
	}

	if !slices.Equal(
		keys,
		[]string{"host", portKey, "api_key", "database.port", "database.max_conns", "labels"},
	) {
		t.Errorf("keys %v are not in declaration order", keys)
	}

	want := map[string]strata.SourceKind{
		"host":          strata.SourceEnv,
		portKey:         strata.SourceDefault,
		"database.port": strata.SourceFile,
	}

	for key, source := range want {
		if sources[key] != source {
			t.Errorf("source of %s = %q, want %q (all: %v)", key, sources[key], source, sources)
		}
	}
}

func TestWhereReportsTheExactOriginPerSource(t *testing.T) {
	tomlPath := writeFile(t, "c.toml", "host = 'h'\nport = 9000\n")
	yamlPath := writeFile(t, "c.yaml", "host: h\nlabels:\n  env: prod\n")

	for _, tc := range []struct {
		name string
		opts []strata.Option
		env  map[string]string
		key  string
		want strata.Origin
	}{
		{
			"default", nil, nil, portKey,
			strata.Origin{Key: portKey, Source: strata.SourceDefault, RawValue: "8080"},
		},
		{
			"toml file",
			[]strata.Option{strata.WithPath(tomlPath), strata.WithFormats("toml")},
			nil, portKey,
			strata.Origin{Key: portKey, Source: strata.SourceFile, Path: tomlPath, Line: 2, RawValue: "9000"},
		},
		{
			"yaml map entry",
			[]strata.Option{strata.WithPath(yamlPath), strata.WithFormats("yaml")},
			nil, "labels.env",
			strata.Origin{Key: "labels.env", Source: strata.SourceFile, Path: yamlPath, Line: 3, RawValue: "prod"},
		},
		{
			"env",
			[]strata.Option{strata.WithEnvPrefix("PROV_")},
			map[string]string{"PROV_DATABASE_PORT": "6000"},
			"database.port",
			strata.Origin{Key: "database.port", Source: strata.SourceEnv, Path: "PROV_DATABASE_PORT", RawValue: "6000"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, value := range tc.env {
				t.Setenv(name, value)
			}

			_, meta, err := strata.LoadWithMetadata[typoConfig](tc.opts...)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got, ok := meta.Where(tc.key); !ok || got != tc.want {
				t.Fatalf("Where(%s) = %+v, %t; want %+v", tc.key, got, ok, tc.want)
			}
		})
	}
}

func TestMapEntriesWithSurroundingSpacesKeepTheirOwnOrigins(t *testing.T) {
	t.Parallel()

	const spacedLabel = " key "

	type config struct {
		Port   int
		Labels map[string]string
	}

	stdin := strings.NewReader(`{"port": 8080, "labels": {"key": "one", " key ": "two"}}`)

	loaded, meta, err := strata.LoadWithMetadata[config](
		strata.WithStdin(stdin),
		strata.WithPath("-"),
		strata.WithFormats("json"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if want := map[string]string{
		"key":       "one",
		spacedLabel: "two",
	}; !maps.Equal(
		loaded.Labels,
		want,
	) {
		t.Fatalf("Labels = %q, want %q", loaded.Labels, want)
	}

	for _, test := range []struct {
		key   string
		value string
	}{
		{key: "labels.key", value: "one"},
		{key: "labels." + spacedLabel, value: "two"},
		{key: " port ", value: "8080"},
		{key: "labels .key", value: "one"},
	} {
		origin, found := meta.Where(test.key)
		if !found || origin.RawValue != test.value {
			t.Errorf("Where(%q) = %+v, %t; want %q", test.key, origin, found, test.value)
		}
	}

	origins := meta.Origins()

	keys := make([]string, 0, len(origins))
	for _, origin := range origins {
		keys = append(keys, origin.Key)
	}

	if want := []string{
		"port",
		"labels",
		"labels." + spacedLabel,
		"labels.key",
	}; !slices.Equal(
		keys,
		want,
	) {
		t.Errorf("origin keys = %q, want %q", keys, want)
	}
}

func TestMapEntriesSpelledAlikeKeepTheirOwnOrigins(t *testing.T) {
	t.Parallel()

	type config struct {
		Labels map[string]string
	}

	path := writeFile(
		t,
		"config.yaml",
		"labels:\n  foo_bar: one\n  foobar: two\n  Env: three\n  env: four\n",
	)

	_, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(path),
		strata.WithFormats("yaml"),
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		key   string
		value string
		line  int
	}{
		{key: "labels.foo_bar", value: "one", line: 2},
		{key: "labels.foobar", value: "two", line: 3},
		{key: "labels.Env", value: "three", line: 4},
		{key: "labels.env", value: "four", line: 5},
		{key: "Labels.env", value: "four", line: 5},
	} {
		origin, found := meta.Where(test.key)
		if !found || origin.RawValue != test.value || origin.Line != test.line {
			t.Errorf(
				"Where(%q) = %+v, %t; want %q from line %d",
				test.key,
				origin,
				found,
				test.value,
				test.line,
			)
		}
	}

	if origin, found := meta.Where("labels.ENV"); found {
		t.Errorf("Where(labels.ENV) = %+v, want no match for a spelling two entries share", origin)
	}

	origins := meta.Origins()

	keys := make([]string, 0, len(origins))
	for _, origin := range origins {
		keys = append(keys, origin.Key)
	}

	if want := []string{
		"labels",
		"labels.foo_bar",
		"labels.foobar",
		"labels.Env",
		"labels.env",
	}; !slices.Equal(
		keys,
		want,
	) {
		t.Errorf("origin keys = %v, want %v", keys, want)
	}
}

func TestLiteralDottedKeysKeepTheirOwnOrigins(t *testing.T) {
	t.Parallel()

	type config struct {
		Labels map[string]any
	}

	for name, document := range map[string]string{
		"config.json": "{\"labels\": {\n\"a.b\": \"literal\",\n\"a\": {\"b\": \"nested\"}}}",
		"config.toml": "[labels]\n\"a.b\" = \"literal\"\n[labels.a]\nb = \"nested\"\n",
		"config.yaml": "labels:\n  a.b: literal\n  a:\n    b: nested\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := writeFile(t, name, document)

			got, meta, err := strata.LoadWithMetadata[config](
				strata.WithPath(path),
				strata.WithFormats(filepath.Ext(name)),
			)
			if err != nil {
				t.Fatal(err)
			}

			want := map[string]any{"a.b": "literal", "a": map[string]any{"b": "nested"}}
			if !reflect.DeepEqual(got.Labels, want) {
				t.Fatalf("labels = %v, want %v", got.Labels, want)
			}

			for key, raw := range map[string]string{`labels.a\.b`: "literal", "labels.a.b": "nested"} {
				if origin, found := meta.Where(key); !found || origin.RawValue != raw {
					t.Errorf("Where(%q) = %+v, %t; want raw value %q", key, origin, found, raw)
				}
			}
		})
	}
}

type nullPointerInner struct{ X int }

type nullPointerConfig struct {
	P *nullPointerInner
	S nullPointerInner
}

func (c *nullPointerConfig) SetDefaults() {
	c.P = &nullPointerInner{X: 1}
	c.S.X = 2
}

func TestOriginsDropChildrenOfANullValue(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, body string }{
		{"config.yaml", "p: null\ns: ~\n"},
		{"config.json", `{"p": null, "s": null}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			path := writeFile(t, test.name, test.body)

			cfg, meta, err := strata.LoadWithMetadata[nullPointerConfig](
				strata.WithPath(path),
				strata.WithFormats(filepath.Ext(test.name)),
			)
			if err != nil {
				t.Fatal(err)
			}

			if cfg.P != nil || cfg.S.X != 0 {
				t.Fatalf("cfg = %+v, want both values reset", cfg)
			}

			for _, key := range []string{"p.x", "s.x"} {
				if origin, ok := meta.Where(key); ok {
					t.Errorf("Where(%s) = %+v after its parent was set to null", key, origin)
				}
			}

			if origin, ok := meta.Where("p"); !ok || origin.Source != strata.SourceFile {
				t.Errorf("Where(p) = %+v, %t; want the file", origin, ok)
			}
		})
	}
}

func TestOriginsKeepChildrenOfAnEmptyMapping(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "config.yaml", "p: {}\n")

	_, meta, err := strata.LoadWithMetadata[nullPointerConfig](
		strata.WithPath(path),
		strata.WithFormats("yaml"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if origin, ok := meta.Where("p.x"); !ok || origin.RawValue != "1" {
		t.Fatalf("Where(p.x) = %+v, %t; want the kept default", origin, ok)
	}
}

func TestLiteralRedactedValueDoesNotMarkKeySecret(t *testing.T) {
	path := writeFile(t, "config.toml", "token = \"[REDACTED]\"\n")
	t.Setenv("PROVENANCE_TOKEN", "visible")

	type config struct{ Token string }

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(path),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("PROVENANCE_"),
	)
	if err != nil {
		t.Fatal(err)
	}

	origin, _ := meta.Where("token")
	if cfg.Token != "visible" || origin.RawValue != "visible" {
		t.Fatalf("Token = %q, Where(token) = %+v", cfg.Token, origin)
	}
}

func TestReplacedInterfaceDropsChildOrigins(t *testing.T) {
	type config struct {
		Dynamic any
		Extras  map[string]any `strata:",inline"`
	}

	base := writeFile(t, "base.yaml", "dynamic:\n  a: 1\nother:\n  b: 2\n")
	override := writeFile(t, "override.yaml", "dynamic:\n  - 1\n  - 2\nother: scalar\n")

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(base),
		strata.WithFormats("yaml"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := meta.Where("dynamic.a"); !ok {
		t.Fatalf("base load missing dynamic.a origin")
	}

	_ = cfg

	// Load both layers via user + explicit path so override replaces base.
	userDir := t.TempDir()

	appDir := filepath.Join(userDir, "ifaceapp")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(appDir, "config.yaml"),
		[]byte("dynamic:\n  a: 1\nother:\n  b: 2\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XDG_CONFIG_HOME", userDir)
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())

	_, meta, err = strata.LoadWithMetadata[config](
		strata.WithAppName("ifaceapp"),
		strata.WithPath(override),
		strata.WithFormats("yaml"),
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"dynamic.a", "other.b"} {
		if origin, ok := meta.Where(key); ok {
			t.Errorf("Where(%s) = %+v after parent value was replaced, want none", key, origin)
		}
	}
}

func TestResolvePathUsesOriginDirectory(t *testing.T) {
	type config struct {
		Cert string `strata:"cert"`
		Key  string `strata:"key"`
		Abs  string `strata:"abs"`
	}

	dir := t.TempDir()
	absPath := filepath.Join(t.TempDir(), "absolute.pem")
	filePath := filepath.Join(dir, "config.toml")

	body := "cert = \"certs/ca.pem\"\nkey = \"certs/key.pem\"\nabs = \"" +
		filepath.ToSlash(absPath) + "\"\n"
	if err := os.WriteFile(filePath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("RESOLVE_KEY", "env/key.pem")

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(filePath),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("RESOLVE_"),
	)
	if err != nil {
		t.Fatalf("LoadWithMetadata: %v", err)
	}

	if got, want := meta.ResolvePath(
		"cert",
		cfg.Cert,
	), filepath.Join(
		dir,
		"certs",
		"ca.pem",
	); got != want {
		t.Errorf("ResolvePath(cert) = %q, want %q", got, want)
	}

	if got := meta.ResolvePath("key", cfg.Key); got != "env/key.pem" {
		t.Errorf("ResolvePath(key from env) = %q, want unchanged %q", got, "env/key.pem")
	}

	if got := meta.ResolvePath("abs", cfg.Abs); got != cfg.Abs {
		t.Errorf("ResolvePath(abs) = %q, want unchanged %q", got, cfg.Abs)
	}

	if got := meta.ResolvePath("cert", ""); got != "" {
		t.Errorf("ResolvePath(empty) = %q, want empty", got)
	}

	var nilMeta *strata.Metadata
	if got := nilMeta.ResolvePath("cert", "rel.pem"); got != "rel.pem" {
		t.Errorf("nilMeta.ResolvePath = %q, want rel.pem", got)
	}
}

func TestMetadataHistoryTracksAndRedactsOverrides(t *testing.T) {
	type config struct {
		Port  int           `strata:"port"`
		Token strata.Secret `strata:"token"`
	}

	userDir := t.TempDir()

	appDir := filepath.Join(userDir, "histapp")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}

	userPath := filepath.Join(appDir, "config.toml")
	if err := os.WriteFile(
		userPath,
		[]byte("port = 8100\ntoken = \"user-secret\"\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	overridePath := writeFile(t, "override.toml", "port = 8200\n")

	t.Setenv("XDG_CONFIG_HOME", userDir)
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())
	t.Setenv("HIST_PORT", "8300")
	t.Setenv("HIST_TOKEN", "env-secret")

	_, meta, err := strata.LoadWithMetadata[config](
		strata.WithAppName("histapp"),
		strata.WithPath(overridePath),
		strata.WithFormats("toml"),
		strata.WithEnvPrefix("HIST_"),
	)
	if err != nil {
		t.Fatalf("LoadWithMetadata: %v", err)
	}

	portHistory := meta.History("port")
	if len(portHistory) != 4 {
		t.Fatalf("History(port) len = %d, want 4: %+v", len(portHistory), portHistory)
	}

	wantSources := []strata.SourceKind{
		strata.SourceDefault,
		strata.SourceUser,
		strata.SourceFile,
		strata.SourceEnv,
	}
	wantValues := []string{"0", "8100", "8200", "8300"}

	for i := range wantSources {
		if portHistory[i].Source != wantSources[i] || portHistory[i].RawValue != wantValues[i] {
			t.Errorf("History(port)[%d] = %+v, want source=%s value=%s",
				i, portHistory[i], wantSources[i], wantValues[i])
		}
	}

	// Mutating the returned slice must not mutate Metadata's internal state.
	portHistory[0].RawValue = "mutated"
	if got := meta.History("port")[0].RawValue; got != "0" {
		t.Errorf("History returned aliased slice: got %q, want 0", got)
	}

	// Secrets must be redacted in every historical entry, including retroactively via RecordSecret.
	for _, entry := range meta.History("token") {
		if !entry.IsSecret || entry.RawValue != "[REDACTED]" {
			t.Errorf("History(token) leaked entry: %+v", entry)
		}
	}

	manual := strata.NewRecorder()
	manual.Record(strata.Origin{Key: "api_key", Source: strata.SourceUser, RawValue: "old-secret"})
	manual.Record(strata.Origin{Key: "api_key", Source: strata.SourceEnv, RawValue: "new-secret"})
	manual.RecordSecret("api_key")

	for _, entry := range manual.Metadata().History("api_key") {
		if !entry.IsSecret || entry.RawValue != "[REDACTED]" {
			t.Errorf("RecordSecret did not redact history entry: %+v", entry)
		}
	}

	var nilMeta *strata.Metadata
	if got := nilMeta.History("port"); got != nil {
		t.Errorf("nilMeta.History = %+v, want nil", got)
	}
}

func TestJSONCaseIgnoreRecordsOriginAndPassesStrict(t *testing.T) {
	t.Parallel()

	type config struct {
		DBHost string `json:"db_host,case:ignore"`
	}

	path := writeFile(t, "config.json", `{"DB_HOST": "prod.example"}`)

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithPath(path),
		strata.WithFormats("json"),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatalf("LoadWithMetadata with WithStrict: %v", err)
	}

	if cfg.DBHost != "prod.example" {
		t.Fatalf("DBHost = %q, want prod.example", cfg.DBHost)
	}

	origin, ok := meta.Where("db_host")
	if !ok || origin.Source != strata.SourceFile || origin.RawValue != "prod.example" {
		t.Fatalf("Where(db_host) = %+v, %t; want file origin with prod.example", origin, ok)
	}

	if unknown := meta.UnknownKeys(); len(unknown) != 0 {
		t.Fatalf("UnknownKeys = %+v, want none", unknown)
	}
}

func TestFormatExcludedFieldDoesNotRecordOrigin(t *testing.T) {
	t.Parallel()

	type config struct {
		Port int `toml:"port" json:"-"`
	}

	path := writeFile(t, "config.json", `{"port": 9999}`)

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithDefaults(config{Port: 8080}),
		strata.WithPath(path),
		strata.WithFormats("json"),
		strata.WithStrict(),
	)
	if err != nil {
		t.Fatalf("LoadWithMetadata: %v", err)
	}

	if cfg.Port != 8080 {
		t.Fatalf("Port = %d, want default 8080", cfg.Port)
	}

	origin, ok := meta.Where("port")
	if !ok || origin.Source != strata.SourceDefault || origin.RawValue != "8080" {
		t.Fatalf("Where(port) = %+v, %t; want default 8080", origin, ok)
	}
}

func TestSingleFormatExclusionLoadsFromOtherFormats(t *testing.T) {
	t.Parallel()

	type config struct {
		OnlyYAML string `toml:"-" yaml:"only_yaml"`
		OnlyJSON string `         yaml:"-"         json:"only_json"`
	}

	for _, test := range []struct {
		name     string
		file     string
		document string
		key      string
		want     config
		source   strata.SourceKind
	}{
		{
			name:     "yaml key from yaml",
			file:     "config.yaml",
			document: "only_yaml: file\n",
			key:      "only_yaml",
			want:     config{OnlyYAML: "file", OnlyJSON: "default"},
			source:   strata.SourceFile,
		},
		{
			name:     "yaml key ignored in toml",
			file:     "config.toml",
			document: "only_yaml = \"file\"\n",
			key:      "only_yaml",
			want:     config{OnlyYAML: "default", OnlyJSON: "default"},
			source:   strata.SourceDefault,
		},
		{
			name:     "json key from json",
			file:     "config.json",
			document: `{"only_json": "file"}`,
			key:      "only_json",
			want:     config{OnlyYAML: "default", OnlyJSON: "file"},
			source:   strata.SourceFile,
		},
		{
			name:     "json key ignored in yaml",
			file:     "config.yaml",
			document: "only_json: file\n",
			key:      "only_json",
			want:     config{OnlyYAML: "default", OnlyJSON: "default"},
			source:   strata.SourceDefault,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			path := writeFile(t, test.file, test.document)

			got, meta, err := strata.LoadWithMetadata[config](
				strata.WithDefaults(config{OnlyYAML: "default", OnlyJSON: "default"}),
				strata.WithPath(path),
				strata.WithFormats(filepath.Ext(test.file)),
				strata.WithStrict(),
			)
			if err != nil {
				t.Fatalf("LoadWithMetadata: %v", err)
			}

			if got != test.want {
				t.Fatalf("loaded %+v, want %+v", got, test.want)
			}

			origin, ok := meta.Where(test.key)
			if !ok || origin.Source != test.source {
				t.Fatalf("Where(%s) = %+v, %t; want source %v", test.key, origin, ok, test.source)
			}
		})
	}
}

func TestOriginsClearStaleNullParentWhenHigherLayerSetsChild(t *testing.T) {
	type dbConfig struct {
		Host string `json:"host"`
	}

	type config struct {
		DB dbConfig `json:"db"`
	}

	xdgHome := t.TempDir()
	userDir := filepath.Join(xdgHome, "nullparentapp")

	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(userDir, "config.json"),
		[]byte(`{"db": null}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	overridePath := writeFile(t, "override.json", `{"db": {"host": "prod"}}`)

	t.Setenv("XDG_CONFIG_HOME", xdgHome)
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithAppName("nullparentapp"),
		strata.WithPath(overridePath),
		strata.WithFormats("json"),
	)
	if err != nil {
		t.Fatalf("LoadWithMetadata: %v", err)
	}

	if cfg.DB.Host != "prod" {
		t.Fatalf("DB.Host = %q, want prod", cfg.DB.Host)
	}

	if origin, ok := meta.Where("db"); ok {
		t.Errorf("Where(db) = %+v, want stale null parent removed", origin)
	}

	origin, ok := meta.Where("db.host")
	if !ok || origin.Source != strata.SourceFile || origin.RawValue != "prod" {
		t.Errorf("Where(db.host) = %+v, %t; want override file origin", origin, ok)
	}
}
