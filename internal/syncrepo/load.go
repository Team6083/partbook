// Package syncrepo reads and writes the files of an external source: a
// directory of YAML files, one record per file.
package syncrepo

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/external"
)

// MarkerFile marks a data directory, so that a wrong directory is never read
// as a source without records.
const (
	MarkerFile    = "partbook.yaml"
	FormatVersion = 1
)

// The folders of the data directory, one per kind of record.
const (
	Categories = "categories"
	Templates  = "templates"
	Companies  = "companies"
	Parts      = "parts"
)

var folders = []string{Categories, Templates, Companies, Parts}

type marker struct {
	FormatVersion int    `yaml:"formatVersion"`
	Source        string `yaml:"source"`
	// ImageURL is the URL of a file of the repository, with {commit} and {path}.
	ImageURL string `yaml:"imageUrl"`
}

// Problem is one thing that is wrong with the files.
type Problem struct {
	Path    string // slash-separated, relative to the data directory
	Key     string
	Field   string
	Message string
}

// String is "path: [key] field: message" without the parts that are unknown.
func (p Problem) String() string {
	s := p.Path + ":"
	if p.Key != "" {
		s += " [" + p.Key + "]"
	}
	if p.Field != "" {
		s += " " + p.Field + ":"
	} else if p.Key != "" {
		s += ":"
	}
	return s + " " + p.Message
}

// Repo is what Load read.
type Repo struct {
	Source string
	State  external.State
	// Files are the YAML files of the four folders.
	Files []string
	// Problems are those of reading and parsing the files.
	Problems []Problem
	// incomplete means that the state lacks records that could not be read.
	incomplete bool

	dir, imageURL string
	images        []imageRef // those with a path that is usable
}

// Load reads the data directory dir. An error means that dir is not a usable
// data directory at all; everything else is in Repo.Problems.
func Load(dir string) (*Repo, error) {
	m, err := loadMarker(dir)
	if err != nil {
		return nil, err
	}
	r := &Repo{Source: m.Source, dir: dir, imageURL: m.ImageURL, State: external.State{
		Categories: []external.Category{}, ParameterTemplates: []external.ParameterTemplate{},
		Companies: []external.Company{}, Parts: []external.Part{},
	}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the data directory: %w", err)
	}
	for _, e := range entries {
		// "Parts" would otherwise be ignored, and its records with it.
		for _, f := range folders {
			if e.Name() != f && strings.EqualFold(e.Name(), f) {
				r.drop(e.Name(), "the folder must be named "+f)
			}
		}
	}
	for _, f := range folders {
		// git keeps no empty folders: a missing one is an empty list.
		// Only a folder with exactly this name: where case does not count, as on
		// macOS, "parts" would open the "Parts" that is reported already.
		if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == f }) {
			r.walk(dir, f)
		}
	}
	for _, e := range entries {
		// A folder such as "Parts" is reported already.
		if !slices.ContainsFunc(folders, func(f string) bool { return strings.EqualFold(e.Name(), f) }) {
			r.stray(dir, e.Name())
		}
	}
	return r, nil
}

func loadMarker(dir string) (m marker, err error) {
	name := filepath.Join(dir, MarkerFile)
	info, err := os.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return m, fmt.Errorf("%s not found in %s: not a data directory (use --dir)", MarkerFile, dir)
	case err != nil:
		return m, err
	case !info.Mode().IsRegular():
		return m, fmt.Errorf("%s must be a regular file", name)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return m, err
	}
	if _, errs := decode(data, &m); len(errs) > 0 {
		return m, fmt.Errorf("%s: %s", MarkerFile, errs[0].text())
	}
	switch {
	case m.FormatVersion != FormatVersion:
		return m, fmt.Errorf("%s: formatVersion must be %d", MarkerFile, FormatVersion)
	case !external.ValidSourceName(m.Source):
		return m, fmt.Errorf("%s: source must be a source name: at most %d lowercase letters and digits, separated by . _ or -",
			MarkerFile, external.MaxSourceLen)
	}
	if m.ImageURL != "" {
		if err := checkImageURL(m.ImageURL); err != nil {
			return m, fmt.Errorf("%s: %w", MarkerFile, err)
		}
	}
	return m, nil
}

func (e fieldError) text() string {
	s := e.message
	if e.line > 0 {
		s = fmt.Sprintf("line %d: %s", e.line, s)
	}
	if e.field != "" {
		s = e.field + ": " + s
	}
	return s
}

// drop records a problem that leaves records out of the state.
func (r *Repo) drop(path, message string) {
	r.Problems = append(r.Problems, Problem{Path: path, Message: message})
	r.incomplete = true
}

