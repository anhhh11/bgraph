package dartdyn

import (
	"fmt"
	"strings"
	"testing"
)

func mustGuard(t *testing.T, base, head string) []Span {
	t.Helper()
	spans, _, _, why := BodyGuard("lib/sample.dart", []byte(base), []byte(head))
	if why != "" {
		t.Fatalf("unexpected refusal: %s", why)
	}
	return spans
}

func mustRefuse(t *testing.T, path, base, head, want string) {
	t.Helper()
	_, _, _, why := BodyGuard(path, []byte(base), []byte(head))
	if why == "" {
		t.Fatalf("expected refusal containing %q, got accepted", want)
	}
	if want != "" && !strings.Contains(why, want) {
		t.Fatalf("refusal %q does not contain %q", why, want)
	}
}

func TestBodyGuardAcceptsBodies(t *testing.T) {
	base := `import 'dart:math';

int add(int a, int b) {
  return a + b;
}

class Calc {
  final int base;
  Calc(this.base);

  int get doubled {
    return base * 2;
  }

  set bias(int v) {
    print(v);
  }

  int operator +(int other) {
    return base + other;
  }

  Future<int> compute(int x) async {
    final s = 'val=$x';
    return s.length + max(base, x);
  }
}

enum Mode {
  fast,
  slow;

  int weight() {
    return 1;
  }
}
`
	cases := []struct {
		name, old, repl, what string
		from, to              int
	}{
		{"top-level fn", "return a + b;", "return a + b + 1;", "function add", 3, 5},
		{"getter", "return base * 2;", "return base * 3;", "method Calc.get doubled", 11, 13},
		{"setter", "print(v);", "print(v + 1);", "method Calc.set bias", 15, 17},
		{"operator", "return base + other;", "return base - other;", "method Calc.operator+", 19, 21},
		{"async method + interp", "'val=$x'", "'val=${x + 1}'", "method Calc.compute", 23, 26},
		{"enum method", "return 1;", "return 2;", "method Mode.weight", 33, 35},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			head := strings.Replace(base, tc.old, tc.repl, 1)
			spans := mustGuard(t, base, head)
			if len(spans) != 1 || spans[0].From != tc.from || spans[0].To != tc.to || spans[0].What != tc.what {
				t.Fatalf("spans = %+v, want [{From:%d To:%d What:%q}]", spans, tc.from, tc.to, tc.what)
			}
		})
	}

	t.Run("same-line string $ident interpolation change inside body", func(t *testing.T) {
		b := "String fmt(int a, int b) {\n  return 'x=$a';\n}\n"
		h := "String fmt(int a, int b) {\n  return 'x=$b';\n}\n"
		spans := mustGuard(t, b, h)
		if len(spans) != 1 || spans[0].From != 1 || spans[0].To != 3 {
			t.Fatalf("spans = %+v", spans)
		}
	})

	t.Run("same-line unicode escape change inside body", func(t *testing.T) {
		b := "String ch() {\n  return '\\u0041';\n}\n"
		h := "String ch() {\n  return '\\u0042';\n}\n"
		spans := mustGuard(t, b, h)
		if len(spans) != 1 {
			t.Fatalf("spans = %+v", spans)
		}
	})
}

