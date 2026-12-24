package syncrepo

// A strict decoder of one YAML document into the types of a state. The YAML
// library's own decoding is not used: it drops null list items and converts
// some scalars, and both must not happen silently here.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"
)

// fieldError is one problem of a document.
type fieldError struct {
	line    int // 0 when unknown
	field   string
	message string
}

type decoder struct {
	errs []fieldError
	// lines are those of the file, to see what follows a scalar.
	lines [][]rune
}

func (d *decoder) fail(n *yaml.Node, field, format string, args ...any) {
	d.errs = append(d.errs, fieldError{n.Line, field, fmt.Sprintf(format, args...)})
}

// decode reads the single document of data into the struct out points at.
// parsed is false when there is nothing usable in out.
func decode(data []byte, out any) (parsed bool, errs []fieldError) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, next yaml.Node
	switch err := dec.Decode(&doc); {
	case errors.Is(err, io.EOF):
		return false, []fieldError{{message: "the file is empty"}}
	case err != nil:
		return false, []fieldError{{message: strings.TrimPrefix(err.Error(), "yaml: ")}}
	}
	d := &decoder{lines: splitLines(data)}
	switch err := dec.Decode(&next); {
	case err == nil:
		d.fail(&next, "", "the file holds several YAML documents; write one record per file")
	case !errors.Is(err, io.EOF):
		d.errs = append(d.errs, fieldError{message: strings.TrimPrefix(err.Error(), "yaml: ")})
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		d.fail(root, "", "must be a mapping of fields")
		return false, d.errs
	}
	d.value(root, reflect.ValueOf(out).Elem(), "")
	return true, d.errs
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

// splitLines splits data where the YAML library does, so that its line and
// column numbers can be used.
func splitLines(data []byte) [][]rune {
	text := []rune(string(data))
	// The library reads UTF-16 with a byte order mark too.
	if len(data) >= 2 && (data[0] == 0xff && data[1] == 0xfe || data[0] == 0xfe && data[1] == 0xff) {
		units := make([]uint16, len(data)/2-1)
		for i := range units {
			hi, lo := data[2*i+2], data[2*i+3]
			if data[0] == 0xff {
				hi, lo = lo, hi
			}
			units[i] = uint16(hi)<<8 | uint16(lo)
		}
		text = utf16.Decode(units)
	}
	if len(text) > 0 && text[0] == '\ufeff' {
		text = text[1:]
	}
	var lines [][]rune
	start := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\r', '\n', '\u0085', '\u2028', '\u2029':
			lines = append(lines, text[start:i])
			if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	return append(lines, text[start:])
}

func blank(r rune) bool { return strings.ContainsRune(" \t\r\n\u0085\u2028\u2029", r) }

// cursor is a place in the lines of a file.
type cursor struct {
	lines     [][]rune
	line, col int // from 0
}

func (d *decoder) at(n *yaml.Node) cursor { return cursor{d.lines, n.Line - 1, n.Column - 1} }

// peek is the character at the cursor, or 0 at the end of a line.
func (c *cursor) peek() rune {
	if c.line < len(c.lines) && c.col < len(c.lines[c.line]) {
		return c.lines[c.line][c.col]
	}
	return 0
}

// skip moves over blanks and line ends.
func (c *cursor) skip() {
	for c.line < len(c.lines) {
		switch r := c.peek(); {
		case r == 0:
			c.line, c.col = c.line+1, 0
		case blank(r):
			c.col++
		default:
			return
		}
	}
}

// spaces moves over the spaces and tabs of the line.
func (c *cursor) spaces() {
	for c.peek() == ' ' || c.peek() == '\t' {
		c.col++
	}
}

// properties moves over the anchor and the tag of a node and what separates
// them from it, and returns the place right after the last of them.
func (c *cursor) properties() cursor {
	end := *c
	for c.peek() == '&' || c.peek() == '!' {
		for r := c.peek(); r != 0 && !blank(r); r = c.peek() {
			c.col++
		}
		end = *c
		c.skip()
		for c.peek() == '#' {
			c.line, c.col = c.line+1, 0
			c.skip()
		}
	}
	return end
}

// text moves over the text of a scalar that is written without escapes. Line
// folding only changes its blanks, so only the rest is compared.
func (c *cursor) text(s string) bool {
	for _, r := range s {
		if blank(r) {
			continue
		}
		c.skip()
		if c.peek() != r {
			return false
		}
		c.col++
	}
	return true
}

