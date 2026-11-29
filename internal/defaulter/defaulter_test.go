package defaulter_test

import (
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zigai/strata/internal/defaulter"
)

type serverConfig struct {
	Host string `toml:"host"`
	Port int    `toml:"port"`
}

func (s *serverConfig) SetDefaults() {
	s.Host = "127.0.0.1"
	s.Port = 8080
}

type databaseConfig struct {
	MaxConns int           `strata:"max_conns"`
	Timeout  time.Duration `strata:"timeout"`
}

func (d *databaseConfig) SetDefaults() {
	d.MaxConns = 10
	d.Timeout = 5 * time.Second
}

type appConfig struct {
	AppName  string          `strata:"app_name"`
	Server   serverConfig    `strata:"server"`
	Database *databaseConfig `strata:"database"`
	Debug    bool            `strata:"debug"`
}

func (a *appConfig) SetDefaults() {
	a.AppName = "default-app"
	a.Debug = true
}

func TestContainsSecretsFindsSecretsBeyondCycles(t *testing.T) {
	t.Parallel()

	type node struct {
		Next  *node
		Value any
	}

	value := &node{}
	value.Next = value

	if defaulter.ContainsSecrets(reflect.ValueOf(value)) {
		t.Fatal("public cycle reported a secret")
	}

	value.Value = struct {
		Token string `strata:",secret"`
	}{Token: "private-value"}
	if !defaulter.ContainsSecrets(reflect.ValueOf(value)) {
		t.Fatal("secret after cycle was missed")
	}
}

func TestApplyDefaults(t *testing.T) {
	t.Parallel()

	t.Run("non pointer returns error", func(t *testing.T) {
		t.Parallel()

		var cfg appConfig

		err := defaulter.Apply(cfg)
		if !errors.Is(err, defaulter.ErrInvalidTarget) {
			t.Fatalf("expected ErrInvalidTarget, got %v", err)
		}
	})

	t.Run("nil pointer returns error", func(t *testing.T) {
		t.Parallel()

		var cfg *appConfig

		err := defaulter.Apply(cfg)
		if !errors.Is(err, defaulter.ErrInvalidTarget) {
			t.Fatalf("expected ErrInvalidTarget, got %v", err)
		}
	})

	t.Run("applies defaults recursively and records origins", func(t *testing.T) {
		t.Parallel()

		var cfg appConfig

		recorded := make(map[jsontext.Pointer]string)

		recordFn := func(key jsontext.Pointer, val string, _ bool) {
			recorded[key] = val
		}

		if err := defaulter.Apply(&cfg); err != nil {
			t.Fatalf("ApplyDefaults error: %v", err)
		}

		if err := defaulter.Report(&cfg, recordFn); err != nil {
			t.Fatalf("Report error: %v", err)
		}

		if cfg.AppName != "default-app" {
			t.Errorf("AppName = %q, want %q", cfg.AppName, "default-app")
		}

		if !cfg.Debug {
			t.Errorf("Debug = false, want true")
		}

		if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 8080 {
			t.Errorf("Server = %+v, want 127.0.0.1:8080", cfg.Server)
		}

		if cfg.Database == nil || cfg.Database.MaxConns != 10 ||
			cfg.Database.Timeout != 5*time.Second {
			t.Errorf("Database = %+v, want maxConns 10, timeout 5s", cfg.Database)
		}

		if val, ok := recorded["/app_name"]; !ok || val != "default-app" {
			t.Errorf("recorded app_name = %v, want default-app", val)
		}

		if val, ok := recorded["/server/port"]; !ok || val != "8080" {
			t.Errorf("recorded server.port = %v, want 8080", val)
		}
	})
}

type InnerConfig struct {
	Host string `strata:"host"`
}

func (i *InnerConfig) SetDefaults() {
	i.Host = "127.0.0.1"
}

type OuterConfig struct {
	*InnerConfig

	Port int `strata:"port"`
}

func TestEmbeddedNilPointerDefaulter(t *testing.T) {
	t.Parallel()

	var cfg OuterConfig
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.InnerConfig == nil || cfg.Host != "127.0.0.1" {
		t.Errorf("Host = %v, want 127.0.0.1", cfg.Host)
	}
}

type nestedOuterConfig struct {
	Outer OuterConfig `strata:"outer"`
}

