package rules

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/model"
)

// Suggest returns a bgraph.toml snippet ([[config]], [[dynamic]] or [[rule]]) that can narrow or acknowledge u.
// It returns "" when u is already a diagnostic on bgraph.toml itself (such as a stale [[dynamic]] declaration).
func Suggest(u model.Unresolved) string {
	if u.ScopeTier == model.TierNone && u.File == FileName {
		return ""
	}
	// A runner-config key computed in code: describe it with [[config]] (see docs/bgraph.example.toml).
	if strings.HasPrefix(u.Detail, model.ReasonConfigIsCode+":") {
		if file, key, ok := strings.Cut(u.Spec, ": "); ok {
			key, _, _ = strings.Cut(key, " ")
			return fmt.Sprintf("[[config]]\nfile = %q\nreplaces = [%q]\n"+
				"# alias = { ... } / alias_regex = { ... } / tests = [ ... ]: what the code computes\nreason = \"...\"", file, key)
		}
	}
	// A Python or Ruby dynamic import / sys.path edit that bgraph cannot evaluate: describe what it loads with [[dynamic]].
	if u.Class == model.UnresolvedDynamic && u.ScopeTier != model.TierNone && isDynamicDeclTarget(u) {
		lines := ""
		if u.Line > 0 {
			lines = fmt.Sprintf("lines = [%d]\n", u.Line)
		}
		return fmt.Sprintf("[[dynamic]]\nfile = %q\n%sloads = [\"<globs of the files this site can load>\"]  # or: none = true (loads nothing from the repo)\nreason = \"...\"", u.File, lines)
	}
	dir := u.ScopeDir
	if dir == "" {
		dir = "."
	}
	return fmt.Sprintf("[[rule]]\npaths = [%q]\naffects = [%q]  # or a test glob; \"none\" if surely harmless", u.File, dir)
}

func isDynamicDeclTarget(u model.Unresolved) bool {
	switch path.Ext(u.File) {
	case ".py", ".pyw", ".rb", ".rake", ".ru", ".gemspec":
		return true
	}
	switch path.Base(u.File) {
	case "Gemfile", "gems.rb", "Rakefile", "rakefile", "Rakefile.rb":
		return true
	}
	return slices.Contains(u.TriggerGlobs, "**/*.rb")
}