func TestBodyGuardRefusesDeclarationsAndSpecialFiles(t *testing.T) {
	base := `import 'dart:math';

const kVersion = 1;
final kLabel = 'a=$kVersion';
final kCode = '\u0041';

class C {
  static const tag = 'v1';
  final int x;
  const C(this.x);

  int arrow(int n) => n + 1;

  int oneLine(int n) { return n; }

  @pragma('vm:prefer-inline')
  int hot(int n) {
    return n + 1;
  }

  int normal(int n, [int d = 1]) {
    return n + d;
  }
}
`
	// Generated files.
	mustRefuse(t, "lib/model.g.dart", base, strings.Replace(base, "n + d", "n - d", 1), "generated")
	mustRefuse(t, "lib/state.freezed.dart", base, strings.Replace(base, "n + d", "n - d", 1), "generated")

	// part / part of / augment directives.
	mustRefuse(t, "lib/a.dart", "part 'b.dart';\nint f() {\n  return 1;\n}\n", "part 'b.dart';\nint f() {\n  return 2;\n}\n", "part")
	mustRefuse(t, "lib/b.dart", "part of 'a.dart';\nint f() {\n  return 1;\n}\n", "part of 'a.dart';\nint f() {\n  return 2;\n}\n", "part")
	mustRefuse(t, "lib/c.dart", "import augment 'd.dart';\nint f() {\n  return 1;\n}\n", "import augment 'd.dart';\nint f() {\n  return 2;\n}\n", "augment")

	// Const, field, skeleton string $ident / \u escape, signature, default value, arrow, one-line, @pragma, import, class header.
	refusals := []struct{ name, old, repl, want string }{
		{"top-level const", "const kVersion = 1;", "const kVersion = 2;", "outside function/method bodies"},
		{"skeleton $ident string", "'a=$kVersion'", "'a=$kCode'", "outside function/method bodies"},
		{"skeleton unicode escape", "'\\u0041'", "'\\u0042'", "outside function/method bodies"},
		{"static const", "static const tag = 'v1';", "static const tag = 'v2';", "outside function/method bodies"},
		{"import changed", "import 'dart:math';", "import 'dart:core';", "outside function/method bodies"},
		{"signature default param", "[int d = 1]", "[int d = 2]", "outside function/method bodies"},
		{"arrow method", "=> n + 1;", "=> n + 2;", "outside function/method bodies"},
		{"one-line method", "{ return n; }", "{ return n + 1; }", "outside function/method bodies"},
		{"pragma method", "return n + 1;", "return n + 2;", "@pragma"},
		{"class renamed", "class C {", "class D {", "outside function/method bodies"},
		{"unbalanced head", "return n + d;", "if (n > 0) {", "unclosed"},
		{"unterminated string head", "return n + d;", "return 'unterminated;", "lexer"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			head := strings.Replace(base, tc.old, tc.repl, 1)
			mustRefuse(t, "lib/sample.dart", base, head, tc.want)
		})
	}
}

func TestBodyGuardConstructorInitializerBraces(t *testing.T) {
	// Constructor with braced map literal in initializer list and no body (ending in ';'): editing map literal must refuse.
	semiBase := `class Box {
  final Map<String, int> data;
  Box() : data = {
    'version': 1,
  };
}
`
	mustRefuse(t, "lib/box.dart", semiBase, strings.Replace(semiBase, "'version': 1", "'version': 2", 1), "outside function/method bodies")

	// Constructor with braced map literal in initializer list AND a real trailing body:
	// editing the initializer map literal must refuse; editing the trailing body must accept ONLY the constructor span.
	bodyBase := `class Box {
  final Map<String, int> data;
  final int y;
  Box(int? x) : data = const {
    'version': 1,
  }, y = x ?? 0 {
    init();
  }
  void init() {
    print(y);
  }
}
`
	mustRefuse(t, "lib/box.dart", bodyBase, strings.Replace(bodyBase, "'version': 1", "'version': 2", 1), "outside function/method bodies")
	spans, _, _, why := BodyGuard("lib/box.dart", []byte(bodyBase), []byte(strings.Replace(bodyBase, "init();", "print(data);", 1)))
	if why != "" {
		t.Fatalf("editing constructor trailing body should pass: %s", why)
	}
	if len(spans) != 1 || spans[0].From != 4 || spans[0].To != 8 || spans[0].What != "method Box.Box" {
		t.Fatalf("spans = %+v, want [{From:4 To:8 What:\"method Box.Box\"}]", spans)
	}

	// Constructor with closure in initializer list AND a real trailing body.
	closureBase := `class Box {
  final int Function() fn;
  Box() : fn = () {
    return 1;
  } {
    init();
  }
  void init() {
    print(fn());
  }
}
`
	mustRefuse(t, "lib/box.dart", closureBase, strings.Replace(closureBase, "return 1;", "return 2;", 1), "outside function/method bodies")
	spans, _, _, why = BodyGuard("lib/box.dart", []byte(closureBase), []byte(strings.Replace(closureBase, "init();", "print(fn());", 1)))
	if why != "" {
		t.Fatalf("editing closure-init constructor trailing body should pass: %s", why)
	}
	if len(spans) != 1 || spans[0].From != 3 || spans[0].To != 7 {
		t.Fatalf("spans = %+v, want [{From:3 To:7}]", spans)
	}
}

