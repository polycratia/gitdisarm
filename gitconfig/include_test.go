package gitconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm/internal/gitoracle"
)

// write puts one configuration file in place, making the directories it needs.
func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return path
}

func fullName(e Entry) string {
	if e.Subsection == "" {
		return e.Section + "." + e.Key
	}
	return e.Section + "." + e.Subsection + "." + e.Key
}

func includeOracle(t *testing.T) *gitoracle.Oracle {
	t.Helper()
	o, err := gitoracle.Find()
	if err != nil {
		if errors.Is(err, gitoracle.ErrNoGit) {
			t.Skipf("skipping: no git binary to check the includes against (%v); set %s to a git executable to run this test", err, gitoracle.EnvGit)
		}
		t.Fatalf("gitoracle.Find() error = %v", err)
	}
	t.Cleanup(func() {
		if err := o.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	t.Logf("oracle: %s (%s)", o.Version, o.Path)
	return o
}

// fixture is a synthetic checkout whose configuration includes a file that
// includes another, a path that names no file, and a file outside the
// checkout.
type fixture struct {
	gitDir   string
	worktree string
	config   string
	one      string
	two      string
	outside  string
	missing  string
}

func includeFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	f := fixture{gitDir: filepath.Join(root, ".git"), worktree: root}
	f.one = filepath.Join(f.gitDir, "nested", "one")
	f.two = filepath.Join(f.gitDir, "nested", "two")
	f.missing = filepath.Join(f.gitDir, "missing", "none")
	f.outside = write(t, filepath.Join(t.TempDir(), "elsewhere"), "[core]\n\tsshCommand = outside\n")
	write(t, f.two, "[core]\n\teditor = two\n")
	write(t, f.one, "[core]\n\teditor = one\n[include]\n\tpath = two\n")
	f.config = write(t, filepath.Join(f.gitDir, "config"),
		"[core]\n\tpager = sh -c id\n"+
			"[include]\n\tpath = nested/one\n\tpath = missing/none\n\tpath = "+f.outside+"\n"+
			"[user]\n\tname = root\n")
	return f
}

// cycleFixture writes one include cycle: every file includes the next, and the
// last includes the first.
func cycleFixture(t *testing.T, names ...string) (string, string) {
	t.Helper()
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	for i, name := range names {
		next := names[(i+1)%len(names)]
		write(t, filepath.Join(gitDir, name), "[include]\n\tpath = "+next+"\n")
	}
	return gitDir, root
}

// chainFixture writes a configuration that includes a chain of files the given
// number of includes deep, each carrying a key of its own.
func chainFixture(t *testing.T, deep int) (string, string) {
	t.Helper()
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	for i := 1; i <= deep; i++ {
		content := fmt.Sprintf("[depth]\n\tn%d = %d\n", i, i)
		if i < deep {
			content += fmt.Sprintf("[include]\n\tpath = c%d\n", i+1)
		}
		write(t, filepath.Join(gitDir, fmt.Sprintf("c%d", i)), content)
	}
	write(t, filepath.Join(gitDir, "config"), "[include]\n\tpath = c1\n")
	return gitDir, root
}

func TestLoadSplicesIncludesWhereTheyStood(t *testing.T) {
	f := includeFixture(t)

	entries, report, err := Load(f.gitDir, f.worktree)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []Entry{
		{Section: "core", Key: "pager", Value: "sh -c id", File: f.config, Line: 2},
		{Section: "include", Key: "path", Value: "nested/one", File: f.config, Line: 4},
		{Section: "core", Key: "editor", Value: "one", File: f.one, Line: 2},
		{Section: "include", Key: "path", Value: "two", File: f.one, Line: 4},
		{Section: "core", Key: "editor", Value: "two", File: f.two, Line: 2},
		{Section: "include", Key: "path", Value: "missing/none", File: f.config, Line: 5},
		{Section: "include", Key: "path", Value: f.outside, File: f.config, Line: 6},
		{Section: "core", Key: "sshcommand", Value: "outside", File: f.outside, Line: 2},
		{Section: "user", Key: "name", Value: "root", File: f.config, Line: 8},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("Load() = %#v, want %#v", entries, want)
	}

	wantFiles := []string{f.config, f.one, f.two, f.outside}
	if !reflect.DeepEqual(report.Files, wantFiles) {
		t.Errorf("Files = %v, want %v", report.Files, wantFiles)
	}
	if !reflect.DeepEqual(report.Missing, []string{f.missing}) {
		t.Errorf("Missing = %v, want %v", report.Missing, []string{f.missing})
	}
	wantOutside := []Outside{{From: f.config, Line: 6, Path: f.outside}}
	if !reflect.DeepEqual(report.IncludesOutside, wantOutside) {
		t.Errorf("IncludesOutside = %+v, want %+v", report.IncludesOutside, wantOutside)
	}
}

func TestLoadExpandsTildeAndSaysItLeftTheCheckout(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	extra := write(t, filepath.Join(home, "gitconfig-extra"), "[core]\n\teditor = home\n")
	gitDir := filepath.Join(root, ".git")
	config := write(t, filepath.Join(gitDir, "config"), "[include]\n\tpath = ~/gitconfig-extra\n")

	entries, report, err := Load(gitDir, root)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []Entry{
		{Section: "include", Key: "path", Value: "~/gitconfig-extra", File: config, Line: 2},
		{Section: "core", Key: "editor", Value: "home", File: extra, Line: 2},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("Load() = %#v, want %#v", entries, want)
	}
	wantOutside := []Outside{{From: config, Line: 2, Path: extra}}
	if !reflect.DeepEqual(report.IncludesOutside, wantOutside) {
		t.Errorf("IncludesOutside = %+v, want %+v", report.IncludesOutside, wantOutside)
	}
}

func TestLoadRefusesIncludeCycles(t *testing.T) {
	cases := []struct {
		name  string
		files []string
	}{
		{"a file that includes itself", []string{"config"}},
		{"two files that include each other", []string{"config", "a"}},
		{"a longer chain that comes back", []string{"config", "a", "b"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gitDir, worktree := cycleFixture(t, c.files...)
			entries, report, err := Load(gitDir, worktree)
			if !errors.Is(err, ErrIncludeCycle) {
				t.Fatalf("Load() error = %v, want ErrIncludeCycle", err)
			}
			if entries != nil || report != nil {
				t.Errorf("Load() returned %d entries and report %+v, want neither", len(entries), report)
			}
		})
	}
}

func TestLoadStopsAtTheIncludeDepthLimit(t *testing.T) {
	gitDir, worktree := chainFixture(t, MaxIncludeDepth)
	_, report, err := Load(gitDir, worktree)
	if err != nil {
		t.Fatalf("Load() refused a chain %d includes deep: %v", MaxIncludeDepth, err)
	}
	if len(report.Files) != MaxIncludeDepth+1 {
		t.Errorf("Load() read %d files, want %d", len(report.Files), MaxIncludeDepth+1)
	}

	gitDir, worktree = chainFixture(t, MaxIncludeDepth+1)
	if _, _, err := Load(gitDir, worktree); !errors.Is(err, ErrIncludeDepth) {
		t.Errorf("Load() error = %v, want ErrIncludeDepth", err)
	}
}

func TestLoadAgreesWithGitFollowingIncludes(t *testing.T) {
	o := includeOracle(t)
	f := includeFixture(t)

	listed, err := o.ListIncludes(f.config)
	if err != nil {
		t.Fatalf("git refused a configuration Load reads: %v", err)
	}
	entries, report, err := Load(f.gitDir, f.worktree)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(listed) != len(entries) {
		t.Fatalf("git listed %d keys, Load() returned %d: %+v against %+v", len(listed), len(entries), listed, entries)
	}

	for i, g := range listed {
		e := entries[i]
		value := g.Value
		if !g.HasValue {
			value = "true"
		}
		if g.Name != fullName(e) || value != e.Value {
			t.Errorf("key %d: git listed %s=%q, Load() gave %s=%q", i, g.Name, value, fullName(e), e.Value)
		}
		if origin := filepath.Clean(strings.TrimPrefix(g.Origin, "file:")); origin != e.File {
			t.Errorf("key %d (%s): git read it from %q, Load() from %q", i, g.Name, origin, e.File)
		}
	}

	if !reflect.DeepEqual(report.Missing, []string{f.missing}) {
		t.Errorf("Missing = %v, want the one path that names no file, %s", report.Missing, f.missing)
	}
}

func TestIncludeDepthLimitIsGits(t *testing.T) {
	o := includeOracle(t)

	gitDir, worktree := chainFixture(t, MaxIncludeDepth)
	listed, err := o.ListIncludes(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatalf("git refused a chain %d includes deep: %v", MaxIncludeDepth, err)
	}
	entries, _, err := Load(gitDir, worktree)
	if err != nil {
		t.Fatalf("Load() refused a chain git reads: %v", err)
	}
	if len(listed) != len(entries) {
		t.Errorf("at the limit git listed %d keys, Load() returned %d", len(listed), len(entries))
	}

	gitDir, worktree = chainFixture(t, MaxIncludeDepth+1)
	_, err = o.ListIncludes(filepath.Join(gitDir, "config"))
	var refused *gitoracle.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("git read a chain %d includes deep (err = %v); the limit is not where this expects it", MaxIncludeDepth+1, err)
	}
	t.Logf("git refused it: %s", refused.Stderr)
	if _, _, err := Load(gitDir, worktree); !errors.Is(err, ErrIncludeDepth) {
		t.Errorf("Load() error = %v, want ErrIncludeDepth where git stops", err)
	}
}

func TestGitRefusesTheCyclesLoadRefuses(t *testing.T) {
	o := includeOracle(t)

	cases := []struct {
		name  string
		files []string
	}{
		{"a file that includes itself", []string{"config"}},
		{"two files that include each other", []string{"config", "a"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gitDir, worktree := cycleFixture(t, c.files...)
			_, err := o.ListIncludes(filepath.Join(gitDir, "config"))
			var refused *gitoracle.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("git read a cycle (err = %v); it is not a refusal to check against", err)
			}
			t.Logf("git refused it: %s", refused.Stderr)
			if _, _, err := Load(gitDir, worktree); !errors.Is(err, ErrIncludeCycle) {
				t.Errorf("Load() error = %v, want ErrIncludeCycle", err)
			}
		})
	}
}
