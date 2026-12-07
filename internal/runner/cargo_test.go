package runner

import (
	"reflect"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func cargoUnit(id, dir, pkg string) model.SelectedTest {
	return model.SelectedTest{Unit: id, Project: dir, Runner: "cargo", Package: pkg, Files: []string{"<rust:" + id + ">"}}
}

func TestCargoCommands(t *testing.T) {
	s := model.Selection{Scope: model.TierGraph, Tests: []model.SelectedTest{
		cargoUnit("crates/foo::test:b", "crates/foo", "foo"),
		cargoUnit("crates/foo::lib", "crates/foo", "foo"),
		cargoUnit("crates/foo::test:a", "crates/foo", "foo"),
		cargoUnit("crates/foo::doc", "crates/foo", "foo"),
		cargoUnit("crates/foo::bin:cli", "crates/foo", "foo"),
		cargoUnit("crates/foo::bench:fast", "crates/foo", "foo"),
		cargoUnit("crates/foo::example:demo", "crates/foo", "foo"),
		cargoUnit(".::lib", ".", "root-pkg"),
		cargoUnit("crates/bar::doc", "crates/bar", "bar"),
	}}
	p, err := Commands(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for _, c := range p.Commands {
		got = append(got, c.Argv)
		if c.Runner != "cargo" {
			t.Errorf("runner %q", c.Runner)
		}
	}
	want := [][]string{
		{"cargo", "test", "-p", "root-pkg", "--lib"},
		{"cargo", "test", "-p", "bar", "--doc"},
		{"cargo", "test", "-p", "foo", "--lib", "--bin", "cli", "--test", "a", "--test", "b", "--bench", "fast", "--example", "demo"},
		{"cargo", "test", "-p", "foo", "--doc"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%v\nwant\n%v", got, want)
	}
	found := false
	for _, n := range p.Notes {
		if strings.Contains(n, "feature unification") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing feature-unification note: %v", p.Notes)
	}
}

func TestCargoFallbacks(t *testing.T) {
	// No package name: address the package by manifest path. Unknown ID: the whole package, never dropped.
	s := model.Selection{Scope: model.TierModule, Tests: []model.SelectedTest{
		{Unit: "x/y::lib", Project: "x/y", Runner: "cargo"},
		{Unit: "weird", Project: "w", Runner: "cargo", Package: "w"},
	}}
	p, _ := Commands(s, Options{})
	var got [][]string
	for _, c := range p.Commands {
		got = append(got, c.Argv)
	}
	want := [][]string{
		{"cargo", "test", "-p", "w", "--all-targets"},
		{"cargo", "test", "-p", "w", "--doc"},
		{"cargo", "test", "--manifest-path", "x/y/Cargo.toml", "--lib"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%v\nwant\n%v", got, want)
	}
}

func TestCargoClassFilter(t *testing.T) {
	libFiltered := cargoUnit("crates/foo::lib", "crates/foo", "foo")
	libFiltered.ClassFilter = true
	libFiltered.Classes = []string{"math::tests::adds", "math::tests::subs"}

	emptyFiltered := cargoUnit("crates/foo::test:api", "crates/foo", "foo")
	emptyFiltered.ClassFilter = true
	emptyFiltered.Classes = nil

	wholeBin := cargoUnit("crates/foo::bin:cli", "crates/foo", "foo")

	docUnit := cargoUnit("crates/foo::doc", "crates/foo", "foo")

	// A filtered target whose --exact list exceeds MaxArgChars falls back to running that target whole.
	overflow := cargoUnit("crates/bar::lib", "crates/bar", "bar")
	overflow.ClassFilter = true
	overflow.Classes = []string{"very_long_module_name::very_long_test_function_name_one", "very_long_module_name::very_long_test_function_name_two"}

	p, err := Commands(model.Selection{Scope: model.TierGraph, Tests: []model.SelectedTest{
		emptyFiltered, libFiltered, wholeBin, docUnit, overflow,
	}}, Options{MaxArgChars: 90})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for _, c := range p.Commands {
		got = append(got, c.Argv)
	}
	want := [][]string{
		{"cargo", "test", "-p", "bar", "--lib"},
		{"cargo", "test", "-p", "foo", "--bin", "cli"},
		{"cargo", "test", "-p", "foo", "--doc"},
		{"cargo", "test", "-p", "foo", "--lib", "--", "--exact", "math::tests::adds", "math::tests::subs"},
		{"cargo", "test", "-p", "foo", "--test", "api", "--no-run"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%v\nwant\n%v", got, want)
	}
	if !strings.Contains(p.Commands[3].Note, "2 test functions") {
		t.Errorf("lib note %q", p.Commands[3].Note)
	}
	if !strings.Contains(p.Commands[4].Note, "still compiled") {
		t.Errorf("empty note %q", p.Commands[4].Note)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "do not fit on one command line") {
		t.Errorf("missing overflow fallback note: %v", p.Notes)
	}
}
