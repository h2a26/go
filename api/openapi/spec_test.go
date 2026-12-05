// Package openapi holds the BFF contracts. This test keeps them valid OpenAPI: YAML flow mappings
// end a plain value at the first comma, so an unquoted comma in a description turns the rest of the
// sentence into a stray key that oapi-codegen ignores but client generators reject.
package openapi

import (
	"context"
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
