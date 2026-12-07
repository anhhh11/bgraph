package jvm

import "testing"

func FuzzScanScala(f *testing.F) {
	seeds := []string{
		"",
		"package a.b\nimport c.d.{E, F => G, _}\nclass X { val s = \"../x/y\" }",
		"package a:\n  import b.given\n  enum E { case A }",
		"/* /* nested */ */ val q = 'sym; val r = \"\"\"a\"b\"\"\"\"",
		"val interp = s\"${foo(\"bar/baz\")}/$x\"",
		"/* unterminated /* nested",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r1 := ScanScala(data)
		r2 := ScanScala(data)
		if r1.Uncertain != r2.Uncertain || len(r1.Imports) != len(r2.Imports) {
			t.Fatalf("non-deterministic ScanScala")
		}
	})
}

func FuzzScanGroovy(f *testing.F) {
	seeds := []string{
		"",
		"package a.b\nimport spock.lang.Specification\nclass S extends Specification { def x = '../a/b' }",
		"import static a.b.C.*\ndef rx = /foo\\/bar/\ndef ds = $/a/b/$$/$",
		`def g = """hello ${world("x/y")}"""`,
		"'''unterminated",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r1 := ScanGroovy(data)
		r2 := ScanGroovy(data)
		if r1.Uncertain != r2.Uncertain || len(r1.Imports) != len(r2.Imports) {
			t.Fatalf("non-deterministic ScanGroovy")
		}
	})
}
