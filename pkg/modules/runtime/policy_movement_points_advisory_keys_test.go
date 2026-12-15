package modrt

import (
	"context"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// DMW 15 Dec, release 10: Joel's client logged "movement points advisory
// output contains gameplay or unrelated fields" 65 times. The bundle's
// decide() decorated the advisory pass like an ordinary decision
// (engageIntent and the rest), and under recovery custody the recovery branch
// answered first with phase, deathRecovery or even a committed action. Go
// refused each such pass, so in-flight geometry was never refreshed.
func TestMovementPointsAdvisoryOutputCarriesOnlyAdvisoryFields(t *testing.T) {
	allowed := map[string]bool{"movementPoints": true, "movementPointStatus": true, "encounterOwnership": true, "patrolMonitor": true}
	for _, recovery := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "recovery_custody"}[recovery], func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			pointObserve(t, vm, obs, "encounter")
			if recovery {
				obs["interaction"] = map[string]any{"owner": "recovery"}
			}
			obs["navigation"].(map[string]any)["movementPoints"].(map[string]any)["reason"] = "protected_cast_pending"
			advisory := pointObserve(t, vm, obs, "movement_points")
			for key := range advisory.Output {
				if !allowed[key] {
					t.Errorf("advisory output has %q: %v", key, advisory.Output)
				}
			}
			if _, ok := advisory.Output["movementPointStatus"]; !ok {
				t.Fatal("advisory pass did not answer as an advisory", advisory.Output)
			}
		})
	}
}
