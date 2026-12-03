package e2e

import (
	"os"
	"testing"

	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
)

// pgtest starts a Postgres only if a test asks for one, so runs that never touch the
// database pay nothing.
func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }
