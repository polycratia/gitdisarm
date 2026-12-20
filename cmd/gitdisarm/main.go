// Command gitdisarm reads the git configuration of a repository that arrived
// as files and prints every program that configuration would make git run,
// each with the override that takes it away.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/polycratia/gitdisarm/catalog"
	"github.com/polycratia/gitdisarm/gitconfig"
	"github.com/polycratia/gitdisarm/repo"
)

const usageText = `gitdisarm lists every program a repository's git configuration would run.

usage:
  gitdisarm [flags] [repository-or-config-file ...]

With no argument it reads .git/config in the current directory. A directory is
read the same way, or as a bare repository's own config file, together with
every file its include and includeIf directives pull in, each condition decided
for that checkout; anything else is read as a single configuration file, which
decides no condition. A directory is also walked for the bare repositories
sitting in its work tree, which git discovery would open as repositories of
their own, and each of those is read as well. Values are listed and never run.

exit status:
  0  no key this catalog covers names a program, which is not a claim that the
     repository is safe: every report ends with what the catalog does not decide
  1  at least one key names a program
  2  a file could not be read, or is malformed

flags:
`

const (
	exitClean    = 0
	exitExecutes = 1
	exitError    = 2
)

func main() { os.Exit(run(os.Stdout, os.Stderr, os.Args[1:])) }

func run(out, errOut io.Writer, args []string) int {
	fs := flag.NewFlagSet("gitdisarm", flag.ContinueOnError)
	fs.SetOutput(errOut)
	all := fs.Bool("all", false, "report the covered keys that name no program as well")
	fs.Usage = func() {
		fmt.Fprint(errOut, usageText)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitClean
		}
		return exitError
	}

	paths := fs.Args()
	if len(paths) == 0 {
		paths = []string{"."}
	}

	var r Report
	for _, p := range paths {
		if err := r.addPath(out, p, *all); err != nil {
			fmt.Fprintf(errOut, "gitdisarm: %v\n", err)
			return exitError
		}
	}
	r.summary(out)

	if r.executes > 0 {
		return exitExecutes
	}
	return exitClean
}

// source is one argument resolved to what to read: the configuration file
// itself, and, when the argument named a repository, the checkout whose
// includes are followed and whose conditions are decided.
type source struct {
	// config is the file to read.
	config string
	// gitDir and worktree are the checkout the configuration belongs to, both
	// empty when the argument was a plain file.
	gitDir   string
	worktree string
	// layout is the resolved checkout, nil when the argument resolved to none.
	layout *repo.Layout
	// dir reports that the argument was a directory, whose work tree is walked
	// for the repositories sitting in it.
	dir bool
}

// resolve settles one argument: a checkout by its resolved layout, a bare
// repository by its own directory, or a plain configuration file.
func resolve(path string) (source, error) {
	info, err := os.Stat(path)
	if err != nil {
		return source{}, err
	}
	if !info.IsDir() {
		return source{config: path}, nil
	}
	if l, err := repo.Resolve(path); err == nil {
		if config := filepath.Join(l.GitDir, "config"); isFile(config) {
			return source{config: config, gitDir: l.GitDir, worktree: l.Worktree, layout: l, dir: true}, nil
		}
	}
	// A checkout whose pointers refuse to resolve carries a configuration all
	// the same, and it is still the configuration worth reading.
	if config := filepath.Join(path, ".git", "config"); isFile(config) {
		return source{config: config, gitDir: filepath.Join(path, ".git"), worktree: path, dir: true}, nil
	}
	// A bare repository is its own git directory, which is also the only place
	// a relative include of its own can stay inside.
	if config := filepath.Join(path, "config"); isFile(config) {
		return source{config: config, gitDir: path, worktree: path, dir: true}, nil
	}
	return source{}, fmt.Errorf("%s: holds neither .git/config nor a bare repository's config", path)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func parse(file string) ([]gitconfig.Entry, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return gitconfig.Parse(f, file)
}

// Report is what one run has to say: the counts, the overrides the findings
// ask for, the includes that led out of the checkout, and the repositories
// found inside a work tree.
type Report struct {
	// EmbeddedBare are the bare repositories git discovery would open as
	// repositories of their own, in the order they were walked.
	EmbeddedBare []repo.Bare
	// IncludesOutside are the includes that resolved outside the checkout that
	// carried them, in the order they were followed.
	IncludesOutside []gitconfig.Outside

	executes  int
	inert     int
	undecided int
	// config holds the -c overrides and flags the ones belonging to the
	// command, each once, in the order they were found.
	config []string
	flags  []string
}

func (r *Report) addPath(out io.Writer, path string, all bool) error {
	s, err := resolve(path)
	if err != nil {
		return err
	}
	if err := r.addSource(out, s, all); err != nil {
		return err
	}
	if !s.dir {
		return nil
	}
	return r.addEmbeddedBare(out, path, s.layout, all)
}

// addSource reads one configuration and classifies every key it holds. A
// repository is read with the files its include and includeIf directives pull
// in, each condition decided for that checkout; a plain file is read on its
// own, because a file that is no repository decides no condition.
func (r *Report) addSource(out io.Writer, s source, all bool) error {
	if s.gitDir == "" {
		entries, err := parse(s.config)
		if err != nil {
			return err
		}
		r.add(out, s.config, entries, nil, all)
		return nil
	}
	entries, loaded, err := gitconfig.Load(s.gitDir, s.worktree)
	if err != nil {
		return err
	}
	r.add(out, s.config, entries, loaded, all)
	return nil
}

// addEmbeddedBare reports the bare repositories sitting in a work tree. Each
// one carries a configuration of its own, so each one is read and classified
// on its own, and their presence asks for the override that keeps git from
// opening any of them.
func (r *Report) addEmbeddedBare(out io.Writer, path string, l *repo.Layout, all bool) error {
	found, err := embeddedBare(path, l)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}
	r.EmbeddedBare = append(r.EmbeddedBare, found...)
	r.addDisarm(repo.DisarmEmbeddedBare)
	for _, b := range found {
		fmt.Fprintf(out, "%s: a bare repository in the work tree, which git discovery would open\n", b.Rel)
		if b.Config == "" {
			fmt.Fprint(out, "          it carries no configuration of its own\n\n")
			continue
		}
		if err := r.addSource(out, source{config: b.Config, gitDir: b.Dir, worktree: b.Dir}, all); err != nil {
			return err
		}
	}
	return nil
}

