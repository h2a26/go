// Package scan reads from the source how the services really talk to each other: which RPCs
// each one calls, which events it writes, which consumer groups read them and what they act
// on, and which RPCs stand behind every endpoint of the apps' APIs. It reads syntax only:
// an RPC is called where its request message is built, an event is written where a message
// of a topic is built with fields. tools/sysmap compares the result with internal/rpcpolicy.
package scan

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/h2a26/go/gen/openapi/driverapi"
	"github.com/h2a26/go/gen/openapi/opsapi"
	"github.com/h2a26/go/gen/openapi/riderapi"
	"github.com/h2a26/go/internal/rpcpolicy"
)

const module = "github.com/h2a26/go/"

// Group is a consumer group: who reads which topics, under which name it dead-letters, and
// the events it acts on (all of the topics' when its handler looks at none by name).
type Group struct {
	Service, Name, DLQ string
	Topics             []string
	Events             []string // full message names
}

// Job is work a service does by the clock, on one of its instances at a time.
type Job struct {
	Service, Name, Every string
}

// Endpoint is one operation of an app API with the RPCs behind it, in source order.
type Endpoint struct {
	Service, Method, Path, Operation string
	RPCs                             []string // full method names
	Roles                            []string // ops-bff: the staff roles that may call it
}

// Key is "METHOD /path", as the BFFs' route tables write it.
func (e Endpoint) Key() string { return e.Method + " " + e.Path }

// System is what the source says.
type System struct {
	Services  []string
	RPCs      []string            // every RPC of the contracts, by full name
	Calls     map[string][]string // service → full RPC names
	Writes    map[string][]string // service → full event names
	Groups    []Group
	Jobs      []Job
	Endpoints []Endpoint
	Strings   map[string]map[string]bool // service → string literals (phone message names)
}

// pkg is one directory's non-test source.
type pkg struct {
	dir   string
	funcs map[string]*fn
	vars  map[string]ast.Expr // package-level const and var values
	files map[string]map[string]string
	deps  []string // directories in this module it imports
}

type fn struct {
	recv string
	body ast.Node
	imps map[string]string
}

type scanner struct {
	root    string
	pkgs    map[string]*pkg
	rpcOf   map[string]string // full input message name → full RPC name
	eventOf map[string]string // full event name → topic
	protos  map[string]string // Go import path → proto package
}

// Load reads the repository at root.
func Load(root string) (*System, error) {
	s := &scanner{root: root, pkgs: map[string]*pkg{}, rpcOf: map[string]string{}, eventOf: map[string]string{}, protos: map[string]string{}}
	s.registry()
	dirs, err := os.ReadDir(filepath.Join(root, "services"))
	if err != nil {
		return nil, err
	}
	sys := &System{Calls: map[string][]string{}, Writes: map[string][]string{}, Strings: map[string]map[string]bool{}}
	for _, d := range dirs {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		sys.Services = append(sys.Services, d.Name())
		if err := s.service(sys, d.Name()); err != nil {
			return nil, err
		}
	}
	for _, rpc := range s.rpcOf {
		sys.RPCs = append(sys.RPCs, rpc)
	}
	slices.Sort(sys.RPCs)
	return sys, nil
}

// registry indexes the contracts linked into this program (rpcpolicy imports them all).
func (s *scanner) registry() {
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(string(f.Package()), "rh.") {
			return true
		}
		o, _ := f.Options().(*descriptorpb.FileOptions)
		goPkg, _, _ := strings.Cut(o.GetGoPackage(), ";")
		s.protos[goPkg] = string(f.Package())
		for i := range f.Services().Len() {
			ms := f.Services().Get(i).Methods()
			for j := range ms.Len() {
				m := ms.Get(j)
				s.rpcOf[string(m.Input().FullName())] = "/" + string(m.Parent().FullName()) + "/" + string(m.Name())
			}
		}
		return true
	})
	for topic, types := range rpcpolicy.EventTypes {
		for _, m := range types {
			s.eventOf[string(m.ProtoReflect().Descriptor().FullName())] = topic
		}
	}
}

