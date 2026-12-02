package doctor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/privacy"
	"github.com/crucibledx/ember/internal/setup"
)

func agentCheck(addr string, agent Agent, err error) Check {
	url := "http://" + addr + "/status"
	switch {
	case errors.Is(err, ErrNotEmber):
		return Check{ID: "agent", Status: Fail, Message: fmt.Sprintf("something answers on %s, but it is not Ember (%v)", url, err),
			Fix: "stop the program answering there, or set another listen.status in config.yaml"}
	case err != nil:
		return Check{ID: "agent", Status: Fail, Message: fmt.Sprintf("nothing answers on %s (%v)", url, err), Fix: "start Ember: ember up"}
	case !agent.Mine:
		return Check{ID: "agent", Status: Fail,
			Message: fmt.Sprintf("the Ember answering on %s runs as user %q (pid %d), not as you", url, agent.User, agent.PID),
			Fix:     "stop that Ember, or set another listen.status in config.yaml"}
	}
	return Check{ID: "agent", Status: OK, Message: fmt.Sprintf("Ember %s answers on %s (pid %d, mode %s)", agent.Version, url, agent.PID, agent.Mode)}
}

// listen checks that each listen address is free or held by this user's Ember.
func (d *doctor) listen(cfg config.Config, statusAddr string, running *Agent) []Check {
	owner := setup.PortOwner{StatusAddr: statusAddr}
	if d.setups.Listen == cfg.Listen.HTTP {
		owner.Since = d.setups.ListenSince
	}
	var checks []Check
	for _, l := range []struct{ key, raw string }{
		{"grpc", cfg.Listen.GRPC}, {"http", cfg.Listen.HTTP}, {"status", cfg.Listen.Status},
	} {
		addr, _ := config.Expand(l.raw, d.lookup) // Validate passed, so it expands
		checks = append(checks, d.listenCheck(l.key, addr, owner, running))
	}
	return checks
}

// listenCheck blames an Ember only for an address in use, and calls it yours only as setup does: your Ember answers
// on listen.status and, when setup applied this listen.http, started after it first did.
func (d *doctor) listenCheck(key, addr string, owner setup.PortOwner, running *Agent) Check {
	id := "listen." + key
	elsewhere := fmt.Sprintf("set listen.%s in config.yaml to a free address", key)
	err := d.network.CheckPort(addr, setup.PortOwner{})
	switch {
	case err == nil:
		return Check{ID: id, Status: OK, Message: addr + " is free"}
	case !errors.Is(err, setup.ErrPortInUse):
		return Check{ID: id, Status: Fail, Message: err.Error(), Fix: elsewhere}
	case running == nil:
		return Check{ID: id, Status: Fail, Message: err.Error(), Fix: "stop the process holding it, or " + elsewhere}
	case !running.Mine:
		return Check{ID: id, Status: Fail, Message: fmt.Sprintf("%s is held by the Ember of user %q (pid %d)", addr, running.User, running.PID),
			Fix: "ask that user to stop it, or " + elsewhere}
	}
	if err := d.network.CheckPort(addr, owner); err != nil {
		return Check{ID: id, Status: Fail, Message: err.Error(), Fix: "stop the process holding it, or " + elsewhere}
	}
	return Check{ID: id, Status: OK, Message: fmt.Sprintf("%s is held by your Ember (pid %d)", addr, running.PID)}
}

// hashKey shows the id of the key human ids are hashed with, never the key.
func (d *doctor) hashKey(cfg config.Config, mine *Agent) Check {
	key, _ := d.lookup(config.HashKeyVar)
	if key = strings.TrimSpace(key); key == "" {
		return Check{ID: "hash_key", Status: OK, Message: fmt.Sprintf("no hash key (privacy.human_identity: %s)", cfg.Privacy.HumanIdentity)}
	}
	id := privacy.KeyID(key)
	if mine != nil && mine.HashKeyID != "" && mine.HashKeyID != id {
		return Check{ID: "hash_key", Status: Warn,
			Message: fmt.Sprintf("hash key id %s, but the running Ember hashes with key id %s", id, mine.HashKeyID),
			Fix:     "restart Ember so it reads the current key: ember down, then ember up"}
	}
	return Check{ID: "hash_key", Status: OK, Message: "hash key id " + id}
}

// gateway checks gateway mode; the mismatch count comes from this user's Ember, mine, when it answers.
func gateway(cfg config.Config, mine *Agent) []Check {
	insecure := Check{ID: "gateway.insecure", Status: OK, Message: "gateway.insecure is false"}
	if cfg.Gateway.Insecure {
		insecure = Check{ID: "gateway.insecure", Status: Warn,
			Message: "gateway.insecure is true: the gateway may accept telemetry from other machines without a token or TLS",
			Fix:     "set gateway.token and gateway.tls in config.yaml and remove gateway.insecure"}
	}
	checks := []Check{insecure}
	switch {
	case mine == nil:
	case mine.HashKeyMismatch > 0:
		checks = append(checks, Check{ID: "gateway.hash_key", Status: Fail,
			Message: fmt.Sprintf("%d batches arrived with a hash key id other than this gateway's %s, so one human gets "+
				"different ids", mine.HashKeyMismatch, mine.HashKeyID),
			Fix: "copy EMBER_HASH_KEY from this gateway's EMBER_HOME/export.env to every agent's export.env, then restart those agents"})
	default:
		checks = append(checks, Check{ID: "gateway.hash_key", Status: OK,
			Message: fmt.Sprintf("every batch carried this gateway's hash key id %s", mine.HashKeyID)})
	}
	return checks
}

// droppedCheck lists the keys the privacy filter dropped with their counts, never their values.
func droppedCheck(agent Agent) Check {
	if len(agent.Dropped) == 0 {
		return Check{ID: "dropped", Status: OK, Message: "no attribute keys dropped"}
	}
	parts := make([]string, 0, len(agent.Dropped))
	for _, d := range agent.Dropped {
		parts = append(parts, fmt.Sprintf("%s (%d)", d.Key, d.Count))
	}
	return Check{ID: "dropped", Status: OK, Message: "dropped attribute keys: " + strings.Join(parts, ", ")}
}
