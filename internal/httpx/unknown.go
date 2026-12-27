package httpx

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// UnknownFields reports whether err is the unknown-field error of a
// json.Decoder with DisallowUnknownFields, decoding raw into v, and if so
// returns the JSON path of every unknown field (such as "parameters[1].foo")
// in the order they appear. encoding/json only names the first bare key, so
// raw is walked against the type of v; should that find nothing, the bare key
// is returned.
func UnknownFields(err error, raw []byte, v any) ([]string, bool) {
	rest, ok := strings.CutPrefix(err.Error(), "json: unknown field ")
	if !ok {
		return nil, false
	}
	var first json.RawMessage
	var out []string
	if json.NewDecoder(bytes.NewReader(raw)).Decode(&first) == nil {
		findUnknown(first, reflect.TypeOf(v), "", &out)
	}
	if len(out) == 0 {
		name, uerr := strconv.Unquote(rest)
		if uerr != nil {
			name = rest
		}
		out = []string{name}
	}
	return out, true
}

var unmarshalerType = reflect.TypeFor[json.Unmarshaler]()

// findUnknown appends to out the paths of the keys in raw that a value of
// type t has no field for. A value of another shape than t is left alone, and
// so is a type that decodes itself, optional.Optional excepted.
func findUnknown(raw json.RawMessage, t reflect.Type, path string, out *[]string) {
	for t.Kind() == reflect.Pointer && !t.Implements(unmarshalerType) {
		t = t.Elem()
	}
	if o, ok := reflect.Zero(t).Interface().(interface{ JSONValueType() reflect.Type }); ok {
		findUnknown(raw, o.JSONValueType(), path, out) // optional.Optional
		return
	}
	if t.Implements(unmarshalerType) || reflect.PointerTo(t).Implements(unmarshalerType) {
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		fields := jsonFields(t)
		eachMember(raw, func(key string, value json.RawMessage) {
			p := key
			if path != "" {
				p = path + "." + key
			}
			if ft, ok := lookupField(fields, key); ok {
				findUnknown(value, ft, p, out)
			} else {
				*out = append(*out, p)
			}
		})
	case reflect.Map:
		eachMember(raw, func(key string, value json.RawMessage) {
			findUnknown(value, t.Elem(), path+"."+key, out)
		})
	case reflect.Slice, reflect.Array:
		var elems []json.RawMessage
		if json.Unmarshal(raw, &elems) != nil {
			return
		}
		for i, e := range elems {
			findUnknown(e, t.Elem(), path+"["+strconv.Itoa(i)+"]", out)
		}
	}
}

// eachMember calls f for every member of the object raw, in order.
func eachMember(raw json.RawMessage, f func(key string, value json.RawMessage)) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return
	}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		var value json.RawMessage
		if err != nil || !ok || dec.Decode(&value) != nil {
			return
		}
		f(key, value)
	}
}

type jsonField struct {
	name string
	typ  reflect.Type
}

// lookupField matches a key as encoding/json does: exactly, else ignoring case.
func lookupField(fields []jsonField, key string) (reflect.Type, bool) {
	for _, f := range fields {
		if f.name == key {
			return f.typ, true
		}
	}
	for _, f := range fields {
		if strings.EqualFold(f.name, key) {
			return f.typ, true
		}
	}
	return nil, false
}

// jsonFields lists the JSON fields of struct type t, including those promoted
// from embedded structs; a field hides the deeper ones of the same name.
func jsonFields(t reflect.Type) []jsonField {
	var out []jsonField
	named := map[string]bool{}
	visited := map[reflect.Type]bool{}
	for level := []reflect.Type{t}; len(level) > 0; {
		var next []reflect.Type
		var found []jsonField
		for _, st := range level {
			if visited[st] {
				continue
			}
			visited[st] = true
			for i := range st.NumField() {
				f := st.Field(i)
				tag := f.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if f.Anonymous && name == "" {
					ft := f.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct {
						next = append(next, ft)
						continue
					}
				}
				if !f.IsExported() {
					continue
				}
				if name == "" {
					name = f.Name
				}
				if !named[name] {
					found = append(found, jsonField{name, f.Type})
				}
			}
		}
		for _, f := range found {
			named[f.name] = true
		}
		out = append(out, found...)
		level = next
	}
	return out
}
