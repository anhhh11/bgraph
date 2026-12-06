package rustdyn

import (
	"strings"
	"testing"
)

func TestBodyGuardSafeEdits(t *testing.T) {
	base := `//! Crate docs stay in skeleton.

/// Adds two numbers.
#[inline]
#[allow(dead_code)]
pub fn add(a: i32, b: i32) -> i32 {
    a + b
}

pub fn borrow<'a>(s: &'a str) -> &'a str {
    s.trim()
}

pub struct Cart {
    pub items: Vec<i32>,
}

impl Cart {
    pub fn total(&self) -> i32 {
        self.items.iter().sum()
    }
}

pub mod math {
    pub async fn double(x: i32) -> i32 {
        x * 2
    }
}
`
	// 1. Concrete free fn body edit (same line count -> no shift).
	head1 := strings.Replace(base, "a + b", "a + b + 1", 1)
	spans, shift, first, why := BodyGuard("src/lib.rs", []byte(base), []byte(head1))
	if why != "" {
		t.Fatalf("free fn body edit refused: %s", why)
	}
	if shift || first != 0 || len(spans) != 1 || spans[0].What != "add" || spans[0].From != 6 || spans[0].To != 8 {
		t.Fatalf("free fn: spans=%+v shift=%v first=%d", spans, shift, first)
	}

	// 2. Lifetime-only fn body edit.
	head2 := strings.Replace(base, "s.trim()", "s.trim_start()", 1)
	spans, shift, _, why = BodyGuard("src/lib.rs", []byte(base), []byte(head2))
	if why != "" || shift || len(spans) != 1 || spans[0].What != "borrow" {
		t.Fatalf("lifetime fn: spans=%+v shift=%v why=%q", spans, shift, why)
	}

	// 3. Concrete impl method + nested mod async fn edit with a line shift.
	head3 := strings.Replace(base, "self.items.iter().sum()", "let mut s = 0;\n        for x in &self.items { s += *x; }\n        s", 1)
	head3 = strings.Replace(head3, "x * 2", "x * 3", 1)
	spans, shift, first, why = BodyGuard("src/lib.rs", []byte(base), []byte(head3))
	if why != "" {
		t.Fatalf("impl + mod edit refused: %s", why)
	}
	if !shift || first != 20 || len(spans) != 2 || spans[0].What != "Cart::total" || spans[1].What != "math::double" {
		t.Fatalf("impl + mod: spans=%+v shift=%v first=%d", spans, shift, first)
	}

	// 4. Plain comment edit (same line count -> no spans, no shift; extra line -> shift only).
	head4 := strings.Replace(base, "a + b", "a + b /* nested /* comment */ */", 1)
	spans, shift, _, why = BodyGuard("src/lib.rs", []byte(base), []byte(head4))
	if why != "" || shift || len(spans) != 0 {
		t.Fatalf("plain comment: spans=%+v shift=%v why=%q", spans, shift, why)
	}
	head5 := "// header comment\n" + base
	spans, shift, first, why = BodyGuard("src/lib.rs", []byte(base), []byte(head5))
	if why != "" || !shift || first != 1 || len(spans) != 0 {
		t.Fatalf("header plain comment shift: spans=%+v shift=%v first=%d why=%q", spans, shift, first, why)
	}

	// 5. Braced const generic in return type + const item with braces: body edit accepted while signature stays in skeleton.
	constBase := "pub const X: Buf<{ 4 }> = Buf { n: 4 };\npub fn make_buf() -> Buf<{ 4 }> {\n    Buf::new()\n}\n"
	constHead := strings.Replace(constBase, "Buf::new()", "Buf::default()", 1)
	spans, shift, _, why = BodyGuard("src/lib.rs", []byte(constBase), []byte(constHead))
	if why != "" || shift || len(spans) != 1 || spans[0].What != "make_buf" || spans[0].From != 2 || spans[0].To != 4 {
		t.Fatalf("const generic return type body edit: spans=%+v shift=%v why=%q", spans, shift, why)
	}
}

func TestBodyGuardLexerEdgeCases(t *testing.T) {
	base := "pub fn tricky(s: &str) -> bool {\n    let a = r#\"foo \"bar\" /* not a comment */\"#;\n    let b = b'\\x41';\n    let c = '\\u{1F600}';\n    let r#type = br##\"raw\"#end\"##;\n    let _ = (a, b, c, r#type);\n    s.is_empty()\n}\n"
	head := strings.Replace(base, "s.is_empty()", "!s.is_empty()", 1)
	spans, shift, _, why := BodyGuard("src/lib.rs", []byte(base), []byte(head))
	if why != "" || shift || len(spans) != 1 || spans[0].What != "tricky" {
		t.Fatalf("tricky literals: spans=%+v shift=%v why=%q", spans, shift, why)
	}

	// UTF-8 BOM and shebang are accepted.
	bomBase := "\xef\xbb\xbf#!/usr/bin/env -S cargo +nightly -Zscript\npub fn f() -> i32 { 1 }\n"
	bomHead := strings.Replace(bomBase, "{ 1 }", "{ 2 }", 1)
	if spans, _, _, why := BodyGuard("src/lib.rs", []byte(bomBase), []byte(bomHead)); why != "" || len(spans) != 1 {
		t.Fatalf("bom/shebang: spans=%+v why=%q", spans, why)
	}
}

