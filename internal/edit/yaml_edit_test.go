package edit_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zigai/strata/codec"
	"github.com/zigai/strata/internal/edit"
)

func TestUpdateYAMLPreservesComments(t *testing.T) {
	t.Parallel()

	input := `# Main configuration
server:
  # Host comment
  host: 127.0.0.1 # inline host
  port: 8080 # inline port

database:
  # DB comment
  port: 5432
`

	updated, err := edit.UpdateYAML([]byte(input), []string{"server", "port"}, 9090)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	result := string(updated)

	if !strings.Contains(result, "port: 9090") {
		t.Errorf("expected port: 9090 in result, got:\n%s", result)
	}

	if !strings.Contains(result, "# Main configuration") {
		t.Errorf("expected # Main configuration comment preserved, got:\n%s", result)
	}

	if !strings.Contains(result, "# Host comment") {
		t.Errorf("expected # Host comment preserved, got:\n%s", result)
	}

	if !strings.Contains(result, "# DB comment") {
		t.Errorf("expected # DB comment preserved, got:\n%s", result)
	}

	if !strings.Contains(result, "host: 127.0.0.1") {
		t.Errorf("expected host: 127.0.0.1 preserved, got:\n%s", result)
	}

	withAppended, err := edit.UpdateYAML([]byte(input), []string{"server", "timeout"}, "30s")
	if err != nil {
		t.Fatalf("UpdateYAML append error: %v", err)
	}

	if !strings.Contains(string(withAppended), "timeout: 30s") {
		t.Errorf("expected appended timeout, got:\n%s", string(withAppended))
	}
}

func TestYAMLPreservesAliasFields(t *testing.T) {
	t.Parallel()

	input := `default: &default
  timeout: 30s
  retries: 3

production: *default
`

	updated, err := edit.UpdateYAML([]byte(input), []string{"production", "retries"}, 5)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	result := string(updated)

	if !strings.Contains(result, "timeout: 30s") {
		t.Errorf("expected production to retain timeout: 30s from alias, got:\n%s", result)
	}

	if !strings.Contains(result, "retries: 5") {
		t.Errorf("expected production.retries to be 5, got:\n%s", result)
	}
}

