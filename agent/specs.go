package agent

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

// ToolSpec describes one tool for a host that serves it from its own MCP server: the name, the description shown to the
// agent, the JSON schemas of the arguments and of the structured result, and whether it only reads.
type ToolSpec struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	// ReadOnly: the tool changes nothing (MCP annotations readOnlyHint and idempotentHint, openWorldHint false). A tool that is
	// not read-only may write files (test_commands writes runner list files into list_dir) but never deletes or edits
	// anything else: it is served as readOnlyHint false, destructiveHint false, idempotentHint true, openWorldHint false.
	ReadOnly bool `json:"readOnly"`
}

// Tool descriptions, as the agent reads them.
const (
	descAffected = "Select the tests affected by the change between base and head (default: merge-base with the default branch → working tree). " +
		"Returns scope (none|graph|package|module|full), the tests (with reasons unless compact=true), and the widening/warnings sections that explain why " +
		"the scope was widened. Pass compact=true to null the verbose per-test reasons/files arrays (runner_paths and test_modules are kept) while keeping fail-closed scope, widening, warnings and counts. " +
		"scope=full means run everything. To get the commands that run the selection, use test_commands."
	descTestCommands = "After editing code: the commands that run only the tests affected by the change (default: merge-base with the " +
		"default branch → working tree), one shell line each, to run from the repository root instead of the whole suite. " +
		"scope=full returns no command and means run the whole test suite; scope=none means no test is affected. " +
		"The widening section says why the scope was widened."
	descDependents = "List the files that depend (transitively) on the given files, tests first, each with the dependency chain (unless compact=true), " +
		"plus the test units reached. Pass compact=true to null the chain and reasons/files arrays on large fan-out queries (runner_paths and test_modules are kept) while keeping unresolved imports and counts. " +
		"Use it before changing a file to see what the change can break. `unresolved` lists imports that could not be resolved " +
		"and whose scope contains a queried file: they MAY also depend on it."
	descExplain = "Explain why a test unit is selected, or where a changed file leads, for the change between base and head. " +
		"Also returns the selection's scope and widening/warnings."
	descUnresolved = "List imports in the repository (or at rev) that bgraph could not resolve statically, filterable by class " +
		"(unknown|dynamic|ambiguous|uncertain_scan) and path_prefix, each with its widening scope and a ready-to-paste bgraph.toml " +
		"[[rule]], [[config]] or [[dynamic]] suggestion."
	descRepoStatus = "Report repository health and index status: git HEAD and default base, bgraph.toml presence and validation, " +
		"working-tree graph statistics, detected ecosystems and test runners, durable scan-cache warnings, and dynamic-layer record " +
		"store status."
)

// Specs returns the tool specs, in the order a server should list them.
func Specs() ([]ToolSpec, error) {
	var specs []ToolSpec
	add := func(name, desc string, in, out *jsonschema.Schema, err error) error {
		// test_commands writes runner list files when list_dir is given (runner.Commands), so it is not read-only.
		readOnly := name != ToolTestCommands
		if err != nil {
			return fmt.Errorf("%s schema: %w", name, err)
		}
		ib, err := json.Marshal(in)
		if err != nil {
			return err
		}
		ob, err := json.Marshal(out)
		if err != nil {
			return err
		}
		specs = append(specs, ToolSpec{Name: name, Description: desc, InputSchema: ib, OutputSchema: ob, ReadOnly: readOnly})
		return nil
	}
	for _, f := range []func() error{
		func() error {
			in, out, err := schemas[AffectedInput, AffectedOutput]()
			return add(ToolAffected, descAffected, in, out, err)
		},
		func() error {
			in, out, err := schemas[TestCommandsInput, TestCommandsOutput]()
			return add(ToolTestCommands, descTestCommands, in, out, err)
		},
		func() error {
			in, out, err := schemas[DependentsInput, DependentsOutput]()
			return add(ToolDependents, descDependents, in, out, err)
		},
		func() error {
			in, out, err := schemas[ExplainInput, ExplainOutput]()
			return add(ToolExplain, descExplain, in, out, err)
		},
		func() error {
			in, out, err := schemas[UnresolvedInput, UnresolvedOutput]()
			return add(ToolUnresolved, descUnresolved, in, out, err)
		},
		func() error {
			in, out, err := schemas[RepoStatusInput, RepoStatusOutput]()
			return add(ToolRepoStatus, descRepoStatus, in, out, err)
		},
	} {
		if err := f(); err != nil {
			return nil, err
		}
	}
	return specs, nil
}

func schemas[In, Out any]() (*jsonschema.Schema, *jsonschema.Schema, error) {
	in, err := jsonschema.For[In](nil)
	if err != nil {
		return nil, nil, err
	}
	out, err := jsonschema.For[Out](nil)
	return in, out, err
}