func (s *scanner) service(sys *System, name string) error {
	base := filepath.Join("services", name)
	var own []string
	err := filepath.WalkDir(filepath.Join(s.root, base), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if d.Name() == "testdata" || strings.HasSuffix(d.Name(), "test") {
			return filepath.SkipDir
		}
		rel, _ := filepath.Rel(s.root, p)
		own = append(own, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	// The service's own packages, and the shared ones they use, directly or not.
	seen := map[string]bool{}
	var visit func(dir string) error
	visit = func(dir string) error {
		if seen[dir] {
			return nil
		}
		seen[dir] = true
		p, err := s.load(dir)
		if err != nil || p == nil {
			return err
		}
		for _, d := range p.deps {
			if strings.HasPrefix(d, "internal/") && d != "internal/rpcpolicy" {
				if err := visit(d); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, d := range own {
		if err := visit(d); err != nil {
			return err
		}
	}
	calls, writes, strs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for dir := range seen {
		p := s.pkgs[dir]
		if p == nil {
			continue
		}
		for _, fname := range p.names() {
			f := p.funcs[fname]
			ast.Inspect(f.body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CompositeLit:
					msg := s.message(n.Type, f.imps)
					if rpc := s.rpcOf[msg]; rpc != "" {
						calls[rpc] = true
					}
					if s.eventOf[msg] != "" && len(n.Elts) > 0 && strings.HasPrefix(dir, "services/") {
						writes[msg] = true
					}
				case *ast.BasicLit:
					if v, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil && strings.HasPrefix(dir, "services/") {
						strs[v] = true
					}
				}
				return true
			})
		}
	}
	sys.Calls[name], sys.Writes[name], sys.Strings[name] = sorted(calls), sorted(writes), strs
	for _, d := range own {
		if p := s.pkgs[d]; p != nil {
			sys.Groups = append(sys.Groups, s.groups(name, p)...)
			sys.Jobs = append(sys.Jobs, s.jobs(name, p)...)
		}
	}
	if strings.HasSuffix(name, "-bff") {
		es, err := s.endpoints(name)
		if err != nil {
			return err
		}
		sys.Endpoints = append(sys.Endpoints, es...)
	}
	return nil
}

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (p *pkg) names() []string {
	out := make([]string, 0, len(p.funcs))
	for n := range p.funcs {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func (s *scanner) load(dir string) (*pkg, error) {
	if p, ok := s.pkgs[dir]; ok {
		return p, nil
	}
	files, err := filepath.Glob(filepath.Join(s.root, dir, "*.go"))
	if err != nil {
		return nil, err
	}
	p := &pkg{dir: dir, funcs: map[string]*fn{}, vars: map[string]ast.Expr{}, files: map[string]map[string]string{}}
	deps := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		imps := map[string]string{}
		for _, im := range f.Imports {
			ip, _ := strconv.Unquote(im.Path.Value)
			alias := path.Base(ip)
			if im.Name != nil {
				alias = im.Name.Name
			}
			imps[alias] = ip
			if d, ok := strings.CutPrefix(ip, module); ok {
				deps[d] = true
			}
		}
		p.files[file] = imps
		for i, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				n, recv := d.Name.Name, ""
				if d.Recv != nil && len(d.Recv.List) > 0 {
					if len(d.Recv.List[0].Names) > 0 {
						recv = d.Recv.List[0].Names[0].Name
					}
					if _, taken := p.funcs[n]; taken { // the same method on two types
						n = fmt.Sprintf("%s#%s%d", n, path.Base(file), i)
					}
				}
				p.funcs[n] = &fn{recv: recv, body: d.Body, imps: imps}
			case *ast.GenDecl:
				p.funcs[fmt.Sprintf("decl#%s%d", path.Base(file), i)] = &fn{body: d, imps: imps}
				for _, sp := range d.Specs {
					if v, ok := sp.(*ast.ValueSpec); ok {
						for k, id := range v.Names {
							if k < len(v.Values) {
								p.vars[id.Name] = v.Values[k]
							}
						}
					}
				}
			}
		}
	}
	p.deps = sorted(deps)
	if len(p.files) == 0 {
		p = nil
	}
	s.pkgs[dir] = p
	return p, nil
}

// message is the full proto name of a generated type written alias.Name, or "".
func (s *scanner) message(t ast.Expr, imps map[string]string) string {
	sel, ok := t.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	if pp := s.protos[imps[id.Name]]; pp != "" {
		return pp + "." + sel.Sel.Name
	}
	return ""
}

// text is the value of a string expression: a literal, a constant here or in another
// package of this module, or a sum of them.
func (s *scanner) text(p *pkg, e ast.Expr, imps map[string]string) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		v, _ := strconv.Unquote(e.Value)
		return v
	case *ast.Ident:
		if v, ok := p.vars[e.Name]; ok {
			return s.text(p, v, s.importsOf(p, e.Name))
		}
	case *ast.BinaryExpr:
		return s.text(p, e.X, imps) + s.text(p, e.Y, imps)
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			if d, ok := strings.CutPrefix(imps[id.Name], module); ok {
				if q, err := s.load(d); err == nil && q != nil {
					return s.text(q, e.Sel, nil)
				}
			}
		}
	}
	return ""
}

