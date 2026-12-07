package dartdyn

import (
	"strings"
	"testing"
)

// The Flutter toolchain description must not change as days pass: --machine fields only, or the human output without the
// relative age of the revisions.
func TestFlutterVersionStableOverTime(t *testing.T) {
	machine := func(date string) string {
		return `Flutter is already up to date
{
  "frameworkVersion": "3.24.0",
  "channel": "stable",
  "repositoryUrl": "https://github.com/flutter/flutter.git",
  "frameworkRevision": "80c2e84975",
  "frameworkCommitDate": "` + date + `",
  "engineRevision": "b8800d88be",
  "dartSdkVersion": "3.5.0",
  "devToolsVersion": "2.37.2",
  "flutterVersion": "3.24.0",
  "flutterRoot": "/opt/flutter"
}`
	}
	a, b := parseFlutterMachine(machine("2024-07-30 19:41:09 +0700")), parseFlutterMachine(machine("2024-07-30 19:41:09 +0700"))
	if a == "" || a != b {
		t.Fatalf("machine output: %q vs %q", a, b)
	}
	for _, want := range []string{"3.24.0", "stable", "80c2e84975", "b8800d88be", "dart 3.5.0"} {
		if !strings.Contains(a, want) {
			t.Errorf("machine description %q lacks %q", a, want)
		}
	}
	if parseFlutterMachine("Flutter 3.24.0 • channel stable") != "" {
		t.Error("non-JSON output must fall back")
	}

	human := func(age string) string {
		return "Flutter 3.24.0 • channel stable • https://github.com/flutter/flutter.git\n" +
			"Framework • revision 80c2e84975 (" + age + ") • 2024-07-30 11:51:12 -0700\n" +
			"Engine • revision b8800d88be (" + age + ") • 2024-07-30 06:36:53 +0000\n" +
			"Tools • Dart 3.5.0 • DevTools 2.37.2\n"
	}
	h1, h2 := parseVersionOutput(human("3 weeks ago"), true), parseVersionOutput(human("4 weeks ago"), true)
	if h1 != h2 {
		t.Fatalf("human output changes with the age:\n%q\n%q", h1, h2)
	}
	if !strings.Contains(h1, "80c2e84975") || strings.Contains(h1, "ago") {
		t.Errorf("human description = %q", h1)
	}
}
