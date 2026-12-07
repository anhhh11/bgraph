package dartdyn

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeRunnerSrc is a dart/flutter stand-in: `run test --version` logs "prepare <package dir>" (and fails when
// FAKE_PREP_FAIL=1); `test ... <file>` logs "start" and "end" around a short sleep, so the test can see overlaps.
const fakeRunnerSrc = `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func log(s string) {
	f, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(9)
	}
	defer f.Close()
	fmt.Fprintln(f, s)
}

func main() {
	wd, _ := os.Getwd()
	pkg := filepath.Base(wd)
	a := os.Args[1:]
	if len(a) == 3 && a[0] == "run" && a[1] == "test" && a[2] == "--version" {
		log("prepare " + pkg)
		if os.Getenv("FAKE_PREP_FAIL") == "1" {
			fmt.Println("Resolving dependencies... failed")
			os.Exit(1)
		}
		return
	}
	if len(a) > 0 && a[0] == "test" {
		file := a[len(a)-1]
		log("start " + pkg + " " + file)
		time.Sleep(150 * time.Millisecond)
		log("end " + pkg + " " + file)
		fmt.Println("{\"type\":\"done\",\"success\":true}")
		return
	}
	os.Exit(2)
}
`

func buildFakeRunner(t *testing.T) string {
	t.Helper()
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeRunnerSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command(goExe, "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fake runner: %v\n%s", err, out)
	}
	return bin
}

func readLog(t *testing.T, p string) []string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(b)), " ", "_"))
}

// Dart packages are prepared once before the parallel phase; Flutter runs of one package never overlap.
func TestCollectPreparesDartAndSerializesFlutterPackages(t *testing.T) {
	fake := buildFakeRunner(t)
	root := t.TempDir()
	for _, d := range []string{"dpkg/test", "fpkg/test", "gpkg/test"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var units []Unit
	for _, n := range []string{"a", "b", "c", "d"} {
		units = append(units,
			Unit{ID: "dpkg/test/" + n + "_test.dart", Project: "dpkg", Runner: RunnerDart},
			Unit{ID: "fpkg/test/" + n + "_test.dart", Project: "fpkg", Runner: RunnerFlutter},
			Unit{ID: "gpkg/test/" + n + "_test.dart", Project: "gpkg", Runner: RunnerFlutter})
	}
	logFile := filepath.Join(t.TempDir(), "calls.log")
	opt := RunOptions{Dart: fake, Flutter: fake, Root: root, TmpDir: t.TempDir(), Timeout: time.Minute, Jobs: 6,
		Env: []string{"FAKE_LOG=" + logFile}}
	outs, err := Collect(context.Background(), opt, units)
	if err != nil {
		t.Fatal(err)
	}
	if len(outs) != len(units) {
		t.Fatalf("%d outcomes for %d units", len(outs), len(units))
	}
	lines := readLog(t, logFile)
	prepared, started := 0, false
	running := map[string]int{}
	parallelDart := 0
	for _, l := range lines {
		f := strings.Split(l, "_")
		switch f[0] {
		case "prepare":
			if f[1] != "dpkg" {
				t.Errorf("prepared Flutter package %s", f[1])
			}
			if started {
				t.Error("prepare ran after a test started")
			}
			prepared++
		case "start":
			started = true
			running[f[1]]++
			if f[1] != "dpkg" && running[f[1]] > 1 {
				t.Errorf("two Flutter runs of %s overlap: %v", f[1], lines)
			}
			if f[1] == "dpkg" {
				parallelDart = max(parallelDart, running[f[1]])
			}
		case "end":
			running[f[1]]--
		}
	}
	if prepared != 1 {
		t.Errorf("Dart package prepared %d times, want once: %v", prepared, lines)
	}
	if parallelDart < 2 {
		t.Logf("Dart runs did not overlap (max %d): scheduling, not an error", parallelDart)
	}

	// A failed prepare is the error of every unit of that package, which then does not run.
	logFile2 := filepath.Join(t.TempDir(), "calls.log")
	opt.Env = []string{"FAKE_LOG=" + logFile2, "FAKE_PREP_FAIL=1"}
	outs, err = Collect(context.Background(), opt, units[:3])
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outs {
		isDart := strings.HasPrefix(o.Unit, "dpkg/")
		if hasErr := strings.Contains(o.Err, "prepare package dpkg (dart run test --version)"); hasErr != isDart {
			t.Errorf("%s: Err = %q", o.Unit, o.Err)
		}
	}
	for _, l := range readLog(t, logFile2) {
		if strings.HasPrefix(l, "start_dpkg") {
			t.Errorf("unit of a package that failed to prepare ran: %s", l)
		}
	}
}
