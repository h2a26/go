// Package migrations embeds the driver-supply schema, applied by `driver-supply migrate`
// (pgdb.Migrate). Files are append-only: change the schema with a new file.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