func TestBodyGuardRefusals(t *testing.T) {
	cases := []struct {
		name, base, head string
	}{
		{"lex error base", "pub fn f() { \"unclosed }", "pub fn f() { 1 }"},
		{"lex error head", "pub fn f() { 1 }", "pub fn f() { /* unclosed }"},
		{"unbalanced brace", "pub fn f() { 1 }", "pub fn f() { 1 }}"},
		{"feature attr", "#![feature(never_type)]\npub fn f() { 1 }", "#![feature(never_type)]\npub fn f() { 2 }"},
		{"proc_macro", "#[proc_macro]\npub fn m(t: T) -> T { t }", "#[proc_macro]\npub fn m(t: T) -> T { t }"},
		{"proc_macro_derive", "#[proc_macro_derive(Foo)]\npub fn d(t: T) -> T { t }", "#[proc_macro_derive(Foo)]\npub fn d(t: T) -> T { t }"},
		{"const fn", "pub const fn c() -> i32 { 1 }", "pub const fn c() -> i32 { 2 }"},
		{"extern fn", "pub extern \"C\" fn f() -> i32 { 1 }", "pub extern \"C\" fn f() -> i32 { 2 }"},
		{"generic fn", "pub fn g<T>(x: T) -> T { x }", "pub fn g<T>(x: T) -> T { let y = x; y }"},
		{"impl trait param", "pub fn g(x: impl Copy) -> i32 { let _ = x; 1 }", "pub fn g(x: impl Copy) -> i32 { let _ = x; 2 }"},
		{"impl trait return", "pub fn g() -> impl Iterator<Item = i32> { vec![1].into_iter() }", "pub fn g() -> impl Iterator<Item = i32> { vec![2].into_iter() }"},
		{"where clause", "pub fn g<'a>(x: &'a str) -> &'a str where 'a: 'static { x }", "pub fn g<'a>(x: &'a str) -> &'a str where 'a: 'static { x.trim() }"},
		{"generic impl", "struct S<T>(T);\nimpl<T> S<T> { pub fn f(&self) -> i32 { 1 } }", "struct S<T>(T);\nimpl<T> S<T> { pub fn f(&self) -> i32 { 2 } }"},
		{"trait default method", "pub trait Tr { fn f(&self) -> i32 { 1 } }", "pub trait Tr { fn f(&self) -> i32 { 2 } }"},
		{"cfg(test) inline module", "pub fn a() -> i32 { 1 }\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn t() { assert_eq!(super::a(), 1); }\n}\n",
			"pub fn a() -> i32 { 1 }\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn t() { assert_eq!(super::a(), 2); }\n}\n"},
		{"cfg attr on fn", "#[cfg(unix)]\npub fn f() -> i32 { 1 }", "#[cfg(unix)]\npub fn f() -> i32 { 2 }"},
		{"track_caller on fn", "#[track_caller]\npub fn f() -> i32 { 1 }", "#[track_caller]\npub fn f() -> i32 { 2 }"},
		{"no_mangle on fn", "#[no_mangle]\npub fn f() -> i32 { 1 }", "#[no_mangle]\npub fn f() -> i32 { 2 }"},
		{"scoped proc attr", "#[tracing::instrument]\npub fn f() -> i32 { 1 }", "#[tracing::instrument]\npub fn f() -> i32 { 2 }"},
		{"doc comment edit", "/// old doc\npub fn f() -> i32 { 1 }", "/// new doc\npub fn f() -> i32 { 1 }"},
		{"inner doc comment edit", "//! old\npub fn f() -> i32 { 1 }", "//! new\npub fn f() -> i32 { 1 }"},
		{"block doc comment edit", "/** old */\npub fn f() -> i32 { 1 }", "/** new */\npub fn f() -> i32 { 1 }"},
		{"signature edit", "pub fn f(a: i32) -> i32 { a }", "pub fn f(a: i64) -> i64 { a }"},
		{"const item edit", "pub const N: i32 = 1;\npub fn f() -> i32 { N }", "pub const N: i32 = 2;\npub fn f() -> i32 { N }"},
		{"static item edit", "static X: i32 = 1;", "static X: i32 = 2;"},
		{"struct edit", "pub struct S { pub a: i32 }", "pub struct S { pub a: i64 }"},
		{"use edit", "use std::fmt;\npub fn f() {}", "use std::io;\npub fn f() {}"},
		{"macro_rules edit", "macro_rules! m { () => { 1 }; }", "macro_rules! m { () => { 2 }; }"},
		{"nested const in body", "pub fn f() -> i32 { const K: i32 = 1; K }", "pub fn f() -> i32 { const K: i32 = 2; K }"},
		{"nested impl in body", "pub fn f() { struct A; impl A { fn x() {} } }", "pub fn f() { struct A; impl A { fn x() { let _ = 1; } } }"},
		{"nested cfg in body", "pub fn f() -> i32 { #[cfg(unix)] { 1 } }", "pub fn f() -> i32 { #[cfg(unix)] { 2 } }"},
		{"nested include_str in body", "pub fn f() -> &'static str { include_str!(\"a.txt\") }", "pub fn f() -> &'static str { include_str!(\"b.txt\") }"},
		{"nested macro_rules in body", "pub fn f() -> i32 { macro_rules! k { () => { 1 }; } k!() }", "pub fn f() -> i32 { macro_rules! k { () => { 2 }; } k!() }"},
		{"nested global_asm in body", "pub fn f() { core::arch::global_asm!(\"nop\"); }", "pub fn f() { core::arch::global_asm!(\"ret\"); }"},
		{"nested naked_asm in body", "pub fn f() { core::arch::naked_asm!(\"ret\"); }", "pub fn f() { core::arch::naked_asm!(\"nop\"); }"},
		{"braced const generic return type edit", "pub fn make_buf() -> Buf<{ 4 }> {\n    Buf::new()\n}", "pub fn make_buf() -> Buf<{ 8 }> {\n    Buf::new()\n}"},
		{"const generic expr with lt in return type", "pub fn make_buf() -> Buf<{ 1 < 2 }> {\n    Buf::new()\n}", "pub fn make_buf() -> Buf<{ 2 < 1 }> {\n    Buf::new()\n}"},
		{"fn pointer arrow inside generics", "pub fn call<F: Fn() -> i32>(f: F) -> i32 {\n    f()\n}", "pub fn call<F: Fn() -> i32>(f: F) -> i32 {\n    f() + 1\n}"},
		{"nested impl trait return type", "pub fn make() -> Result<impl Copy, ()> {\n    Ok(1)\n}", "pub fn make() -> Result<impl Copy, ()> {\n    Ok(2)\n}"},
		{"const item with struct brace edit", "pub const X: Buf<{ 4 }> = Buf { a: 1 };\npub fn f() -> i32 { 1 }", "pub const X: Buf<{ 4 }> = Buf { a: 2 };\npub fn f() -> i32 { 1 }"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, why := BodyGuard("src/lib.rs", []byte(tc.base), []byte(tc.head)); why == "" {
				t.Fatalf("expected BodyGuard refusal for %s", tc.name)
			}
		})
	}
}

