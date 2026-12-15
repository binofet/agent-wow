package modrt

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// A Lua policy can withdraw an unacknowledged START only by naming its
// revision, so the START's receipt must carry it.
func TestMeleeStartReceiptReportsOperationRevision(t *testing.T) {
	for _, phase := range []string{"outcome_unconfirmed_no_retry", "confirmed_attack_start"} {
		op := &policySpell{capability: "melee_start", target: 77, melee: &policyMelee{self: 5, visit: 9}}
		body, err := proto.Marshal(&actionsv1.MeleeOperation{SelfGuid: 5, TargetGuid: 77, VisitId: 9, Enabled: true,
			Phase: phase, TransportWritten: true, OperationRevision: 4242})
		if err != nil {
			t.Fatal(err)
		}
		outcome, payload, err := op.decodeMeleeEffect(body)
		if err != nil || outcome == "" || payload["operation_revision"] != "4242" || payload["phase"] != phase {
			t.Fatalf("%s: outcome %q payload %v err %v", phase, outcome, payload, err)
		}
	}
	stop := &policySpell{capability: "melee_stop", target: 77, melee: &policyMelee{self: 5, visit: 9, stop: true}}
	body, _ := proto.Marshal(&actionsv1.MeleeOperation{SelfGuid: 5, TargetGuid: 77, VisitId: 9,
		Phase: "confirmed_attack_stop", TransportWritten: true, OperationRevision: 4242})
	outcome, payload, err := stop.decodeMeleeEffect(body)
	if err != nil || outcome != behavior.ActionConfirmed {
		t.Fatal(outcome, err)
	}
	if _, present := payload["operation_revision"]; present {
		t.Fatal("a STOP receipt does not name a START revision of its own", payload)
	}
}
