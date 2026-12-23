package strata_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zigai/strata"
)

type envPayload []byte

func TestNamedByteSliceEnvironmentBinding(t *testing.T) {
	type config struct {
		Payload envPayload `strata:"payload" env:"BINDING_PAYLOAD"`
	}

	for _, value := range []string{"plain text", "a,b", "", "café"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("BINDING_PAYLOAD", value)

			cfg, meta, err := strata.LoadWithMetadata[config]()
			if err != nil {
				t.Fatal(err)
			}

			if string(cfg.Payload) != value {
				t.Fatalf("payload = %q, want %q", cfg.Payload, value)
			}

			origin, found := meta.Where("payload")
			if !found || origin.Source != strata.SourceEnv || origin.Path != "BINDING_PAYLOAD" ||
				origin.RawValue != value {
				t.Fatalf("origin = %+v, found = %t", origin, found)
			}
		})
	}
}

type envCount uint8

type envLevel uint8

func (level *envLevel) UnmarshalText(raw []byte) error {
	switch string(raw) {
	case "low":
		*level = 1
	case "high":
		*level = 2
	default:
		return errors.New("invalid level")
	}

	return nil
}

func TestDefinedUint8SliceEnvironmentBinding(t *testing.T) {
	type config struct {
		Counts []envCount `env:"BINDING_COUNTS"`
		Levels []envLevel `env:"BINDING_LEVELS"`
	}

	t.Setenv("BINDING_COUNTS", "1,2")
	t.Setenv("BINDING_LEVELS", "high,low")

	got, err := strata.Load[config]()
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got.Counts, []envCount{1, 2}) || !slices.Equal(got.Levels, []envLevel{2, 1}) {
		t.Fatalf("config = %+v", got)
	}

	t.Setenv("BINDING_LEVELS", "invalid")

	if _, err := strata.Load[config](); !errors.Is(err, strata.ErrInvalidEnvValue) {
		t.Fatalf("invalid level error = %v, want ErrInvalidEnvValue", err)
	}
}

type numericConfig struct {
	MaxAge uint64  `strata:"max_age"`
	Rate   float64 `strata:"rate"`
}

func TestEnvRoundsFloat32ToDeclaredPrecision(t *testing.T) {
	type config struct {
		Ratio float32 `env:"PRECISION_RATIO"`
	}

	t.Setenv("PRECISION_RATIO", "1.0000000596046448")

	got, err := strata.Load[config](strata.WithoutFileDiscovery())
	if err != nil {
		t.Fatal(err)
	}

	want := config{Ratio: 0x1.000002p0}
	if got != want {
		t.Fatalf("environment configuration = %+v, want %+v", got, want)
	}
}

func TestEnvUnmarshalUintAndFloat(t *testing.T) {
	t.Setenv("NUM_MAX_AGE", "100")
	t.Setenv("NUM_RATE", "3.1415")

	cfg, err := strata.Load[numericConfig](
		strata.WithEnvPrefix("NUM_"),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	if cfg.MaxAge != 100 {
		t.Errorf("MaxAge = %d, want 100", cfg.MaxAge)
	}

	if cfg.Rate != 3.1415 {
		t.Errorf("Rate = %f, want 3.1415", cfg.Rate)
	}
}

// Regression: int8(300) wrapped to 44 and float32(1e40) saturated to +Inf.
func TestEnvRejectsValuesThatDoNotFitTheField(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		value string
	}{
		{"int8 too large", "NARROW_SMALL", "300"},
		{"int8 too small", "NARROW_SMALL", "-129"},
		{"uint8 too large", "NARROW_TINY", "300"},
		{"float32 overflows", "NARROW_FLOAT", "1e40"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)

			got, err := strata.Load[narrowConfig](
				strata.WithEnvPrefix("NARROW_"),
				strata.WithoutFileDiscovery(),
			)
			if err == nil {
				t.Fatalf("%s = %q loaded as %+v, want an error", tc.key, tc.value, got)
			}

			if !errors.Is(err, strata.ErrInvalidEnvValue) {
				t.Errorf("err = %v, want it to wrap ErrInvalidEnvValue", err)
			}
		})
	}
}

