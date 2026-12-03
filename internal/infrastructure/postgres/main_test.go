package postgres_test

import (
	"os"
	"testing"

	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }
