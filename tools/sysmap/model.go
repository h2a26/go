package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/h2a26/go/internal/rpcpolicy"
	"github.com/h2a26/go/tools/sysmap/scan"
)

// model answers questions about the scanned system by the short names the map uses.
type model struct {
	sys     *scan.System
	rpcs    map[string]string   // "PricingService/ClaimQuote" → the service that answers ("" for the parameter RPCs)
	topics  map[string]string   // event → topic
	readers map[string][]string // event → services that act on it
	jobs    map[string]bool     // "service name"
}

const device = "device.outbound.v1"

func short(full string) string { return full[strings.LastIndexAny(full, ".")+1:] }

func shortRPC(full string) string { return short(strings.TrimPrefix(full, "/")) }

func newModel(sys *scan.System) *model {
	m := &model{sys: sys, rpcs: map[string]string{}, topics: map[string]string{}, readers: map[string][]string{}, jobs: map[string]bool{}}
	for _, svc := range rpcpolicy.Services() {
		for rpc := range rpcpolicy.For(svc) {
			if _, twice := m.rpcs[shortRPC(rpc)]; twice {
				m.rpcs[shortRPC(rpc)] = ""
			} else {
				m.rpcs[shortRPC(rpc)] = svc
			}
		}
	}
	for topic, types := range rpcpolicy.EventTypes {
		for _, t := range types {
			m.topics[string(t.ProtoReflect().Descriptor().Name())] = topic
		}
	}
	for _, g := range sys.Groups {
		for _, e := range g.Events {
			if n := short(e); !slices.Contains(m.readers[n], g.Service) {
				m.readers[n] = append(m.readers[n], g.Service)
			}
		}
	}
	for _, j := range sys.Jobs {
		m.jobs[j.Service+" "+j.Name] = true
	}
	return m
}

func (m *model) calls(svc, rpc string) bool {
	return slices.ContainsFunc(m.sys.Calls[svc], func(r string) bool { return shortRPC(r) == rpc })
}

func (m *model) endpoint(service, key string) (scan.Endpoint, bool) {
	for _, e := range m.sys.Endpoints {
		if e.Service == service && strings.Replace(e.Key(), " /v1/", " /", 1) == key {
			return e, true
		}
	}
	return scan.Endpoint{}, false
}

// groups are the consumer groups of a service that act on an event.
func (m *model) groups(service, event string) []string {
	var out []string
	for _, g := range m.sys.Groups {
		if g.Service == service && g.Name != "" && slices.ContainsFunc(g.Events, func(e string) bool { return short(e) == event }) {
			out = append(out, g.Name)
		}
	}
	return out
}