func TestEnvAcceptsValuesAtTheFieldBoundary(t *testing.T) {
	t.Setenv("NARROW_SMALL", "-128")
	t.Setenv("NARROW_TINY", "255")
	t.Setenv("NARROW_FLOAT", "3.5")

	got, err := strata.Load[narrowConfig](
		strata.WithEnvPrefix("NARROW_"),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.Small != -128 || got.Tiny != 255 || got.Float != 3.5 {
		t.Fatalf("got %+v, want {Small:-128 Tiny:255 Float:3.5}", got)
	}
}

type ptrConfig struct {
	Count *int    `strata:"count"`
	Name  *string `strata:"name"`
	Debug *bool   `strata:"debug"`
}

func TestPrimitivePointerEnv(t *testing.T) {
	t.Setenv("PTR_COUNT", "42")
	t.Setenv("PTR_NAME", "pointer-test")
	t.Setenv("PTR_DEBUG", "true")

	cfg, meta, err := strata.LoadWithMetadata[ptrConfig](
		strata.WithEnvPrefix("PTR_"),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}

	if cfg.Count == nil || *cfg.Count != 42 {
		t.Errorf("Count = %v, want 42", cfg.Count)
	}

	if cfg.Name == nil || *cfg.Name != "pointer-test" {
		t.Errorf("Name = %v, want pointer-test", cfg.Name)
	}

	if cfg.Debug == nil || *cfg.Debug != true {
		t.Errorf("Debug = %v, want true", cfg.Debug)
	}

	orig, ok := meta.Where("count")
	if !ok || orig.Source != strata.SourceEnv {
		t.Errorf("meta.Where(count) = %+v, want SourceEnv", orig)
	}
}

func TestEnvironmentNeedsPrefixForDerivedNames(t *testing.T) {
	t.Setenv("PORT", "1234")
	t.Setenv("HOST", "from-env")
	t.Setenv("TAGGED_TOKEN", "abc")

	type config struct {
		Host  string
		Port  int
		Token string `env:"TAGGED_TOKEN"`
	}

	cfg, err := strata.Load[config]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Host != "" || cfg.Port != 0 {
		t.Errorf("cfg = %+v, want PORT and HOST ignored without a prefix", cfg)
	}

	if cfg.Token != "abc" {
		t.Errorf("Token = %q, want the explicitly tagged variable to bind", cfg.Token)
	}
}

func TestEnvVars(t *testing.T) {
	t.Parallel()

	vars := strata.EnvVars[typoConfig]("myapp")

	got := make(map[string]strata.EnvVar)
	for _, v := range vars {
		got[v.Key] = v
	}

	tests := []struct {
		key    string
		name   string
		secret bool
	}{
		{key: "host", name: "MYAPP_HOST"},
		{key: "api_key", name: "MYAPP_API_KEY", secret: true},
		{key: "database.max_conns", name: "MYAPP_DATABASE_MAX_CONNS"},
	}

	for _, tt := range tests {
		v, ok := got[tt.key]
		if !ok {
			t.Fatalf("no variable for %s in %+v", tt.key, vars)
		}

		if v.Name != tt.name || v.IsSecret != tt.secret {
			t.Errorf("%s = %+v, want name %s secret %t", tt.key, v, tt.name, tt.secret)
		}
	}

	if _, ok := got["labels"]; ok {
		t.Error("a map field is listed, but the environment cannot set one")
	}

	if names := got["database.port"].Names; !slices.Equal(
		names,
		[]string{"MYAPP_DATABASE__PORT", "MYAPP_DATABASE_PORT"},
	) {
		t.Errorf("database.port names = %v", names)
	}

	if unprefixed := strata.EnvVars[typoConfig](""); len(unprefixed) != 0 {
		t.Errorf("EnvVars without a prefix = %+v, want none for untagged fields", unprefixed)
	}
}

type envDecodeConfig struct {
	Flag  bool            `strata:"flag"`
	Wait  time.Duration   `strata:"wait"`
	Span  strata.Duration `strata:"span"`
	Tags  []string        `strata:"tags"`
	Level editLevel       `strata:"level"`
}

func TestEnvDecodesBoolSpellings(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"1", true},
		{"t", true},
		{"true", true},
		{"yes", true},
		{"y", true},
		{"on", true},
		{"TRUE", true},
		{"Yes", true},
		{" on ", true},
		{"0", false},
		{"f", false},
		{"false", false},
		{"no", false},
		{"n", false},
		{"off", false},
		{"FALSE", false},
		{"Off", false},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("DEC_FLAG", tc.value)

			got, err := strata.Load[envDecodeConfig](
				strata.WithDefaults(envDecodeConfig{Flag: !tc.want}),
				strata.WithEnvPrefix("DEC_"),
			)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got.Flag != tc.want {
				t.Fatalf("DEC_FLAG=%q loaded as %t, want %t", tc.value, got.Flag, tc.want)
			}
		})
	}
}