// embeddedBare walks a directory as a work tree, using its resolved layout
// when it has one so that the checkout's own git directory stays out of the
// walk.
func embeddedBare(path string, l *repo.Layout) ([]repo.Bare, error) {
	if l != nil {
		return l.EmbeddedBare()
	}
	return repo.EmbeddedBare(path)
}

func (r *Report) add(out io.Writer, file string, entries []gitconfig.Entry, loaded *gitconfig.Report, all bool) {
	fmt.Fprintf(out, "%s: %d keys\n", file, len(entries))
	if loaded != nil {
		for _, f := range loaded.Files[1:] {
			fmt.Fprintf(out, "          include: %s\n", f)
		}
		for _, o := range loaded.IncludesOutside {
			r.IncludesOutside = append(r.IncludesOutside, o)
			printOutside(out, o)
		}
	}
	for _, f := range catalog.ClassifyAll(entries) {
		switch f.Class {
		case catalog.Executes:
			r.executes++
			r.addDisarm(f.Disarm)
		case catalog.Unknown:
			r.undecided++
		default:
			r.inert++
			if !all {
				continue
			}
		}
		printFinding(out, f)
	}
	fmt.Fprintln(out)
}

func (r *Report) addDisarm(disarm string) {
	dst := &r.config
	if !strings.HasPrefix(disarm, "-c ") {
		dst = &r.flags
	}
	for _, have := range *dst {
		if have == disarm {
			return
		}
	}
	*dst = append(*dst, disarm)
}

func (r *Report) summary(out io.Writer) {
	fmt.Fprintf(out, "keys that name a program: %d; keys this catalog does not decide: %d (catalog version %d, rows read from git %s)\n",
		r.executes, r.undecided, catalog.Version, catalog.DocumentedAgainst)

	if len(r.IncludesOutside) > 0 {
		fmt.Fprint(out, "\nIncludes that led outside the checkout, whose keys a git run would read all the same:\n\n")
		for _, o := range r.IncludesOutside {
			fmt.Fprintf(out, "  %s — named by %s:%d\n", o.Path, o.From, o.Line)
		}
	}

	if len(r.EmbeddedBare) > 0 {
		fmt.Fprint(out, "\nBare repositories in the work tree, which git discovery would open as repositories of their own:\n\n")
		for _, b := range r.EmbeddedBare {
			fmt.Fprintf(out, "  %s\n", b.Rel)
		}
	}

	if len(r.config) > 0 {
		fmt.Fprintf(out, "\nRun git with every override at once:\n\n  git %s <command>\n", strings.Join(r.config, " "))
	}
	if len(r.flags) > 0 {
		fmt.Fprintf(out, "\nThese belong to the command that honours them rather than to git:\n\n  %s\n", strings.Join(r.flags, " "))
	}

	fmt.Fprint(out, "\nNot decided here, and still able to end in a program being run:\n\n")
	for _, g := range catalog.NotCovered {
		fmt.Fprintf(out, "  %s — %s\n", g.Name, g.Why)
	}
}

func printFinding(out io.Writer, f catalog.Finding) {
	fmt.Fprintf(out, "%-8s  %s = %q\n", f.Class, catalog.Name(f.Entry), f.Entry.Value)
	detail := f.Reason
	if f.Rule != nil {
		detail += " — git " + f.Rule.Since + ", " + string(f.Rule.Family)
	}
	fmt.Fprintf(out, "          %s\n", detail)
	if f.Disarm != "" {
		fmt.Fprintf(out, "          disarm: %s\n", f.Disarm)
	}
}

// printOutside reports an include that led out of the checkout. Its keys are
// classified with the rest, because a git run would read them; what it adds is
// that they are keys the checkout does not carry.
func printOutside(out io.Writer, o gitconfig.Outside) {
	fmt.Fprintf(out, "%-8s  include.path = %q\n", "outside", o.Path)
	fmt.Fprintf(out, "          named by %s:%d, outside the work tree and the git directory both\n", o.From, o.Line)
}