func TestUpdateYAMLRetainsAliasComment(t *testing.T) {
	t.Parallel()

	input := "base: &base\n  x: 1\n  y: 2\ncopy: *base # keep alias comment\n"

	updated, err := edit.UpdateYAML([]byte(input), []string{"copy", "x"}, 3)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Count(string(updated), "# keep alias comment") != 1 {
		t.Fatalf("alias comment lost or duplicated:\n%s", updated)
	}

	var got map[string]map[string]int
	if err := yaml.Unmarshal(updated, &got); err != nil {
		t.Fatal(err)
	}

	want := map[string]map[string]int{"base": {"x": 1, "y": 2}, "copy": {"x": 3, "y": 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("document = %v, want %v", got, want)
	}
}

func TestUpdateYAMLRejectsDanglingAliases(t *testing.T) {
	t.Parallel()

	input := []byte("base:\n  x: &value 1\ncopy: *value\n")

	updated, err := edit.UpdateYAML(input, []string{"base"}, map[string]int{"y": 2})
	if !errors.Is(err, codec.ErrMalformed) || updated != nil {
		t.Fatalf("UpdateYAML = %q, %v, want nil and ErrMalformed", updated, err)
	}

	if string(input) != "base:\n  x: &value 1\ncopy: *value\n" {
		t.Fatalf("input changed: %s", input)
	}
}

func TestYAMLCaseSensitiveKeyMatching(t *testing.T) {
	t.Parallel()

	input := `Port: 8080
port: 9090
`

	updated, err := edit.UpdateYAML([]byte(input), []string{portKey}, 9999)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	result := string(updated)
	if !strings.Contains(result, "Port: 8080") {
		t.Errorf("expected Port: 8080 untouched, got:\n%s", result)
	}

	if !strings.Contains(result, "port: 9999") {
		t.Errorf("expected port: 9999 updated, got:\n%s", result)
	}
}

func TestUpdateYAMLAnchorPreserved(t *testing.T) {
	t.Parallel()

	input := "base: &base 10\ncopy: *base\n"

	updated, err := edit.UpdateYAML([]byte(input), []string{"base"}, 20)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	result := string(updated)
	if !strings.Contains(result, "&base") {
		t.Errorf("anchor was lost:\n%s", result)
	}
}

func TestUpdateYAMLKeepsIndentationOfAnchoredMappings(t *testing.T) {
	t.Parallel()

	updated, err := edit.UpdateYAML(
		[]byte("base: &b\n  host: a\nprod: *b\n"),
		[]string{"prod", "host"},
		"z",
	)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	if want := "base: &b\n  host: a\nprod:\n  host: z\n"; string(updated) != want {
		t.Fatalf("updated =\n%s\nwant\n%s", updated, want)
	}
}

func TestUpdateYAMLAliasDeepClone(t *testing.T) {
	t.Parallel()

	input := `default: &default
  nested:
    val: 10
server: *default
`

	updated, err := edit.UpdateYAML([]byte(input), []string{"server", "nested", "val"}, 999)
	if err != nil {
		t.Fatalf("UpdateYAML error: %v", err)
	}

	result := string(updated)
	if strings.Contains(result, "val: 999") &&
		strings.Contains(result, "default:\n  nested:\n    val: 999") {
		t.Errorf("mutating server.nested.val corrupted default.nested.val:\n%s", result)
	}
}

func TestUpdateYAMLKeepsContentAndDropsBlankLines(t *testing.T) {
	t.Parallel()

	const document = `# heading
defaults: &d
    timeout: 30
    retries: 3

server:
    port: 8080        # port

    host: "0.0.0.0"
    quoted: 'single'
    flow: {a: 1}
    block: |
      text

production:
    <<: *d
`

	updated, err := edit.UpdateYAML([]byte(document), []string{"server", "port"}, 9090)
	if err != nil {
		t.Fatalf("UpdateYAML: %v", err)
	}

	got := string(updated)

	for _, want := range []string{
		"&d",
		"*d",
		"# heading",
		"# port",
		"'single'",
		`"0.0.0.0"`,
		"{a: 1}",
		"block: |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lost %q:\n%s", want, got)
		}
	}

	if strings.Contains(got, "\n\n") {
		t.Errorf("blank lines were not dropped:\n%s", got)
	}

	if !strings.Contains(got, "    port: 9090") {
		t.Errorf("the source indentation was not reproduced:\n%s", got)
	}

	if !strings.Contains(got, "<<: *d") {
		t.Errorf("the merge key was rewritten:\n%s", got)
	}

	if strings.Contains(got, "!!merge") {
		t.Errorf("the merge key gained a tag:\n%s", got)
	}

	// Compare decoded content because scalar indentation may change.
	var before, after struct {
		Server struct {
			Block string `yaml:"block"`
		} `yaml:"server"`
	}

	if err := yaml.Unmarshal([]byte(document), &before); err != nil {
		t.Fatalf("parse the input: %v", err)
	}

	if err := yaml.Unmarshal(updated, &after); err != nil {
		t.Fatalf("parse the output: %v", err)
	}

	if before.Server.Block != "text\n" || after.Server.Block != "text\n" {
		t.Errorf(
			"block scalar before = %q, after = %q; want %q",
			before.Server.Block,
			after.Server.Block,
			"text\n",
		)
	}
}

