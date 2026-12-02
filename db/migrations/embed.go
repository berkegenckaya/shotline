// Package migrations embeds the SQL migrations into the binary, so services
// and tests can migrate a database without the goose CLI being installed.
package migrations

import "embed"

// FS holds every *.sql migration in this directory.
//
//go:embed *.sql
var FS embed.FS
