package urts

import (
	"slices"
	"strings"
	"testing"
)

func TestSupportedFormats(t *testing.T) {
	yes := []string{
		"config/app.json",
		"config/app.yaml",
		"config/app.yml",
		"config/app.toml",
		"config/app.ini",
		"config/app.properties",
		".env",
		".env.production",
		"deploy/staging.env",
	}
	for _, p := range yes {
		if !Supported(p) {
			t.Errorf("Supported(%q) = false, want true", p)
		}
	}
	no := []string{
		"package.json",
		"package-lock.json",
		"tsconfig.json",
		"tsconfig.build.json",
		"Cargo.toml",
		"Cargo.lock",
		"pyproject.toml",
		"uv.lock",
		"pnpm-lock.yaml",
		"pnpm-workspace.yaml",
		"bgraph.toml",
		"gradle/libs.versions.toml",
		"vite.config.ts",
		"settings.py",
		"main.go",
		"README.md",
	}
	for _, p := range no {
		if Supported(p) {
			t.Errorf("Supported(%q) = true, want false", p)
		}
	}
}

func TestDiffFormatsAndSiblingIsolation(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		base     string
		head     string
		wantKeys []string
		hitKey   string
		missKey  string
		hitEnv   string
		missEnv  string
	}{
		{
			name:     "json",
			path:     "config/app.json",
			base:     `{"server":{"timeout":10,"host":"localhost"},"database":{"pool":5}}`,
			head:     `{"server":{"timeout":30,"host":"localhost"},"database":{"pool":5}}`,
			wantKeys: []string{"server.timeout"},
			hitKey:   "server.timeout",
			missKey:  "server.host",
			hitEnv:   "SERVER_TIMEOUT",
			missEnv:  "DATABASE_POOL",
		},
		{
			name:     "json_type_change",
			path:     "config/app.json",
			base:     `{"retries":1,"other":"x"}`,
			head:     `{"retries":"1","other":"x"}`,
			wantKeys: []string{"retries"},
			hitKey:   "retries",
			missKey:  "other",
		},
		{
			name:     "yaml",
			path:     "config/app.yaml",
			base:     "server:\n  timeout: 10\n  host: a\ndatabase:\n  pool: 5\n",
			head:     "server:\n  timeout: 25\n  host: a\ndatabase:\n  pool: 5\n",
			wantKeys: []string{"server.timeout"},
			hitKey:   "server",
			missKey:  "server.host",
			hitEnv:   "SERVER_TIMEOUT",
			missEnv:  "SERVER_HOST",
		},
		{
			name:     "toml",
			path:     "config/app.toml",
			base:     "[server]\ntimeout = 10\n[database]\npool = 5\n",
			head:     "[server]\ntimeout = 20\n[database]\npool = 5\n",
			wantKeys: []string{"server.timeout"},
			hitKey:   "server.timeout",
			missKey:  "database.pool",
		},
		{
			name:     "ini",
			path:     "config/app.ini",
			base:     "[server]\ntimeout = 10\n[db]\nurl = pg\n",
			head:     "[server]\ntimeout = 15\n[db]\nurl = pg\n",
			wantKeys: []string{"server.timeout"},
			hitKey:   "server.timeout",
			missKey:  "db.url",
		},
		{
			name:     "properties",
			path:     "config/app.properties",
			base:     "server.timeout=10\ndb.pool: 5\n",
			head:     "server.timeout=99\ndb.pool: 5\n",
			wantKeys: []string{"server.timeout"},
			hitKey:   "server.timeout",
			missKey:  "db.pool",
		},
		{
			name:     "dotenv",
			path:     ".env",
			base:     "# comment\nexport TIMEOUT=10\nDB_URL='postgres://a'\n",
			head:     "export TIMEOUT=30\nDB_URL='postgres://a'\n",
			wantKeys: []string{"TIMEOUT"},
			hitKey:   "TIMEOUT",
			missKey:  "DB_URL",
			hitEnv:   "TIMEOUT",
			missEnv:  "DB_URL",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Diff(tc.path, []byte(tc.base), []byte(tc.head))
			if err != nil {
				t.Fatalf("Diff: %v", err)
			}
			if !slices.Equal(d.ChangedKeys, tc.wantKeys) {
				t.Fatalf("ChangedKeys = %v, want %v", d.ChangedKeys, tc.wantKeys)
			}
			if keep, _ := Match(tc.path, d.ChangedKeys, nil, []string{tc.hitKey}, false); !keep {
				t.Errorf("expected configKey %q to match %v", tc.hitKey, d.ChangedKeys)
			}
			if keep, why := Match(tc.path, d.ChangedKeys, nil, []string{tc.missKey}, false); keep {
				t.Errorf("expected sibling/unrelated configKey %q to NOT match %v (got %q)", tc.missKey, d.ChangedKeys, why)
			}
			if tc.hitEnv != "" {
				if keep, _ := Match(tc.path, d.ChangedKeys, []string{tc.hitEnv}, nil, false); !keep {
					t.Errorf("expected envKey %q to match %v", tc.hitEnv, d.ChangedKeys)
				}
			}
			if tc.missEnv != "" {
				if keep, why := Match(tc.path, d.ChangedKeys, []string{tc.missEnv}, nil, false); keep {
					t.Errorf("expected envKey %q to NOT match %v (got %q)", tc.missEnv, d.ChangedKeys, why)
				}
			}
		})
	}
}

