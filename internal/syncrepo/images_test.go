package syncrepo_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/syncrepo"
)

const (
	png       = "\x89PNG\r\n\x1a\n"
	imgMarker = marker + "imageUrl: https://raw.example.com/o/r/{commit}/{path}\n"
	partHead  = "key: p\nname: P\ncategory: c\n"
	category  = "key: c\nname: C\n"
)

func TestImageURLOfTheMarker(t *testing.T) {
	for pattern, ok := range map[string]bool{
		"https://example.com/{commit}/{path}":          true,
		"https://example.com/{path}?ref={commit}":      true,
		"http://example.com/{commit}/{path}":           false,
		"https://example.com/{path}":                   false,
		"https://example.com/{commit}":                 false,
		"https://example.com/{commit}/{commit}/{path}": false,
		"/{commit}/{path}":                             false,
		"https://example.com/<owner>/{commit}/{path}":  false,
		"https://example.com/{owner}/{commit}/{path}":  false,
	} {
		_, err := syncrepo.Load(tree(t, map[string]string{syncrepo.MarkerFile: marker + "imageUrl: \"" + pattern + "\"\n"}))
		if (err == nil) != ok {
			t.Errorf("%s: %v", pattern, err)
		}
	}
}

func TestImageProblems(t *testing.T) {
	for name, c := range map[string]struct{ images, want string }{
		"same folder":     {"[{path: a.png}]", ""},
		"dot":             {"[{path: ./a.png, alt: front}]", ""},
		"other folder":    {"[{path: ../images/b.JPG}]", ""},
		"url":             {"[{url: https://example.com/x}]", ""},
		"neither":         {"[{alt: x}]", "images[0]: needs a path"},
		"both":            {"[{path: a.png, url: https://example.com/x}]", "images[0]: must have either"},
		"http url":        {"[{url: http://example.com/x}]", "images[0].url: "},
		"missing":         {"[{path: nope.png}]", "no such file: parts/nope.png"},
		"other case":      {"[{path: A.png}]", "no such file"},
		"outside":         {"[{path: ../../a.png}]", "inside the data directory"},
		"absolute":        {"[{path: /a.png}]", "relative to this file"},
		"backslash":       {"[{path: ..\\images\\b.JPG}]", "relative to this file"},
		"extension":       {"[{path: a.svg}]", "must be a file named"},
		"folder":          {"[{path: dir.png}]", "not a regular file"},
		"not an image":    {"[{path: lfs.png}]", "Git LFS"},
		"empty file":      {"[{path: empty.png}]", "Git LFS"},
		"link":            {"[{path: link.png}]", "symbolic links"},
		"through a link":  {"[{path: linked/b.JPG}]", "symbolic links"},
		"too large":       {"[{path: large.png}]", "larger than 5 MiB"},
		"two":             {"[{path: a.png}, {path: a.png}]", "at most 1"},
		"long alt":        {"[{path: a.png, alt: " + strings.Repeat("a", 201) + "}]", "images[0].alt"},
		"unknown field":   {"[{path: a.png, size: 3}]", "images[0].size: "},
		"part of the URL": {"[{path: \"a b#?.png\"}]", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tree(t, map[string]string{
				syncrepo.MarkerFile: imgMarker, "categories/c.yaml": category, "parts/p.yaml": partHead + "images: " + c.images + "\n",
				"parts/a.png": png, "parts/a.svg": "<svg/>", "parts/images/x": "", "images/b.JPG": "\xff\xd8\xff\xe0",
				"parts/lfs.png": "version https://git-lfs.github.com/spec/v1\n", "parts/empty.png": "", "parts/dir.png/x": "",
				"parts/large.png": png + strings.Repeat("a", 5<<20), "parts/a b#?.png": png,
			})
			isLink := strings.Contains(c.want, "symbolic")
			if isLink {
				for link, to := range map[string]string{"parts/link.png": "a.png", "parts/linked": "../images"} {
					if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
						t.Skip(err)
					}
				}
			}
			got := problems(t, dir)
			if isLink { // links in the four folders are problems of their own
				got = slices.DeleteFunc(got, func(s string) bool { return !strings.HasPrefix(s, "parts/p.yaml") })
			}
			if c.want == "" && len(got) > 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
				t.Errorf("problems %q, want %q", got, c.want)
			}
		})
	}
	got := problems(t, tree(t, map[string]string{"categories/c.yaml": category, "parts/a.png": png,
		"parts/p.yaml": partHead + "images: [{path: a.png}]\n"}))
	if len(got) != 1 || !strings.Contains(got[0], "no imageUrl") {
		t.Errorf("without imageUrl: %q", got)
	}
}

