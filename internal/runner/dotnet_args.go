package runner

import "strings"

// dotnetBuildValueSwitches are `dotnet test` switches that `dotnet build` accepts with the same meaning and a value.
// -a is --arch since .NET 7 (before, it was --test-adapter-path, which build does not take).
var dotnetBuildValueSwitches = map[string]bool{
	"-c": true, "--configuration": true, "-f": true, "--framework": true, "-r": true, "--runtime": true,
	"-a": true, "--arch": true, "--os": true, "--artifacts-path": true, "-v": true, "--verbosity": true,
	"-p": true, "--property": true,
}

// dotnetBuildFlagSwitches are `dotnet test` switches without a value that `dotnet build` accepts.
var dotnetBuildFlagSwitches = map[string]bool{
	"--no-restore": true, "--no-dependencies": true, "--nologo": true, "--disable-build-servers": true,
	"--interactive": true, "--use-current-runtime": true, "--ucr": true,
}

// msbuildSwitches are MSBuild switches (after their -, -- or / prefix, lower case) that dotnet build forwards to MSBuild.
var msbuildSwitches = map[string]bool{
	"p": true, "property": true, "bl": true, "binarylogger": true, "tl": true, "terminallogger": true,
	"m": true, "maxcpucount": true, "nr": true, "nodereuse": true, "warnaserror": true, "warnasmessage": true,
	"nowarn": true, "clp": true, "consoleloggerparameters": true, "rp": true, "restoreproperty": true,
}

// dotnetBuildArgs keeps the `dotnet test` runner_args that `dotnet build` accepts, for the build-only command of a narrowed
// project with 0 affected test classes. It is an allowlist: VSTest switches, Microsoft.Testing.Platform switches and
// extension switches (--coverage, --crashdump, --hangdump-timeout ...) fail `dotnet build` with MSB1001, and RunSettings
// arguments after `--` mean nothing to it. mtp: the project runs on Microsoft.Testing.Platform, where --output is the
// output verbosity instead of the output directory. dropped reports whether anything was left out.
func dotnetBuildArgs(args []string, mtp bool) (out []string, dropped bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return out, dropped || i+1 < len(args)
		}
		name, inline := splitDotnetSwitch(a)
		takesNext := !inline && i+1 < len(args) && args[i+1] != "--"
		switch {
		case name == "-o" || name == "--output":
			if mtp {
				dropped = true
				if takesNext {
					i++
				}
				continue
			}
			out = append(out, a)
			if takesNext {
				out = append(out, args[i+1])
				i++
			}
		case dotnetBuildValueSwitches[name]:
			out = append(out, a)
			if takesNext {
				out = append(out, args[i+1])
				i++
			}
		case dotnetBuildFlagSwitches[name] && !inline:
			out = append(out, a)
		case (strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/")) && msbuildSwitches[strings.ToLower(strings.TrimLeft(name, "-/"))]:
			out = append(out, a)
		default:
			dropped = true
			// A dropped switch takes the next token with it when that token cannot be a switch (its value).
			if strings.HasPrefix(a, "-") && takesNext && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		}
	}
	return out, dropped
}

// dotnetUserFilter removes a --filter (with its value) from runner_args before any `--`, and returns its expression.
func dotnetUserFilter(args []string) (filter string, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return filter, append(rest, args[i:]...)
		}
		name, inline := splitDotnetSwitch(a)
		if name != "--filter" {
			rest = append(rest, a)
			continue
		}
		v := ""
		if inline {
			v = a[len(name)+1:]
		} else if i+1 < len(args) {
			v = args[i+1]
			i++
		}
		if v != "" {
			if filter == "" {
				filter = v
			} else {
				filter = "(" + filter + ")&(" + v + ")"
			}
		}
	}
	return filter, rest
}