// importsOf is the import table of the file that declares a package-level name.
func (s *scanner) importsOf(p *pkg, name string) map[string]string {
	for _, f := range p.funcs {
		g, ok := f.body.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range g.Specs {
			if v, ok := sp.(*ast.ValueSpec); ok && slices.ContainsFunc(v.Names, func(i *ast.Ident) bool { return i.Name == name }) {
				return f.imps
			}
		}
	}
	return nil
}

// jobs finds the periodic jobs a package starts: Periodic(ctx, db, "name", every, fn), or
// through a local job("name", every, fn).
func (s *scanner) jobs(service string, p *pkg) []Job {
	var out []Job
	for _, n := range p.names() {
		f := p.funcs[n]
		ast.Inspect(f.body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var args []ast.Expr
			switch fun := c.Fun.(type) {
			case *ast.SelectorExpr:
				if fun.Sel.Name == "Periodic" && len(c.Args) == 5 {
					args = c.Args[2:4]
				}
			case *ast.Ident:
				if fun.Name == "job" && len(c.Args) == 3 {
					args = c.Args[:2]
				}
			}
			if args == nil {
				return true
			}
			if name := s.text(p, args[0], f.imps); name != "" {
				out = append(out, Job{Service: service, Name: name, Every: interval(p, args[1])})
			}
			return true
		})
	}
	return out
}

// interval writes a duration as people do; a setting (s.every) is looked up where the
// settings are read: every: e.Duration("EVERY", time.Minute).
func interval(p *pkg, e ast.Expr) string {
	switch e := e.(type) {
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && id.Name == "time" {
			return map[string]string{"Second": "1 s", "Minute": "1 min", "Hour": "1 h"}[e.Sel.Name]
		}
		out := ""
		for _, n := range p.names() {
			ast.Inspect(p.funcs[n].body, func(n ast.Node) bool {
				kv, ok := n.(*ast.KeyValueExpr)
				if !ok {
					return true
				}
				k, ok := kv.Key.(*ast.Ident)
				c, isCall := kv.Value.(*ast.CallExpr)
				if ok && isCall && k.Name == e.Sel.Name && len(c.Args) == 2 {
					out = interval(p, c.Args[1])
				}
				return true
			})
		}
		return out
	case *ast.BinaryExpr:
		if n, ok := e.X.(*ast.BasicLit); ok {
			if unit := interval(p, e.Y); unit != "" {
				return n.Value + strings.TrimPrefix(unit, "1")
			}
		}
	}
	return ""
}

// groups finds the consumers a package starts.
func (s *scanner) groups(service string, p *pkg) []Group {
	var out []Group
	for _, n := range p.names() {
		f := p.funcs[n]
		ast.Inspect(f.body, func(n ast.Node) bool {
			var args []ast.Expr
			switch n := n.(type) {
			case *ast.CallExpr:
				args = n.Args
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ConsumeTopics" && f.imps["kgo"] != "" && strings.HasPrefix(p.dir, "services/") {
					g := Group{Service: service}
					for _, a := range n.Args {
						g.Topics = append(g.Topics, s.text(p, a, f.imps))
					}
					g.Events = s.all(g.Topics)
					out = append(out, g)
				}
			case *ast.CompositeLit:
				args = n.Elts
			}
			for i, a := range args {
				lit, ok := a.(*ast.CompositeLit)
				if !ok {
					continue
				}
				if t, ok := lit.Type.(*ast.SelectorExpr); !ok || t.Sel.Name != "ConsumerOptions" {
					continue
				}
				g := Group{Service: service}
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch kv.Key.(*ast.Ident).Name {
					case "Group":
						g.Name = s.text(p, kv.Value, f.imps)
					case "Name":
						g.DLQ = s.text(p, kv.Value, f.imps)
					case "Topics":
						if ts, ok := kv.Value.(*ast.CompositeLit); ok {
							for _, t := range ts.Elts {
								g.Topics = append(g.Topics, s.text(p, t, f.imps))
							}
						}
					}
				}
				if i+1 < len(args) {
					g.Events = s.handled(args[i+1], f.imps, g.Topics)
				}
				if len(g.Events) == 0 {
					g.Events = s.all(g.Topics)
				}
				out = append(out, g)
			}
			return true
		})
	}
	return out
}

