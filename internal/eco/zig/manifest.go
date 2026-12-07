package zig

import (
	"path"
	"slices"
	"strconv"
	"strings"

	zigscan "github.com/qxbao/bgraph/internal/scan/zig"
)

type zonManifest struct {
	name         string
	localDeps    map[string]string // dep name → relative path
	externalDeps map[string]bool   // dep name with url/hash (non-local)
	canonical    string
	opaque       string
}

type moduleRef struct {
	localFile string // resolved relative file within this project (from addModule/createModule)
	depName   string // dependency name from b.dependency(depName, ...).module(depMod)
	depMod    string // exported module name in depName
	unknown   bool   // target module expression could not be statically resolved
}

type testDecl struct {
	varName    string
	name       string
	rootFile   string // relative path to root .zig source file
	imports    map[string]moduleRef
	needsBuild bool   // requires `zig build <step>` (modules, build_options, C libs/sources, or explicit build step)
	step       string // dedicated step name if wired to a non-"test" step (e.g. "test-math"), else "" or "test"
}

type buildManifest struct {
	modules          map[string]string // public module name → relative root .zig file
	varModules       map[string]string // local variable name → relative root .zig file
	varArtifacts     map[string]string // addExecutable/addLibrary/... variable → relative root .zig file of its root module
	varImports       map[string]map[string]moduleRef
	anonymousImports map[string]string // addAnonymousImport name → relative file
	tests            []testDecl
	includeDirs      []string
	cSourceFiles     []string
	localImports     []string // relative @import("...") inside build.zig
	hasTestStep      bool
	canonical        string
	opaque           string
}

// canonicalTokens builds a comment- and whitespace-free representation for harmless-edit checks.
func canonicalTokens(toks []zigscan.Token) string {
	var sb strings.Builder
	for i, tk := range toks {
		if i > 0 {
			sb.WriteByte('\x00')
		}
		sb.WriteByte(byte('0' + tk.Kind))
		if tk.Kind == zigscan.String {
			sb.WriteString(tk.Decoded)
		} else {
			sb.WriteString(tk.Text)
		}
	}
	return sb.String()
}

// parseZon parses build.zig.zon statically using the Zig lexer.
func parseZon(src []byte) *zonManifest {
	lx := zigscan.Lex(src)
	z := &zonManifest{
		localDeps:    map[string]string{},
		externalDeps: map[string]bool{},
		canonical:    canonicalTokens(lx.Tokens),
	}
	if lx.Uncertain {
		z.opaque = "build.zig.zon lexical scan uncertain: " + lx.UncertainReason
		return z
	}
	toks := lx.Tokens
	// Expect top-level `.{ ... }`.
	open := findTopStructOpen(toks)
	if open < 0 {
		z.opaque = "build.zig.zon has no top-level struct literal"
		return z
	}
	end := matchingBrace(toks, open)
	if end < 0 {
		z.opaque = "unbalanced braces in build.zig.zon"
		return z
	}
	fields := parseStructFields(toks, open, end)
	if v, ok := fields["name"]; ok {
		z.name = extractIdentOrString(v)
	}
	if depToks, ok := fields["dependencies"]; ok {
		dOpen := findTopStructOpen(depToks)
		if dOpen >= 0 {
			if dEnd := matchingBrace(depToks, dOpen); dEnd > dOpen {
				for depName, body := range parseStructFields(depToks, dOpen, dEnd) {
					bOpen := findTopStructOpen(body)
					if bOpen < 0 {
						continue
					}
					bEnd := matchingBrace(body, bOpen)
					if bEnd < 0 {
						continue
					}
					df := parseStructFields(body, bOpen, bEnd)
					if pt, ok := df["path"]; ok {
						if p := extractString(pt); p != "" {
							z.localDeps[depName] = p
							continue
						}
					}
					if _, hasURL := df["url"]; hasURL {
						z.externalDeps[depName] = true
					} else if _, hasHash := df["hash"]; hasHash {
						z.externalDeps[depName] = true
					}
				}
			}
		}
	}
	return z
}

