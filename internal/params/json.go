package params

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Sets are stored as the JSON of the service's Go struct (field names as in the code,
// durations in nanoseconds). Proposals may write durations as strings ("90s").

func marshal(v any) ([]byte, error) { return json.Marshal(v) }

// unmarshal decodes body onto v (a pointer), turning duration strings into nanoseconds.
// strict refuses fields v does not have. Maps and lists the body has are emptied first: the
// decoder would otherwise keep removed entries, and mix v's elements with the body's.
func unmarshal(body []byte, v any, strict bool) error {
	var raw any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&raw); err != nil {
		return err
	}
	raw, err := durations(raw, reflect.TypeOf(v).Elem(), "")
	if err != nil {
		return err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	empty(reflect.ValueOf(v).Elem(), raw)
	d = json.NewDecoder(bytes.NewReader(b))
	if strict {
		d.DisallowUnknownFields()
	}
	return d.Decode(v)
}

// empty clears the maps and lists of v that raw has a value for.
func empty(v reflect.Value, raw any) {
	switch v.Kind() {
	case reflect.Map, reflect.Slice:
		v.SetZero()
	case reflect.Struct:
		m, _ := raw.(map[string]any)
		for i := range v.NumField() {
			name := fieldName(v.Type().Field(i))
			for k, x := range m {
				if name != "" && strings.EqualFold(k, name) {
					empty(v.Field(i), x)
				}
			}
		}
	}
}

// fieldName is a field's name in JSON, or "" when it has none.
func fieldName(f reflect.StructField) string {
	tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	switch {
	case !f.IsExported() || tag == "-":
		return ""
	case tag != "":
		return tag
	}
	return f.Name
}

// clone copies v with its maps and lists.
func clone[T any](v T) T {
	rv := reflect.ValueOf(&v).Elem()
	rv.Set(cloned(rv))
	return v
}

func cloned(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(cloned(v.Field(i)))
			}
		}
	case reflect.Map:
		if v.IsNil() {
			return out
		}
		out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), cloned(it.Value()))
		}
	case reflect.Slice:
		if v.IsNil() {
			return out
		}
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(cloned(v.Index(i)))
		}
	case reflect.Pointer:
		if !v.IsNil() {
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(cloned(v.Elem()))
		}
	}
	return out
}

var durationType = reflect.TypeFor[time.Duration]()

// durations walks raw alongside t and replaces a string where t has a time.Duration.
func durations(raw any, t reflect.Type, path string) (any, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == durationType {
		if s, ok := raw.(string); ok {
			d, err := time.ParseDuration(s)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", strings.TrimPrefix(path, "."), err)
			}
			return json.Number(strconv.FormatInt(int64(d), 10)), nil
		}
		return raw, nil
	}
	var err error
	switch t.Kind() {
	case reflect.Struct:
		m, ok := raw.(map[string]any)
		if !ok {
			return raw, nil
		}
		for i := range t.NumField() {
			f := t.Field(i)
			name := fieldName(f)
			for k, v := range m {
				if name != "" && strings.EqualFold(k, name) {
					if m[k], err = durations(v, f.Type, path+"."+name); err != nil {
						return nil, err
					}
				}
			}
		}
	case reflect.Map:
		if m, ok := raw.(map[string]any); ok {
			for k, v := range m {
				if m[k], err = durations(v, t.Elem(), path+"."+k); err != nil {
					return nil, err
				}
			}
		}
	case reflect.Slice, reflect.Array:
		if s, ok := raw.([]any); ok {
			for i, v := range s {
				if s[i], err = durations(v, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return nil, err
				}
			}
		}
	}
	return raw, nil
}

// mergePatch applies an RFC 7396 JSON merge patch to target.
func mergePatch(target, patch []byte) ([]byte, error) {
	if len(bytes.TrimSpace(patch)) == 0 {
		return nil, errors.New("the proposal has no body")
	}
	var t, p any
	if err := decodeNumbers(target, &t); err != nil {
		return nil, fmt.Errorf("active version: %w", err)
	}
	if err := decodeNumbers(patch, &p); err != nil {
		return nil, fmt.Errorf("patch: %w", err)
	}
	if _, ok := p.(map[string]any); !ok {
		return nil, errors.New("the patch must be a JSON object")
	}
	return json.Marshal(merge(t, p))
}

func decodeNumbers(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

func merge(target, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	for k, v := range p {
		// Go's decoder matches field names without case; so does the patch.
		for tk := range t {
			if tk != k && strings.EqualFold(tk, k) {
				t[k] = t[tk]
				delete(t, tk)
			}
		}
		if v == nil {
			delete(t, k)
			continue
		}
		t[k] = merge(t[k], v)
	}
	return t
}
