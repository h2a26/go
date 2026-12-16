// Package migrations embeds the trust-safety schema, applied by `trust-safety migrate`
// (pgdb.Migrate). Files are append-only: change the schema with a new file.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
