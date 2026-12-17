package buddymail

import (
	"context"
	"encoding/binary"
	"sync/atomic"
	"testing"
	"time"

	mailv1 "github.com/agent-wow/agent-wow/modules/buddy-mail/api"
	discovery "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestMailCatalogSeparatesStateFromRefresh(t *testing.T) {
	reg, err := discovery.Load("..")
	if err != nil {
		t.Fatal(err)
	}
	catalog := reg.Catalog()
	for method, want := range map[string]string{
		"state": discovery.EffectRead, "list": discovery.EffectMutation,
		"take_item": discovery.EffectMutation, "take_money": discovery.EffectMutation,
	} {
		view, err := catalog.ForMethod("buddy-mail." + method)
		if err != nil {
			t.Fatal(err)
		}
		if got := view.Methods[0].Effect; got != want {
			t.Errorf("buddy-mail.%s effect %q, want %q", method, got, want)
		}
	}
}

// Hold only the first post-write observation. The next deliberate press must
// be able to use the mailbox while the first caller is awaiting its outcome.
type blockFirstTakeObservation struct {
	sessionAPI
	snapshots atomic.Int32
	waiting   chan struct{}
}

func (b *blockFirstTakeObservation) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if r.Module == "buddy-world" && r.Method == "snapshot" && b.snapshots.Add(1) == 3 {
		close(b.waiting)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return b.sessionAPI.InvokeModule(ctx, r, opts...)
}

func TestTakePendingDoesNotHoldTransportOrLease(t *testing.T) {
	for _, kind := range []string{"item", "money"} {
		t.Run(kind, func(t *testing.T) {
			s, f := bagRig(t)
			f.list = buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 7, "Mail", []mailAttachment{{itemLow: 1000, entry: partyBagEntry, count: 1}}))
			f.ackBag, f.addBag, f.ack, f.walletDelta = false, false, false, 0
			_, v := listedMail(t, s, 77)
			block := &blockFirstTakeObservation{sessionAPI: s.session, waiting: make(chan struct{})}
			s.session = block
			s.timeout = 5 * time.Second
			take := func(ctx context.Context, id string) (*mailv1.State, error) {
				if kind == "item" {
					return s.TakeItem(ctx, itemRequest(v, id, 0, 10))
				}
				return s.TakeMoney(ctx, takeMoneyRequest(v, id, 77, 10000))
			}
			first, stopFirst := context.WithCancel(context.Background())
			defer stopFirst()
			done := make(chan error, 1)
			go func() { _, err := take(first, "first"); done <- err }()
			select {
			case <-block.waiting:
			case err := <-done:
				t.Fatalf("first take exited before observation: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("first take never reached observation")
			}
			if f.releases != 2 {
				t.Errorf("mail lease held while observing, releases=%d", f.releases)
			}
			if _, err := take(context.Background(), "first"); err != nil || len(f.sends) != 2 {
				t.Fatal("pending request replay", err)
			}
			second, stopSecond := context.WithCancel(context.Background())
			defer stopSecond()
			f.ackBag, f.ack = true, true
			f.beforeBagReturn, f.beforeWriteReturn = stopSecond, stopSecond
			st, err := take(second, "second")
			stopFirst()
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			if err != nil || len(f.sends) != 3 || f.releases != 3 || st.OperationInFlight {
				t.Fatal("blocked second transport or leaked lease", err, len(f.sends), f.releases)
			}
			var prior []string
			if kind == "item" {
				if len(st.TakeItemReceipts) != 2 || st.TakeItemReceipts[0].Status != mailv1.ClaimStatus_CLAIM_REQUESTED || st.TakeItemReceipts[0].ServerAcknowledged || st.LastTakeItem.ServerAcknowledged || !st.LastTakeItem.TransportWritten {
					t.Fatal(st)
				}
				prior = st.LastTakeItem.PriorUnresolved
			} else {
				if len(st.TakeMoneyReceipts) != 2 || st.TakeMoneyReceipts[0].Status != mailv1.ClaimStatus_CLAIM_REQUESTED || st.TakeMoneyReceipts[0].ServerAcknowledged || st.LastTakeMoney.ServerAcknowledged || !st.LastTakeMoney.TransportWritten {
					t.Fatal(st)
				}
				prior = st.LastTakeMoney.PriorUnresolved
			}
			if len(prior) != 1 || prior[0] != "first" {
				t.Fatal("missing pending receipt", prior)
			}
		})
	}
}

