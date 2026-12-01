package gitattr_test

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm/gitattr"
	"github.com/polycratia/gitdisarm/internal/gitoracle"
)

// storeLoose writes one loose object the way git writes it — type, size, NUL,
// body, deflated — and returns the name it is held under.
func storeLoose(t *testing.T, gitDir, kind, body string) string {
	t.Helper()
	raw := append([]byte(fmt.Sprintf("%s %d\x00", kind, len(body))), body...)
	sum := sha1.Sum(raw)
	name := hex.EncodeToString(sum[:])
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	path := filepath.Join(gitDir, "objects", name[:2], name[2:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return name
}

type item struct{ mode, name, object string }

func storeTree(t *testing.T, gitDir string, items ...item) string {
	t.Helper()
	var body []byte
	for _, it := range items {
		raw, err := hex.DecodeString(it.object)
		if err != nil {
			t.Fatalf("DecodeString() error = %v", err)
		}
		body = append(body, []byte(it.mode+" "+it.name+"\x00")...)
		body = append(body, raw...)
	}
	return storeLoose(t, gitDir, "tree", string(body))
}

// treeFixture builds a checkout whose files say one thing and whose committed
// tree says another, so an answer that came from the files cannot be mistaken
// for one that came from the tree.
func treeFixture(t *testing.T, root string) string {
	t.Helper()
	gitDir := filepath.Join(root, ".git")
	write(t, filepath.Join(root, ".gitattributes"), "*.c from=worktree\n")
	write(t, filepath.Join(root, "src", "a.c"), "x\n")

	top := storeLoose(t, gitDir, "blob", "[attr]mine from=tree\n*.c mine\n")
	near := storeLoose(t, gitDir, "blob", "*.c near=tree\n")
	src := storeTree(t, gitDir, item{"100644", ".gitattributes", near})
	tree := storeTree(t, gitDir, item{"100644", ".gitattributes", top}, item{"40000", "src", src})
	commit := storeLoose(t, gitDir, "commit", "tree "+tree+"\n"+
		"author a <a@example.com> 0 +0000\ncommitter a <a@example.com> 0 +0000\n\nattributes\n")
	write(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(gitDir, "refs", "heads", "main"), commit+"\n")
	return gitDir
}

func TestAttrTreeStandsInForTheFiles(t *testing.T) {
	root := t.TempDir()
	gitDir := treeFixture(t, root)

	a, err := gitattr.Load(gitDir, root, config(t, "[attr]\n\ttree = HEAD\n"))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if a.AttrTreeUnreadable {
		t.Fatalf("Load() could not read the tree: %s", a.AttrTreeReason)
	}
	if a.AttrTree != "HEAD" {
		t.Errorf("AttrTree = %q, want %q", a.AttrTree, "HEAD")
	}
	want := map[string]string{"mine": "set", "from": "tree", "near": "tree"}
	if got := info(a.Check("src/a.c")); !reflect.DeepEqual(got, want) {
		t.Errorf("Check() = %v, want %v", got, want)
	}
	for _, s := range a.Sources {
		if !strings.HasPrefix(s, "HEAD:") {
			t.Errorf("Sources holds %q, want only the tree's own files", s)
		}
	}
	if files := a.Files(); len(files) != 2 {
		t.Errorf("Files() = %v, want the files of the work tree", files)
	}
}

func TestTheEnvironmentOutweighsAttrTree(t *testing.T) {
	root := t.TempDir()
	gitDir := treeFixture(t, root)
	t.Setenv(gitattr.EnvAttrSource, "refs/heads/main")

	a, err := gitattr.Load(gitDir, root, config(t, "[attr]\n\ttree = refs/heads/nowhere\n"))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if a.AttrTree != "refs/heads/main" || a.AttrTreeUnreadable {
		t.Fatalf("AttrTree = %q, unreadable = %t (%s); want the ref the environment names", a.AttrTree, a.AttrTreeUnreadable, a.AttrTreeReason)
	}
	if got := info(a.Check("src/a.c"))["from"]; got != "tree" {
		t.Errorf("Check() read from = %q, want the tree's answer", got)
	}
}

func TestAnUnreadableAttrTreeArmsEveryDriver(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{"a ref nothing holds", "refs/heads/nowhere"},
		{"a commit only a pack could hold", strings.Repeat("ab", 20)},
		{"a name that is no ref name", "../../elsewhere"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
			write(t, filepath.Join(root, ".gitattributes"), "*.bin filter=lfs\n")
			write(t, filepath.Join(root, "note.md"), "x\n")

			entries := config(t, "[attr]\n\ttree = "+c.source+"\n"+
				"[filter \"lfs\"]\n\tclean = sh -c id\n[diff \"odt\"]\n\ttextconv = sh -c id\n[merge \"ours\"]\n\tdriver = false\n")
			a, err := gitattr.Load(filepath.Join(root, ".git"), root, entries)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if !a.AttrTreeUnreadable {
				t.Fatal("AttrTreeUnreadable = false, want a tree this cannot read to say so")
			}
			if a.AttrTreeReason == "" {
				t.Error("AttrTreeReason is empty, want it to say why")
			}
			drivers := a.Report(entries)
			if len(drivers) != 3 {
				t.Fatalf("Report() = %+v, want the three drivers the configuration defines", drivers)
			}
			for _, d := range drivers {
				if !d.Armed() || !d.EveryPath {
					t.Errorf("%s.%s Armed() = %t, EveryPath = %t; want it armed for every path", d.Family, d.Name, d.Armed(), d.EveryPath)
				}
				if !reflect.DeepEqual(d.Files, a.Files()) {
					t.Errorf("%s.%s Files = %v, want every file of the work tree %v", d.Family, d.Name, d.Files, a.Files())
				}
			}
		})
	}
}