func TestNestedEmbeddedNilPointerDefaulter(t *testing.T) {
	t.Parallel()

	var cfg nestedOuterConfig
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Outer.InnerConfig == nil || cfg.Outer.Host != "127.0.0.1" {
		t.Errorf("Outer.Host = %v, want 127.0.0.1", cfg.Outer.Host)
	}
}

type CountingEmbeddedDefaulter struct{ Calls int }

func (e *CountingEmbeddedDefaulter) SetDefaults() { e.Calls++ }

func TestEmbeddedDefaulterCalledOnce(t *testing.T) {
	t.Parallel()

	cfg := struct{ CountingEmbeddedDefaulter }{}
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.Calls != 1 {
		t.Errorf("SetDefaults called %d times on the same embedded object, want 1", cfg.Calls)
	}
}

type allocatedDatabase struct {
	Host string
	Port int
}

func (d *allocatedDatabase) SetDefaults() {
	d.Host = "localhost"
	d.Port = 5432
}

type allocatedHolder struct {
	DB    allocatedDatabase
	Extra *allocatedHolderExtra
}

type allocatedHolderExtra struct{ DB allocatedDatabase }

type allocatingConfig struct {
	Holder *allocatedHolder
	Copied *allocatedHolder
}

func (c *allocatingConfig) SetDefaults() {
	c.Holder = &allocatedHolder{
		DB:    allocatedDatabase{Host: "", Port: 7000},
		Extra: &allocatedHolderExtra{DB: allocatedDatabase{Host: "replica", Port: 0}},
	}
}

func TestSetDefaultsReachesSubtreesTheParentAllocates(t *testing.T) {
	t.Parallel()

	var cfg allocatingConfig
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatal(err)
	}

	if got := cfg.Holder.DB; got != (allocatedDatabase{Host: "localhost", Port: 7000}) {
		t.Errorf("holder.db = %+v, want the parent's port over the nested host default", got)
	}

	if got := cfg.Holder.Extra.DB; got != (allocatedDatabase{Host: "replica", Port: 5432}) {
		t.Errorf("holder.extra.db = %+v, want the parent's host over the nested port default", got)
	}

	if cfg.Copied != nil {
		t.Errorf("copied = %+v, want a pointer the parent left nil to stay nil", cfg.Copied)
	}
}

type readyPeer struct{ Name string }

type readyDatabase struct {
	Port  int
	ready bool
	peer  *readyPeer
}

func (d *readyDatabase) SetDefaults() {
	d.Port = 5432
	d.ready = true
}

type readyConfig struct{ DB *readyDatabase }

func (c *readyConfig) SetDefaults() {
	c.DB = &readyDatabase{Port: 7000, ready: false, peer: &readyPeer{Name: "peer"}}
}

func TestSetDefaultsKeepsPrivateInitializationOfParentAllocatedStructs(t *testing.T) {
	t.Parallel()

	var cfg readyConfig
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatal(err)
	}

	if got := *cfg.DB; got.Port != 7000 || !got.ready || got.peer == nil ||
		got.peer.Name != "peer" {
		t.Errorf(
			"db = %+v, want the parent's port and peer and the nested private initialization",
			got,
		)
	}
}

type countedDatabase struct{ Port int }

//nolint:gochecknoglobals // counts calls on a type only one test uses
var countedDatabaseCalls atomic.Int32

func (d *countedDatabase) SetDefaults() {
	d.Port = 5432

	countedDatabaseCalls.Add(1)
}

type sharedHolder struct{ DB *countedDatabase }

type sharingConfig struct {
	DB     *countedDatabase
	Holder *sharedHolder
}

func (c *sharingConfig) SetDefaults() { c.Holder = &sharedHolder{DB: c.DB} }

func TestSetDefaultsRunsOnceOnStructsTheParentShares(t *testing.T) {
	t.Parallel()

	var cfg sharingConfig
	if err := defaulter.Apply(&cfg); err != nil {
		t.Fatal(err)
	}

	calls := countedDatabaseCalls.Load()
	if cfg.Holder.DB != cfg.DB || calls != 1 || cfg.DB.Port != 5432 {
		t.Errorf("db = %+v after %d calls, shared = %t; want one call on one database",
			*cfg.DB, calls, cfg.Holder.DB == cfg.DB)
	}
}
