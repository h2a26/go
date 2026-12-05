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
// strict refuses fields v does not have.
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
	d = json.NewDecoder(bytes.NewReader(b))
	if strict {
		d.DisallowUnknownFields()
	}
	return d.Decode(v)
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
			if !f.IsExported() {
				continue
			}
			name := f.Name
			if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag == "-" {
				continue
			} else if tag != "" {
				name = tag
			}
			for k, v := range m {
				if strings.EqualFold(k, name) {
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
