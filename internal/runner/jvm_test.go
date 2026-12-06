package runner

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/eco/jvm"
	"github.com/qxbao/bgraph/internal/model"
)

func sbtTest(buildDir, projectPath, dir, config string, whole bool) model.SelectedTest {
	id := jvm.UnitID(jvm.RunnerSbt, buildDir, projectPath)
	return model.SelectedTest{
		Unit:    id,
		Project: dir,
		Runner:  jvm.RunnerSbt,
		Config:  config,
		Package: projectPath,
		Whole:   whole,
		Files:   []string{jvm.Node(id)},
	}
}

func millTest(buildDir, projectPath, dir, config string, whole bool) model.SelectedTest {
	id := jvm.UnitID(jvm.RunnerMill, buildDir, projectPath)
	return model.SelectedTest{
		Unit:    id,
		Project: dir,
		Runner:  jvm.RunnerMill,
		Config:  config,
		Package: projectPath,
		Whole:   whole,
		Files:   []string{jvm.Node(id)},
	}
}

func TestSbtCommands(t *testing.T) {
	withGOOS(t, "linux")
	cfg := jvm.LaunchConfig("build.sbt", "")

	// Multi-module selection
	p := plan(t,
		sbtTest(".", ":api", "modules/api", cfg, false),
		sbtTest(".", ":core", "modules/core", cfg, false),
		sbtTest(".", ":api", "modules/api", cfg, false),
	)
	if len(p.Commands) != 1 {
		t.Fatalf("commands = %+v", p.Commands)
	}
	want := []string{"sbt", "api/test", "core/test"}
	if !reflect.DeepEqual(p.Commands[0].Argv, want) || p.Commands[0].Project != "." || p.Commands[0].Runner != jvm.RunnerSbt {
		t.Fatalf("got %+v, want argv=%v", p.Commands[0], want)
	}

	// Single-project root build
	single := plan(t, sbtTest(".", ":", ".", cfg, false))
	if len(single.Commands) != 1 || !reflect.DeepEqual(single.Commands[0].Argv, []string{"sbt", "test"}) {
		t.Fatalf("single sbt = %+v", single.Commands)
	}

	// Nested sbt build in backend/ + whole fallback
	subCfg := jvm.LaunchConfig("backend/build.sbt", "")
	wholePlan := plan(t, sbtTest("backend", ":", "backend", subCfg, true))
	if len(wholePlan.Commands) != 1 || wholePlan.Commands[0].Project != "backend" ||
		!reflect.DeepEqual(wholePlan.Commands[0].Argv, []string{"sbt", "test"}) {
		t.Fatalf("whole nested sbt = %+v", wholePlan.Commands)
	}

	// Long subproject list batches cleanly
	var many []model.SelectedTest
	for i := 0; i < 400; i++ {
		many = append(many, sbtTest(".", ":subproject_"+itoaT(i), "sub_"+itoaT(i), cfg, false))
	}
	batched, err := Commands(model.Selection{Scope: model.TierGraph, Tests: many}, Options{MaxArgChars: 1200})
	if err != nil {
		t.Fatal(err)
	}
	if len(batched.Commands) < 2 || batched.Commands[0].Batches != len(batched.Commands) {
		t.Fatalf("expected batched sbt commands, got %d", len(batched.Commands))
	}
}

func TestMillCommands(t *testing.T) {
	withGOOS(t, "linux")
	cfg := jvm.LaunchConfig("build.mill", "millw")
	p := plan(t,
		millTest(".", ":core", "core", cfg, false),
		millTest(".", ":service:api", "service/api", cfg, false),
	)
	if len(p.Commands) != 1 {
		t.Fatalf("commands = %+v", p.Commands)
	}
	want := []string{"./millw", "core.test", "service.api.test"}
	if !reflect.DeepEqual(p.Commands[0].Argv, want) {
		t.Fatalf("mill argv = %v, want %v", p.Commands[0].Argv, want)
	}

	withGOOS(t, "windows")
	winWhole := plan(t, millTest(".", ":", ".", cfg, true))
	if len(winWhole.Commands) != 1 || !reflect.DeepEqual(winWhole.Commands[0].Argv, []string{`.\millw.bat`, "__.test"}) {
		t.Fatalf("windows whole mill = %+v", winWhole.Commands)
	}
}