func TestMailOneWalletIncreaseCannotConfirmTwoClaims(t *testing.T) {
	for _, legacy := range []string{"neither", "first", "second"} {
		t.Run(legacy, func(t *testing.T) {
			s, f := rig(t)
			f.list = buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 1, "Training stipend", nil), buildMailRow(88, 0, 0, 10000, 0, 61, 1, "Training stipend", nil))
			_, v := listedMail(t, s, 77)
			take := func(id uint32, key string, delta uint32) {
				t.Helper()
				f.walletDelta, f.ackID = delta, id
				var err error
				if legacy == key {
					_, err = s.ClaimStipend(context.Background(), &mailv1.ClaimRequest{SessionId: v.SessionId, MailboxGuid: v.MailboxGuid, ListRevision: v.ListRevision, MailId: id})
				} else {
					_, err = s.TakeMoney(context.Background(), takeMoneyRequest(v, key, id, 10000))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			take(77, "first", 0)
			take(88, "second", 10000)
			st, err := s.GetState(context.Background(), &emptypb.Empty{})
			if err != nil || len(f.sends) != 3 || f.w.SelfCopper != 10500 || f.w.SelfCopperRevision != 2 {
				t.Fatal(err, st)
			}
			for _, r := range st.TakeMoneyReceipts {
				if !r.ServerAcknowledged || r.ConfirmedCopper != 0 || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
					t.Errorf("attributed ambiguous wallet credit to %v", r)
				}
			}
			if r := st.LastClaim; r != nil && (!r.ServerAcknowledged || r.ConfirmedCopper != 0 || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED) {
				t.Errorf("attributed ambiguous stipend %v", r)
			}
		})
	}
}

func TestTakeRelistPreservesAcknowledgedLateEffects(t *testing.T) {
	for _, kind := range []string{"money", "item"} {
		t.Run(kind, func(t *testing.T) {
			s, f := bagRig(t)
			f.list = buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 7, "Mail", []mailAttachment{{itemLow: 1000, entry: partyBagEntry, count: 1}}))
			f.addBag, f.walletDelta = false, 0
			_, v := listedMail(t, s, 77)
			var err error
			if kind == "money" {
				_, err = s.TakeMoney(context.Background(), takeMoneyRequest(v, "first", 77, 10000))
			} else {
				_, err = s.TakeItem(context.Background(), itemRequest(v, "first", 0, 10))
			}
			if err != nil {
				t.Fatal(err)
			}
			f.list = buildMailList(buildMailRow(88, 0, 0, 0, 0, 61, 2, "Other", nil))
			_, next := listedMail(t, s, 88)
			if kind == "money" {
				if r := next.LastTakeMoney; !r.ServerAcknowledged || !r.Reconciled || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
					t.Fatal(r)
				}
				f.w.SelfCopper, f.w.SelfCopperRevision = 10500, 2
			} else {
				if r := next.LastTakeItem; !r.ServerAcknowledged || !r.Reconciled || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
					t.Fatal(r)
				}
				f.addLocked(1000)
			}
			st, err := s.GetState(context.Background(), &emptypb.Empty{})
			if err != nil || len(f.sends) != 3 {
				t.Fatal(err, "replay", len(f.sends))
			}
			if kind == "money" {
				if r := st.LastTakeMoney; r.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED || r.ConfirmedCopper != 10000 {
					t.Fatal("late credit lost", r)
				}
			} else if r := st.LastTakeItem; r.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED || !r.InventoryConfirmed {
				t.Fatal("late inventory lost", r)
			}
		})
	}
}

func TestMailSeparateWalletIncreasesEachConfirmOnce(t *testing.T) {
	s, f := rig(t)
	f.list = buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 1, "Training stipend", nil), buildMailRow(88, 0, 0, 10000, 0, 61, 1, "Other", nil))
	_, v := listedMail(t, s, 77)
	if _, err := s.ClaimStipend(context.Background(), &mailv1.ClaimRequest{SessionId: v.SessionId, MailboxGuid: v.MailboxGuid, ListRevision: v.ListRevision, MailId: 77}); err != nil {
		t.Fatal(err)
	}
	f.ackID = 88
	st, err := s.TakeMoney(context.Background(), takeMoneyRequest(v, "second", 88, 10000))
	if err != nil || st.LastClaim.ConfirmedCopper != 10000 || st.LastTakeMoney.ConfirmedCopper != 10000 || st.LastClaim.ObservedCopperRevision != 2 || st.LastTakeMoney.ObservedCopperRevision != 3 || st.LastTakeMoney.ObservedCopper != 20500 {
		t.Fatal(st, err)
	}
}

