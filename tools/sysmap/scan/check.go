package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/rpcpolicy"
)

// servers is the services that answer an RPC: one, but for the parameter RPCs (ADR-0018).
func servers(rpc string) []string {
	var out []string
	for _, svc := range rpcpolicy.Services() {
		if _, ok := rpcpolicy.For(svc)[rpc]; ok {
			out = append(out, svc)
		}
	}
	return out
}

// Problems is where the source and the tables of internal/rpcpolicy disagree: each is a
// call that will be refused, a permission nobody needs, or an event nobody can read.
func (sys *System) Problems(root string) ([]string, error) {
	var out []string
	bad := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }

	called := map[string][]string{} // rpc → callers
	for _, svc := range sys.Services {
		for _, rpc := range sys.Calls[svc] {
			called[rpc] = append(called[rpc], svc)
			to := servers(rpc)
			if len(to) == 0 {
				bad("%s calls %s, which no policy lists", svc, rpc)
			}
			for _, s := range to {
				r := rpcpolicy.For(s)[rpc]
				if s != svc && !slices.Contains(r.Callers, svc) && (svc != grpcx.OpsBFF || len(r.Staff) == 0) {
					bad("%s calls %s, which %s refuses it", svc, rpc, s)
				}
			}
		}
	}
	for _, svc := range rpcpolicy.Services() {
		for rpc, r := range rpcpolicy.For(svc) {
			callers := slices.Clone(r.Callers)
			if len(r.Staff) > 0 {
				callers = append(callers, grpcx.OpsBFF)
			}
			for _, c := range callers {
				if !slices.Contains(called[rpc], c) {
					bad("%s may call %s, but does not", c, rpc)
				}
			}
		}
	}

	wrote := map[string][]string{} // event → services
	for _, svc := range sys.Services {
		for _, e := range sys.Writes[svc] {
			if svc == rpcpolicy.Pricing && strings.HasPrefix(e, "rh.payments.") {
				continue // pricing keeps a rider's debt in Valkey in the form of payments' event
			}
			wrote[e] = append(wrote[e], svc)
		}
	}
	read := map[string]bool{}
	dlqs := map[string]bool{}
	for _, g := range sys.Groups {
		for _, t := range g.Topics {
			if len(rpcpolicy.EventProducers[t]) == 0 {
				bad("group %q of %s reads topic %q, which has no producer", g.Name, g.Service, t)
			}
			if g.DLQ != "" {
				dlqs[t+".dlq."+g.DLQ] = true
			}
		}
		for _, e := range g.Events {
			read[e] = true
		}
	}
	shared := map[string]bool{"platform.params.activated.v1": true, "safety.sos.fallback.v1": true, "ops.audit.v1": true} // written by shared packages
	for topic, types := range rpcpolicy.EventTypes {
		var from []string
		for _, m := range types {
			e := string(m.ProtoReflect().Descriptor().FullName())
			if len(wrote[e]) == 0 && !shared[topic] {
				bad("nobody writes %s on %s", e, topic)
			}
			for _, svc := range wrote[e] {
				from = append(from, svc)
				if !slices.Contains(rpcpolicy.EventProducers[topic], svc) {
					bad("%s writes %s, but is no producer of %s", svc, e, topic)
				}
			}
		}
		for _, svc := range rpcpolicy.EventProducers[topic] {
			if !shared[topic] && !slices.Contains(from, svc) {
				bad("%s is a producer of %s, but writes nothing there", svc, topic)
			}
		}
	}

	// The broker creates no topic by itself: a missing one stops its producer, and a missing
	// dead-letter topic stops a consumer at the first record it cannot read.
	b, err := os.ReadFile(filepath.Join(root, "deploy/local/kafka/topics.txt"))
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] != "#" {
			have[f[0]] = true
		}
	}
	for topic := range rpcpolicy.EventTypes {
		if !have[topic] {
			bad("topics.txt does not create %s", topic)
		}
	}
	for t := range dlqs {
		if !have[t] {
			bad("topics.txt does not create %s", t)
		}
	}
	for t := range have {
		if rpcpolicy.EventTypes[t] == nil && !dlqs[t] {
			bad("topics.txt creates %s, which nobody uses", t)
		}
	}

	for _, e := range sys.Endpoints {
		for _, rpc := range e.RPCs {
			for _, role := range e.Roles {
				if !slices.ContainsFunc(servers(rpc), func(s string) bool { return slices.Contains(rpcpolicy.For(s)[rpc].Staff, role) }) {
					bad("%s lets %s in, whom %s refuses", e.Key(), role, rpc)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
