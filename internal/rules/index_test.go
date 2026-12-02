package rules

import (
	"strings"
	"testing"
)

func TestIndexExclude(t *testing.T) {
	f, err := Parse("bgraph.toml", []byte("[index]\nexclude = [\"vendor/upstream/**\", \"third_party/**\"]\nreason = \"vendored\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !f.HasExclude() || !f.Excluded("vendor/upstream/a/b.c") || !f.Excluded("third_party/x.php") || f.Excluded("src/a.go") {
		t.Fatalf("%+v", f.Index)
	}
	if f.Index.Reason != "vendored" || len(f.Index.RawExclude) != 2 {
		t.Fatalf("%+v", f.Index)
	}
	var nilFile *File
	if nilFile.Excluded("a") || nilFile.HasExclude() || nilFile.NestedGlobal() != NestedGlobalFull {
		t.Fatal("nil file")
	}
}

func TestNestedGlobalInputs(t *testing.T) {
	for src, want := range map[string]string{
		"": NestedGlobalFull,
		"[options]\nnested_global_inputs = \"full\"\n":    NestedGlobalFull,
		"[options]\nnested_global_inputs = \"subtree\"\n": NestedGlobalSubtree,
	} {
		f, err := Parse("bgraph.toml", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if got := f.NestedGlobal(); got != want {
			t.Errorf("%q: %q, want %q", src, got, want)
		}
	}
}

func TestIndexOptionErrors(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"exclude without reason", "[index]\nexclude = [\"a/**\"]", "'reason' is required"},
		{"blank reason", "[index]\nexclude = [\"a/**\"]\nreason = \" \"", "'reason' is required"},
		{"reason without exclude", "[index]\nreason = \"x\"", "'exclude' is required"},
		{"empty glob", "[index]\nexclude = [\"\"]\nreason = \"x\"", "empty glob"},
		{"bad glob", "[index]\nexclude = [\"[a\"]\nreason = \"x\"", "index.exclude"},
		{"whole repo", "[index]\nexclude = [\"**\"]\nreason = \"x\"", "whole repository"},
		{"rules file", "[index]\nexclude = [\"bgraph.*\"]\nreason = \"x\"", "bgraph.toml itself"},
		{"unknown index key", "[index]\nexclude = [\"a/**\"]\nreason = \"x\"\ninclude = []", "include"},
		{"bad mode", "[options]\nnested_global_inputs = \"project\"", "nested_global_inputs"},
	}
	for _, tc := range tests {
		_, err := Parse("bgraph.toml", []byte(tc.src))
		if err == nil {
			t.Errorf("%s: want error", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q lacks %q", tc.name, err, tc.want)
		}
	}
}
