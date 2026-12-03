// Command nora is the multi-chain deposit indexer and wallet backend.
//
// This file only starts the program. The command tree is assembled in
// internal/cli, each command lives in internal/commands/<name>, and what they
// share (config, Redis, start-up steps) is in internal/app.
package main

import (
	"os"

	"github.com/LoopRail/nora/cmd/nora/internal/cli"
)

func main() { os.Exit(run()) }

// run exists so the deferred Close happens before the process exits (os.Exit skips defers).
func run() int {
	c := cli.New()
	defer c.Close()

	if err := c.Root.Execute(); err != nil {
		return 1
	}
	return 0
}
