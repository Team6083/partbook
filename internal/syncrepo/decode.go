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

	"go.yaml.in/yaml/v3"
)

// fieldError is one problem of a document.
type fieldError struct {
	line    int // 0 when unknown
	field   string
	message string
}

type decoder struct{ errs []fieldError }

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
	d := &decoder{}
	several := true
	switch err := dec.Decode(&next); {
	case err == nil:
		d.fail(&next, "", "the file holds several YAML documents; write one record per file")
	case errors.Is(err, io.EOF):
		several = false
	default:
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
	if several {
		return true, d.errs // cutText only knows the first document
	}
	if cut := cutText(data, &doc); len(cut) > 0 {
		// The other errors may only follow from the missing text.
		return true, cut
	}
	return true, d.errs
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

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
				d.fail(n.Content[i], item, "a list item must not be null or empty")
				continue
			}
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
		index, known := fields[key.Value]
		switch {
		case seen[key.Value]:
			d.fail(key, name, "the field is written twice")
		case !known:
			d.fail(key, name, "unknown field")
		default:
			d.value(val, v.Field(index), name)
		}
		seen[key.Value] = true
	}
}