type gitRepo struct {
	t   *testing.T
	dir string
}

func (g gitRepo) git(args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", g.dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g gitRepo) commit() string {
	g.t.Helper()
	g.git("add", "-A")
	g.git("commit", "--quiet", "--allow-empty", "-m", "x")
	return g.git("rev-parse", "HEAD")
}

// pinned loads the data directory and returns the URL of the only image.
func pinned(t *testing.T, dir string) (string, []syncrepo.Problem, error) {
	t.Helper()
	r, err := syncrepo.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ps := r.Check(); len(ps) > 0 {
		t.Fatal(ps)
	}
	ps, err := r.PinImages(context.Background())
	return r.State.Parts[0].Images[0].URL, ps, err
}

func TestPinImages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// The data directory is a folder of the repository, and the name of the
	// image has characters that mean something to git and in a URL.
	g := gitRepo{t, t.TempDir()}
	dir := filepath.Join(g.dir, "data")
	put(t, dir, syncrepo.MarkerFile, imgMarker)
	put(t, dir, "categories/c.yaml", category)
	put(t, dir, "parts/p.yaml", partHead+"images: [{path: \"圖 [1]*.png\"}]\n")
	put(t, dir, "parts/圖 [1]*.png", png)
	put(t, dir, "parts/圖 1x.png", png) // what the name matches as a pattern
	want := func(commit string) {
		t.Helper()
		got, ps, err := pinned(t, dir)
		if w := "https://raw.example.com/o/r/" + commit + "/data/parts/%E5%9C%96%20%5B1%5D%2A.png"; err != nil || len(ps) > 0 || got != w {
			t.Errorf("%s %v %v, want %s", got, ps, err, w)
		}
	}
	uncommitted := func(when string) {
		t.Helper()
		if _, ps, err := pinned(t, dir); err != nil || len(ps) != 1 || !strings.Contains(ps[0].String(), "parts/p.yaml: [p] images[0].path: the image is not committed") {
			t.Errorf("%s: %v %v", when, ps, err)
		}
	}

	if _, _, err := pinned(t, dir); err == nil {
		t.Error("no repository: no error")
	}
	g.git("init", "--quiet", "--initial-branch=main")
	g.git("commit", "--quiet", "--allow-empty", "-m", "empty")
	uncommitted("never committed")
	first := g.commit()
	want(first)

	// Other changes leave the URL alone, also the pattern's other match.
	put(t, dir, "parts/圖 1x.png", png+"2")
	put(t, dir, "parts/p.yaml", read(t, dir, "parts/p.yaml")+"description: d\n")
	g.commit()
	want(first)

	put(t, dir, "parts/圖 [1]*.png", png+"2")
	uncommitted("changed")

	// On a branch that is then merged: the commit of the branch, not the merge.
	g.git("checkout", "--quiet", "-b", "change")
	second := g.commit()
	g.git("checkout", "--quiet", "main")
	put(t, dir, "categories/c.yaml", category+"description: d\n")
	g.commit()
	g.git("merge", "--quiet", "--no-edit", "change")
	want(second)

	// Removed from git, but still there.
	g.git("rm", "--quiet", "--cached", "--", ":(literal)data/parts/圖 [1]*.png")
	g.git("commit", "--quiet", "-m", "gone")
	uncommitted("removed")
	g.commit()

	// A filter: git sees no difference, but the URL would show another file.
	want(g.git("rev-parse", "HEAD"))
	put(t, g.dir, ".gitattributes", "*.png filter=x\n")
	g.git("config", "filter.x.clean", "tr 2 3")
	put(t, dir, "parts/圖 [1]*.png", png+"22")
	g.commit()
	if s := g.git("status", "--porcelain"); s != "" {
		t.Fatalf("status %q", s)
	}
	uncommitted("filtered")
	put(t, dir, "parts/圖 [1]*.png", png+strings.Repeat("a", 3))

	clone := filepath.Join(t.TempDir(), "clone")
	g.git("clone", "--quiet", "--depth=1", "file://"+g.dir, clone)
	if _, _, err := pinned(t, filepath.Join(clone, "data")); err == nil || !strings.Contains(err.Error(), "fetch-depth: 0") {
		t.Errorf("shallow: %v", err)
	}
}

// Without an image that has a path, git is not needed.
func TestPinImagesWithoutPaths(t *testing.T) {
	dir := tree(t, map[string]string{"categories/c.yaml": category, "parts/p.yaml": partHead + "images: [{url: https://example.com/x}]\n"})
	if got, ps, err := pinned(t, dir); got != "https://example.com/x" || len(ps) > 0 || err != nil {
		t.Errorf("%s %v %v", got, ps, err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