func TestSpawnCalls(t *testing.T) {
	src := `use std::process::Command;
use std::process::Command as Cmd;
// Command::new("ignored in comment")
pub fn safe() -> i32 { 1 }
pub fn run_git() {
    let _ = Command::new("git").status();
}
pub fn run_alias() {
    let _ = Cmd::new("sh").status();
}
pub fn run_bin() {
    let p = env!("CARGO_BIN_EXE_mycli");
    let _ = p;
}
pub fn run_assert_cmd() {
    let _ = cargo_bin!("mycli");
    let _ = assert_cmd::cargo::cargo_bin("mycli");
}
pub fn run_libc() {
    unsafe { libc::execvp(std::ptr::null(), std::ptr::null()); }
}
`
	got, ok := SpawnCalls([]byte(src))
	if !ok {
		t.Fatal("SpawnCalls failed to lex")
	}
	if got[3] != "" {
		t.Errorf("comment falsely flagged: %v", got)
	}
	if got[6] != "Command::new" {
		t.Errorf("line 6: got %q, want Command::new", got[6])
	}
	if got[9] != "Cmd::new" {
		t.Errorf("line 9: got %q, want Cmd::new", got[9])
	}
	if got[12] != "CARGO_BIN_EXE_" {
		t.Errorf("line 12: got %q, want CARGO_BIN_EXE_", got[12])
	}
	if got[16] != "cargo_bin!" {
		t.Errorf("line 16: got %q, want cargo_bin!", got[16])
	}
	if got[17] != "::cargo_bin" {
		t.Errorf("line 17: got %q, want ::cargo_bin", got[17])
	}
	if got[20] != "libc::execvp" {
		t.Errorf("line 20: got %q, want libc::execvp", got[20])
	}
	if _, ok := SpawnCalls([]byte("pub fn bad() { \"unclosed }")); ok {
		t.Error("unlexable source must return ok=false")
	}
}
