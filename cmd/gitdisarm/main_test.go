package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := run(&out, &errOut, args)
	return code, out.String(), errOut.String()
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

func writeRepo(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(dir, ".git", "config"), config)
	return dir
}

// wantReport requires an exit code, a silent stderr and the given pieces of
// the report.
func wantReport(t *testing.T, wantCode int, args []string, want ...string) string {
	t.Helper()
	code, out, errOut := runCLI(t, args...)
	if code != wantCode {
		t.Errorf("run(%q) = %d, want %d", args, code, wantCode)
	}
	if errOut != "" {
		t.Errorf("run(%q) wrote %q to stderr, want nothing", args, errOut)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output does not contain %q; output was:\n%s", w, out)
		}
	}
	return out
}

func TestRunTrusted(t *testing.T) {
	dir := writeRepo(t, "[core]\n\tfsmonitor = true\n")

	out := wantReport(t, 0, []string{dir}, ": trusted\n", "hook.<name>.command", ".git/hooks/<name>")
	if strings.Contains(out, "<command>") {
		t.Errorf("a trusted report asks for overrides:\n%s", out)
	}
}

func TestRunArmed(t *testing.T) {
	dir := writeRepo(t, "[core]\n\tpager = sh -c id\n\tpager = less\n[diff]\n\texternal = sh -c id\n[user]\n\tname = someone\n")

	wantReport(t, 1, []string{dir},
		": armed\n",
		"core.pager",
		"\"sh -c id\"",
		filepath.Join(".git", "config")+":2",
		"  git -c core.pager=cat <command>\n",
		"rather than to git:\n\n  --no-ext-diff\n",
		"no verdict for:\n\n  user.name\n",
	)
}

func TestRunArmedByAnEmbeddedBareRepository(t *testing.T) {
	dir := writeRepo(t, "")
	bare := filepath.Join(dir, "vendor", "payload.git")
	writeFile(t, filepath.Join(bare, "HEAD"), "ref: refs/heads/main\n")
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(bare, sub), 0o700); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
	}

	wantReport(t, 1, []string{dir},
		"  "+filepath.Join("vendor", "payload.git")+"\n",
		"  git -c safe.bareRepository=explicit <command>\n",
	)
}

func TestRunUntrusted(t *testing.T) {
	dir := writeRepo(t, "[core]\n\tpager = sh -c id\n[include]\n\tpath = extra\n")

	out := wantReport(t, 2, []string{dir}, ": untrusted\n", "is an include", "core.pager", "git clone --no-local")
	if strings.Contains(out, "<command>") {
		t.Errorf("an untrusted report offers overrides as if they won:\n%s", out)
	}

	wantReport(t, 2, []string{t.TempDir()}, ": untrusted\n")
}

func TestRunReadsFlagsOnEitherSideOfTheDirectory(t *testing.T) {
	dir := writeRepo(t, "[core]\n\tpager = sh -c id && true\n")

	first := wantReport(t, 1, []string{"-json", dir}, "sh -c id && true")
	last := wantReport(t, 1, []string{dir, "-json"})
	if first != last {
		t.Errorf("flag position changed the report:\n%s\n%s", first, last)
	}
	var r gitdisarm.Report
	if err := json.Unmarshal([]byte(last), &r); err != nil {
		t.Fatalf("-json wrote no JSON: %v\n%s", err, last)
	}
	if r.Verdict != gitdisarm.Armed || len(r.Findings) != 1 || r.Findings[0].Key != "core.pager" {
		t.Errorf("decoded report = %+v, want armed by core.pager alone", r)
	}
}

func TestRunSARIF(t *testing.T) {
	dir := writeRepo(t, "[core]\n\tpager = sh -c id\n")

	out := wantReport(t, 1, []string{dir, "-sarif"}, `"version": "2.1.0"`, `"ruleId": "pager"`, `"startLine": 2`)
	if !json.Valid([]byte(out)) {
		t.Errorf("-sarif wrote no JSON:\n%s", out)
	}
}

func TestRunShowsNoTerminalControls(t *testing.T) {
	dir := writeRepo(t, "[filter \"\x1b[2K\"]\n\tclean = sh -c id\n")

	if out := wantReport(t, 1, []string{dir}, "filter."); strings.Contains(out, "\x1b") {
		t.Errorf("the report carries an escape sequence of the repository's: %q", out)
	}
}

func TestRunUsageErrors(t *testing.T) {
	dir := writeRepo(t, "")
	for name, args := range map[string][]string{
		"unknown flag":         {"-nosuchflag"},
		"unknown flag last":    {dir, "-nosuchflag"},
		"two formats":          {"-json", dir, "-sarif"},
		"two directories":      {dir, dir},
		"flag after the dash":  {"--", dir, "-json"},
		"missing directory":    {filepath.Join(dir, "missing")},
		"file, no directory":   {filepath.Join(dir, ".git", "config")},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := runCLI(t, args...)
			if code != exitUsage || out != "" || errOut == "" {
				t.Errorf("run(%q) = %d with stdout %q and stderr %q, want %d and a message on stderr alone", args, code, out, errOut, exitUsage)
			}
		})
	}
}
