package rustdyn

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEffectiveRustflags(t *testing.T) {
	const host = "x86_64-unknown-linux-gnu"
	writeCfg := func(t *testing.T, dir, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, ".cargo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".cargo", "config.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// setup returns a repo dir (with a crate dir under it) and a CARGO_HOME, both with the given config bodies ("" = none).
	setup := func(t *testing.T, home, repo, crate string) (string, []string) {
		t.Helper()
		base := t.TempDir()
		h := filepath.Join(base, "cargo-home")
		r := filepath.Join(base, "repo")
		c := filepath.Join(r, "crates", "a")
		if err := os.MkdirAll(c, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(h, 0o755); err != nil {
			t.Fatal(err)
		}
		if home != "" {
			if err := os.WriteFile(filepath.Join(h, "config.toml"), []byte(home), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if repo != "" {
			writeCfg(t, r, repo)
		}
		if crate != "" {
			writeCfg(t, c, crate)
		}
		return c, []string{"CARGO_HOME=" + h}
	}

	cases := []struct {
		name              string
		home, repo, crate string
		env, args         []string
		want              []string
		refuse            string // substring of why
	}{
		{name: "none", want: nil},
		{name: "encoded set empty wins over config", repo: "[build]\nrustflags = [\"--cfg\", \"x\"]\n",
			env: []string{"CARGO_ENCODED_RUSTFLAGS="}, want: nil},
		{name: "encoded", env: []string{"CARGO_ENCODED_RUSTFLAGS=--cfg\x1fa b"}, want: []string{"--cfg", "a b"}},
		{name: "RUSTFLAGS wins over config", repo: "[build]\nrustflags = [\"--cfg\", \"x\"]\n",
			env: []string{"RUSTFLAGS=-D warnings"}, want: []string{"-D", "warnings"}},
		{name: "build.rustflags joined, home first then outer to inner",
			home: "[build]\nrustflags = [\"--cfg\", \"home\"]\n", repo: "[build]\nrustflags = [\"--cfg\", \"repo\"]\n",
			crate: "[build]\nrustflags = [\"--cfg\", \"crate\"]\n",
			want:  []string{"--cfg", "home", "--cfg", "repo", "--cfg", "crate"}},
		{name: "env after files, --config last", repo: "[build]\nrustflags = [\"--cfg\", \"repo\"]\n",
			env:  []string{"CARGO_BUILD_RUSTFLAGS=--cfg env"},
			args: []string{"--config", `build.rustflags=["--cfg","cli"]`},
			want: []string{"--cfg", "repo", "--cfg", "env", "--cfg", "cli"}},
		{name: "matching target table replaces build",
			repo: "[build]\nrustflags = [\"--cfg\", \"build\"]\n[target.x86_64-unknown-linux-gnu]\nrustflags = [\"--cfg\", \"tgt\"]\n",
			want: []string{"--cfg", "tgt"}},
		{name: "other target's table leaves build",
			repo: "[build]\nrustflags = [\"--cfg\", \"build\"]\n[target.aarch64-apple-darwin]\nrustflags = [\"--cfg\", \"mac\"]\n",
			want: []string{"--cfg", "build"}},
		{name: "--target picks the table", args: []string{"--target", "aarch64-apple-darwin"},
			repo: "[build]\nrustflags = [\"--cfg\", \"build\"]\n[target.aarch64-apple-darwin]\nrustflags = [\"--cfg\", \"mac\"]\n",
			want: []string{"--cfg", "mac"}},
		{name: "env target flags", env: []string{"CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_RUSTFLAGS=--cfg t"},
			repo: "[build]\nrustflags = [\"--cfg\", \"build\"]\n", want: []string{"--cfg", "t"}},
		{name: "string alone", repo: "[build]\nrustflags = \"--cfg tokio_unstable\"\n", want: []string{"--cfg", "tokio_unstable"}},
		{name: "string merged refused", repo: "[build]\nrustflags = \"--cfg a\"\n", home: "[build]\nrustflags = [\"--cfg\", \"b\"]\n",
			refuse: "is a string"},
		{name: "cfg target refused", home: "[target.'cfg(unix)']\nrustflags = [\"--cfg\", \"u\"]\n", refuse: "cfg(unix)"},
		{name: "--config file refused", args: []string{"--config", "extra.toml"}, refuse: "names a file"},
		{name: "unreadable config refused", repo: "[build\nrustflags = 1", refuse: "cargo configuration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, env := setup(t, tc.home, tc.repo, tc.crate)
			got, why := effectiveRustflags(append(env, tc.env...), dir, tc.args, host)
			if tc.refuse != "" {
				if !strings.Contains(why, tc.refuse) {
					t.Fatalf("why = %q, want it to mention %q (flags %q)", why, tc.refuse, got)
				}
				return
			}
			if why != "" {
				t.Fatalf("refused: %s", why)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("flags = %q, want %q", got, tc.want)
			}
		})
	}
}

// The recording build gets the project's rustflags plus instrument-coverage in CARGO_ENCODED_RUSTFLAGS, and RUSTFLAGS is
// removed (it would be ignored anyway).
func TestCoverageEnvKeepsConfigRustflags(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".cargo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".cargo", "config.toml"), []byte("[build]\nrustflags = [\"--cfg\", \"tokio_unstable\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env, why := coverageEnv([]string{"CARGO_HOME=" + t.TempDir(), "PATH=/bin"}, dir, nil, "x86_64-unknown-linux-gnu")
	if why != "" {
		t.Fatal(why)
	}
	want := "CARGO_ENCODED_RUSTFLAGS=--cfg\x1ftokio_unstable\x1f-C\x1finstrument-coverage"
	if !slices.Contains(env, want) {
		t.Fatalf("env = %q, want %q", env, want)
	}
	if why := CheckRustflags(dir, []string{"CARGO_HOME=" + t.TempDir(), "CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_RUSTFLAGS=-Cfoo"}, []string{"--config=extra.toml"}, "x86_64-unknown-linux-gnu"); !strings.Contains(why, "the project's rustflags") {
		t.Fatalf("CheckRustflags = %q", why)
	}
}
