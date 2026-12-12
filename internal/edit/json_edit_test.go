package edit_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zigai/strata/internal/edit"
)

func TestUpdateJSONNullInput(t *testing.T) {
	t.Parallel()

	updated, err := edit.UpdateJSON([]byte("null"), []string{"key"}, "val")
	if err != nil {
		t.Fatalf("UpdateJSON on null error: %v", err)
	}

	if !strings.Contains(string(updated), "\"key\": \"val\"") {
		t.Errorf("expected key: val in JSON, got:\n%s", string(updated))
	}
}

func TestUpdateJSONKeepsValuesAndIndentation(t *testing.T) {
	t.Parallel()

	const document = `{
    "server": {
        "port": 8080,
        "host": "0.0.0.0"
    },
    "big": 9007199254740993
}
`

	updated, err := edit.UpdateJSON([]byte(document), []string{"server", "port"}, 9090)
	if err != nil {
		t.Fatalf("UpdateJSON: %v", err)
	}

	got := string(updated)

	if !strings.Contains(got, "9007199254740993") {
		t.Errorf("an untouched number lost its exact digits:\n%s", got)
	}

	if !strings.HasSuffix(got, "\n") {
		t.Errorf("a trailing newline was not added: %q", got)
	}

	if strings.Index(got, `"big"`) > strings.Index(got, `"server"`) {
		t.Errorf("object keys are not sorted:\n%s", got)
	}

	if !strings.Contains(got, "    \"server\": {") {
		t.Errorf("the source indentation was not reproduced:\n%s", got)
	}
}

func TestUpdateJSONRejectsNonObjectRoot(t *testing.T) {
	t.Parallel()

	for _, doc := range []string{`[1, 2]`, `"hello"`, `42`, `true`} {
		if _, err := edit.UpdateJSON(
			[]byte(doc),
			[]string{"a"},
			1,
		); !errors.Is(
			err,
			edit.ErrRootNotMapping,
		) {
			t.Errorf("UpdateJSON(%s) err = %v, want ErrRootNotMapping", doc, err)
		}
	}
}

func TestUpdateJSONKeepsCRLFLineEndings(t *testing.T) {
	t.Parallel()

	const document = "{\r\n  \"a\": 1,\r\n  \"b\": 2\r\n}\r\n"

	updated, err := edit.UpdateJSON([]byte(document), []string{"a"}, 3)
	if err != nil {
		t.Fatalf("UpdateJSON: %v", err)
	}

	const want = "{\r\n  \"a\": 3,\r\n  \"b\": 2\r\n}\r\n"
	if string(updated) != want {
		t.Fatalf("UpdateJSON = %q, want %q", updated, want)
	}
}