func TestEnvDecodesByFieldType(t *testing.T) {
	t.Setenv("DEC_WAIT", "7d")
	t.Setenv("DEC_SPAN", "2w")
	t.Setenv("DEC_TAGS", "a,b")
	t.Setenv("DEC_LEVEL", "debug")

	got, err := strata.Load[envDecodeConfig](strata.WithEnvPrefix("DEC_"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := envDecodeConfig{
		Wait:  168 * time.Hour,
		Span:  strata.Duration(336 * time.Hour),
		Tags:  []string{"a", "b"},
		Level: "debug",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestEnvErrorsNameTheKeyAndVariable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		variable string
		value    string
		key      string
	}{
		{"bool", "DEC_FLAG", "maybe", "flag"},
		{"duration", "DEC_WAIT", "5x", "wait"},
		{"text decoder", "DEC_LEVEL", "bogus", "level"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.variable, tc.value)

			_, err := strata.Load[envDecodeConfig](strata.WithEnvPrefix("DEC_"))
			if !errors.Is(err, strata.ErrInvalidEnvValue) {
				t.Fatalf("err = %v, want ErrInvalidEnvValue", err)
			}

			if msg := err.Error(); !strings.Contains(msg, tc.variable) ||
				!strings.Contains(msg, `"`+tc.key+`"`) && !strings.Contains(msg, " "+tc.key) {
				t.Errorf("err = %q, want it to name %s and key %s", msg, tc.variable, tc.key)
			}
		})
	}
}

