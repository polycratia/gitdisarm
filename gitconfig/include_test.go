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

// appendTo adds to a file that is already there, so that a configuration git
// itself wrote keeps what it says.
func appendTo(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("OpenFile() error = %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString() error = %v", err)
	}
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

// condition is one includeIf condition a fixture asks: the condition as it
// stands in the file, the file it pulls in, the key that file carries, and
// whether it holds for the checkout.
type condition struct {
	cond  string
	path  string
	key   string
	holds bool
}

// conditions are the includeIf conditions asked of a checkout at root sitting
// on the given branch: one of every kind this reader decides, including two
// that differ only in case, one naming another directory, and one pattern
// relative to the file that carries it.
func conditions(root, branch string) (main, inc []condition) {
	real := realPath(root)
	main = []condition{
		{cond: "gitdir:" + real + "/", path: "by-gitdir", key: "bygitdir", holds: true},
		{cond: "gitdir:" + filepath.Base(real) + "/", path: "by-relative", key: "byrelative", holds: true},
		{cond: "gitdir:" + strings.ToUpper(real) + "/", path: "by-case", key: "bycase", holds: false},
		{cond: "gitdir/i:" + strings.ToUpper(real) + "/", path: "by-icase", key: "byicase", holds: true},
		{cond: "gitdir:" + filepath.Join(real, "elsewhere") + "/", path: "by-elsewhere", key: "byelsewhere", holds: false},
		{cond: "onbranch:main", path: "on-main", key: "onmain", holds: branch == "main"},
		{cond: "onbranch:feature/", path: "on-feature", key: "onfeature", holds: strings.HasPrefix(branch, "feature/")},
	}
	// A pattern beginning with ./ stands for the directory of the file that
	// carried it, which is the work tree here, and so holds for its .git.
	inc = []condition{{cond: "gitdir:./", path: ".git/by-dot", key: "bydot", holds: true}}
	return main, inc
}

// writeConditions puts every file the conditions pull in in place, together
// with the file carrying the relative condition, and returns the text the
// repository's own configuration has to carry.
func writeConditions(t *testing.T, root string, main, inc []condition) string {
	t.Helper()
	gitDir := filepath.Join(root, ".git")
	var config, relative strings.Builder
	config.WriteString("[core]\n\tpager = sh -c id\n")
	for _, c := range main {
		config.WriteString("[includeIf \"" + c.cond + "\"]\n\tpath = " + c.path + "\n")
		write(t, filepath.Join(gitDir, c.path), "[cond]\n\t"+c.key+" = yes\n")
	}
	config.WriteString("[include]\n\tpath = ../cond.inc\n")
	for _, c := range inc {
		relative.WriteString("[includeIf \"" + c.cond + "\"]\n\tpath = " + c.path + "\n")
		write(t, filepath.Join(root, filepath.FromSlash(c.path)), "[cond]\n\t"+c.key+" = yes\n")
	}
	write(t, filepath.Join(root, "cond.inc"), relative.String())
	return config.String()
}

// assertConditions requires Load to have pulled in exactly the files whose
// conditions hold for the checkout.
func assertConditions(t *testing.T, gitDir, worktree string, groups ...[]condition) {
	t.Helper()
	entries, _, err := Load(gitDir, worktree)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		if e.Section == "cond" {
			got[e.Key] = true
		}
	}
	for _, g := range groups {
		for _, c := range g {
			if got[c.key] != c.holds {
				t.Errorf("includeIf %q: cond.%s read = %t, want %t", c.cond, c.key, got[c.key], c.holds)
			}
		}
	}
}

// origin is the file git reported a key came from; git spells a repository's
// own configuration relative to the directory it ran in.
func origin(dir, shown string) string {
	path := strings.TrimPrefix(shown, "file:")
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

// sameFile reports whether two paths name one file, so that an origin spelled
// differently is still the file Load read.
func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

func gitKeys(listed []gitoracle.Entry) string {
	var names []string
	for _, g := range listed {
		names = append(names, g.Name)
	}
	return strings.Join(names, " ")
}

func loadKeys(entries []Entry) string {
	var names []string
	for _, e := range entries {
		names = append(names, fullName(e))
	}
	return strings.Join(names, " ")
}

// sameAsGit requires Load to return exactly the keys git lists for the
// repository's own configuration with its includes followed, in git's order
// and each from the file git read it from.
func sameAsGit(t *testing.T, o *gitoracle.Oracle, root, gitDir string) {
	t.Helper()
	listed, err := o.ListLocal(root)
	if err != nil {
		t.Fatalf("git refused a configuration Load reads: %v", err)
	}
	entries, _, err := Load(gitDir, root)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(listed) != len(entries) {
		t.Fatalf("git listed %d keys, Load() returned %d:\n git: %s\nLoad: %s",
			len(listed), len(entries), gitKeys(listed), loadKeys(entries))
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
		if !sameFile(origin(root, g.Origin), e.File) {
			t.Errorf("key %d (%s): git read it from %q, Load() from %q", i, g.Name, g.Origin, e.File)
		}
	}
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

func TestLoadDecidesIncludeIfForThisCheckout(t *testing.T) {
	root := filepath.Join(t.TempDir(), "conditional-checkout")
	gitDir := filepath.Join(root, ".git")
	main, inc := conditions(root, "main")
	write(t, filepath.Join(gitDir, "config"), writeConditions(t, root, main, inc))
	write(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")

	assertConditions(t, gitDir, root, main, inc)

	// The same configuration decides differently once HEAD names another
	// branch, which is all a branch switch leaves behind for this question.
	write(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/feature/x\n")
	main, inc = conditions(root, "feature/x")
	assertConditions(t, gitDir, root, main, inc)

	// A detached HEAD is on no branch at all.
	write(t, filepath.Join(gitDir, "HEAD"), strings.Repeat("ab", 20)+"\n")
	main, inc = conditions(root, "")
	assertConditions(t, gitDir, root, main, inc)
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

func TestLoadAgreesWithGitDecidingConditions(t *testing.T) {
	o := includeOracle(t)

	root := filepath.Join(t.TempDir(), "conditional-checkout")
	gitDir := filepath.Join(root, ".git")
	if _, err := o.In(filepath.Dir(root), "init", root); err != nil {
		t.Fatalf("git init error = %v", err)
	}
	// The branch a fresh repository starts on is the binary's to choose, and
	// these conditions name one.
	if _, err := o.In(root, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		t.Fatalf("git symbolic-ref error = %v", err)
	}
	if _, err := o.In(root, "-c", "user.name=gitdisarm", "-c", "user.email=gitdisarm@example.invalid",
		"commit", "--allow-empty", "-m", "one"); err != nil {
		t.Fatalf("git commit error = %v", err)
	}

	main, inc := conditions(root, "main")
	appendTo(t, filepath.Join(gitDir, "config"), writeConditions(t, root, main, inc))

	sameAsGit(t, o, root, gitDir)
	assertConditions(t, gitDir, root, main, inc)

	if _, err := o.In(root, "checkout", "-b", "feature/x"); err != nil {
		t.Fatalf("git checkout -b error = %v", err)
	}
	main, inc = conditions(root, "feature/x")
	sameAsGit(t, o, root, gitDir)
	assertConditions(t, gitDir, root, main, inc)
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
