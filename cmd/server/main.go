// Command server starts ingest-api on Vercel, whose Go preset only looks
// for a server in main.go, cmd/api or cmd/server. It is the same service
// as cmd/ingest-api; everywhere else, use that one.
package main

import (
	"fmt"
	"os"

	"github.com/berkegenckaya/shotline/internal/ingestapi"
)

func main() {
	if err := ingestapi.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "ingest-api:", err)
		os.Exit(1)
	}
}
