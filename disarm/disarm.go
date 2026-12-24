// Package disarm turns what was read from a repository's configuration into the
// arguments and the environment that keep git from running the programs it
// names, or says that no override can be trusted to do so.
package disarm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/polycratia/gitdisarm/catalog"
	"github.com/polycratia/gitdisarm/gitconfig"
	"github.com/polycratia/gitdisarm/repo"
)

// ErrNeedsIngest reports that no override provably wins over this
// configuration, so the repository has to be taken in through IngestCommand
// instead of being worked in where it lies.
var ErrNeedsIngest = errors.New("overrides cannot be trusted to win, ingest the repository instead")

// Report is what is known about the configuration of one checkout.
type Report struct {
	// Entries are the configuration's entries in the order git applies them.
	Entries []gitconfig.Entry
	// Config is what following the includes had to say. Without it nothing is
	// known to have been read, and nothing is disarmed.
	Config *gitconfig.Report
	// Err is why the configuration could not be read whole, nil when it was.
	Err error
	// HooksDir is an empty directory, named by an absolute path, for
	// core.hooksPath to point at. When it is not set, DisarmArgs makes a
	// temporary one, which is the caller's to remove.
	HooksDir string
}

// Read loads the configuration of a checkout into a Report. A configuration
// that cannot be read is kept as the report's uncertainty.
func Read(gitDir, worktree string) Report {
	entries, config, err := gitconfig.Load(gitDir, worktree)
	return Report{Entries: entries, Config: config, Err: err}
}

// DisarmArgs returns the -c overrides to put between git and its command. The
// hooks directory, the file-system monitor, the credential helpers and
// embedded bare repositories are always overridden; every other key only when
// the configuration declares it. An external diff is replaced by a program
// that fails, so git diff stops on it rather than showing no difference; pass
// --no-ext-diff to the command to get git's own diff.
//
// Keys named in catalog.NotCovered have no override and are not disarmed. When
// an override does not provably win, the error matches ErrNeedsIngest.
func DisarmArgs(r Report) ([]string, error) {
	declared, err := overrides(r)
	if err != nil {
		return nil, err
	}
	dir, err := hooksDir(r.HooksDir)
	if err != nil {
		return nil, err
	}
	all := append([]override{
		{"core.fsmonitor", "false"},
		{"core.hooksPath", dir},
		{"credential.helper", ""},
	}, declared...)

	args := strings.Fields(repo.DisarmEmbeddedBare)
	seen := map[string]bool{}
	for _, o := range all {
		if seen[o.key] {
			continue
		}
		seen[o.key] = true
		args = append(args, "-c", o.key+"="+o.value)
	}
	return args, nil
}

// DisarmEnv returns the KEY=value settings that outweigh the configuration, to
// be appended to the environment git runs in. They go with DisarmArgs rather
// than in place of it, and are refused with ErrNeedsIngest in the same cases.
func DisarmEnv(r Report) ([]string, error) {
	if _, err := overrides(r); err != nil {
		return nil, err
	}
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_PAGER=cat",
		"GIT_EDITOR=true",
		"GIT_SEQUENCE_EDITOR=true",
		"GIT_SSH_COMMAND=ssh",
	}
	for _, e := range r.Entries {
		if catalog.Name(e) == "diff.external" {
			// Set only when needed: git has no value that means its own diff, so
			// setting this always would break git diff everywhere.
			return append(env, "GIT_EXTERNAL_DIFF=false"), nil
		}
	}
	return env, nil
}

// IngestCommand returns the command that takes a repository in without its
// configuration: a clone through git's transport into a fresh directory. Only
// committed history arrives; what is uncommitted stays behind. Run it from
// outside the repository.
func IngestCommand(src, fresh string) ([]string, error) {
	// Absolute paths can be read neither as options nor as host:path.
	from, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	to, err := filepath.Abs(fresh)
	if err != nil {
		return nil, err
	}
	return []string{"git", "clone", "--no-local", from, to}, nil
}

type override struct{ key, value string }

// configOnly replaces the overrides of rows that the catalog disarms with an
// option of one command, which cannot stand before the command.
var configOnly = map[string]string{
	"diff.external":        "-c diff.external=false",
	"diff.<name>.command":  "-c diff.<name>.command=false",
	"diff.<name>.textconv": "-c diff.<name>.textconv=cat",
}

// overrides answers the override of every entry that names a program, or
// ErrNeedsIngest when one of them could lose.
func overrides(r Report) ([]override, error) {
	if err := settled(r); err != nil {
		return nil, err
	}
	var found []override
	for _, e := range r.Entries {
		f := catalog.Classify(e)
		if f.Class != catalog.Executes {
			continue
		}
		if strings.Contains(e.Subsection, "=") {
			return nil, needsIngest(e, "holds a '=', where git -c ends the key")
		}
		if f.Rule == nil {
			found = append(found, override{catalog.Name(e), ""})
			continue
		}
		row := *f.Rule
		if disarm, ok := configOnly[row.Pattern]; ok {
			row.Disarm = disarm
		}
		// The template is split before the name is filled in, because a driver's
		// name may hold spaces.
		words := strings.Fields(row.Disarm)
		for i := 0; i < len(words); i += 2 {
			if words[i] != "-c" || i+1 == len(words) {
				return nil, needsIngest(e, "has no override in the form of git -c")
			}
			key, value, _ := strings.Cut(words[i+1], "=")
			row.Disarm = key
			found = append(found, override{row.DisarmFor(e), value})
		}
	}
	return found, nil
}

// settled refuses a report that does not hold everything git would read.
func settled(r Report) error {
	if r.Err != nil {
		return fmt.Errorf("%w: %w", ErrNeedsIngest, r.Err)
	}
	if r.Config == nil {
		return fmt.Errorf("%w: no configuration was read", ErrNeedsIngest)
	}
	for _, e := range r.Entries {
		switch {
		case e.Key == "path" && (e.Section == "include" || e.Section == "includeif"):
			// One that is skipped now counts too: a checkout can bring the file
			// it names, or the branch its condition asks for.
			return needsIngest(e, "is an include, which git -c cannot remove")
		case e.Section == "extensions" && e.Key == "worktreeconfig":
			return needsIngest(e, "can make git read config.worktree, which was not read here")
		case namelessDriver(e):
			return needsIngest(e, "may belong to a driver whose name is empty")
		}
	}
	if len(r.Config.Files) > 1 {
		return fmt.Errorf("%w: %s is included", ErrNeedsIngest, r.Config.Files[1])
	}
	return nil
}

// namelessDriver reports a driver's key without a driver. git reads
// [filter ""] as a driver an attribute can name, and an entry does not tell
// that header from a plain [filter].
func namelessDriver(e gitconfig.Entry) bool {
	if e.Subsection != "" {
		return false
	}
	switch catalog.Name(e) {
	case "filter.clean", "filter.smudge", "filter.process", "diff.command", "diff.textconv", "merge.driver":
		return true
	}
	return false
}

func needsIngest(e gitconfig.Entry, why string) error {
	return fmt.Errorf("%w: %s:%d: %s %s", ErrNeedsIngest, e.File, e.Line, catalog.Name(e), why)
}

// hooksDir answers a directory that holds no hook, making one when none was
// given.
func hooksDir(dir string) (string, error) {
	if dir == "" {
		made, err := os.MkdirTemp("", "gitdisarm-hooks-")
		if err != nil {
			return "", err
		}
		return filepath.Abs(made)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("hooks directory %s: not an absolute path", dir)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(ents) > 0 {
		return "", fmt.Errorf("hooks directory %s: not empty", dir)
	}
	return dir, nil
}