// A list response has no request ID. Even with FIFO delivery, a timed-out
// list can supply the next request's response. A second refresh may therefore
// show contents from before the first take. Only the ACK identifies the mail.
func TestTakeLateAckAfterDelayedLists(t *testing.T) {
	for _, kind := range []string{"money", "item"} {
		for _, second := range []bool{false, true} {
			name := kind + "/unique"
			if second {
				name = kind + "/ambiguous"
			}
			t.Run(name, func(t *testing.T) {
				s, f := bagRig(t)
				old := buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 7, "Mail", []mailAttachment{{itemLow: 1000, entry: partyBagEntry, count: 1}}))
				f.list = nil
				f.ackBag, f.ack, f.addBag, f.walletDelta = false, false, false, 0
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f.beforeWriteReturn = cancel
				if st, err := s.List(ctx, &mailv1.ListRequest{}); err != nil || st.ListKnown || len(f.sends) != 1 {
					t.Fatal("expected outstanding list", err, st)
				}
				f.beforeWriteReturn = nil
				f.list = old // L1 receives delayed L0.
				_, v := listedMail(t, s, 77)
				take := func(v *mailv1.State, key string) {
					t.Helper()
					var err error
					if kind == "money" {
						_, err = s.TakeMoney(context.Background(), takeMoneyRequest(v, key, 77, 10000))
					} else {
						_, err = s.TakeItem(context.Background(), itemRequest(v, key, 0, 10))
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				take(v, "A")
				_, next := listedMail(t, s, 77) // L2 receives L1, sent before A.
				wantSends := 4
				if second {
					take(next, "B")
					wantSends++
				}
				var packet []byte
				if kind == "money" {
					packet = make([]byte, 12)
					binary.LittleEndian.PutUint32(packet, 77)
					binary.LittleEndian.PutUint32(packet[4:], 1)
					f.w.SelfCopper, f.w.SelfCopperRevision = 10500, 2
				} else {
					packet = bagAck(77, 1000, 1, 0)
					f.addLocked(1000)
				}
				_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSendMailResult, Payload: packet})
				st, err := s.GetState(context.Background(), &emptypb.Empty{})
				if err != nil || len(f.sends) != wantSends {
					t.Fatal("unexpected transport", len(f.sends), err)
				}
				check := func(id string, status mailv1.ClaimStatus, ack, relisted bool, prior []string) {
					t.Helper()
					if id == "A" && !relisted {
						t.Error("lost list observation")
					}
					if second {
						if id == "B" && (len(prior) != 1 || prior[0] != "A") {
							t.Error("lost unresolved A", prior)
						}
						if ack || status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
							t.Errorf("ambiguous ACK assigned to %s: %v", id, status)
						}
					} else if id != "A" || !ack || status != mailv1.ClaimStatus_CLAIM_CONFIRMED {
						t.Errorf("unique late ACK lost for %s: %v", id, status)
					}
				}
				if len(st.TakeMoneyReceipts)+len(st.TakeItemReceipts) != wantSends-3 {
					t.Fatal("missing receipts")
				}
				for _, r := range st.TakeMoneyReceipts {
					check(r.RequestId, r.Status, r.ServerAcknowledged, r.Reconciled, r.PriorUnresolved)
				}
				for _, r := range st.TakeItemReceipts {
					check(r.RequestId, r.Status, r.ServerAcknowledged, r.Reconciled, r.PriorUnresolved)
				}
			})
		}
	}
}

func TestTakeRelistedUnknownMoneyRemainsWalletCandidate(t *testing.T) {
	s, f := rig(t)
	f.list = buildMailList(buildMailRow(77, 0, 0, 10000, 0, 61, 1, "A", nil), buildMailRow(88, 0, 0, 10000, 0, 61, 1, "B", nil))
	f.ack, f.walletDelta = false, 0
	_, v := listedMail(t, s, 77)
	if _, err := s.TakeMoney(context.Background(), takeMoneyRequest(v, "A", 77, 10000)); err != nil {
		t.Fatal(err)
	}
	_, next := listedMail(t, s, 88)
	f.ack, f.ackID, f.walletDelta = true, 88, 10000
	st, err := s.TakeMoney(context.Background(), takeMoneyRequest(next, "B", 88, 10000))
	if err != nil || !st.TakeMoneyReceipts[0].Reconciled || !st.LastTakeMoney.ServerAcknowledged || st.LastTakeMoney.ConfirmedCopper != 0 || st.LastTakeMoney.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
		t.Fatal("mail-specific ACK cannot identify the wallet increase", err, st)
	}
}
