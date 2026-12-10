// Package gitoracle runs a real git binary as an oracle for the configuration
// parser: it asks git which keys and values it reads from a file, and what it
// makes of a tree. It only ever asks. No value found in a configuration is
// used as a program.
package gitoracle

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// EnvGit names the environment variable that pins the git binary to use.
const EnvGit = "GITDISARM_GIT"

// ErrNoGit reports that no binary was pinned and none was found on PATH.
var ErrNoGit = errors.New("no git binary")

// Entry is one key git listed for a configuration file, in git's own order.
type Entry struct {
	// Origin is the origin git reports, for example "file:/tmp/x/config".
	Origin string
	// Name is the full key name: lowercased section and key, subsection as
	// written.
	Name  string
	Value string
	// HasValue is false when git listed a key that has no value at all.
	HasValue bool
}

// Oracle is a located git binary together with the throwaway home directory
// its invocations see.
type Oracle struct {
	Path    string
	Version string
	Home    string
}

// RefusedError reports that git exited with a status instead of listing.
type RefusedError struct {
	Args   []string
	Code   int
	Stderr string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("git %s: exit status %d: %s", strings.Join(e.Args, " "), e.Code, e.Stderr)
}

// Find locates git, preferring $GITDISARM_GIT over PATH, and records its
// version. When nothing is pinned and PATH has no git, the error matches
// ErrNoGit; a pinned binary that cannot be used is an error of its own, never
// a fallback. Close releases the temporary home directory.
func Find() (*Oracle, error) {
	pinned := os.Getenv(EnvGit)
	wanted := pinned
	if wanted == "" {
		wanted = "git"
	}
	path, err := exec.LookPath(wanted)
	if err != nil {
		if pinned != "" {
			return nil, fmt.Errorf("%s=%q: %w", EnvGit, pinned, err)
		}
		return nil, fmt.Errorf("%w: %v", ErrNoGit, err)
	}
	home, err := os.MkdirTemp("", "gitoracle-home-")
	if err != nil {
		return nil, err
	}
	o := &Oracle{Path: path, Home: home}
	version, err := o.run("--version")
	if err != nil {
		o.Close()
		return nil, err
	}
	o.Version = strings.TrimSpace(string(version))
	return o, nil
}

// Close removes the temporary home directory.
func (o *Oracle) Close() error { return os.RemoveAll(o.Home) }

// List reports the keys git reads from the configuration file at an absolute
// path, without following the includes it carries. A file git refuses yields a
// *RefusedError.
func (o *Oracle) List(file string) ([]Entry, error) { return o.list(file, false) }

// ListIncludes reports the keys git reads from the configuration file at an
// absolute path when it follows every include directive the file carries:
//
//	git config --file <file> --list --show-origin --null --includes
//
// Each entry keeps the origin git read it from, so an included file's keys can
// be told from the including one's. A chain git refuses to follow, which is
// how it answers a circular include as well, yields a *RefusedError.
func (o *Oracle) ListIncludes(file string) ([]Entry, error) { return o.list(file, true) }

// ListLocal reports the keys git reads from the configuration of the
// repository holding dir, with every include and includeIf directive followed:
//
//	git config --local --list --show-origin --null --includes
//
// git is run from inside the repository, which is the only way an includeIf
// condition about a checkout — gitdir:, gitdir/i:, onbranch: — is decidable at
// all. Only the repository's own configuration is listed: the system file is
// off and the home directory is a throwaway one. The origin of a key read from
// the repository's own file is the path git spells it with, which may be
// relative to dir.
func (o *Oracle) ListLocal(dir string) ([]Entry, error) {
	out, err := o.runIn(dir, "config", "--local", "--list", "--show-origin", "--null", "--includes")
	if err != nil {
		return nil, err
	}
	return parseList(out)
}

func (o *Oracle) list(file string, includes bool) ([]Entry, error) {
	args := []string{"config", "--file", file, "--list", "--show-origin", "--null"}
	if includes {
		args = append(args, "--includes")
	}
	out, err := o.run(args...)
	if err != nil {
		return nil, err
	}
	return parseList(out)
}

// In runs git from inside a directory, with the same isolated environment as
// every other invocation, and returns what it printed. It is how a test asks
// git what it makes of a tree; the arguments come from the test, never from a
// configuration under test.
func (o *Oracle) In(dir string, args ...string) ([]byte, error) {
	return o.runIn(dir, args...)
}

// run invokes git from the throwaway home, which keeps repository discovery
// away from whatever tree the caller happens to sit in.
func (o *Oracle) run(args ...string) ([]byte, error) { return o.runIn(o.Home, args...) }

func (o *Oracle) runIn(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command(o.Path, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"HOME=" + o.Home,
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
		"PATH=" + os.Getenv("PATH"),
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, &RefusedError{
				Args:   args,
				Code:   exit.ExitCode(),
				Stderr: strings.TrimSpace(stderr.String()),
			}
		}
		return nil, fmt.Errorf("%s %s: %w", o.Path, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// parseList reads the output of --list --show-origin --null: an origin and a
// key, each terminated by NUL, with a newline between key and value when the
// key has one.
func parseList(out []byte) ([]Entry, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if out[len(out)-1] != 0 {
		return nil, errors.New("git output does not end with NUL")
	}
	fields := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("git printed %d fields, want pairs of origin and key", len(fields))
	}
	var entries []Entry
	for i := 0; i < len(fields); i += 2 {
		e := Entry{Origin: fields[i], Name: fields[i+1]}
		if nl := strings.IndexByte(e.Name, '\n'); nl >= 0 {
			e.Name, e.Value, e.HasValue = e.Name[:nl], e.Name[nl+1:], true
		}
		entries = append(entries, e)
	}
	return entries, nil
}
