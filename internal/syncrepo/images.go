package syncrepo

// Images of parts. A file names an image in the repository by its path; the
// state needs a URL, which partbook.yaml has a pattern for. The URL holds the
// last commit that changed the image, so that it always shows what was
// reviewed and changes only when the image does.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/team6083/partbook/internal/parts"
)

const (
	commitPart = "{commit}"
	pathPart   = "{path}"
	// maxImageSize is generous for a picture in a list.
	maxImageSize = 5 << 20
)

// noCommit stands for the commit until PinImages, so that the URLs can be
// checked without git.
var noCommit = strings.Repeat("0", 40)

var (
	imageExts  = []string{".png", ".jpg", ".jpeg", ".gif", ".webp"}
	imageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}
)

// imageRef is an image given by its path: State.Parts[part].Images[index].
type imageRef struct {
	part, index int
	file        string // slash-separated, relative to the data directory
}

func checkImageURL(pattern string) error {
	if strings.Count(pattern, commitPart) != 1 || strings.Count(pattern, pathPart) != 1 {
		return fmt.Errorf("imageUrl must contain %s and %s once each", commitPart, pathPart)
	}
	if strings.ContainsAny(strings.NewReplacer(commitPart, "", pathPart, "").Replace(pattern), "<>{}") {
		return errors.New("imageUrl still has a placeholder: write the owner and name of the repository")
	}
	u, err := url.Parse(imageURL(pattern, noCommit, "x.png"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("imageUrl must be an https URL")
	}
	return nil
}

func imageURL(pattern, commit, file string) string {
	segments := strings.Split(file, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.NewReplacer(commitPart, commit, pathPart, strings.Join(segments, "/")).Replace(pattern)
}

// addImages checks the images of the part that was read last and gives those
// with a path a provisional URL.
func (r *Repo) addImages() {
	at := len(r.State.Parts) - 1
	p := &r.State.Parts[at]
	for i := range p.Images {
		im := &p.Images[i]
		field := fmt.Sprintf("images[%d]", i)
		bad := func(field, message string) {
			r.Problems = append(r.Problems, Problem{Path: p.Path, Key: p.Key, Field: field, Message: message})
		}
		switch {
		case im.Path == "" && im.URL == "":
			bad(field, "needs a path (of a file in this repository) or a url")
			continue
		case im.Path == "":
			continue
		case im.URL != "":
			bad(field, "must have either a path or a url, not both")
			continue
		case r.imageURL == "":
			bad(field+".path", MarkerFile+" has no imageUrl, which images with a path need")
			im.URL = "https://example.invalid/" // not reported again as missing
			continue
		}
		file := path.Join(path.Dir(p.Path), im.Path)
		im.URL = imageURL(r.imageURL, noCommit, file)
		if err := checkImageFile(r.dir, im.Path, file); err != nil {
			bad(field+".path", err.Error())
			continue
		}
		r.images = append(r.images, imageRef{at, i, file})
	}
}

// checkImageFile checks the image file, which was written as given.
func checkImageFile(dir, given, file string) error {
	switch {
	case path.IsAbs(given) || strings.Contains(given, `\`):
		return errors.New("must be relative to this file, with / between folders")
	case file == ".." || strings.HasPrefix(file, "../"):
		return errors.New("must stay inside the data directory")
	case !slices.Contains(imageExts, strings.ToLower(path.Ext(file))):
		return errors.New("must be a file named " + strings.Join(imageExts, ", "))
	}
	// Every folder on the way too: git does not look through links.
	name := dir
	var info fs.FileInfo
	for _, s := range strings.Split(file, "/") {
		name = filepath.Join(name, s)
		var err error
		if info, err = os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("no such file: %s", file)
		} else if err != nil {
			return fmt.Errorf("cannot be read: %w", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return errors.New("symbolic links are not supported")
		}
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if info.Size() > maxImageSize {
		return fmt.Errorf("the image is larger than %d MiB", maxImageSize>>20)
	}
	f, err := os.Open(name)
	if err != nil {
		return fmt.Errorf("cannot be read: %w", err)
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return fmt.Errorf("cannot be read: %w", err)
	}
	if !slices.Contains(imageTypes, http.DetectContentType(head[:n])) {
		return errors.New("is not a PNG, JPEG, GIF or WebP image (Git LFS is not supported)")
	}
	return nil
}

// PinImages gives the images with a path their final URL. It needs git and the
// whole history, and does nothing when there are none. Call it on files without
// problems, before the state is sent. The problems are images that are not
// committed as they are.
func (r *Repo) PinImages(ctx context.Context) ([]Problem, error) {
	if len(r.images) == 0 {
		return nil, nil
	}
	shallow, err := r.git(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	if shallow != "false" {
		return nil, errors.New("the URLs of images need the whole git history, and this is a shallow clone: " +
			"set fetch-depth: 0 on actions/checkout, or run git fetch --unshallow")
	}
	prefix, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	var problems []Problem
	commits := map[string]string{}
	for _, ref := range r.images {
		commit, done := commits[ref.file]
		if !done {
			if commit, err = r.lastCommit(ctx, prefix, ref.file); err != nil {
				return nil, err
			}
			commits[ref.file] = commit
		}
		p := &r.State.Parts[ref.part]
		bad := func(message string) {
			problems = append(problems, Problem{Path: p.Path, Key: p.Key, Field: fmt.Sprintf("images[%d].path", ref.index), Message: message})
		}
		if commit == "" {
			bad("the image is not committed, or the committed file is another one: commit it first " +
				"(Git LFS and conversions by .gitattributes are not supported)")
			continue
		}
		u := imageURL(r.imageURL, commit, prefix+ref.file)
		if len(u) > parts.MaxImageURLLen {
			bad(fmt.Sprintf("the URL of the image is longer than %d characters", parts.MaxImageURLLen))
			continue
		}
		p.Images[ref.index].URL = u
	}
	return problems, nil
}

// lastCommit is the last commit that changed file, or "" when the file is not
// in the current commit byte for byte as it is on disk, where it was checked.
// (git diff would not tell when a filter such as Git LFS converts the file.)
func (r *Repo) lastCommit(ctx context.Context, prefix, file string) (string, error) {
	entry, err := r.git(ctx, "ls-tree", "--full-tree", "-z", "HEAD", "--", prefix+file)
	if err != nil || entry == "" {
		return "", err
	}
	onDisk, err := r.git(ctx, "hash-object", "--no-filters", "--", file)
	if err != nil {
		return "", err
	}
	// "<mode> blob <hash>\t<path>"
	if f := strings.Fields(entry); len(f) < 3 || f[2] != onDisk {
		return "", nil
	}
	return r.git(ctx, "rev-list", "-1", "HEAD", "--", file)
}

// git runs git in the data directory and returns its output.
func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", r.dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("find the commits of images: git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