// cut reports text that was taken for a comment: a "#" after the cursor, with
// blanks before it and none after it, as in "Screw #8-32".
func (d *decoder) cut(c cursor, field string) bool {
	start := c.col
	c.spaces()
	if c.col == start || c.peek() != '#' {
		return false
	}
	rest := c.lines[c.line][c.col:]
	if len(rest) < 2 || unicode.IsSpace(rest[1]) {
		return false
	}
	d.errs = append(d.errs, fieldError{c.line + 1, field, fmt.Sprintf(
		"%q was read as a comment and cut off: put the text in quotes, or write a space after # if it is a comment",
		strings.TrimSpace(string(rest)))})
	return true
}

// plain reports whether n is a scalar without quotes that is not a block. Only
// such a one can lose text to a comment.
func plain(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Style&^yaml.TaggedStyle == 0 }

// cutScalar checks what follows the plain scalar n. For an empty one, n is
// where it would stand, as in "- #1".
func (d *decoder) cutScalar(n *yaml.Node, field string) bool {
	if !plain(n) {
		return false
	}
	c := d.at(n)
	end := c.properties()
	if n.Value != "" {
		if !c.text(n.Value) {
			return false
		}
		end = c
	}
	return d.cut(end, field)
}

// cutEmpty checks what follows the key of a value that is empty, as in
// "unit: #x". The place of such a value is not known well enough: in a flow
// mapping it is that of whatever comes next.
func (d *decoder) cutEmpty(key, val *yaml.Node, field string) bool {
	if !plain(val) {
		return false
	}
	c := d.at(key)
	quote := func() {
		if c.peek() == '"' || c.peek() == '\'' {
			c.col++
		}
	}
	quote()
	if !c.text(key.Value) {
		return false
	}
	quote()
	c.spaces()
	if c.peek() != ':' {
		return false
	}
	c.col++
	end := c
	c.spaces()
	if c.peek() == '&' || c.peek() == '!' {
		end = c.properties()
	}
	return d.cut(end, field)
}

// value stores n in v. A null leaves v empty, so that a required field is
// reported as missing by the rules of the state.
func (d *decoder) value(n *yaml.Node, v reflect.Value, field string) {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Style&yaml.TaggedStyle != 0 && n.ShortTag() != "!!str" {
		d.fail(n, field, "explicit YAML tags are not supported")
		return
	}
	if isNull(n) {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		d.value(n, p.Elem(), field)
		v.Set(p)
	case reflect.String:
		if n.Kind != yaml.ScalarNode {
			d.fail(n, field, "must be a string")
			return
		}
		// The text as written: 0805, 1e3 and 2026-01-02 stay as they are.
		v.SetString(n.Value)
	case reflect.Bool:
		if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
			d.fail(n, field, "must be true or false")
			return
		}
		v.SetBool(strings.EqualFold(n.Value, "true"))
	case reflect.Int:
		i, err := strconv.Atoi(n.Value)
		if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || err != nil {
			d.fail(n, field, "must be a whole number")
			return
		}
		v.SetInt(int64(i))
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			d.fail(n, field, "must be a list")
			return
		}
		out := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, c := range n.Content {
			item := field + "[" + strconv.Itoa(i) + "]"
			if c.Kind == yaml.AliasNode {
				c = c.Alias
			}
			if isNull(c) {
				if !d.cutScalar(n.Content[i], item) {
					d.fail(n.Content[i], item, "a list item must not be null or empty")
				}
				continue
			}
			d.cutScalar(n.Content[i], item)
			d.value(c, out.Index(i), item)
		}
		v.Set(out)
	case reflect.Struct:
		d.mapping(n, v, field)
	default:
		panic("syncrepo: cannot decode into " + v.Type().String())
	}
}

func (d *decoder) mapping(n *yaml.Node, v reflect.Value, field string) {
	if n.Kind != yaml.MappingNode {
		d.fail(n, field, "must be a mapping of fields")
		return
	}
	fields := map[string]int{}
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			fields[name] = i
		}
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			d.fail(key, field, "a field name must be a string")
			continue
		}
		name := key.Value
		if field != "" {
			name = field + "." + name
		}
		d.cutScalar(key, name)
		index, known := fields[key.Value]
		switch {
		case seen[key.Value]:
			d.fail(key, name, "the field is written twice")
		case !known:
			d.fail(key, name, "unknown field")
		default:
			// Here, not in value: an empty value is found from its key.
			if val.Value == "" {
				d.cutEmpty(key, val, name)
			} else {
				d.cutScalar(val, name)
			}
			d.value(val, v.Field(index), name)
		}
		seen[key.Value] = true
	}
}
