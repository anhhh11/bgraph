package runner

import (
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/jvm"
	"github.com/qxbao/bgraph/internal/model"
)

const (
	sbtNote  = "sbt: one sbt invocation compiles upstream dependsOn subprojects automatically and runs each selected <subproject>/test task"
	millNote = "mill: one Mill invocation compiles upstream moduleDeps automatically and runs each selected <module>.test target"
)

// sbtCommands turns selected sbt units of one build into `sbt <subproject>/test ...` (or `sbt test` for a single-project or whole build).
func sbtCommands(k jvmKey, tests []model.SelectedTest, opt Options) ([]Command, []string) {
	rArgs, rEnv := tests[0].RunnerArgs, tests[0].RunnerEnv
	tool := launcher(k.root, k.wrapper, "sbt", ".bat")
	var tasks []string
	whole := false
	for _, t := range tests {
		if t.Whole {
			whole = true
			break
		}
		_, _, pp, ok := jvm.ParseUnitID(t.Unit)
		sub := strings.TrimPrefix(pp, ":")
		if !ok {
			sub = strings.TrimPrefix(t.Package, ":")
		}
		if strings.ContainsAny(sub, "/\n\r;\"") {
			whole = true
			break
		}
		if sub == "" {
			tasks = append(tasks, "test")
		} else {
			tasks = append(tasks, sub+"/test")
		}
	}
	prefix := append([]string{tool}, rArgs...)
	if whole {
		return []Command{{
			Runner:  jvm.RunnerSbt,
			Project: k.root,
			Argv:    append(slices.Clone(prefix), "test"),
			Env:     slices.Clone(mergeEnv(rEnv)),
			Note:    "the subproject set of this sbt build is computed or cannot be passed individually: running the whole build",
		}}, []string{sbtNote}
	}
	cmds, bn := batchWith(jvm.RunnerSbt, k.root, prefix, dedupeOrder(tasks, opt.failFast()), nil, rEnv, maxArgs(opt))
	return cmds, append([]string{sbtNote}, bn...)
}

// millCommands turns selected Mill module units of one build into `mill <module>.test ...` (or `mill __.test` when whole).
func millCommands(k jvmKey, tests []model.SelectedTest, opt Options) ([]Command, []string) {
	rArgs, rEnv := tests[0].RunnerArgs, tests[0].RunnerEnv
	tool := launcher(k.root, k.wrapper, "mill", ".bat")
	var tasks []string
	whole := false
	for _, t := range tests {
		if t.Whole {
			whole = true
			break
		}
		_, _, pp, ok := jvm.ParseUnitID(t.Unit)
		mod := strings.ReplaceAll(strings.TrimPrefix(pp, ":"), ":", ".")
		if !ok {
			mod = t.Package
		}
		if mod == "" || strings.ContainsAny(mod, "/\n\r;\" ") {
			whole = true
			break
		}
		tasks = append(tasks, mod+".test")
	}
	prefix := append([]string{tool}, rArgs...)
	if whole {
		return []Command{{
			Runner:  jvm.RunnerMill,
			Project: k.root,
			Argv:    append(slices.Clone(prefix), "__.test"),
			Env:     slices.Clone(mergeEnv(rEnv)),
			Note:    "the module set of this Mill build is computed or root-scoped: running every test module",
		}}, []string{millNote}
	}
	cmds, bn := batchWith(jvm.RunnerMill, k.root, prefix, dedupeOrder(tasks, opt.failFast()), nil, rEnv, maxArgs(opt))
	return cmds, append([]string{millNote}, bn...)
}
