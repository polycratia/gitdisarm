package gitdisarm_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm"
	"github.com/polycratia/gitdisarm/repo"
)

const plainConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// gitDir writes what git looks for in a repository, with the configuration
// given.
func gitDir(t *testing.T, dir, config string) {
	t.Helper()
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
	}
	write(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n", 0o644)
	write(t, filepath.Join(dir, "config"), config, 0o644)
}

func inspect(t *testing.T, dir string, want gitdisarm.Verdict) gitdisarm.Report {
	t.Helper()
	r, err := gitdisarm.Inspect(dir)
	if err != nil {
		t.Fatalf("Inspect() error = %v", err)
	}
	if r.Verdict != want {
		t.Fatalf("Inspect() verdict = %q, want %q: %+v", r.Verdict, want, r)
	}
	return r
}

func finding(t *testing.T, r gitdisarm.Report, key string) gitdisarm.Finding {
	t.Helper()
	for _, f := range r.Findings {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("no finding for %s in %+v", key, r.Findings)
	return gitdisarm.Finding{}
}

func TestInspectTrusted(t *testing.T) {
	root := t.TempDir()
	gitDir(t, filepath.Join(root, ".git"), plainConfig)
	write(t, filepath.Join(root, ".git", "hooks", "pre-commit.sample"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(root, "a.txt"), "a\n", 0o644)

	r := inspect(t, root, gitdisarm.Trusted)
	if len(r.Findings) != 0 || len(r.Problems) != 0 {
		t.Errorf("Inspect() = %+v, want no findings and no problems", r)
	}
	if len(r.Undecided) == 0 {
		t.Error("Inspect() hid the keys the catalog does not decide")
	}
}

func TestInspectArmedByDriversAndHooks(t *testing.T) {
	root := t.TempDir()
	gitDir(t, filepath.Join(root, ".git"),
		"[filter \"payload\"]\n\tclean = sh -c id\n[filter \"idle\"]\n\tclean = sh -c id\n")
	write(t, filepath.Join(root, ".git", "hooks", "pre-commit"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(root, ".gitattributes"), "*.bin filter=payload\n", 0o644)
	write(t, filepath.Join(root, "a.bin"), "a\n", 0o644)
	write(t, filepath.Join(root, "a.txt"), "a\n", 0o644)

	r := inspect(t, root, gitdisarm.Armed)
	if len(r.Findings) != 3 {
		t.Errorf("Inspect() found %d programs, want 3: %+v", len(r.Findings), r.Findings)
	}

	bound := finding(t, r, "filter.payload.clean")
	if bound.Line != 2 || bound.Value != "sh -c id" || bound.Disarm == "" {
		t.Errorf("bound driver = %+v, want its value, line 2 and an override", bound)
	}
	if len(bound.Files) != 1 || filepath.Base(bound.Files[0]) != "a.bin" {
		t.Errorf("bound driver files = %v, want a.bin alone", bound.Files)
	}
	if idle := finding(t, r, "filter.idle.clean"); len(idle.Files) != 0 {
		t.Errorf("unbound driver files = %v, want none", idle.Files)
	}
	if hook := finding(t, r, "hooks/pre-commit"); filepath.Base(hook.File) != "pre-commit" {
		t.Errorf("hook file = %q, want the hook itself", hook.File)
	}
}

func TestInspectArmedByEmbeddedBare(t *testing.T) {
	root := t.TempDir()
	gitDir(t, filepath.Join(root, ".git"), plainConfig)
	gitDir(t, filepath.Join(root, "vendor", "payload.git"), "[core]\n\tpager = sh -c id\n")
	gitDir(t, filepath.Join(root, "vendor", "torn.git"), "[core\n")

	r := inspect(t, root, gitdisarm.Armed)
	if len(r.Embedded) != 2 {
		t.Fatalf("Inspect() embedded = %+v, want two repositories", r.Embedded)
	}
	payload, torn := r.Embedded[0], r.Embedded[1]
	if payload.Path != filepath.Join("vendor", "payload.git") || payload.Unread != "" || payload.Disarm != repo.DisarmEmbeddedBare {
		t.Errorf("embedded repository = %+v", payload)
	}
	if torn.Unread == "" {
		t.Error("a malformed embedded configuration was not reported as unread")
	}
	if f := finding(t, r, "core.pager"); !strings.Contains(f.File, "payload.git") {
		t.Errorf("core.pager came from %q, want the embedded repository", f.File)
	}
}

func TestInspectUntrusted(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		problem string
	}{
		{"malformed configuration", "[core\n", "invalid section header"},
		{"an include", "[include]\n\tpath = absent.inc\n", "include.path"},
		{"a configuration that was not read", "[extensions]\n\tworktreeConfig = true\n", "config.worktree"},
		{"a hook named in configuration", "[hook \"x\"]\n\tcommand = sh -c id\n", "hook.x.command"},
		{"a proxy command", "[core]\n\tgitProxy = sh\n", "core.gitproxy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			gitDir(t, filepath.Join(root, ".git"), c.config)

			r := inspect(t, root, gitdisarm.Untrusted)
			if got := strings.Join(r.Problems, "\n"); !strings.Contains(got, c.problem) {
				t.Errorf("Inspect() problems = %q, want them to name %q", got, c.problem)
			}
		})
	}
}

func TestInspectUntrustedWhenThePointerEscapes(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git"), "gitdir: ../elsewhere\n", 0o644)
	gitDir(t, filepath.Join(root, "payload.git"), plainConfig)

	r := inspect(t, root, gitdisarm.Untrusted)
	if got := strings.Join(r.Problems, "\n"); !strings.Contains(got, repo.ErrEscapesCheckout.Error()) {
		t.Errorf("Inspect() problems = %q, want the escape", got)
	}
	if len(r.Embedded) != 1 {
		t.Errorf("Inspect() embedded = %+v, want the tree walked all the same", r.Embedded)
	}
}

func TestInspectRefusesWhatIsNoDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, "", 0o644)
	for _, path := range []string{file, file + "-absent"} {
		if _, err := gitdisarm.Inspect(path); err == nil {
			t.Errorf("Inspect(%s) returned no error", path)
		}
	}
}

func TestVerdictExitCodes(t *testing.T) {
	for verdict, want := range map[gitdisarm.Verdict]int{
		gitdisarm.Trusted:   0,
		gitdisarm.Armed:     1,
		gitdisarm.Untrusted: 2,
		"":                  2,
	} {
		if got := verdict.ExitCode(); got != want {
			t.Errorf("Verdict(%q).ExitCode() = %d, want %d", verdict, got, want)
		}
	}
}
