// Command ingest-api receives sessions and shots from launch monitors.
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
