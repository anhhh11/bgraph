package rustdyn

import (
	"os"
	"path/filepath"
	"testing"
)

// A system llvm-profdata on PATH (GitHub's Windows runners ship LLVM) is used only when its LLVM major matches rustc's.
func TestFindLLVMToolPathNeedsMatchingMajor(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "llvm-profdata"+exeSuffix())
	if err := os.WriteFile(tool, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	version := func(out string) func(string) string { return func(string) string { return out } }

	if got := findLLVMTool("llvm-profdata", "", "", "", "19.1.7", version("LLVM (http://llvm.org/):\n  LLVM version 18.1.8\n")); got != "" {
		t.Errorf("LLVM 18 tool for rustc LLVM 19: got %q, want none", got)
	}
	if got := findLLVMTool("llvm-profdata", "", "", "", "", version("LLVM version 19.1.7")); got != "" {
		t.Errorf("unknown rustc LLVM version: got %q, want none", got)
	}
	if got := findLLVMTool("llvm-profdata", "", "", "", "19.1.7", version("Ubuntu LLVM version 19.1.1\n")); got == "" {
		t.Error("matching LLVM 19 tool on PATH was not used")
	}
}

func TestLLVMVersionParsing(t *testing.T) {
	for in, want := range map[string]string{"LLVM version 19.1.7": "19", "  LLVM version 20.0.0git\n": "20", "Homebrew LLVM version 18.1.8": "18", "nothing": ""} {
		if got := llvmMajor(llvmToolVersion(in)); got != want {
			t.Errorf("major(%q) = %q, want %q", in, got, want)
		}
	}
}
