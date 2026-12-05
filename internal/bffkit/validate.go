package bffkit

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
)

// validator checks requests against the BFF's OpenAPI document before any domain call.
type validator struct {
	spec  *openapi3.T
	ops   map[string]*openapi3.Operation // "METHOD /pattern" without the /v1 server prefix
	paths map[string]*openapi3.PathItem
	opts  *openapi3filter.Options
}

// Prefix is the servers URL every route lives under.
const Prefix = "/v1"

// uuidFormat registers "format: uuid" once: kin-openapi checks it only when defined. The
// plain 8-4-4-4-12 hex form, as the domain services parse IDs; no version or variant check.
var uuidFormat sync.Once

const uuidPattern = `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`

func newValidator(spec *openapi3.T) *validator {
	uuidFormat.Do(func() {
		openapi3.DefineStringFormatValidator("uuid", openapi3.NewRegexpFormatValidator(uuidPattern))
	})
	v := &validator{spec: spec, ops: map[string]*openapi3.Operation{}, paths: map[string]*openapi3.PathItem{},
		opts: &openapi3filter.Options{MultiError: true, AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			v.ops[method+" "+path] = op
			v.paths[method+" "+path] = item
		}
	}
	return v
}

func (v *validator) validate(r *http.Request, pattern string, params map[string]string, domain string) *Problem {
	path := strings.TrimPrefix(pattern, Prefix)
	op, ok := v.ops[r.Method+" "+path]
	if !ok {
		return nil
	}
	in := &openapi3filter.RequestValidationInput{
		Request:    r,
		PathParams: params,
		Route:      &routers.Route{Spec: v.spec, Path: path, PathItem: v.paths[r.Method+" "+path], Method: r.Method, Operation: op},
		Options:    v.opts,
	}
	err := openapi3filter.ValidateRequest(context.WithoutCancel(r.Context()), in)
	if err == nil {
		return nil
	}
	p := NewProblem(domain, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "the request is not valid")
	p.Errors = fieldErrors(err)
	if len(p.Errors) == 0 {
		p.Errors = []FieldError{{Field: "", Message: "request does not match the API"}}
	}
	return p
}

// fieldErrors flattens kin-openapi's error tree. Type switches, not errors.As: a schema
// error's cause can itself wrap a MultiError, which errors.As would find first.
func fieldErrors(err error) []FieldError {
	switch e := err.(type) { //nolint:errorlint // deliberate: see above
	case openapi3.MultiError:
		var out []FieldError
		for _, x := range e {
			out = append(out, fieldErrors(x)...)
		}
		return out
	case *openapi3filter.RequestError:
		field := "body"
		if e.Parameter != nil {
			field = e.Parameter.In + ":" + e.Parameter.Name
		}
		var inner []FieldError
		if e.Err != nil {
			inner = fieldErrors(e.Err)
		} else {
			inner = []FieldError{{Message: e.Reason}}
		}
		for i := range inner {
			switch {
			case inner[i].Field == "":
				inner[i].Field = field
			case strings.HasPrefix(inner[i].Field, "/"):
				inner[i].Field = field + ":" + inner[i].Field
			}
		}
		return inner
	case *openapi3.SchemaError:
		msg := e.Reason
		if i := strings.LastIndex(msg, "- at "); i >= 0 { // jsonschema (OpenAPI 3.1): "- at '/x': why"
			msg = msg[i+2:]
		}
		ptr := ""
		if p := e.JSONPointer(); len(p) > 0 {
			ptr = "/" + strings.Join(p, "/")
		}
		if rest, ok := strings.CutPrefix(msg, "at '"); ok {
			if at, why, ok := strings.Cut(rest, "': "); ok {
				msg = why
				if ptr == "" && at != "" {
					ptr = at
				}
			}
		}
		return []FieldError{{Field: ptr, Message: msg}}
	default:
		msg := err.Error()
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		return []FieldError{{Message: msg}}
	}
}