// checkReacts compares reacts.go with what the handlers look at.
func (m *model) checkReacts() []string {
	var bad []string
	for topic := range rpcpolicy.EventTypes {
		if keys[topic] == "" {
			bad = append(bad, "reacts.go has no key for "+topic)
		}
	}
	if len(keys) > len(rpcpolicy.EventTypes) {
		bad = append(bad, "reacts.go has a key for a topic that is gone")
	}
	have := map[string]bool{}
	for e, svcs := range m.readers {
		for _, s := range svcs {
			have[e+" "+s] = true
			if reacts[e+" "+s] == "" {
				bad = append(bad, fmt.Sprintf("reacts.go does not say what %s does on %s", s, e))
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(reacts)) {
		if !have[k] {
			bad = append(bad, fmt.Sprintf("reacts.go: %q is not so", k))
		}
	}
	return bad
}

// arrow is one line of a drawn flow.
type arrow struct {
	Kind     string // tap, call, event, phone, stream, job, out, when, done
	From, To string
	What     string // the name: endpoint, RPC, event, message, job
	Why      string
	Topic    string
	Groups   []string // the consumer groups that read it
}

type drawnFlow struct {
	flow
	Arrows []arrow
}

var bffOf = map[string]string{riderApp: "rider-bff", driverApp: "driver-bff", console: "ops-bff", "anyone with the link": "rider-bff"}

// compile checks a flow against the source and fills in what the source knows.
func (m *model) compile(f flow) (drawnFlow, []string) {
	d := drawnFlow{flow: f}
	var bad []string
	wrong := func(format string, a ...any) { bad = append(bad, "flow "+f.ID+": "+fmt.Sprintf(format, a...)) }
	open := false
	for _, s := range f.Steps {
		switch s.kind {
		case "tap":
			bff := bffOf[s.from]
			e, ok := m.endpoint(bff, s.what)
			if !ok {
				wrong("%s has no endpoint %s", bff, s.what)
				continue
			}
			d.Arrows = append(d.Arrows, arrow{Kind: "tap", From: s.from, To: bff, What: s.what})
			for _, rpc := range e.RPCs {
				to := m.rpcs[shortRPC(rpc)]
				if to == "" {
					to = "the rule's owner"
				}
				d.Arrows = append(d.Arrows, arrow{Kind: "call", From: bff, To: to, What: shortRPC(rpc)})
			}
		case "call":
			if !m.calls(s.from, s.what) {
				wrong("%s does not call %s", s.from, s.what)
			}
			d.Arrows = append(d.Arrows, arrow{Kind: "call", From: s.from, To: m.rpcs[s.what], What: s.what, Why: s.why})
		case "event":
			topic := m.topics[s.what]
			if !slices.Contains(rpcpolicy.EventProducers[topic], s.from) {
				wrong("%s does not write %s", s.from, s.what)
			}
			if len(m.readers[s.what]) == 0 {
				d.Arrows = append(d.Arrows, arrow{Kind: "event", From: s.from, To: "Kafka", What: s.what, Topic: topic})
			}
			for _, r := range m.readers[s.what] {
				d.Arrows = append(d.Arrows, arrow{Kind: "event", From: s.from, To: r, What: s.what, Topic: topic,
					Why: reacts[s.what+" "+r], Groups: m.groups(r, s.what)})
			}
		case "phone":
			if !m.sys.Strings[s.from][s.what] || !slices.Contains(rpcpolicy.EventProducers[device], s.from) {
				wrong("%s sends no %s to a phone", s.from, s.what)
			}
			d.Arrows = append(d.Arrows, arrow{Kind: "event", From: s.from, To: "push-router", What: s.what, Topic: device,
				Groups: m.groups("push-router", "OutboundMessage")},
				arrow{Kind: "deliver", From: "push-router", To: "device-gateway", What: "GatewayInternalService/Deliver"})
			for to := range strings.SplitSeq(s.to, ",") {
				d.Arrows = append(d.Arrows, arrow{Kind: "phone", From: "device-gateway", To: to, What: s.what})
			}
		case "stream":
			if !slices.Contains(deviceRPCs(), s.what) {
				wrong("device-gateway has no %s", s.what)
			}
			d.Arrows = append(d.Arrows, arrow{Kind: "stream", From: s.from, To: "device-gateway", What: s.what, Why: s.why})
		case "job":
			if !m.jobs[s.from+" "+s.what] {
				wrong("%s has no job %s", s.from, s.what)
			}
			d.Arrows = append(d.Arrows, arrow{Kind: "job", From: s.from, To: s.from, What: s.what, Why: s.why})
		case "out":
			d.Arrows = append(d.Arrows, arrow{Kind: "out", From: s.from, To: s.to, Why: s.why})
		case "when":
			if open {
				d.Arrows = append(d.Arrows, arrow{Kind: "done"})
			}
			open = true
			d.Arrows = append(d.Arrows, arrow{Kind: "when", Why: s.why})
		case "done":
			open = false
			d.Arrows = append(d.Arrows, arrow{Kind: "done"})
		}
	}
	if open {
		d.Arrows = append(d.Arrows, arrow{Kind: "done"})
	}
	return d, bad
}

// uncalled are the RPCs that no service calls: written ahead of their caller, or left behind by it.
func (m *model) uncalled() []string {
	called := map[string]bool{}
	for _, rpcs := range m.sys.Calls {
		for _, rpc := range rpcs {
			called[shortRPC(rpc)] = true
		}
	}
	for _, e := range m.sys.Endpoints {
		for _, rpc := range e.RPCs {
			called[shortRPC(rpc)] = true
		}
	}
	for _, rpc := range deviceRPCs() {
		called[rpc] = true
	}
	var out []string
	for _, rpc := range m.sys.RPCs {
		if !called[shortRPC(rpc)] {
			out = append(out, shortRPC(rpc))
		}
	}
	return out
}

// deviceRPCs is the API that the phones call on device-gateway itself.
func deviceRPCs() []string {
	return []string{"DeviceService/ReportLocations", "DeviceService/Subscribe", "DeviceService/Sync", "DeviceService/Ack"}
}
