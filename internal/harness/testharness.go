package harness

import (
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// TestHarness is the harness `harness test-harness` implements.
const TestHarness = "test"

// testDriver runs `harness test-harness --mode MODEL`, which emits codex's events for testing, the model naming its mode. It
// takes no prompt, MCP servers or updates hook.
type testDriver struct{ driverDefaults }

func (testDriver) name() string { return TestHarness }

func (testDriver) command(m Manager, session Session) []string {
	return []string{m.Bins[session.Harness], "test-harness", "--mode", session.Model}
}

func (testDriver) parse(at time.Time, line []byte, p *parsed, t tools) { parseCodex(at, line, p, t) }

// invocation maps a model as pi and opencode do, so a models file can be tried on it.
func (testDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	return modelproviders.ProviderInvocation(model)
}
