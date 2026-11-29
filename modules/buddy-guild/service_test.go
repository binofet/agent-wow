package buddyguild

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	guildv1 "github.com/agent-wow/agent-wow/modules/buddy-guild/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type realm struct {
	modv1.SessionClient
	t              *testing.T
	s              *Service
	actor          *guildv1.Actor
	vault          *guildv1.Vault
	world          *worldv1.SnapshotResponse
	selfRank, tabs uint32
	ranks          []*guildv1.Rank
	queryName      string
	mutations      []*modv1.SendPacketRequest
	reads          modcb.GuildSetupReads
	vaultOpens     int
	writeErr       error
}

func newRealm(t *testing.T) *realm {
	t.Helper()
	f := &realm{t: t, tabs: 1, queryName: "Example Guild"}
	f.actor = &guildv1.Actor{SessionId: "session", SelfGuid: 7, GuildId: 13, VisitRevision: 1}
	f.vault = &guildv1.Vault{Guid: 0xf110000000000001 | uint64(91)<<24, Entry: 91, PositionRevision: 4}
	f.world = &worldv1.SnapshotResponse{VisitRevision: 1, Self: &worldv1.PlayerState{Guid: 7, Present: true, MapKnown: true, MapId: 0, AliveKnown: true, Alive: true},
		SelfMotionAuthority: &worldv1.OwnMotionAuthority{SelfGuid: 7, VisitRevision: 1, TransportScope: &modv1.TransportScope{ConnectionId: "connection", SelfGuid: 7, VisitBound: true, VisitRevision: 9}},
		SelfCopperKnown:     true, SelfCopper: 1_500_000, SelfCopperRevision: 21,
		RequestedGameObjects: []*worldv1.GameObjectState{{Guid: f.vault.Guid, Entry: 91, Present: true, MapKnown: true, PositionKnown: true, PositionRevision: 4, TypeKnown: true, GameObjectType: 34}}}
	for i, name := range []string{"Guild Master", "Members"} {
		r := &guildv1.Rank{Index: uint32(i), Name: name, GuildFlags: 0x43, MoneyWithdrawalLimit: 17}
		for range tabCount {
			r.Tabs = append(r.Tabs, &guildv1.TabRights{})
		}
		if i == 0 {
			r.GuildFlags = 0x1df1ff
			r.MoneyWithdrawalLimit = 0xffffffff
			for _, tab := range r.Tabs {
				tab.Flags = 255
				tab.WithdrawalStacksPerDay = 0xffffffff
			}
		}
		f.ranks = append(f.ranks, r)
	}
	f.s = NewService(f, f.actor.SessionId, f.actor.SelfGuid)
	return f
}
func zstr(b []byte, s string) []byte { return append(append(b, s...), 0) }
func word(b []byte, n uint32) []byte { return binary.LittleEndian.AppendUint32(b, n) }
func (f *realm) InvokeModule(_ context.Context, q *modv1.InvokeModuleRequest, _ ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if q.Module != "buddy-world" || q.Method != "snapshot" {
		f.t.Fatal("unexpected module invocation", q)
	}
	var input worldv1.SnapshotRequest
	if err := q.Request.UnmarshalTo(&input); err != nil || input.GameObjectEntry != 0 && input.GameObjectEntry != f.vault.Entry {
		f.t.Fatal("wrong vault query", q)
	}
	result, err := anypb.New(f.world)
	return &modv1.InvokeModuleResponse{Result: result}, err
}
func (f *realm) roster() []byte {
	b := word(nil, 3)
	b = zstr(zstr(b, ""), "")
	b = word(b, uint32(len(f.ranks)))
	for _, r := range f.ranks {
		b = word(word(b, r.GuildFlags), r.MoneyWithdrawalLimit)
		for _, tab := range r.Tabs {
			b = word(word(b, tab.Flags), tab.WithdrawalStacksPerDay)
		}
	}
	for _, m := range []struct {
		id   uint64
		rank uint32
	}{{7, f.selfRank}, {9, 1}, {11, 1}} {
		b = binary.LittleEndian.AppendUint64(b, m.id)
		b = zstr(append(b, 1), "Member")
		b = word(b, m.rank)
		b = append(b, 46, 8, 1)
		b = word(b, 12)
		b = zstr(zstr(b, ""), "")
	}
	return b
}
func (f *realm) SendPacket(ctx context.Context, q *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	if !sameVisit(f.world.GetSelfMotionAuthority().GetTransportScope(), q.TransportScope) {
		f.t.Fatal("wrong physical visit", q.TransportScope)
	}
	var code uint32
	var b []byte
	switch q.Opcode {
	case opcode.CMSGGuildInfo:
		code = opcode.SMSGGuildInfo
		b = append(zstr(nil, "Example Guild"), make([]byte, 12)...)
	case opcode.CMSGGuildQuery:
		code = opcode.SMSGGuildQueryResponse
		if len(q.Payload) != 4 || binary.LittleEndian.Uint32(q.Payload) != f.actor.GuildId {
			f.t.Fatal("wrong guild query")
		}
		b = zstr(word(nil, f.actor.GuildId), f.queryName)
		for i := 0; i < rankCount; i++ {
			name := ""
			if i < len(f.ranks) {
				name = f.ranks[i].Name
			}
			b = zstr(b, name)
		}
		b = word(append(b, make([]byte, 20)...), uint32(len(f.ranks)))
	case opcode.CMSGGuildRoster:
		code = opcode.SMSGGuildRoster
		b = f.roster()
	case opcode.MSGGuildPermissions:
		code = opcode.MSGGuildPermissions
		r := f.ranks[f.selfRank]
		b = append(word(word(word(nil, r.Index), r.GuildFlags), r.MoneyWithdrawalLimit), byte(f.tabs))
		for _, tab := range r.Tabs {
			b = word(word(b, tab.Flags), tab.WithdrawalStacksPerDay)
		}
	case opcode.CMSGGuildBankerActivate:
		f.vaultOpens++
		code = opcode.SMSGGuildBankList
		if len(q.Payload) != 9 || binary.LittleEndian.Uint64(q.Payload) != f.vault.Guid || q.Payload[8] != 1 {
			f.t.Fatal("wrong bank open", q)
		}
		b = make([]byte, 13)
		b = append(b, 1, byte(f.tabs))
		for range f.tabs {
			b = zstr(zstr(b, "Supplies"), "Icon")
		}
		b = append(b, 0)
	case opcode.CMSGGuildRank, opcode.CMSGGuildBankBuyTab:
		md, _ := metadata.FromOutgoingContext(ctx)
		got, provided := modcb.IncomingGuildSetup(metadata.NewIncomingContext(context.Background(), md))
		want, complete := f.reads.Digest(q.Opcode == opcode.CMSGGuildBankBuyTab)
		if !provided || !complete || got != want {
			f.t.Fatal("missing or different original physical guild source")
		}
		f.mutations = append(f.mutations, proto.Clone(q).(*modv1.SendPacketRequest))
		return &emptypb.Empty{}, f.writeErr
	default:
		f.t.Fatalf("unexpected guild packet 0x%x", q.Opcode)
	}
	f.reads.Observe(code, b)
	_, err := f.s.OnPacket(ctx, &modv1.WorldPacket{Opcode: code, Payload: b, TransportScope: q.TransportScope})
	return &emptypb.Empty{}, err
}
func (f *realm) inspect(vault *guildv1.Vault) *guildv1.Observation {
	f.t.Helper()
	v, err := f.s.Inspect(context.Background(), &guildv1.InspectRequest{Actor: f.actor, Vault: vault})
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}
func (f *realm) rights(v *guildv1.Observation, id string) *guildv1.SetDepositAccessRequest {
	return &guildv1.SetDepositAccessRequest{Actor: f.actor, ExpectedRevision: v.Revision, RequestId: id, RankIndex: proto.Uint32(1), TabIndex: proto.Uint32(0),
		RankMembers: []uint64{11, 9}, DailyItemWithdrawals: proto.Uint32(1), MoneyWithdrawalLimit: proto.Uint32(0)}
}
func TestGuildRankDepositConfiguration(t *testing.T) {
	ctx := context.Background()
	f := newRealm(t)
	view := f.inspect(nil)
	if view.SelfRank != 0 || view.PurchasedTabs != 1 || len(view.Members) != 3 || view.Vault != nil || f.vaultOpens != 0 {
		t.Fatal(view)
	}
	zero := f.rights(view, "keep_zero")
	zero.DailyItemWithdrawals = proto.Uint32(0)
	if r, err := f.s.SetDepositAccess(ctx, zero); err != nil || r.GetPhase() != "not_dispatched" || len(f.mutations) != 0 {
		t.Fatal("zero withdrawal was silently widened", r, err)
	}
	q := f.rights(view, "one_stack")
	f.writeErr = errors.New("lost transport result")
	r, err := f.s.SetDepositAccess(ctx, q)
	if err != nil || !r.GetTransportOutcomeUnknown() || r.RequestedStateObserved || len(f.mutations) != 1 || f.vaultOpens != 0 {
		t.Fatal(r, err)
	}
	wire := reader{data: f.mutations[0].Payload}
	if wire.word() != 1 || wire.word() != 0x43 || wire.text(15) != "Members" || wire.word() != 0 || wire.word() != 3 || wire.word() != 1 {
		t.Fatal("wrong rank fields")
	}
	for i := 1; i < tabCount; i++ {
		if wire.word() != 0 || wire.word() != 0 {
			t.Fatal("another tab changed")
		}
	}
	if wire.done() != nil {
		t.Fatal("extra rank wire fields")
	}
	again, err := f.s.SetDepositAccess(ctx, q)
	if err != nil || !again.GetTransportOutcomeUnknown() || len(f.mutations) != 1 {
		t.Fatal("same-ID replay", again, err)
	}
	newID := f.rights(view, "another")
	if _, err = f.s.SetDepositAccess(ctx, newID); err == nil || len(f.mutations) != 1 {
		t.Fatal("new-ID replay")
	}
	if r, err = f.s.Receipt(ctx, &guildv1.ReceiptRequest{Actor: f.actor, RequestId: q.RequestId}); err != nil || r.RequestedStateObserved {
		t.Fatal("write became a success", r, err)
	}
	f.ranks[1].Tabs[0] = &guildv1.TabRights{Flags: 3, WithdrawalStacksPerDay: 1}
	f.ranks[1].MoneyWithdrawalLimit = 0
	if r, err = f.s.Receipt(ctx, &guildv1.ReceiptRequest{Actor: f.actor, RequestId: q.RequestId}); err != nil || !r.RequestedStateObserved || !r.TransportOutcomeUnknown || len(f.mutations) != 1 {
		t.Fatal(r, err)
	}
}
func TestGuildSetupRequiresOriginalAuthority(t *testing.T) {
	ctx := context.Background()
	f := newRealm(t)
	f.queryName = "Another Guild"
	if _, err := f.s.Inspect(ctx, &guildv1.InspectRequest{Actor: f.actor}); err == nil {
		t.Fatal("foreign guild accepted")
	}
	f.queryName = "Example Guild"
	v := f.inspect(nil)
	q := f.rights(v, "wrong_member")
	q.RankMembers = []uint64{9}
	if r, err := f.s.SetDepositAccess(ctx, q); err != nil || r.GetPhase() != "not_dispatched" {
		t.Fatal(r, err)
	}
	f.selfRank = 1
	if r, err := f.s.SetDepositAccess(ctx, f.rights(f.inspect(nil), "ordinary_member")); err != nil || r.GetPhase() != "not_dispatched" || len(f.mutations) != 0 {
		t.Fatal("non-leader edit", r, err)
	}
	f.selfRank = 0
	f.tabs = 2
	if r, err := f.s.SetDepositAccess(ctx, f.rights(f.inspect(nil), "other_tab_zero")); err != nil || r.GetPhase() != "not_dispatched" || len(f.mutations) != 0 {
		t.Fatal("another purchased tab's zero was widened", r, err)
	}
}
func TestGuildBuyNextTabAtObservedVault(t *testing.T) {
	ctx := context.Background()
	f := newRealm(t)
	f.tabs = 0
	v := f.inspect(f.vault)
	q := &guildv1.BuyTabRequest{Actor: f.actor, RequestId: "first", Vault: f.vault, NextTabIndex: proto.Uint32(0), ExpectedCopper: proto.Uint32(v.GetSelfCopper()), ExpectedCopperRevision: v.CopperRevision, ExpectedRevision: v.Revision}
	f.world.SelfCopperRevision++
	if r, err := f.s.BuyTab(ctx, q); err != nil || r.GetPhase() != "not_dispatched" || len(f.mutations) != 0 {
		t.Fatal("wallet changed before purchase", r, err)
	}
	v = f.inspect(f.vault)
	q.RequestId = "actual_first"
	q.ExpectedRevision = v.Revision
	q.ExpectedCopperRevision = v.CopperRevision
	r, err := f.s.BuyTab(ctx, q)
	if err != nil || !r.GetTransportWritten() || r.RequestedStateObserved || len(f.mutations) != 1 || f.mutations[0].Opcode != opcode.CMSGGuildBankBuyTab {
		t.Fatal(r, err)
	}
	wire := f.mutations[0].Payload
	if len(wire) != 9 || binary.LittleEndian.Uint64(wire) != f.vault.Guid || wire[8] != 0 {
		t.Fatal(wire)
	}
	f.tabs = 1
	r, err = f.s.Receipt(ctx, &guildv1.ReceiptRequest{Actor: f.actor, RequestId: q.RequestId})
	if err != nil || !r.RequestedStateObserved || r.ObservedWalletDecrease != nil {
		t.Fatal("a new tab alone did not report the original wallet debit", r, err)
	}
	f.world.SelfCopper -= 1_000_000
	f.world.SelfCopperRevision++
	r, err = f.s.Receipt(ctx, &guildv1.ReceiptRequest{Actor: f.actor, RequestId: q.RequestId})
	if err != nil || !r.RequestedStateObserved || r.GetObservedWalletDecrease() != 1_000_000 || len(f.mutations) != 1 {
		t.Fatal(r, err)
	}
	f.world.RequestedGameObjects = nil
	if _, err = f.s.Inspect(ctx, &guildv1.InspectRequest{Actor: f.actor, Vault: f.vault}); err == nil {
		t.Fatal("missing vault accepted")
	}
}