func (r *Repo) walk(dir, folder string) {
	root := filepath.Join(dir, folder)
	// WalkDir does not follow symlinks, so none is read through.
	_ = filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(dir, name)
		if relErr != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		switch {
		case err != nil:
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			r.drop(rel, "cannot be read: "+err.Error())
			return nil
		case d.Type()&fs.ModeSymlink != 0:
			r.drop(rel, "symbolic links are not supported")
			return nil
		case d.IsDir():
			return nil
		case name == root:
			r.drop(rel, "must be a folder")
			return nil
		}
		ext := filepath.Ext(d.Name())
		switch lower := strings.ToLower(ext); {
		case ext == ".yaml":
		case lower == ".yaml" || lower == ".yml" || lower == ".json":
			r.drop(rel, "record files must be named *.yaml")
			return nil
		default:
			return nil // README.md and the like
		}
		switch {
		case !d.Type().IsRegular():
			r.drop(rel, "not a regular file")
		case !utf8.ValidString(rel):
			r.drop(rel, "the file name is not valid UTF-8")
		default:
			r.Files = append(r.Files, rel)
			data, err := os.ReadFile(name)
			if err != nil {
				var pe *fs.PathError
				if errors.As(err, &pe) {
					err = pe.Err
				}
				r.drop(rel, "cannot be read: "+err.Error())
				return nil
			}
			r.add(folder, rel, data)
		}
		return nil
	})
}

// stray reports the YAML files of top, an entry of dir beside the four folders:
// a record in "part/" would otherwise be lost without a word. Files and folders
// whose names start with a dot, such as .github, are left alone.
func (r *Repo) stray(dir, top string) {
	// WalkDir does not follow symlinks, so none is looked into.
	_ = filepath.WalkDir(filepath.Join(dir, top), func(name string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(dir, name)
		if relErr != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			r.drop(rel, "cannot be read: "+err.Error())
			return nil
		}
		hidden := strings.HasPrefix(d.Name(), ".")
		if d.IsDir() {
			if hidden {
				return fs.SkipDir
			}
			return nil
		}
		if hidden {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 && rel == top {
			// "part" may link to a folder with records.
			if info, err := os.Stat(name); err == nil && info.IsDir() {
				r.drop(rel, "links to folders are not supported")
				return nil
			}
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if (ext == ".yaml" || ext == ".yml") && rel != MarkerFile {
			r.drop(rel, "YAML files belong in "+strings.Join(folders, "/, ")+"/")
		}
		return nil
	})
}

// add decodes one record file into the state.
func (r *Repo) add(folder, path string, data []byte) {
	var key string
	var parsed bool
	var errs []fieldError
	switch folder {
	case Categories:
		var c external.Category
		parsed, errs = decode(data, &c)
		if parsed {
			c.Path, key = path, c.Key
			c.Parameters = nonNil(c.Parameters)
			r.State.Categories = append(r.State.Categories, c)
		}
	case Templates:
		var t external.ParameterTemplate
		parsed, errs = decode(data, &t)
		if parsed {
			t.Path, key = path, t.Key
			t.Choices = nonNil(t.Choices)
			r.State.ParameterTemplates = append(r.State.ParameterTemplates, t)
		}
	case Companies:
		var c external.Company
		parsed, errs = decode(data, &c)
		if parsed {
			c.Path, key = path, c.Key
			c.Aliases = nonNil(c.Aliases)
			r.State.Companies = append(r.State.Companies, c)
		}
	case Parts:
		var p external.Part
		parsed, errs = decode(data, &p)
		if parsed {
			p.Path, key = path, p.Key
			p.Parameters = nonNil(p.Parameters)
			r.State.Parts = append(r.State.Parts, p)
			r.addImages()
		}
	}
	if !parsed {
		r.incomplete = true
	}
	for _, e := range errs {
		msg := e.message
		if e.line > 0 {
			msg = fmt.Sprintf("line %d: %s", e.line, msg)
		}
		r.Problems = append(r.Problems, Problem{Path: path, Key: key, Field: e.field, Message: msg})
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Check returns every problem of the files: those of reading them and those
// of external.Check.
func (r *Repo) Check() []Problem {
	out := slices.Clone(r.Problems)
	for _, it := range external.Check(r.Source, r.State) {
		for _, e := range it.Errors {
			// A field that could not be read would only be reported again.
			if slices.ContainsFunc(r.Problems, func(p Problem) bool { return p.Path == it.Path && within(e.Field, p.Field) }) {
				continue
			}
			// A missing reference may be to a record that could not be read.
			if r.incomplete && e.Details["fieldCode"] == "not_found" {
				continue
			}
			out = append(out, Problem{Path: it.Path, Key: it.Key, Field: e.Field, Message: e.Message})
		}
	}
	slices.SortStableFunc(out, func(a, b Problem) int { return cmp.Compare(a.Path, b.Path) })
	return out
}

// within reports whether the field is the field outer or a part of it.
func within(field, outer string) bool {
	rest, ok := strings.CutPrefix(field, outer)
	return outer != "" && ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}
