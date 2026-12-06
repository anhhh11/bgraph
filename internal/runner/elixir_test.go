package runner

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/eco/elixir"
	"github.com/qxbao/bgraph/internal/model"
)

func TestElixirCommandsSelectiveAndUmbrella(t *testing.T) {
	sel := model.Selection{
		Scope: model.TierGraph,
		Tests: []model.SelectedTest{
			{Unit: "apps/web/test/page_test.exs", Project: "apps/web", Runner: elixir.RunnerMix, Files: []string{"apps/web/test/page_test.exs"}},
			{Unit: "apps/core/test/math_test.exs", Project: "apps/core", Runner: elixir.RunnerMix, Files: []string{"apps/core/test/math_test.exs"}},
			{Unit: "apps/core/test/alpha_test.exs", Project: "apps/core", Runner: elixir.RunnerMix, Files: []string{"apps/core/test/alpha_test.exs"}},
		},
	}
	plan, err := Commands(sel, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Commands) != 2 {
		t.Fatalf("Commands = %+v, want 2", plan.Commands)
	}
	if plan.Commands[0].Project != "apps/core" || !reflect.DeepEqual(plan.Commands[0].Argv, []string{"mix", "test", "test/alpha_test.exs", "test/math_test.exs"}) {
		t.Fatalf("cmd[0] = %+v", plan.Commands[0])
	}
	if plan.Commands[1].Project != "apps/web" || !reflect.DeepEqual(plan.Commands[1].Argv, []string{"mix", "test", "test/page_test.exs"}) {
		t.Fatalf("cmd[1] = %+v", plan.Commands[1])
	}
}

func TestElixirCommandsWholeAndBatching(t *testing.T) {
	// Whole-project unit
	selWhole := model.Selection{
		Scope: model.TierModule,
		Tests: []model.SelectedTest{
			{Unit: elixir.WholeUnitID("."), Project: ".", Runner: elixir.RunnerMix, Whole: true},
		},
	}
	plan, err := Commands(selWhole, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Commands) != 1 || plan.Commands[0].Project != "." || !reflect.DeepEqual(plan.Commands[0].Argv, []string{"mix", "test"}) {
		t.Fatalf("whole plan = %+v", plan)
	}

	// Long file list splits into batches under MaxArgChars
	selBatch := model.Selection{
		Scope: model.TierGraph,
		Tests: []model.SelectedTest{
			{Unit: "test/aaa_long_module_name_test.exs", Project: ".", Runner: elixir.RunnerMix, Files: []string{"test/aaa_long_module_name_test.exs"}},
			{Unit: "test/bbb_long_module_name_test.exs", Project: ".", Runner: elixir.RunnerMix, Files: []string{"test/bbb_long_module_name_test.exs"}},
			{Unit: "test/ccc_long_module_name_test.exs", Project: ".", Runner: elixir.RunnerMix, Files: []string{"test/ccc_long_module_name_test.exs"}},
		},
	}
	plan, err = Commands(selBatch, Options{MaxArgChars: 55})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Commands) != 3 {
		t.Fatalf("expected 3 batched commands, got %+v", plan.Commands)
	}
	for i, c := range plan.Commands {
		if c.Batch != i+1 || c.Batches != 3 {
			t.Errorf("cmd[%d] batch = %d/%d, want %d/3", i, c.Batch, c.Batches, i+1)
		}
	}
}
