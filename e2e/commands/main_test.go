//go:build e2e

package commands_test

import (
	"os"
	"testing"
	"time"

	"github.com/crucibledx/ember/e2e/harness"
)

// ember is set once by TestMain, before any test runs.
var ember *harness.Binary

// sleepEnv makes this test binary a process that only sleeps, which no ember command started.
const sleepEnv = "EMBER_E2E_SLEEP"

func TestMain(m *testing.M) {
	if os.Getenv(sleepEnv) != "" {
		time.Sleep(2 * time.Minute)
		return
	}
	bin, cleanup := harness.Build()
	defer cleanup()
	ember = bin
	m.Run()
}
