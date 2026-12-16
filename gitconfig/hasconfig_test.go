package gitconfig

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// hasconfigConditions are the remote-URL conditions asked of the configuration
// writeHasconfig writes: one glob a declared remote matches, one no remote
// matches, one matching a remote the file declares below the condition itself,
// one matching a remote an unconditional include brought in, and one whose *
// stops at the slash the matching URL carries, as git matches these patterns.
var hasconfigConditions = []condition{
	{cond: "hasconfig:remote.*.url:https://github.com/**", path: "by-match", key: "bymatch", holds: true},
	{cond: "hasconfig:remote.*.url:https://gitlab.invalid/**", path: "by-miss", key: "bymiss", holds: false},
	{cond: "hasconfig:remote.*.url:ssh://git@later.invalid/**", path: "by-later", key: "bylater", holds: true},
	{cond: "hasconfig:remote.*.url:https://included.invalid/**", path: "by-included", key: "byincluded", holds: true},
	{cond: "hasconfig:remote.*.url:https://github.com/*", path: "by-pathname", key: "bypathname", holds: false},
}

// writeHasconfig puts the files those conditions pull in in place and returns
// the configuration text that asks after them.
func writeHasconfig(t *testing.T, gitDir string) string {
	t.Helper()
	var config strings.Builder
	config.WriteString("[remote \"origin\"]\n\turl = https://github.com/polycratia/gitdisarm.git\n")
	config.WriteString("[remote \"other\"]\n\turl = ssh://git@example.invalid/other.git\n")
	// A remote an unconditional include brings in is one these conditions are
	// answered from, which is why the files are walked before any is asked.
	write(t, filepath.Join(gitDir, "remote.inc"), "[remote \"included\"]\n\turl = https://included.invalid/x.git\n")
	config.WriteString("[include]\n\tpath = remote.inc\n")
	for _, c := range hasconfigConditions {
		config.WriteString("[includeIf \"" + c.cond + "\"]\n\tpath = " + c.path + "\n")
		write(t, filepath.Join(gitDir, c.path), "[cond]\n\t"+c.key+" = yes\n")
	}
	config.WriteString("[remote \"later\"]\n\turl = ssh://git@later.invalid/x.git\n")
	return config.String()
}

// knowsHasconfig reports whether the oracle is new enough to be asked the
// question: includeIf hasconfig:remote.*.url: arrived in git 2.36.
func knowsHasconfig(version string) bool {
	fields := strings.Fields(version)
	if len(fields) < 3 {
		return false
	}
	parts := strings.SplitN(fields[2], ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return major > 2 || (major == 2 && minor >= 36)
}

func TestLoadDecidesHasconfigRemoteURL(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	write(t, filepath.Join(gitDir, "config"), writeHasconfig(t, gitDir))

	assertConditions(t, gitDir, root, hasconfigConditions)
}

func TestLoadCountsNoRemoteAConditionBrought(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	write(t, filepath.Join(gitDir, "by-inner"), "[cond]\n\tbyinner = yes\n")
	// The file a condition pulls in declares a remote of its own, which cannot
	// decide a condition of its own: git refuses such a configuration outright
	// rather than let it, so the URL is not one this counts either.
	write(t, filepath.Join(gitDir, "with-remote"),
		"[remote \"inner\"]\n\turl = https://inner.invalid/x.git\n"+
			"[includeIf \"hasconfig:remote.*.url:https://inner.invalid/**\"]\n\tpath = by-inner\n")
	write(t, filepath.Join(gitDir, "config"),
		"[remote \"origin\"]\n\turl = https://github.com/polycratia/gitdisarm.git\n"+
			"[includeIf \"hasconfig:remote.*.url:https://github.com/**\"]\n\tpath = with-remote\n")

	entries, _, err := Load(gitDir, root)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	for _, e := range entries {
		if e.Section == "cond" {
			t.Errorf("Load() read %s from %s, which only a remote a condition brought in could pull in", fullName(e), e.File)
		}
	}
}

func TestLoadAgreesWithGitDecidingRemoteURLs(t *testing.T) {
	o := includeOracle(t)
	if !knowsHasconfig(o.Version) {
		t.Skipf("skipping: %s predates includeIf hasconfig:remote.*.url:, which arrived in git 2.36", o.Version)
	}

	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	config := write(t, filepath.Join(gitDir, "config"), writeHasconfig(t, gitDir))

	listed, err := o.ListIncludes(config)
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
		if !sameFile(origin(gitDir, g.Origin), e.File) {
			t.Errorf("key %d (%s): git read it from %q, Load() from %q", i, g.Name, g.Origin, e.File)
		}
	}

	assertConditions(t, gitDir, root, hasconfigConditions)
}