func (s *scanner) all(topics []string) []string {
	var out []string
	for _, t := range topics {
		for _, m := range rpcpolicy.EventTypes[t] {
			out = append(out, string(m.ProtoReflect().Descriptor().FullName()))
		}
	}
	return out
}

// handled is the events of the topics that a handler, written pkg.Func(…), names.
func (s *scanner) handled(h ast.Expr, imps map[string]string, topics []string) []string {
	call, ok := h.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	p, err := s.load(strings.TrimPrefix(imps[id.Name], module))
	if err != nil || p == nil {
		return nil
	}
	found := map[string]bool{}
	s.walk(p, sel.Sel.Name, func(f *fn, n ast.Node) {
		if t, ok := n.(*ast.SelectorExpr); ok {
			if m := s.message(t, f.imps); slices.Contains(topics, s.eventOf[m]) {
				found[m] = true
			}
		}
	})
	var out []string
	for _, m := range s.all(topics) { // in the catalog's order
		if found[m] {
			out = append(out, m)
		}
	}
	return out
}

// walk visits a function's nodes in source order, and those of the package's functions and
// variables it names, each once.
func (s *scanner) walk(p *pkg, name string, visit func(*fn, ast.Node)) {
	seen := map[string]bool{}
	var do func(string)
	do = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		f := p.funcs[name]
		var body ast.Node
		if f != nil {
			body = f.body
		} else if v, ok := p.vars[name]; ok {
			f = &fn{imps: s.importsOf(p, name)}
			body = v
		} else {
			return
		}
		ast.Inspect(body, func(n ast.Node) bool {
			visit(f, n)
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && id.Name == f.recv && f.recv != "" {
					do(n.Sel.Name)
				}
				ast.Inspect(n.X, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok && m != n.X {
						do(id.Name)
					}
					return true
				})
			case *ast.Ident:
				do(n.Name)
			}
			return true
		})
	}
	do(name)
}

// endpoints lists an app API's operations with the RPCs its handlers call.
func (s *scanner) endpoints(service string) ([]Endpoint, error) {
	spec, err := map[string]func() (*openapi3.T, error){
		"rider-bff":  riderapi.GetSpec,
		"driver-bff": driverapi.GetSpec,
		"ops-bff":    opsapi.GetSpec,
	}[service]()
	if err != nil {
		return nil, err
	}
	p, err := s.load("services/" + service + "/internal/api")
	if err != nil {
		return nil, err
	}
	sosPkg, err := s.load("internal/bffkit/sos")
	if err != nil {
		return nil, err
	}
	roles := s.roles(p)
	var out []Endpoint
	for _, route := range spec.Paths.InMatchingOrder() {
		for method, op := range spec.Paths.Value(route).Operations() {
			e := Endpoint{Service: service, Method: method, Path: "/v1" + route, Operation: op.OperationID}
			if strings.HasPrefix(route, "/v1/") {
				e.Path = route
			}
			e.Roles = roles[e.Key()]
			add := func(rpc string) {
				if rpc != "" && !slices.Contains(e.RPCs, rpc) {
					e.RPCs = append(e.RPCs, rpc)
				}
			}
			s.walk(p, strings.ToUpper(op.OperationID[:1])+op.OperationID[1:], func(f *fn, n ast.Node) {
				switch n := n.(type) {
				case *ast.CompositeLit:
					add(s.rpcOf[s.message(n.Type, f.imps)])
				case *ast.SelectorExpr:
					if x, ok := n.X.(*ast.SelectorExpr); ok && x.Sel.Name == "SOS" { // the shared SOS path
						for _, name := range sosPkg.names() {
							g := sosPkg.funcs[name]
							ast.Inspect(g.body, func(n ast.Node) bool {
								if l, ok := n.(*ast.CompositeLit); ok {
									add(s.rpcOf[s.message(l.Type, g.imps)])
								}
								return true
							})
						}
					}
				}
			})
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Endpoint) int {
		return strings.Compare(a.Path+" "+a.Method, b.Path+" "+b.Method)
	})
	return out, nil
}

// roles reads ops-bff's route table: "METHOD /path": read(RoleA, RoleB).
func (s *scanner) roles(p *pkg) map[string][]string {
	out := map[string][]string{}
	f := p.funcs["Routes"]
	if f == nil {
		return out
	}
	ast.Inspect(f.body, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		call, ok := kv.Value.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || (id.Name != "read" && id.Name != "write") {
			return true
		}
		for _, a := range call.Args {
			out[s.text(p, kv.Key, f.imps)] = append(out[s.text(p, kv.Key, f.imps)], s.text(p, a, f.imps))
		}
		return true
	})
	return out
}
