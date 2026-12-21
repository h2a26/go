// Package openapi holds the BFF contracts. This test keeps them valid OpenAPI: YAML flow mappings
// end a plain value at the first comma, so an unquoted comma in a description turns the rest of the
// sentence into a stray key that oapi-codegen ignores but client generators reject. Likewise YAML 1.1
// parsers, such as the Android client generator's, read a plain yes, no, on or off as a boolean, so
// those words must be quoted where they are names or values.
package openapi

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestSpecsAreValid(t *testing.T) {
	for _, name := range []string{"rider.yaml", "driver.yaml", "ops.yaml"} {
		t.Run(name, func(t *testing.T) {
			doc, err := openapi3.NewLoader().LoadFromFile(name)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if err := doc.Validate(context.Background()); err != nil {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}

// yaml11Bool finds y, n, yes, no, on or off as a plain key or list item. They are read as booleans by
// YAML 1.1 parsers.
var yaml11Bool = regexp.MustCompile(`(?i)(^|[\s\[{,])(y|n|yes|no|on|off)\s*(:\s|[],])`)

func TestNoYAML11Booleans(t *testing.T) {
	for _, name := range []string{"rider.yaml", "driver.yaml", "ops.yaml"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			code := line
			if j := strings.Index(code, "description:"); j >= 0 {
				code = code[:j]
			}
			if m := yaml11Bool.FindString(code); m != "" {
				t.Errorf("%s:%d: quote %q, or YAML 1.1 parsers read it as a boolean", name, i+1, strings.TrimSpace(m))
			}
		}
	}
}
