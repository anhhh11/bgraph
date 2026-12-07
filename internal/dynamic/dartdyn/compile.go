package dartdyn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/qxbao/bgraph/internal/eco/dart"
	"github.com/qxbao/bgraph/internal/tree"
)

// CompileCheck validates that every changed Dart file judged at function/method-body granularity (`KindLines`) compiles
// cleanly at the head using `dart analyze --format=machine` (docs/dynamic-layer.md §13.2).
//
// Dart compiles and type-checks an entire library before executing any test that imports it, so a syntax or type error inside
// an unexecuted function body breaks every importing test at load time. Refusing on any compiler error (or when disk contents
// do not match headTree, or when dart analyze cannot run) keeps narrowing fail-closed.
//
// A file of a Flutter package (its pubspec.yaml depends on the Flutter SDK) is analyzed with the Dart SDK bundled with
// Flutter (flutterExe is called only then): that is the SDK its tests run on, and only it knows dart:ui.
func CompileCheck(ctx context.Context, dartExe string, flutterExe func() (string, error), repoRoot string, head tree.Tree,
	changed []Changed) string {
	var files []string
	for _, c := range changed {
		if c.Kind == KindLines {
			files = append(files, c.Path)
		}
	}
	if len(files) == 0 {
		return ""
	}
	if head == nil {
		return "no head tree for compile check"
	}
	// Verify every file on disk matches headTree byte-for-byte so dart analyze never checks stale working-tree contents.
	var dartFiles, flutterFiles []string
	for _, rel := range files {
		hb, err := head.Read(rel)
		if err != nil {
			return rel + ": cannot read head version for compile check"
		}
		disk, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			return rel + ": cannot read file on disk for compile check"
		}
		if !bytes.Equal(hb, disk) {
			return rel + ": file on disk differs from head tree (cannot run Dart compile check)"
		}
		_, flutter, ok := dart.PackageOf(head, rel)
		switch {
		case !ok:
			return rel + ": no readable enclosing pubspec.yaml (cannot pick the Dart SDK for the compile check)"
		case flutter:
			flutterFiles = append(flutterFiles, rel)
		default:
			dartFiles = append(dartFiles, rel)
		}
	}
	if len(dartFiles) > 0 {
		if dartExe == "" {
			return "dart executable not available for compile check"
		}
		if why := analyze(ctx, dartExe, repoRoot, dartFiles); why != "" {
			return why
		}
	}
	if len(flutterFiles) > 0 {
		var fexe string
		var err error
		if flutterExe == nil {
			err = errors.New("not configured")
		} else {
			fexe, err = flutterExe()
		}
		if err != nil {
			return flutterFiles[0] + ": Flutter package, but flutter is not available for the compile check: " + err.Error()
		}
		fdart, err := FlutterDart(fexe)
		if err != nil {
			return flutterFiles[0] + ": Flutter package: " + err.Error()
		}
		if why := analyze(ctx, fdart, repoRoot, flutterFiles); why != "" {
			return why
		}
	}
	return ""
}

// FlutterDart returns the dart executable bundled with the Flutter SDK of flutterExe (<flutter root>/bin/flutter):
// bin/cache/dart-sdk/bin/dart, else the bin/dart wrapper.
func FlutterDart(flutterExe string) (string, error) {
	exe := flutterExe
	if ev, err := filepath.EvalSymlinks(exe); err == nil {
		exe = ev
	}
	bin := filepath.Dir(exe)
	var cands []string
	if runtime.GOOS == "windows" {
		cands = []string{filepath.Join(bin, "cache", "dart-sdk", "bin", "dart.exe"), filepath.Join(bin, "dart.bat")}
	} else {
		cands = []string{filepath.Join(bin, "cache", "dart-sdk", "bin", "dart"), filepath.Join(bin, "dart")}
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() {
			return c, nil
		}
	}
	return "", fmt.Errorf("no Dart SDK bundled with %s (looked for %s)", flutterExe, strings.Join(cands, ", "))
}

// analyze runs `dart analyze --format=machine` on files and returns the refusal reason, or "".
func analyze(ctx context.Context, dartExe, repoRoot string, files []string) string {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := make([]string, 0, len(files)+3)
	args = append(args, "analyze", "--format=machine", "--no-fatal-warnings")
	for _, rel := range files {
		args = append(args, filepath.FromSlash(rel))
	}
	cmd := exec.CommandContext(cctx, dartExe, args...)
	cmd.Dir = repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	if diag := firstAnalyzeError(stdout.String(), stderr.String(), repoRoot); diag != "" {
		return diag
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Sprintf("dart analyze failed (%v): %s", err, msg)
	}
	return ""
}

// firstAnalyzeError inspects `dart analyze --format=machine` output (`SEVERITY|TYPE|CODE|FILE|LINE|COL|LEN|MESSAGE`)
// and returns a human-readable refusal message for the first ERROR diagnostic, or "" when there are none.
func firstAnalyzeError(stdout, stderr, repoRoot string) string {
	for _, stream := range []string{stdout, stderr} {
		for _, line := range strings.Split(strings.ReplaceAll(stream, "\r\n", "\n"), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "ERROR|") {
				continue
			}
			parts := strings.SplitN(line, "|", 8)
			if len(parts) < 8 {
				return "does not compile at the head: " + line
			}
			file := RepoRel(repoRoot, parts[3])
			if file == "" {
				file = filepath.ToSlash(parts[3])
			}
			return fmt.Sprintf("%s:%s: does not compile at the head (%s: %s)", file, parts[4], parts[2], parts[7])
		}
	}
	return ""
}
