// Package zig models Zig projects (build.zig / build.zig.zon) and test targets
// without executing Zig build scripts. Unit IDs are:
//   - zig:<project-dir>::test:<rel-root> for a statically resolved test target or test file
//   - zig:<project-dir>::all for an opaque Zig project
package zig

import "strings"

const (
	Name            = "zig"
	RunnerZigBuild  = "zig-build"
	RunnerZigTest   = "zig-test"
	AnalyzerVersion = "zig-1"
)

var encodeID = strings.NewReplacer("%", "%25", ":", "%3A")
var decodeID = strings.NewReplacer("%25", "%", "%3A", ":")

func encodeIDPart(s string) string { return encodeID.Replace(s) }
func decodeIDPart(s string) string { return decodeID.Replace(s) }

// UnitID formats a stable Zig test unit ID. Empty dir becomes "."; empty target yields the "::all" project unit.
func UnitID(dir, target string) string {
	if dir == "" {
		dir = "."
	}
	if target == "" {
		return "zig:" + encodeIDPart(dir) + "::all"
	}
	return "zig:" + encodeIDPart(dir) + "::test:" + encodeIDPart(target)
}

// ParseUnitID parses a Zig unit ID created by UnitID. For "::all" units, target is empty and ok is true.
func ParseUnitID(id string) (dir, target string, ok bool) {
	body, valid := strings.CutPrefix(id, "zig:")
	if !valid {
		return "", "", false
	}
	if d, found := strings.CutSuffix(body, "::all"); found {
		return decodeIDPart(d), "", d != ""
	}
	i := strings.LastIndex(body, "::test:")
	if i <= 0 || i+len("::test:") == len(body) {
		return "", "", false
	}
	return decodeIDPart(body[:i]), decodeIDPart(body[i+len("::test:"):]), true
}

// UnitNode returns the virtual graph node name for a Zig test unit.
func UnitNode(dir, target string) string { return "<" + UnitID(dir, target) + ">" }

func sharedNode(dir string) string {
	if dir == "" {
		dir = "."
	}
	return "<zig:" + encodeIDPart(dir) + "::shared>"
}

func libNode(dir string) string {
	if dir == "" {
		dir = "."
	}
	return "<zig:" + encodeIDPart(dir) + "::library>"
}
