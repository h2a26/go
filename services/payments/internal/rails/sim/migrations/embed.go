// Package migrations embeds the simulated rails' schema, applied only when ENV=local.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