func TestUpdateYAMLKeepsSequenceLayoutAndLineEndings(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		in   string
		key  []string
		want string
	}{
		{
			name: "compact sequence",
			in:   "items:\n- a\n- b\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n- a\n- b\nport: 2\n",
		},
		{
			name: "sequence deeper than the mapping step",
			in:   "items:\n    - a\n    - b\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n    - a\n    - b\nport: 2\n",
		},
		{
			name: "nested sequences and comments",
			in:   "outer:\n- inner:\n  - x\n  # foot\n- other:\n    deep:\n    - 1\n# head\nport: 1\n",
			key:  []string{"port"},
			want: "outer:\n- inner:\n  - x\n  # foot\n- other:\n    deep:\n    - 1\n# head\nport: 2\n",
		},
		{
			name: "block scalar item",
			in:   "items:\n- |\n  literal\n   text\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n- |\n  literal\n   text\nport: 2\n",
		},
		{
			name: "sequence of sequences",
			in:   "items:\n-     - a\n      - b\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n-     - a\n      - b\nport: 2\n",
		},
		{
			name: "sequences nested on one dash line",
			in:   "items:\n-   -    - a\n         - b\n    - c\n-  - d\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n-   -    - a\n         - b\n    - c\n-  - d\nport: 2\n",
		},
		{
			name: "compact sequence of sequences under a wide step",
			in:   "root:\n    items:\n    - - a\n      - b\n    port: 1\n",
			key:  []string{"root", "port"},
			want: "root:\n    items:\n    - - a\n      - b\n    port: 2\n",
		},
		{
			name: "indented sequence of sequences",
			in:   "items:\n  - - a\n    - b\n  - - c\nport: 1\n",
			key:  []string{"port"},
			want: "items:\n  - - a\n    - b\n  - - c\nport: 2\n",
		},
		{
			name: "CRLF",
			in:   "a: 1\r\nlist:\r\n- b\r\n",
			key:  []string{"a"},
			want: "a: 2\r\nlist:\r\n- b\r\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := edit.UpdateYAML([]byte(test.in), test.key, 2)
			if err != nil {
				t.Fatal(err)
			}

			if string(got) != test.want {
				t.Fatalf("UpdateYAML(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
}

func TestUpdateYAMLWritesNewSequencesInTheSourceLayout(t *testing.T) {
	t.Parallel()

	got, err := edit.UpdateYAML([]byte("items:\n- a\n"), []string{"more"}, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}

	if want := "items:\n- a\nmore:\n- b\n"; string(got) != want {
		t.Fatalf("UpdateYAML = %q, want %q", got, want)
	}
}

func TestUpdateYAMLOfAnEmptyDocumentKeepsItsText(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ in, want string }{
		{"", "a: 1\n"},
		{"# header\n# port: 80\n", "# header\n# port: 80\na: 1\n"},
		{"---\n", "---\na: 1\n"},
		{"null\n", "a: 1\n"},
		{"~\n", "a: 1\n"},
		{"# header\n---\n", "# header\n---\na: 1\n"},
		{"--- null # why\n", "--- # why\na: 1\n"},
		{"# header\r\n", "# header\r\na: 1\r\n"},
		{"---\nnull\n...\n", "---\na: 1\n...\n"},
		{"---\n# body\n...\n# after\n", "---\n# body\na: 1\n...\n# after\n"},
		{"---\n# kept\n&anchor null\n...\n", "---\n# kept\na: 1\n...\n"},
		{"--- # why\n!!null &anchor ~\n...\n# after\n", "--- # why\na: 1\n...\n# after\n"},
		{"# head\n--- &anchor\n", "# head\n---\na: 1\n"},
		{"---\n&anchor # why\n# kept\nnull # line\n# foot\n...\n", "---\n# why\n# kept\n# line\n# foot\na: 1\n...\n"},
	} {
		got, err := edit.UpdateYAML([]byte(test.in), []string{"a"}, 1)
		if err != nil {
			t.Errorf("UpdateYAML(%q): %v", test.in, err)
			continue
		}

		if string(got) != test.want {
			t.Errorf("UpdateYAML(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

func TestUpdateYAMLOfANullRootThatTextCannotKeep(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ in, want string }{
		{"# kept\n!!null ''\n", "# kept\na: 1\n"},
		{"---\n# kept\n!!null ''\n...\n# after\n", "---\n# kept\na: 1\n...\n# after\n"},
	} {
		got, err := edit.UpdateYAML([]byte(test.in), []string{"a"}, 1)
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != test.want {
			t.Errorf("UpdateYAML(%q) = %q, want %q with the comments and markers kept",
				test.in, got, test.want)
		}
	}
}

func TestUpdateYAMLKeepsDocumentMarkers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"---\na: 1\n...\n", "---\na: 2\n...\n"},
		{"# header\n---\na: 1\n...\n# footer\n", "# header\n---\na: 2\n...\n# footer\n"},
		{
			"# header 1\n\n# header 2\n---\n# body\na: 1\n...\n",
			"# header 1\n\n# header 2\n---\n# body\na: 2\n...\n",
		},
		{"---\r\na: 1\r\n...\r\n", "---\r\na: 2\r\n...\r\n"},
	} {
		got, err := edit.UpdateYAML([]byte(tc.in), []string{"a"}, 2)
		if err != nil {
			t.Fatalf("UpdateYAML(%q): %v", tc.in, err)
		}

		if string(got) != tc.want {
			t.Errorf("UpdateYAML(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUpdateYAMLThroughAliasOfNull(t *testing.T) {
	t.Parallel()

	out, err := edit.UpdateYAML([]byte("A: &x\nb: *x\n"), []string{"b", "A"}, 1)
	if err != nil {
		t.Fatalf("UpdateYAML: %v", err)
	}

	var got map[string]any
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}

	if got["A"] != nil {
		t.Fatalf("A = %#v, want nil", got["A"])
	}

	if inner, _ := got["b"].(map[string]any); inner["A"] != 1 {
		t.Fatalf("b = %#v, want mapping with A: 1", got["b"])
	}
}