func TestParseFailClosedErrors(t *testing.T) {
	bad := []struct {
		name string
		path string
		body string
	}{
		{"json_syntax", "a.json", `{"a":`},
		{"json_trailing", "a.json", `{"a":1}{"b":2}`},
		{"json_array_root", "a.json", `[1,2,3]`},
		{"yaml_syntax", "a.yaml", "a: [unclosed"},
		{"yaml_multidoc", "a.yaml", "a: 1\n---\nb: 2\n"},
		{"yaml_alias", "a.yaml", "base: &b\n  x: 1\ncopy: *b\n"},
		{"yaml_merge", "a.yaml", "a:\n  <<: {x: 1}\n"},
		{"yaml_custom_tag", "a.yaml", "a: !include other.yaml\n"},
		{"yaml_dup_key", "a.yaml", "a: 1\na: 2\n"},
		{"toml_syntax", "a.toml", "[broken\nx = 1"},
		{"ini_unclosed_section", "a.ini", "[server\nx = 1"},
		{"ini_no_eq", "a.ini", "not_a_kv_line\n"},
		{"ini_interpolation", "a.ini", "[s]\na = ${other}\n"},
		{"ini_py_interp", "a.ini", "[s]\na = %(other)s\n"},
		{"props_interp", "a.properties", "a=${b}\n"},
		{"env_unclosed_quote", ".env", `A="hello`},
		{"env_var_expansion", ".env", `A=$OTHER`},
		{"env_brace_expansion", ".env", `A="${OTHER}"`},
		{"env_cmd_sub", ".env", `A=$(whoami)`},
		{"env_backtick", ".env", "A=`id`"},
		{"env_invalid_key", ".env", "1BAD=x\n"},
		{"env_dup_key", ".env", "A=1\nA=2\n"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.path, []byte(tc.body)); err == nil {
				t.Fatalf("Parse(%s) succeeded on invalid/unsafe input %q, want error (fail-closed)", tc.path, tc.body)
			}
		})
	}
}

func TestMatchFailClosedGuards(t *testing.T) {
	delta := []string{"server.timeout"}

	// WildcardEnv always keeps even when tracked keys do not overlap.
	if keep, why := Match("config/app.yaml", delta, []string{"OTHER"}, []string{"db.pool"}, true); !keep || !strings.Contains(why, "wildcard") {
		t.Fatalf("WildcardEnv=true must fail closed, got keep=%v why=%q", keep, why)
	}

	// Untraced unit (no EnvKeys and no ConfigKeys) always keeps.
	if keep, why := Match("config/app.yaml", delta, nil, nil, false); !keep || !strings.Contains(why, "no tracked") {
		t.Fatalf("empty tracked keys must fail closed, got keep=%v why=%q", keep, why)
	}

	// Empty delta always keeps.
	if keep, _ := Match("config/app.yaml", nil, []string{"OTHER"}, nil, false); !keep {
		t.Fatalf("empty delta must fail closed")
	}

	// Scoped key matches only its own config path.
	if keep, _ := Match("config/app.yaml", delta, nil, []string{"config/other.yaml:server.timeout"}, false); keep {
		t.Fatalf("scoped key for another file should not match")
	}
	if keep, _ := Match("config/app.yaml", delta, nil, []string{"config/app.yaml:server.timeout"}, false); !keep {
		t.Fatalf("scoped key for same file must match")
	}
}
