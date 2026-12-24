package syncrepo

import (
	"bytes"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Marshal is the content of the file of one record (a record type of the
// state). Fields that are empty are left out, and decoding the result gives v
// again, except for its path.
func Marshal(v any) ([]byte, error) {
	for _, quoteAll := range []bool{false, true} {
		data, err := encode(v, quoteAll)
		if err != nil {
			return nil, err
		}
		back := reflect.New(reflect.TypeOf(v))
		parsed, errs := decode(data, back.Interface())
		want := reflect.New(reflect.TypeOf(v)).Elem()
		want.Set(reflect.ValueOf(v))
		if f := want.FieldByName("Path"); f.IsValid() {
			f.SetString("")
		}
		if parsed && len(errs) == 0 && reflect.DeepEqual(back.Elem().Interface(), want.Interface()) {
			return data, nil
		}
	}
	return nil, fmt.Errorf("cannot write %+v as YAML without changing it", v)
}

func encode(v any, quoteAll bool) ([]byte, error) {
	n := node(reflect.ValueOf(v))
	quote(n, quoteAll)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// node builds the document of v, one of the types decode reads. It is not
// yaml.Node.Encode, which fails on some multi-line strings.
func node(v reflect.Value) *yaml.Node {
	switch v.Kind() {
	case reflect.Pointer:
		return node(v.Elem())
	case reflect.Struct:
		n := &yaml.Node{Kind: yaml.MappingNode}
		for i := range v.NumField() {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
			f := v.Field(i)
			if name == "" || name == "-" || f.IsZero() || f.Kind() == reflect.Slice && f.Len() == 0 {
				continue
			}
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, node(f))
		}
		return n
	case reflect.Slice:
		n := &yaml.Node{Kind: yaml.SequenceNode}
		for i := range v.Len() {
			n.Content = append(n.Content, node(v.Index(i)))
		}
		return n
	case reflect.Int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(v.Int(), 10)}
	case reflect.Bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v.Bool())}
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v.String()}
	}
}

// quote quotes the string values that another YAML tool, YAML 1.1 ones
// included, could read as something else.
func quote(n *yaml.Node, all bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 { // the values, not the field names
			quote(n.Content[i], all)
		}
	case yaml.ScalarNode:
		if n.ShortTag() == "!!str" && (all || ambiguous(n.Value)) {
			n.Style = yaml.DoubleQuotedStyle
		}
	default:
		for _, c := range n.Content {
			quote(c, all)
		}
	}
}

func ambiguous(s string) bool {
	switch strings.ToLower(s) {
	case "", "y", "n", "yes", "no", "on", "off", "true", "false", "null", "~", "=", "<<":
		return true
	}
	// Numbers in their many forms, and dates.
	return strings.IndexByte("0123456789+-.", s[0]) >= 0
}
