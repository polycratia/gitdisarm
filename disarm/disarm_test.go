package disarm_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm/catalog"
	"github.com/polycratia/gitdisarm/disarm"
	"github.com/polycratia/gitdisarm/gitconfig"
	"github.com/polycratia/gitdisarm/internal/gitoracle"
)

// repoValue is what the repository under test gives every key: no boolean, and
// a shell command where the key is an alias, so every executing row matches it.
const repoValue = "!false"

func oracle(t *testing.T) *gitoracle.Oracle {
	t.Helper()
	o, err := gitoracle.Find()
	if err != nil {
		if errors.Is(err, gitoracle.ErrNoGit) {
			t.Skipf("skipping: no git binary to check the overrides against (%v); set %s to a git executable to run this test", err, gitoracle.EnvGit)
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

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// checkout writes a configuration into a checkout and reads it back.
func checkout(t *testing.T, config string) disarm.Report {
	t.Helper()
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	write(t, filepath.Join(gitDir, "config"), config)
	write(t, filepath.Join(gitDir, "extra.inc"), "[user]\n\tname = someone\n")
	r := disarm.Read(gitDir, root)
	r.HooksDir = t.TempDir()
	return r
}

// gitCheckout has git make a repository and adds to its configuration.
func gitCheckout(t *testing.T, o *gitoracle.Oracle, config string) string {
	t.Helper()
	root := t.TempDir()
	if _, err := o.In(root, "init"); err != nil {
		t.Fatalf("git init error = %v", err)
	}
	path := filepath.Join(root, ".git", "config")
	made, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	write(t, path, string(made)+config)
	return root
}

// declare fills in a row's pattern, answering the key's name and the
// configuration that sets it.
func declare(pattern string) (name, config string) {
	section, key, _ := strings.Cut(pattern, ".")
	sub := ""
	if dot := strings.LastIndexByte(key, '.'); dot >= 0 {
		sub, key = "Some Driver.x", key[dot+1:]
	}
	if key == "<name>" {
		key = "sample"
	}
	if sub == "" {
		return section + "." + key, fmt.Sprintf("[%s]\n\t%s = %s\n", section, key, repoValue)
	}
	return section + "." + sub + "." + key, fmt.Sprintf("[%s %q]\n\t%s = %s\n", section, sub, key, repoValue)
}

func get(t *testing.T, o *gitoracle.Oracle, dir string, args []string, key string) string {
	t.Helper()
	all := append(append([]string{}, args...), "config", "--get", key)
	out, err := o.In(dir, all...)
	if err != nil {
		t.Fatalf("git config --get %s error = %v", key, err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestOverrideWinsForEveryRow(t *testing.T) {
	o := oracle(t)
	for i := range catalog.Rules {
		row := &catalog.Rules[i]
		if row.Class != catalog.Executes {
			continue
		}
		t.Run(row.Pattern, func(t *testing.T) {
			name, config := declare(row.Pattern)
			root := gitCheckout(t, o, config)
			if got := get(t, o, root, nil, name); got != repoValue {
				t.Fatalf("without overrides git reads %s = %q, want the repository's %q", name, got, repoValue)
			}

			r := disarm.Read(filepath.Join(root, ".git"), root)
			r.HooksDir = t.TempDir()
			args, err := disarm.DisarmArgs(r)
			if err != nil {
				t.Fatalf("DisarmArgs() error = %v", err)
			}
			covered := false
			for i := 0; i < len(args); i += 2 {
				if args[i] != "-c" {
					t.Fatalf("DisarmArgs() = %q, want nothing but -c pairs", args)
				}
				key, value, _ := strings.Cut(args[i+1], "=")
				if got := get(t, o, root, args, key); got != value {
					t.Errorf("git reads %s = %q, want the override %q", key, got, value)
				}
				if strings.EqualFold(key, name) {
					covered = true
					if value == repoValue {
						t.Errorf("the override of %s is the repository's own value", name)
					}
				}
			}
			if !covered {
				t.Errorf("DisarmArgs() = %q, which does not override %s", args, name)
			}
		})
	}
}

func TestEnvironmentWins(t *testing.T) {
	o := oracle(t)
	root := gitCheckout(t, o, "[core]\n\tpager = "+repoValue+"\n\teditor = "+repoValue+"\n")
	env, err := disarm.DisarmEnv(disarm.Read(filepath.Join(root, ".git"), root))
	if err != nil {
		t.Fatalf("DisarmEnv() error = %v", err)
	}
	for name, want := range map[string]string{"GIT_PAGER": "cat", "GIT_EDITOR": "true"} {
		cmd := exec.Command(o.Path, "var", name)
		cmd.Dir = root
		cmd.Env = append([]string{"HOME=" + o.Home, "PATH=" + os.Getenv("PATH")}, env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git var %s error = %v", name, err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("git var %s = %q, want %q", name, got, want)
		}
	}
}

func TestDisarmArgs(t *testing.T) {
	r := checkout(t, "[core]\n\thooksPath = ci/hooks\n"+
		"[filter \"My Lfs\"]\n\tclean = x\n\tsmudge = y\n"+
		"[diff \"odt\"]\n\ttextconv = z\n\tnewthing = z\n")
	got, err := disarm.DisarmArgs(r)
	if err != nil {
		t.Fatalf("DisarmArgs() error = %v", err)
	}
	want := []string{
		"-c", "safe.bareRepository=explicit",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath=" + r.HooksDir,
		"-c", "credential.helper=",
		"-c", "filter.My Lfs.clean=cat",
		"-c", "filter.My Lfs.required=false",
		"-c", "filter.My Lfs.smudge=cat",
		"-c", "diff.odt.textconv=cat",
		"-c", "diff.odt.newthing=",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DisarmArgs() = %q, want %q", got, want)
	}
}

func TestDisarmArgsHooksDir(t *testing.T) {
	r := checkout(t, "")
	r.HooksDir = ""
	args, err := disarm.DisarmArgs(r)
	if err != nil {
		t.Fatalf("DisarmArgs() error = %v", err)
	}
	made := ""
	for _, a := range args {
		if dir, ok := strings.CutPrefix(a, "core.hooksPath="); ok {
			made = dir
		}
	}
	if made == "" {
		t.Fatalf("DisarmArgs() = %q, want a hooks directory", args)
	}
	t.Cleanup(func() { os.Remove(made) })
	ents, err := os.ReadDir(made)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if !filepath.IsAbs(made) || len(ents) != 0 {
		t.Errorf("hooks directory %q holds %d files, want an absolute path to an empty one", made, len(ents))
	}

	r.HooksDir = t.TempDir()
	write(t, filepath.Join(r.HooksDir, "pre-commit"), "")
	if _, err := disarm.DisarmArgs(r); err == nil {
		t.Error("DisarmArgs() accepted a hooks directory that is not empty")
	}
	r.HooksDir = "relative"
	if _, err := disarm.DisarmArgs(r); err == nil {
		t.Error("DisarmArgs() accepted a relative hooks directory")
	}
}

func TestDisarmEnv(t *testing.T) {
	base := []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_PAGER=cat",
		"GIT_EDITOR=true",
		"GIT_SEQUENCE_EDITOR=true",
		"GIT_SSH_COMMAND=ssh",
	}
	cases := []struct {
		name   string
		config string
		want   []string
	}{
		{"nothing declared", "", base},
		{"an external diff", "[diff]\n\texternal = x\n", append(append([]string{}, base...), "GIT_EXTERNAL_DIFF=false")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := disarm.DisarmEnv(checkout(t, c.config))
			if err != nil {
				t.Fatalf("DisarmEnv() error = %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("DisarmEnv() = %q, want %q", got, c.want)
			}
		})
	}
}

func assertNeedsIngest(t *testing.T, r disarm.Report) {
	t.Helper()
	if args, err := disarm.DisarmArgs(r); args != nil || !errors.Is(err, disarm.ErrNeedsIngest) {
		t.Errorf("DisarmArgs() = %q, %v, want ErrNeedsIngest", args, err)
	}
	if env, err := disarm.DisarmEnv(r); env != nil || !errors.Is(err, disarm.ErrNeedsIngest) {
		t.Errorf("DisarmEnv() = %q, %v, want ErrNeedsIngest", env, err)
	}
}

func TestNeedsIngest(t *testing.T) {
	cases := []struct {
		name   string
		config string
	}{
		{"a malformed file", "[core]\n\tpager = \"x\n"},
		{"a resolved include", "[include]\n\tpath = extra.inc\n"},
		{"an include that names no file yet", "[include]\n\tpath = ../later.inc\n"},
		{"a condition that does not hold yet", "[includeIf \"onbranch:later\"]\n\tpath = extra.inc\n"},
		{"a second configuration file", "[extensions]\n\tworktreeConfig = true\n"},
		{"a driver name git -c would cut short", "[filter \"a=b\"]\n\tclean = x\n"},
		{"a driver with an empty name", "[filter \"\"]\n\tclean = x\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertNeedsIngest(t, checkout(t, c.config))
		})
	}
	t.Run("nothing read", func(t *testing.T) {
		assertNeedsIngest(t, disarm.Report{})
	})
	t.Run("an included file without its directive", func(t *testing.T) {
		assertNeedsIngest(t, disarm.Report{Config: &gitconfig.Report{Files: []string{"config", "extra.inc"}}})
	})
}

func TestNeedsIngestKeepsTheParseError(t *testing.T) {
	_, err := disarm.DisarmArgs(checkout(t, "[core\n"))
	var parse *gitconfig.ParseError
	if !errors.As(err, &parse) {
		t.Errorf("DisarmArgs() error = %v, want it to carry the *ParseError", err)
	}
}

func TestGitCutsADriverNameAtItsEqualsSign(t *testing.T) {
	o := oracle(t)
	root := gitCheckout(t, o, "[filter \"a=b\"]\n\tclean = "+repoValue+"\n")
	args := []string{"-c", "filter.a=b.clean=cat"}
	if got := get(t, o, root, args, "filter.a=b.clean"); got != repoValue {
		t.Errorf("git reads %q, so the override wins after all and need not be refused", got)
	}
}

func TestIngestCommandWords(t *testing.T) {
	root := t.TempDir()
	src, fresh := filepath.Join(root, "src"), filepath.Join(root, "fresh")
	got, err := disarm.IngestCommand(src, fresh)
	if err != nil {
		t.Fatalf("IngestCommand() error = %v", err)
	}
	if want := []string{"git", "clone", "--no-local", src, fresh}; !reflect.DeepEqual(got, want) {
		t.Errorf("IngestCommand() = %q, want %q", got, want)
	}

	got, err = disarm.IngestCommand("--upload-pack=x", fresh)
	if err != nil {
		t.Fatalf("IngestCommand() error = %v", err)
	}
	if !filepath.IsAbs(got[3]) {
		t.Errorf("IngestCommand() names the source %q, which git would read as an option", got[3])
	}
}

func TestIngestLeavesTheConfigurationBehind(t *testing.T) {
	o := oracle(t)
	src := gitCheckout(t, o, "[include]\n\tpath = pager.inc\n")
	write(t, filepath.Join(src, ".git", "pager.inc"), "[core]\n\tpager = "+repoValue+"\n")
	if got := get(t, o, src, nil, "core.pager"); got != repoValue {
		t.Fatalf("git reads core.pager = %q in the source, want %q", got, repoValue)
	}

	outside := t.TempDir()
	fresh := filepath.Join(outside, "fresh")
	command, err := disarm.IngestCommand(src, fresh)
	if err != nil {
		t.Fatalf("IngestCommand() error = %v", err)
	}
	if _, err := o.In(outside, command[1:]...); err != nil {
		t.Fatalf("%q error = %v", command, err)
	}

	out, err := o.In(fresh, "config", "--get", "core.pager")
	var refused *gitoracle.RefusedError
	if !errors.As(err, &refused) {
		t.Errorf("git reads core.pager = %q in the clone (err = %v), want no such key", out, err)
	}
	if _, err := disarm.DisarmEnv(disarm.Read(filepath.Join(fresh, ".git"), fresh)); err != nil {
		t.Errorf("DisarmEnv() of the clone error = %v, want none", err)
	}
}