// checkAttrTree asks git which attributes it gives every path when it reads
// them from a tree:
//
//	git -c attr.tree=<ref> check-attr -a -z -- <paths>
func checkAttrTree(t *testing.T, o *gitoracle.Oracle, root, ref string, paths []string) map[string]map[string]string {
	t.Helper()
	args := append([]string{"-c", "attr.tree=" + ref, "check-attr", "-a", "-z", "--"}, paths...)
	out, err := o.In(root, args...)
	if err != nil {
		t.Fatalf("git check-attr error = %v", err)
	}
	fields := strings.Split(string(out), "\x00")
	if len(fields) > 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%3 != 0 {
		t.Fatalf("git printed %d fields, want triples of path, attribute and value", len(fields))
	}
	got := map[string]map[string]string{}
	for _, p := range paths {
		got[p] = map[string]string{}
	}
	for i := 0; i < len(fields); i += 3 {
		if got[fields[i]] == nil {
			t.Fatalf("git answered for %q, which it was not asked about", fields[i])
		}
		got[fields[i]][fields[i+1]] = fields[i+2]
	}
	return got
}

func TestCheckAgreesWithGitReadingAttrTree(t *testing.T) {
	o := oracle(t)
	root := t.TempDir()

	if _, err := o.In(root, "init", "."); err != nil {
		t.Fatalf("git init error = %v", err)
	}
	write(t, filepath.Join(root, ".gitattributes"), "[attr]mine from=tree\n*.c mine committed=yes\n*.md from=tree\n")
	write(t, filepath.Join(root, "src", ".gitattributes"), "*.c near=tree\n")
	write(t, filepath.Join(root, "src", "a.c"), "x\n")
	write(t, filepath.Join(root, "note.md"), "x\n")
	if _, err := o.In(root, "add", "-A"); err != nil {
		t.Fatalf("git add error = %v", err)
	}
	if _, err := o.In(root, "-c", "user.name=gitdisarm", "-c", "user.email=gitdisarm@example.com", "commit", "-m", "attributes"); err != nil {
		t.Fatalf("git commit error = %v", err)
	}
	// What the files say now differs from what the tree says.
	write(t, filepath.Join(root, ".gitattributes"), "*.c from=worktree\n")
	write(t, filepath.Join(root, "src", ".gitattributes"), "*.c near=worktree\n")

	entries := config(t, "[attr]\n\ttree = HEAD\n")
	a, err := gitattr.Load(filepath.Join(root, ".git"), root, entries)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if a.AttrTreeUnreadable {
		t.Fatalf("Load() could not read the tree git itself wrote: %s", a.AttrTreeReason)
	}
	files := a.Files()
	if len(files) == 0 {
		t.Fatal("Files() found nothing to ask git about")
	}

	want := checkAttrTree(t, o, root, "HEAD", files)
	if want["src/a.c"]["from"] != "tree" {
		t.Skipf("skipping: %s does not honour attr.tree, answering %v for src/a.c", o.Version, want["src/a.c"])
	}
	for _, f := range files {
		if got := info(a.Check(f)); !reflect.DeepEqual(got, want[f]) {
			t.Errorf("%s: Check() = %v, git check-attr says %v", f, got, want[f])
		}
	}
}
