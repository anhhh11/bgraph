package scancache

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestZigCodecAndPersistentCache(t *testing.T) {
	want := model.ScanResult{
		Imports: []model.ImportRef{
			{Kind: model.ImportZigImport, Spec: "./math.zig", Suffix: "file", Line: 1},
			{Kind: model.ImportZigEmbed, Spec: "data.json", Line: 2},
			{Kind: model.ImportZigCInclude, Spec: "foo.h", Line: 3},
		},
		Zig: &model.ZigScan{
			HasTests:   true,
			HasCImport: true,
			TestNames:  []string{"adds", "subtracts"},
		},
	}
	got, err := decode(encode(want))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("codec round-trip mismatch: got=%+v err=%v", got, err)
	}

	// Verify older rows without Zig trailer still decode cleanly.
	old := model.ScanResult{Imports: []model.ImportRef{{Kind: model.ImportStatic, Spec: "./a", Line: 1}}}
	gotOld, err := decode(encode(old))
	if err != nil || gotOld.Zig != nil || !reflect.DeepEqual(gotOld.Imports, old.Imports) {
		t.Fatalf("old row decode mismatch: got=%+v err=%v", gotOld, err)
	}

	// Persistent SQLite cache round-trip for a .zig file.
	dir := t.TempDir()
	tr := tree.NewMapTree(map[string]string{
		"src/math_test.zig": "const math = @import(\"./math.zig\");\nconst d = @embedFile(\"f.txt\");\ntest \"ok\" { _ = math; _ = d; }\n",
	})
	c1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := c1.Scan(tr, "src/math_test.zig")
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
	r2, err := c2.Scan(ct, "src/math_test.zig")
	if err != nil {
		t.Fatal(err)
	}
	if ct.reads.Load() != 0 || !reflect.DeepEqual(r1, r2) {
		t.Fatalf("warm zig scan mismatch: reads=%d r1=%+v r2=%+v", ct.reads.Load(), r1, r2)
	}
}