// parseBuildZig extracts static modules, test targets, module imports, include dirs and test steps from build.zig.
func parseBuildZig(src []byte) *buildManifest {
	lx := zigscan.Lex(src)
	m := &buildManifest{
		modules:          map[string]string{},
		varModules:       map[string]string{},
		varArtifacts:     map[string]string{},
		varImports:       map[string]map[string]moduleRef{},
		anonymousImports: map[string]string{},
		canonical:        canonicalTokens(lx.Tokens),
	}
	if lx.Uncertain {
		m.opaque = "build.zig lexical scan uncertain: " + lx.UncertainReason
		return m
	}
	bname := buildParamName(lx.Tokens)
	pathOf := func(toks []zigscan.Token) string { return extractPathExpr(toks, bname) }

	// Capture any relative @import(...) inside build.zig itself.
	sr := zigscan.Scan(src)
	for _, im := range sr.Imports {
		if im.Kind == "zig_import" && !im.Dynamic && im.Suffix == zigscan.ImportFile {
			m.localImports = append(m.localImports, im.Spec)
		}
	}

	toks := lx.Tokens
	varDeps := map[string]string{}      // varName → zon dep name from b.dependency("foo", ...)
	varDepMod := map[string]moduleRef{} // varName → dep.module("bar")
	varTestIdx := map[string]int{}      // varName → index in m.tests
	runOfTest := map[string]int{}       // runVarName → index in m.tests
	stepNameOf := map[string]string{}   // stepVarName → step name from b.step("test-x", ...)
	stepTests := map[string][]int{}     // stepName → indices in m.tests
	stepDeps := map[string][]string{}   // stepName → names of the steps it depends on
	stepUnknown := map[string]string{}  // stepName → a dependency that is not a statically resolved addTest (or step)

	addImportTo := func(owner, alias string, ref moduleRef) {
		if alias == "" {
			return
		}
		if idx, ok := varTestIdx[owner]; ok {
			if m.tests[idx].imports == nil {
				m.tests[idx].imports = map[string]moduleRef{}
			}
			m.tests[idx].imports[alias] = ref
			m.tests[idx].needsBuild = true
			return
		}
		if m.varImports[owner] == nil {
			m.varImports[owner] = map[string]moduleRef{}
		}
		m.varImports[owner][alias] = ref
	}

	resolveModExpr := func(expr []zigscan.Token) moduleRef {
		expr = trimExpr(expr)
		if len(expr) == 0 {
			return moduleRef{unknown: true}
		}
		// The root module of an artifact: `exe.root_module` (the `zig init` template tests the executable's module this way).
		if art, ok := rootModuleOwner(expr); ok {
			if f, ok := m.varArtifacts[art]; ok {
				return moduleRef{localFile: f}
			}
			return moduleRef{unknown: true}
		}
		// Local module variable: `core_mod`.
		if len(expr) == 1 && expr[0].Kind == zigscan.Word {
			v := expr[0].Text
			if f, ok := m.varModules[v]; ok {
				return moduleRef{localFile: f}
			}
			if ref, ok := varDepMod[v]; ok {
				return ref
			}
			return moduleRef{unknown: true}
		}
		// `dep_var.module("name")`
		if len(expr) >= 5 && expr[0].Kind == zigscan.Word && expr[1].Text == "." && expr[2].Text == "module" && expr[3].Text == "(" {
			if dep, ok := varDeps[expr[0].Text]; ok {
				if end := matchingParen(expr, 3); end > 4 {
					if name := extractString(expr[4:end]); name != "" {
						return moduleRef{depName: dep, depMod: name}
					}
				}
			}
		}
		// `b.dependency("dep", ...).module("mod")`
		if dep, mod, ok := parseInlineDepModule(expr); ok {
			return moduleRef{depName: dep, depMod: mod}
		}
		// `b.createModule(.{ .root_source_file = ... })`
		if idx := findMethodCall(expr, "createModule"); idx >= 0 {
			if pOpen := idx + 1; pOpen < len(expr) && expr[pOpen].Text == "(" {
				if pEnd := matchingParen(expr, pOpen); pEnd > pOpen {
					if rf, ok := extractRootSourceFile(expr[pOpen+1:pEnd], bname); ok {
						return moduleRef{localFile: rf}
					}
				}
			}
		}
		return moduleRef{unknown: true}
	}

	parseModuleFields := func(argToks []zigscan.Token) (rootFile string, rootModExpr []zigscan.Token, name string, imports map[string]moduleRef, hasOpts bool) {
		open := findTopStructOpen(argToks)
		if open < 0 {
			return "", nil, "", nil, false
		}
		end := matchingBrace(argToks, open)
		if end < 0 {
			return "", nil, "", nil, false
		}
		fields := parseStructFields(argToks, open, end)
		if v, ok := fields["name"]; ok {
			name = extractString(v)
		}
		if v, ok := fields["root_source_file"]; ok {
			rootFile = pathOf(v)
		}
		if v, ok := fields["root_module"]; ok {
			rootModExpr = v
		}
		if v, ok := fields["imports"]; ok {
			imports = parseInlineImports(v, resolveModExpr)
		}
		if _, ok := fields["link_libc"]; ok {
			hasOpts = true
		}
		if _, ok := fields["link_libcpp"]; ok {
			hasOpts = true
		}
		return rootFile, rootModExpr, name, imports, hasOpts
	}

	// rootOf resolves the root module of a compile step (addTest, addExecutable...): a literal root_source_file, or a
	// root_module expression (a module variable, `<artifact>.root_module`, or an inline b.createModule(...)). It returns the root
	// file ("" when not statically known), the module's import bindings, and whether running it needs `zig build` (imports,
	// link options, or a module shared with an artifact, which carries that artifact's target and options).
	rootOf := func(rf string, rmExpr []zigscan.Token, imps map[string]moduleRef, hasOpts bool) (string, map[string]moduleRef, bool) {
		needsBuild := hasOpts || len(imps) > 0
		if rf != "" || len(rmExpr) == 0 {
			return rf, imps, needsBuild
		}
		ref := resolveModExpr(rmExpr)
		if ref.localFile == "" {
			return "", imps, needsBuild
		}
		merge := func(src map[string]moduleRef) {
			for k, v := range src {
				if imps == nil {
					imps = map[string]moduleRef{}
				}
				imps[k] = v
			}
		}
		rmTrim := trimExpr(rmExpr)
		if art, ok := rootModuleOwner(rmTrim); ok {
			// `exe.root_module`: the artifact's bindings (`exe.root_module.addImport`, inline .imports) are the module's.
			merge(m.varImports[art])
			needsBuild = true
		} else if len(rmTrim) == 1 && rmTrim[0].Kind == zigscan.Word {
			// Inherit any imports attached to the root module variable.
			if vImps := m.varImports[rmTrim[0].Text]; len(vImps) > 0 {
				merge(vImps)
				needsBuild = true
			}
		}
		// Inline imports from b.createModule(.{ .imports = ... }).
		if idx := findMethodCall(rmExpr, "createModule"); idx >= 0 && idx+1 < len(rmExpr) && rmExpr[idx+1].Text == "(" {
			if ce := matchingParen(rmExpr, idx+1); ce > idx+1 {
				_, _, _, cImps, cOpts := parseModuleFields(rmExpr[idx+2 : ce])
				if cOpts || len(cImps) > 0 {
					needsBuild = true
				}
				merge(cImps)
			}
		}
		return ref.localFile, imps, needsBuild
	}

	// Single sequential pass over statements/method calls in build.zig.
	for i := 0; i < len(toks); i++ {
		// Detect `const varName = <expr>` assignment prefix on a call.
		if toks[i].Kind == zigscan.Punct && toks[i].Text == "." && i+2 < len(toks) && toks[i+1].Kind == zigscan.Word && toks[i+2].Text == "(" {
			method := toks[i+1].Text
			pOpen := i + 2
			pEnd := matchingParen(toks, pOpen)
			if pEnd < 0 {
				continue
			}
			args := splitTopArgs(toks[pOpen+1 : pEnd])
			assignedVar := findAssignedVar(toks, i)
			receiverVar := findReceiverVar(toks, i)

			switch method {
			case "dependency":
				if assignedVar != "" && len(args) >= 1 {
					if depName := extractString(args[0]); depName != "" {
						varDeps[assignedVar] = depName
					}
				}

			case "module":
				if assignedVar != "" && receiverVar != "" && len(args) == 1 {
					if depName, ok := varDeps[receiverVar]; ok {
						if modName := extractString(args[0]); modName != "" {
							varDepMod[assignedVar] = moduleRef{depName: depName, depMod: modName}
						}
					}
				}

			case "addModule":
				if len(args) >= 2 {
					modName := extractString(args[0])
					rf, _, _, imps, _ := parseModuleFields(args[1])
					if modName != "" && rf != "" {
						m.modules[modName] = rf
					}
					if assignedVar != "" && rf != "" {
						m.varModules[assignedVar] = rf
						for k, v := range imps {
							addImportTo(assignedVar, k, v)
						}
					}
				}

			case "createModule":
				if assignedVar != "" && len(args) >= 1 {
					rf, _, _, imps, _ := parseModuleFields(args[0])
					if rf != "" {
						m.varModules[assignedVar] = rf
						for k, v := range imps {
							addImportTo(assignedVar, k, v)
						}
					}
				}

			case "addExecutable", "addLibrary", "addStaticLibrary", "addSharedLibrary", "addObject":
				// Record the artifact's root module so `addTest(.{ .root_module = exe.root_module })` resolves.
				if assignedVar != "" && len(args) >= 1 {
					rf, rmExpr, _, imps, _ := parseModuleFields(args[0])
					if root, rImps, _ := rootOf(rf, rmExpr, imps, false); root != "" {
						m.varArtifacts[assignedVar] = root
						for k, v := range rImps {
							addImportTo(assignedVar, k, v)
						}
					}
				}

			case "addAnonymousImport":
				if len(args) >= 2 {
					name := extractString(args[0])
					rf, _, _, _, _ := parseModuleFields(args[1])
					if name != "" && rf != "" {
						m.anonymousImports[name] = rf
					}
				}

			case "addTest":
				if len(args) < 1 {
					m.opaque = "addTest without arguments in build.zig"
					continue
				}
				rf, rmExpr, name, imps, hasOpts := parseModuleFields(args[0])
				rf, imps, needsBuild := rootOf(rf, rmExpr, imps, hasOpts)
				if rf == "" {
					m.opaque = "computed addTest target in build.zig"
					continue
				}
				td := testDecl{
					varName:    assignedVar,
					name:       name,
					rootFile:   rf,
					imports:    imps,
					needsBuild: needsBuild,
				}
				idx := len(m.tests)
				m.tests = append(m.tests, td)
				if assignedVar != "" {
					varTestIdx[assignedVar] = idx
				}

			case "addImport":
				if len(args) >= 2 && receiverVar != "" {
					alias := extractString(args[0])
					ref := resolveModExpr(args[1])
					addImportTo(receiverVar, alias, ref)
				}

			case "addOptions":
				if receiverVar != "" {
					if idx, ok := varTestIdx[receiverVar]; ok {
						m.tests[idx].needsBuild = true
					}
				}

			case "linkLibC", "linkLibCpp", "linkSystemLibrary":
				if receiverVar != "" {
					if idx, ok := varTestIdx[receiverVar]; ok {
						m.tests[idx].needsBuild = true
					}
				}

			case "addIncludePath":
				if len(args) >= 1 {
					if dir := pathOf(args[0]); dir != "" {
						m.includeDirs = append(m.includeDirs, dir)
					}
				}
				if receiverVar != "" {
					if idx, ok := varTestIdx[receiverVar]; ok {
						m.tests[idx].needsBuild = true
					}
				}

			case "addCSourceFile":
				if len(args) < 1 {
					m.opaque = "computed addCSourceFile in build.zig"
					continue
				}
				parsed := false
				if open := findTopStructOpen(args[0]); open >= 0 {
					if end := matchingBrace(args[0], open); end > open {
						fs := parseStructFields(args[0], open, end)
						if fToks, ok := fs["file"]; ok {
							if p := pathOf(fToks); p != "" {
								m.cSourceFiles = append(m.cSourceFiles, p)
								parsed = true
							}
						}
					}
				}
				if !parsed && m.opaque == "" {
					m.opaque = "computed addCSourceFile in build.zig"
				}
				if receiverVar != "" {
					if idx, ok := varTestIdx[receiverVar]; ok {
						m.tests[idx].needsBuild = true
					}
				}

			case "addCSourceFiles":
				if files, ok := parseCSourceFilesArgs(args, bname); ok {
					m.cSourceFiles = append(m.cSourceFiles, files...)
				} else if m.opaque == "" {
					m.opaque = "computed addCSourceFiles in build.zig"
				}
				if receiverVar != "" {
					if idx, ok := varTestIdx[receiverVar]; ok {
						m.tests[idx].needsBuild = true
					}
				}

			case "addRunArtifact":
				if assignedVar != "" && len(args) == 1 {
					arg := trimExpr(args[0])
					if len(arg) == 1 && arg[0].Kind == zigscan.Word {
						if idx, ok := varTestIdx[arg[0].Text]; ok {
							runOfTest[assignedVar] = idx
						}
					}
				}

			case "step":
				if len(args) >= 1 {
					stepName := extractString(args[0])
					if isTestStepName(stepName) {
						m.hasTestStep = true
					}
					if assignedVar != "" && stepName != "" {
						stepNameOf[assignedVar] = stepName
					}
				}

			case "dependOn":
				if receiverVar != "" && len(args) == 1 {
					stepName := stepNameOf[receiverVar]
					if stepName != "" {
						arg := trimExpr(args[0])
						known := false
						// `&b.addRunArtifact(tests).step`, `&run_tests.step`, `&tests.step` (compile only), or another step `other_step`.
						if rIdx := findMethodCall(arg, "addRunArtifact"); rIdx >= 0 && rIdx+1 < len(arg) && arg[rIdx+1].Text == "(" {
							if rEnd := matchingParen(arg, rIdx+1); rEnd > rIdx+2 {
								inner := trimExpr(arg[rIdx+2 : rEnd])
								if len(inner) == 1 && inner[0].Kind == zigscan.Word {
									if idx, ok := varTestIdx[inner[0].Text]; ok {
										stepTests[stepName] = append(stepTests[stepName], idx)
										known = true
									}
								}
							}
						} else if len(arg) == 4 && arg[0].Text == "&" && arg[1].Kind == zigscan.Word && arg[2].Text == "." && arg[3].Text == "step" {
							if idx, ok := runOfTest[arg[1].Text]; ok {
								stepTests[stepName] = append(stepTests[stepName], idx)
								known = true
							} else if _, ok := varTestIdx[arg[1].Text]; ok {
								known = true
							}
						} else if len(arg) == 1 && arg[0].Kind == zigscan.Word {
							if other := stepNameOf[arg[0].Text]; other != "" {
								stepDeps[stepName] = append(stepDeps[stepName], other)
								known = true
							}
						} else if len(arg) == 5 && arg[0].Text == bname && arg[1].Text == "." && arg[2].Text == "getInstallStep" &&
							arg[3].Text == "(" && arg[4].Text == ")" {
							known = true // installing builds artifacts, it runs nothing
						}
						if !known && stepUnknown[stepName] == "" {
							stepUnknown[stepName] = tokensText(arg)
						}
					}
				}
			}
		}
	}

	// A step that depends on another step runs that step's tests (and anything else it runs) too.
	for changed := true; changed; {
		changed = false
		for s, deps := range stepDeps {
			for _, d := range deps {
				for _, idx := range stepTests[d] {
					if !slices.Contains(stepTests[s], idx) {
						stepTests[s] = append(stepTests[s], idx)
						changed = true
					}
				}
				if stepUnknown[s] == "" && stepUnknown[d] != "" {
					stepUnknown[s] = stepUnknown[d]
					changed = true
				}
			}
		}
	}

	// A test step that also runs something other than a statically resolved addTest (an executable's run, a system command...)
	// runs code whose inputs bgraph does not model: those files would reach no unit, so the project is opaque.
	if m.opaque == "" {
		names := make([]string, 0, len(stepUnknown))
		for s := range stepUnknown {
			names = append(names, s)
		}
		sortStrings(names)
		for _, s := range names {
			if isTestStepName(s) || len(stepTests[s]) > 0 {
				m.opaque = "test step " + strconv.Quote(s) + " in build.zig depends on " + stepUnknown[s] + ", which is not a statically resolved addTest"
				break
			}
		}
	}

	// Assign custom step names deterministically:
	// - every target wired only to a non-"test" step gets that step (even when 2+ targets share it, e.g. `test-integration`);
	// - a single-target dedicated step also overrides the default "test" step so `zig build <step>` narrows to it.
	wiredToDefault := map[int]bool{}
	for _, idx := range stepTests["test"] {
		wiredToDefault[idx] = true
	}
	stepNames := make([]string, 0, len(stepTests))
	for s := range stepTests {
		if s != "test" {
			stepNames = append(stepNames, s)
		}
	}
	sortStrings(stepNames)
	for _, stepName := range stepNames {
		idxs := stepTests[stepName]
		for _, idx := range idxs {
			if !wiredToDefault[idx] || len(idxs) == 1 {
				if m.tests[idx].step == "" {
					m.tests[idx].step = stepName
				}
			}
		}
	}

	// Fail closed when build.zig imports local helper .zig files (they may register additional tests/modules)
	// or declares a test step with no statically resolved addTest targets.
	if m.opaque == "" {
		if len(m.localImports) > 0 {
			m.opaque = "build.zig imports helper " + m.localImports[0]
		} else if m.hasTestStep && len(m.tests) == 0 {
			m.opaque = "test step in build.zig has no statically resolved addTest target"
		}
	}

	return m
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// parseCSourceFilesArgs parses Zig's addCSourceFiles(.{ .root = b.path("..."), .files = &.{ "a.c", "b.c" } })
// (and legacy addCSourceFiles(&.{ "a.c" }, flags)). Returns ok=false on any non-literal root or file element.
func parseCSourceFilesArgs(args [][]zigscan.Token, bname string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	// Modern Zig 0.12+ options struct form: `.{ .root = ..., .files = &.{ ... }, .flags = ... }`.
	if open := findTopStructOpen(args[0]); open >= 0 {
		if end := matchingBrace(args[0], open); end > open {
			fs := parseStructFields(args[0], open, end)
			if filesToks, hasFiles := fs["files"]; hasFiles {
				root := ""
				if rootToks, hasRoot := fs["root"]; hasRoot {
					root = extractPathExpr(rootToks, bname)
					if root == "" {
						return nil, false
					}
				}
				files, ok := extractStringList(filesToks)
				if !ok || len(files) == 0 {
					return nil, false
				}
				if root != "" {
					for i, f := range files {
						files[i] = path.Join(root, f)
					}
				}
				return files, true
			}
		}
	}
	// Legacy Zig 0.11 form: `addCSourceFiles(&.{ "a.c", "b.c" }, flags)`.
	if files, ok := extractStringList(args[0]); ok && len(files) > 0 {
		return files, true
	}
	return nil, false
}

// extractStringList extracts string literals from `&.{ "a", "b" }`, `.{ "a", "b" }`, or `&[_][]const u8{ "a", "b" }`.
func extractStringList(toks []zigscan.Token) ([]string, bool) {
	toks = trimExpr(toks)
	open := -1
	for i := 0; i < len(toks); i++ {
		if toks[i].Kind == zigscan.Punct && toks[i].Text == "{" {
			open = i
			break
		}
	}
	if open < 0 {
		return nil, false
	}
	end := matchingBrace(toks, open)
	if end < 0 {
		return nil, false
	}
	var out []string
	for _, elem := range splitTopArgs(toks[open+1 : end]) {
		elem = trimExpr(elem)
		if len(elem) == 0 {
			continue
		}
		s := extractString(elem)
		if s == "" {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func findTopStructOpen(toks []zigscan.Token) int {
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Kind == zigscan.Punct && toks[i].Text == "." && toks[i+1].Kind == zigscan.Punct && toks[i+1].Text == "{" {
			return i + 1
		}
	}
	return -1
}

func matchingBrace(toks []zigscan.Token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		if toks[i].Kind == zigscan.Punct {
			switch toks[i].Text {
			case "{":
				depth++
			case "}":
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

func matchingParen(toks []zigscan.Token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		if toks[i].Kind == zigscan.Punct {
			switch toks[i].Text {
			case "(":
				depth++
			case ")":
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

// parseStructFields extracts top-level `.field = <expr>` pairs from a `{ ... }` struct literal.
func parseStructFields(toks []zigscan.Token, open, close int) map[string][]zigscan.Token {
	out := map[string][]zigscan.Token{}
	depth := 0
	i := open + 1
	for i < close {
		if depth == 0 && toks[i].Kind == zigscan.Punct && toks[i].Text == "." && i+2 < close && toks[i+1].Kind == zigscan.Word && toks[i+2].Kind == zigscan.Punct && toks[i+2].Text == "=" {
			field := toks[i+1].Text
			start := i + 3
			j := start
			d := 0
			for j < close {
				if toks[j].Kind == zigscan.Punct {
					switch toks[j].Text {
					case "(", "[", "{":
						d++
					case ")", "]", "}":
						d--
					case ",":
						if d == 0 {
							goto doneField
						}
					}
				}
				j++
			}
		doneField:
			out[field] = toks[start:j]
			i = j + 1
			continue
		}
		if toks[i].Kind == zigscan.Punct {
			switch toks[i].Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		i++
	}
	return out
}

func splitTopArgs(toks []zigscan.Token) [][]zigscan.Token {
	var args [][]zigscan.Token
	start := 0
	depth := 0
	for i, tk := range toks {
		if tk.Kind == zigscan.Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			case ",":
				if depth == 0 {
					args = append(args, toks[start:i])
					start = i + 1
				}
			}
		}
	}
	if start < len(toks) {
		args = append(args, toks[start:])
	}
	return args
}

func trimExpr(toks []zigscan.Token) []zigscan.Token {
	for len(toks) >= 2 && toks[0].Kind == zigscan.Punct && toks[0].Text == "(" && matchingParen(toks, 0) == len(toks)-1 {
		toks = toks[1 : len(toks)-1]
	}
	return toks
}

func extractString(toks []zigscan.Token) string {
	toks = trimExpr(toks)
	if len(toks) == 1 && toks[0].Kind == zigscan.String {
		return toks[0].Decoded
	}
	return ""
}

func extractIdentOrString(toks []zigscan.Token) string {
	toks = trimExpr(toks)
	if len(toks) == 1 && toks[0].Kind == zigscan.String {
		return toks[0].Decoded
	}
	if len(toks) == 2 && toks[0].Kind == zigscan.Punct && toks[0].Text == "." && toks[1].Kind == zigscan.Word {
		return toks[1].Text
	}
	return ""
}

// extractPathExpr extracts a literal relative path when toks is exactly one of the Zig LazyPath forms:
//   - `b.path("src/main.zig")` (b: the build function's parameter, bname; `dep.path(...)` is a path in a dependency)
//   - `.{ .path = "src/main.zig" }` or `.{ .cwd_relative = "src/main.zig" }`
//   - `"src/main.zig"`
//
// Anything else (a conditional, a concatenation, b.pathJoin, a path of another package) returns "", so callers fail closed.
func extractPathExpr(toks []zigscan.Token, bname string) string {
	toks = trimExpr(toks)
	if len(toks) == 0 {
		return ""
	}
	if s := extractString(toks); s != "" {
		return s
	}
	// `b.path("...")`, nothing before or after it.
	if len(toks) >= 6 && toks[0].Kind == zigscan.Word && toks[0].Text == bname && toks[1].Text == "." &&
		toks[2].Kind == zigscan.Word && toks[2].Text == "path" && toks[3].Text == "(" && matchingParen(toks, 3) == len(toks)-1 {
		inner := toks[4 : len(toks)-1]
		if n := len(inner); n > 0 && inner[n-1].Kind == zigscan.Punct && inner[n-1].Text == "," {
			inner = inner[:n-1]
		}
		return extractString(inner)
	}
	// `.{ .path = "..." }` with that single field.
	if len(toks) >= 3 && toks[0].Kind == zigscan.Punct && toks[0].Text == "." && toks[1].Kind == zigscan.Punct && toks[1].Text == "{" &&
		matchingBrace(toks, 1) == len(toks)-1 {
		fs := parseStructFields(toks, 1, len(toks)-1)
		if len(fs) != 1 {
			return ""
		}
		for _, k := range []string{"path", "cwd_relative"} {
			if v, ok := fs[k]; ok {
				return extractString(v)
			}
		}
	}
	return ""
}

// buildParamName is the name of build()'s *std.Build parameter (`pub fn build(b: *std.Build)`), "b" when not found.
func buildParamName(toks []zigscan.Token) string {
	for i := 0; i+4 < len(toks); i++ {
		if toks[i].Kind == zigscan.Word && toks[i].Text == "fn" && toks[i+1].Text == "build" && toks[i+2].Text == "(" &&
			toks[i+3].Kind == zigscan.Word && toks[i+4].Text == ":" {
			return toks[i+3].Text
		}
	}
	return "b"
}

// rootModuleOwner reports whether expr is `<var>.root_module` and returns var.
func rootModuleOwner(expr []zigscan.Token) (string, bool) {
	expr = trimExpr(expr)
	if len(expr) == 3 && expr[0].Kind == zigscan.Word && expr[1].Text == "." && expr[2].Kind == zigscan.Word && expr[2].Text == "root_module" {
		return expr[0].Text, true
	}
	return "", false
}

func extractRootSourceFile(argToks []zigscan.Token, bname string) (string, bool) {
	open := findTopStructOpen(argToks)
	if open < 0 {
		return "", false
	}
	end := matchingBrace(argToks, open)
	if end < 0 {
		return "", false
	}
	fs := parseStructFields(argToks, open, end)
	if v, ok := fs["root_source_file"]; ok {
		if p := extractPathExpr(v, bname); p != "" {
			return p, true
		}
	}
	return "", false
}

func parseInlineImports(toks []zigscan.Token, resolve func([]zigscan.Token) moduleRef) map[string]moduleRef {
	open := findTopStructOpen(toks)
	if open < 0 {
		return nil
	}
	end := matchingBrace(toks, open)
	if end < 0 {
		return nil
	}
	out := map[string]moduleRef{}
	for _, elem := range splitTopArgs(toks[open+1 : end]) {
		eOpen := findTopStructOpen(elem)
		if eOpen < 0 {
			continue
		}
		eEnd := matchingBrace(elem, eOpen)
		if eEnd < 0 {
			continue
		}
		fs := parseStructFields(elem, eOpen, eEnd)
		name := extractString(fs["name"])
		if name == "" {
			continue
		}
		out[name] = resolve(fs["module"])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseInlineDepModule(toks []zigscan.Token) (dep, mod string, ok bool) {
	for i := 0; i+2 < len(toks); i++ {
		if toks[i].Text == "." && toks[i+1].Text == "dependency" && toks[i+2].Text == "(" {
			dEnd := matchingParen(toks, i+2)
			if dEnd < 0 {
				return "", "", false
			}
			dArgs := splitTopArgs(toks[i+3 : dEnd])
			if len(dArgs) == 0 {
				return "", "", false
			}
			depName := extractString(dArgs[0])
			if depName == "" {
				return "", "", false
			}
			if dEnd+3 < len(toks) && toks[dEnd+1].Text == "." && toks[dEnd+2].Text == "module" && toks[dEnd+3].Text == "(" {
				mEnd := matchingParen(toks, dEnd+3)
				if mEnd > dEnd+4 {
					if modName := extractString(toks[dEnd+4 : mEnd]); modName != "" {
						return depName, modName, true
					}
				}
			}
		}
	}
	return "", "", false
}

func findMethodCall(toks []zigscan.Token, name string) int {
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Text == "." && toks[i+1].Kind == zigscan.Word && toks[i+1].Text == name {
			return i + 1
		}
	}
	return -1
}

// findAssignedVar looks backwards from a `.method(` call at dotIdx for `const varName = <chain>`.
func findAssignedVar(toks []zigscan.Token, dotIdx int) string {
	for j := dotIdx - 1; j >= 0; j-- {
		tk := toks[j]
		if tk.Kind == zigscan.Punct {
			switch tk.Text {
			case ";", "{", "}", ",":
				return ""
			case "=":
				// Check `const varName =` or `var varName =` (allowing optional `: Type` skipped only for simple form).
				if j >= 2 && toks[j-1].Kind == zigscan.Word && toks[j-2].Kind == zigscan.Word && (toks[j-2].Text == "const" || toks[j-2].Text == "var") {
					return toks[j-1].Text
				}
				return ""
			}
		}
	}
	return ""
}

// findReceiverVar extracts the root variable name on `varName.method(...)` or `varName.root_module.method(...)`.
func findReceiverVar(toks []zigscan.Token, dotIdx int) string {
	j := dotIdx - 1
	if j >= 2 && toks[j].Kind == zigscan.Word && toks[j].Text == "root_module" && toks[j-1].Text == "." && toks[j-2].Kind == zigscan.Word {
		return toks[j-2].Text
	}
	if j >= 0 && toks[j].Kind == zigscan.Word {
		return toks[j].Text
	}
	return ""
}

// isTestStepName reports whether a build step name is a test step bgraph runs: "test", "test-*" or "test_*".
func isTestStepName(s string) bool {
	return s == "test" || strings.HasPrefix(s, "test-") || strings.HasPrefix(s, "test_")
}

// tokensText renders an expression for a message (tokens joined without spaces; at most 60 bytes).
func tokensText(toks []zigscan.Token) string {
	var sb strings.Builder
	for _, tk := range toks {
		if tk.Kind == zigscan.String {
			sb.WriteString(strconv.Quote(tk.Decoded))
		} else {
			sb.WriteString(tk.Text)
		}
	}
	s := sb.String()
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}
