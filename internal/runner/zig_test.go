package runner

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/eco/zig"
	"github.com/qxbao/bgraph/internal/model"
)

func TestZigCommands(t *testing.T) {
	sel := model.Selection{
		Scope: model.TierGraph,
		Tests: []model.SelectedTest{
			{Unit: zig.UnitID(".", "src/math_test.zig"), Project: ".", Package: "src/math_test.zig", Runner: zig.RunnerZigTest},
			{Unit: zig.UnitID(".", "src/core_test.zig"), Project: ".", Package: "test-core", Runner: zig.RunnerZigBuild},
			{Unit: zig.UnitID("packages/app", "src/a.zig"), Project: "packages/app", Package: "test", Runner: zig.RunnerZigBuild},
			{Unit: zig.UnitID("packages/app", "src/b.zig"), Project: "packages/app", Package: "test", Runner: zig.RunnerZigBuild},
			{Unit: zig.UnitID("packages/opaque", ""), Project: "packages/opaque", Runner: zig.RunnerZigBuild},
		},
	}
	plan, err := Commands(sel, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Scope != model.TierGraph {
		t.Fatalf("scope = %s, want graph", plan.Scope)
	}
	want := []Command{
		{Runner: zig.RunnerZigBuild, Project: ".", Argv: []string{"zig", "build", "test-core"}},
		{Runner: zig.RunnerZigTest, Project: ".", Argv: []string{"zig", "test", "src/math_test.zig"}},
		{Runner: zig.RunnerZigBuild, Project: "packages/app", Argv: []string{"zig", "build", "test"}},
		{Runner: zig.RunnerZigBuild, Project: "packages/opaque", Argv: []string{"zig", "build", "test"},
			Note: "build.zig test targets could not be determined statically: running the whole project test step"},
	}
	if !reflect.DeepEqual(plan.Commands, want) {
		t.Fatalf("commands mismatch:\n got: %+v\nwant: %+v", plan.Commands, want)
	}
}