func TestBodyGuardLineShift(t *testing.T) {
	base := "int add(int a, int b) {\n  return a + b;\n}\n\nint mul(int a, int b) {\n  return a * b;\n}\n"

	// Same-line edit: no shift.
	_, shift, first, why := BodyGuard("lib/math.dart", []byte(base), []byte(strings.Replace(base, "a + b", "a + b + 0", 1)))
	if why != "" || shift || first != 0 {
		t.Fatalf("same-line: shift=%v first=%d why=%q", shift, first, why)
	}
	// Inserted line inside add(): shift starting at base line 2.
	_, shift, first, why = BodyGuard("lib/math.dart", []byte(base), []byte(strings.Replace(base, "  return a + b;\n", "  final s = a + b;\n  return s;\n", 1)))
	if why != "" || !shift || first != 2 {
		t.Fatalf("inserted line: shift=%v first=%d why=%q", shift, first, why)
	}
	// Compensating hunks (same total line count, add() moved down 1 line): shift at line 1.
	comp := "// note\n" + strings.Replace(base, "}\n\nint mul", "}\nint mul", 1)
	_, shift, first, why = BodyGuard("lib/math.dart", []byte(base), []byte(comp))
	if why != "" || !shift || first != 1 {
		t.Fatalf("compensating hunks: shift=%v first=%d why=%q", shift, first, why)
	}
	// Large edit distance (> 1000 lines, same total line count): approximate diff conservatively reports shift.
	var b1, b2 strings.Builder
	b1.WriteString("int big() {\n")
	b2.WriteString("int big() {\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&b1, "  var a%d = %d;\n", i, i)
		fmt.Fprintf(&b2, "  var b%d = %d;\n", i, i+1)
	}
	b1.WriteString("  return 0;\n}\n")
	b2.WriteString("  return 0;\n}\n")
	_, shift, first, why = BodyGuard("lib/big.dart", []byte(b1.String()), []byte(b2.String()))
	if why != "" || !shift || first != 2 {
		t.Fatalf("approximate diff: shift=%v first=%d why=%q", shift, first, why)
	}
}

// Comments the lexer drops but that change the language version or the coverage report refuse narrowing.
func TestBodyGuardRefusesSemanticComments(t *testing.T) {
	body := "int add(int a, int b) {\n  return a + b;\n}\n"
	const want = "comment that carries semantics"
	mustRefuse(t, "lib/sample.dart", body, "// @dart=2.12\n"+body, want)
	mustRefuse(t, "lib/sample.dart", "// @dart=2.12\n"+body, body, want)
	mustRefuse(t, "lib/sample.dart", "// @dart=2.12\n"+body, "// @dart = 2.19\n"+body, want)
	mustRefuse(t, "lib/sample.dart", body, "int add(int a, int b) {\n  return a + b; // coverage:ignore-line\n}\n", want)
	mustRefuse(t, "lib/sample.dart", "// coverage:ignore-file\n"+body, "// plain\n"+body, want)
	// Unchanged markers and ordinary comment edits still pass.
	mustGuard(t, "// @dart=2.12\n// note\n"+body, "// @dart=2.12\n// other note\n"+body)
	mustGuard(t, "// @dart=2.12\n"+body, "//   @dart=2.12\n"+body)
}
