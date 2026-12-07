package pathx

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Windows runners' TEMP is spelled with 8.3 short names (C:\Users\RUNNER~1) while git reports the long form.
func TestRealExpandsShortNames(t *testing.T) {
	long, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(long, "a-long-directory-name")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, 1024)
	n, err := syscall.GetShortPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		t.Skipf("GetShortPathName: %v", err)
	}
	short := syscall.UTF16ToString(buf[:n])
	if short == dir {
		t.Skip("8.3 short names are disabled on this volume")
	}
	if got := Real(filepath.Join(short, "missing", "x.dll")); got != filepath.Join(dir, "missing", "x.dll") {
		t.Errorf("Real(%q) = %q, want under %q", short, got, dir)
	}
}
