package buddyactions

import (
	"testing"

	servedapi "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/modules/servedcheck"
)

// Every manifest rpc must reach this module's own code, never the generated
// Unimplemented stub (the gap that shipped buddy-quests.query_giver_statuses).
func TestEveryManifestRPCIsServed(t *testing.T) {
	service := &Service{}
	servedcheck.Check(t, "module.yaml",
		servedcheck.Served{Desc: &servedapi.BuddyActions_ServiceDesc, Impl: service},
		servedcheck.Served{Desc: &servedapi.OwnedItemInteractionGuard_ServiceDesc, Impl: service},
		servedcheck.Served{Desc: &servedapi.BuddyGossip_ServiceDesc, Impl: service},
	)
}