func TestEnvVarsMatchesWhatLoadReads(t *testing.T) {
	want := []strata.EnvVar{
		{Key: "host", Name: "MYAPP_HOST", Names: []string{"MYAPP_HOST"}},
		{Key: portKey, Name: "MYAPP_PORT", Names: []string{"MYAPP_PORT"}},
		{Key: "api_key", Name: "MYAPP_API_KEY", Names: []string{"MYAPP_API_KEY"}, IsSecret: true},
		{
			Key:   "database.port",
			Name:  "MYAPP_DATABASE_PORT",
			Names: []string{"MYAPP_DATABASE__PORT", "MYAPP_DATABASE_PORT"},
		},
		{
			Key:   "database.max_conns",
			Name:  "MYAPP_DATABASE_MAX_CONNS",
			Names: []string{"MYAPP_DATABASE__MAX_CONNS", "MYAPP_DATABASE_MAX_CONNS"},
		},
	}

	vars := strata.EnvVars[typoConfig]("myapp")
	if !reflect.DeepEqual(vars, want) {
		t.Fatalf("EnvVars =\n%+v\nwant\n%+v", vars, want)
	}

	values := map[string]string{
		"host":               "h",
		portKey:              "1",
		"api_key":            "k",
		"database.port":      "2",
		"database.max_conns": "3",
	}
	wantCfg := typoConfig{
		Host:     "h",
		Port:     1,
		APIKey:   "k",
		Database: typoDatabase{Port: 2, MaxConns: 3},
	}

	for _, tc := range []struct {
		name string
		pick func(strata.EnvVar) string
	}{
		{"documented Name", func(v strata.EnvVar) string { return v.Name }},
		{"first of Names", func(v strata.EnvVar) string { return v.Names[0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, v := range vars {
				t.Setenv(tc.pick(v), values[v.Key])
			}

			got, err := strata.Load[typoConfig](strata.WithEnvPrefix("myapp"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if !reflect.DeepEqual(got, wantCfg) {
				t.Fatalf("got %+v, want %+v", got, wantCfg)
			}
		})
	}
}

func TestDerivedEnvironmentNamesAreShellIdentifiers(t *testing.T) {
	type config struct {
		LogLevel string `json:"log-level"`
		Dotted   string `json:"a.b"`
	}

	vars := strata.EnvVars[config]("APP_")
	for _, v := range vars {
		for _, name := range v.Names {
			if strings.ContainsFunc(name, func(r rune) bool {
				return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_'
			}) {
				t.Errorf("key %s reads %s, which a shell cannot export", v.Key, name)
			}
		}
	}

	t.Setenv("APP_LOG_LEVEL", "debug")

	cfg, err := strata.Load[config](strata.WithEnvPrefix("APP_"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.LogLevel != "debug" {
		t.Fatalf("LogLevel = %q, want it bound from APP_LOG_LEVEL", cfg.LogLevel)
	}
}

func TestDerivedEnvironmentNameSetsOneKey(t *testing.T) {
	type config struct {
		AB string `json:"a_b"`
		A  struct{ B string }
	}

	for name, want := range map[string]config{
		"APP_A_B":  {AB: "set", A: struct{ B string }{B: ""}},
		"APP_A__B": {AB: "", A: struct{ B string }{B: "set"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "set")

			cfg, err := strata.Load[config](strata.WithEnvPrefix("APP_"))
			if err != nil {
				t.Fatal(err)
			}

			if cfg != want {
				t.Fatalf("%s loaded %+v, want %+v", name, cfg, want)
			}
		})
	}

	names := make(map[string][]string)
	for _, v := range strata.EnvVars[config]("APP_") {
		names[v.Key] = v.Names
	}

	if !slices.Equal(names["a.b"], []string{"APP_A__B"}) ||
		slices.Contains(names["a_b"], "APP_A__B") || len(names["a_b"]) == 0 {
		t.Errorf("environment names by key = %v, want a.b read only from APP_A__B", names)
	}
}

func TestDerivedEnvironmentNameBindsTheExactlySpelledKey(t *testing.T) {
	type config struct {
		Hyphen     string `json:"log-level"`
		Underscore string `json:"log_level"`
	}

	t.Setenv("APP_LOG_LEVEL", "debug")

	cfg, err := strata.Load[config](strata.WithEnvPrefix("APP_"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Underscore != "debug" || cfg.Hyphen != "" {
		t.Fatalf(
			"log_level = %q, log-level = %q; want only log_level set",
			cfg.Underscore,
			cfg.Hyphen,
		)
	}
}

type unexportedEnvBase struct {
	Area string `strata:"area" toml:"area" yaml:"area" json:"area"`
}

type unexportedEmbedEnvConfig struct {
	unexportedEnvBase

	Port int `strata:"port" toml:"port" yaml:"port" json:"port"`
}

func TestEnvBindsFieldsPromotedFromAnUnexportedEmbed(t *testing.T) {
	want := []strata.EnvVar{
		{Key: "area", Name: "APP_AREA", Names: []string{"APP_AREA"}},
		{Key: "port", Name: "APP_PORT", Names: []string{"APP_PORT"}},
	}

	if vars := strata.EnvVars[unexportedEmbedEnvConfig]("APP"); !reflect.DeepEqual(vars, want) {
		t.Fatalf("EnvVars = %+v, want %+v", vars, want)
	}

	t.Setenv("APP_AREA", "from-env")

	cfg, meta, err := strata.LoadWithMetadata[unexportedEmbedEnvConfig](
		strata.WithEnvPrefix("APP"),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Area != "from-env" {
		t.Errorf("Area = %q, want from-env", cfg.Area)
	}

	if origin, found := meta.Where("area"); !found || origin.Source != strata.SourceEnv ||
		origin.Path != "APP_AREA" {
		t.Errorf("Where(area) = %+v, %t; want APP_AREA from env", origin, found)
	}
}

func TestEnvLeavesANilUnexportedEmbeddedPointerUnbound(t *testing.T) {
	type config struct {
		*unexportedEnvBase

		Port int `strata:"port"`
	}

	t.Setenv("APP_AREA", "from-env")

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithEnvPrefix("APP"),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.unexportedEnvBase != nil {
		t.Fatalf("embedded pointer = %+v, want nil", cfg.unexportedEnvBase)
	}

	if origin, found := meta.Where("area"); found && origin.Source == strata.SourceEnv {
		t.Fatalf("Where(area) = %+v, want no env origin for unbound nil pointer", origin)
	}
}

func TestWithEnvLookupUsesInjectedLookup(t *testing.T) {
	t.Parallel()

	type config struct {
		Host string `strata:"host"`
		Port int    `strata:"port"`
	}

	envMap := map[string]string{
		"APP_HOST": "10.0.0.5",
		"APP_PORT": "9090",
	}

	cfg, meta, err := strata.LoadWithMetadata[config](
		strata.WithEnvPrefix("APP"),
		strata.WithEnvLookup(func(key string) (string, bool) {
			val, ok := envMap[key]
			return val, ok
		}),
		strata.WithoutFileDiscovery(),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Host != "10.0.0.5" || cfg.Port != 9090 {
		t.Fatalf("got = %+v, want {Host:10.0.0.5 Port:9090}", cfg)
	}

	origin, ok := meta.Where("host")
	if !ok || origin.Source != strata.SourceEnv || origin.Path != "APP_HOST" {
		t.Fatalf("Where(host) = %+v, %t", origin, ok)
	}
}
