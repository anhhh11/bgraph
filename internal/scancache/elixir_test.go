package scancache

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestElixirCodecAndPersistentCache(t *testing.T) {
	want := model.ScanResult{
		Imports: []model.ImportRef{
			{Kind: model.ImportElixirAlias, Spec: "MyApp.Math", Line: 2},
			{Kind: model.ImportElixirUse, Spec: "MyApp.Case", Line: 3},
			{Kind: model.ImportElixirResource, Spec: "priv/a.json", Suffix: "root", Line: 4},
			{Kind: model.ImportElixirDynamic, Spec: "Module.concat", Dynamic: true, Line: 5},
		},
		Elixir: &model.ElixirScan{
			Modules:       []string{"MyApp.MathTest"},
			Impls:         []model.ElixirImpl{{Protocol: "MyApp.Printable", For: "MyApp.User"}},
			HasCompileEnv: true,
		},
	}
	got, err := decode(encode(want))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("codec round-trip mismatch: got=%+v err=%v", got, err)
	}

	// Verify older blobs without Elixir trailer still decode cleanly.
	old := model.ScanResult{Imports: []model.ImportRef{{Kind: model.ImportStatic, Spec: "./a", Line: 1}}}
	gotOld, err := decode(encode(old))
	if err != nil || gotOld.Elixir != nil || !reflect.DeepEqual(gotOld.Imports, old.Imports) {
		t.Fatalf("old row decode mismatch: got=%+v err=%v", gotOld, err)
	}

	// Persistent SQLite cache round-trip for .ex / .exs files.
	dir := t.TempDir()
	tr := tree.NewMapTree(map[string]string{
		"test/math_test.exs": "defmodule MathTest do\n  use ExUnit.Case\n  alias MyApp.Math\n  test \"ok\" do Math.add(1, 2) end\nend\n",
	})
	c1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := c1.Scan(tr, "test/math_test.exs")
	if err != nil {
		t.Fatal(err)
	}
	c1.Close()

	c2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	ct := &countTree{Tree: tr}
	r2, err := c2.Scan(ct, "test/math_test.exs")
	if err != nil {
		t.Fatal(err)
	}
	if ct.reads.Load() != 0 || !reflect.DeepEqual(r1, r2) {
		t.Fatalf("warm elixir scan mismatch: reads=%d r1=%+v r2=%+v", ct.reads.Load(), r1, r2)
	}
}
