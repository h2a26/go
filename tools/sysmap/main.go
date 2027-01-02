// Command sysmap draws the map of the whole system from its source (tools/sysmap/scan) and
// the permission tables in internal/rpcpolicy:
//
//	docs/02-hla/system-map.md   who calls whom, every event with its readers, every job
//	docs/02-hla/flows.md        the complete flows, step by step (flows.go)
//	docs/02-hla/endpoints.md    every endpoint of the apps' APIs with the RPCs behind it
//	deploy/local/observability/grafana/flows.json   the same flows, for the dashboard "Flows"
//
// It fails when the source and the tables disagree, or a flow names something that is not
// there, so the map cannot go stale: make sysmap, and make ci checks that it was run.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/h2a26/go/tools/sysmap/scan"
)

func main() {
	if err := run("."); err != nil {
		fmt.Fprintln(os.Stderr, "sysmap:", err)
		os.Exit(1)
	}
}

func run(root string) error {
	files, err := generate(root)
	if err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil { //nolint:gosec // documents
			return err
		}
	}
	return nil
}

// generate is every file the map consists of, by path.
func generate(root string) (map[string]string, error) {
	sys, err := scan.Load(root)
	if err != nil {
		return nil, err
	}
	problems, err := sys.Problems(root)
	if err != nil {
		return nil, err
	}
	m := newModel(sys)
	problems = append(problems, m.checkReacts()...)
	var drawn []drawnFlow
	for _, f := range flows {
		d, bad := m.compile(f)
		problems = append(problems, bad...)
		drawn = append(drawn, d)
	}
	if len(problems) > 0 {
		out := fmt.Sprintf("%d problems:", len(problems))
		for _, p := range problems {
			out += "\n  " + p
		}
		return nil, fmt.Errorf("%s", out)
	}
	dash, err := dashboard(drawn)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"docs/02-hla/system-map.md":                     m.systemMap(),
		"docs/02-hla/flows.md":                          flowsPage(drawn),
		"docs/02-hla/endpoints.md":                      m.endpointsPage(),
		"deploy/local/observability/grafana/flows.json": dash,
	}, nil
}
