package buddymail

import (
	"context"
	"encoding/binary"
	"testing"

	mailv1 "github.com/agent-wow/agent-wow/modules/buddy-mail/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestTakeMoneyOneResultCannotConfirmTwoWrites(t *testing.T) {
	s, f := rig(t)
	f.ack, f.walletDelta = false, 0
	m, list := listedMail(t, s, 77)
	if _, err := s.TakeMoney(context.Background(), takeMoneyRequest(list, "first", 77, m.Money)); err != nil {
		t.Fatal(err)
	}
	f.ack, f.walletDelta = true, m.Money
	st, err := s.TakeMoney(context.Background(), takeMoneyRequest(list, "second", 77, m.Money))
	if err != nil || len(st.TakeMoneyReceipts) != 2 || len(f.sends) != 3 {
		t.Fatal(st, err)
	}
	for _, r := range st.TakeMoneyReceipts {
		if r.ServerAcknowledged || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || r.ConfirmedCopper != 0 {
			t.Fatalf("reply names only the envelope, but was assigned to %v", r)
		}
	}
}

func TestTakeMoneyReplayBindsSessionMailboxAndList(t *testing.T) {
	s, f := rig(t)
	m, list := listedMail(t, s, 77)
	req := takeMoneyRequest(list, "same", 77, m.Money)
	if _, err := s.TakeMoney(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*mailv1.TakeMoneyRequest){
		func(r *mailv1.TakeMoneyRequest) { r.SessionId = "other" },
		func(r *mailv1.TakeMoneyRequest) { r.MailboxGuid++ },
		func(r *mailv1.TakeMoneyRequest) { r.ListRevision++ },
	} {
		changed := proto.Clone(req).(*mailv1.TakeMoneyRequest)
		change(changed)
		if _, err := s.TakeMoney(context.Background(), changed); status.Code(err) != codes.AlreadyExists {
			t.Errorf("mismatched replay returned %v", err)
		}
	}
	if len(f.sends) != 2 {
		t.Fatal("replayed a take")
	}
}

func itemRequest(v *mailv1.State, id string, index int, revision uint64) *mailv1.TakeItemRequest {
	m := v.Mails[0]
	a := m.Attachments[index]
	return &mailv1.TakeItemRequest{SessionId: v.SessionId, RequestId: id, ListRevision: v.ListRevision, MailboxGuid: v.MailboxGuid, MailId: m.MailId, AttachmentIndex: a.AttachmentIndex, ItemGuidLow: a.ItemGuidLow, ExpectedCount: a.Count, ExpectedInventoryRevision: revision}
}

func TestTakeItemRejectionWithoutItemIdentityCannotResolveTwoAttachments(t *testing.T) {
	s, f := bagRig(t)
	f.ackBag, f.addBag = false, false
	_, v := listedMail(t, s, 77)
	if _, err := s.TakeItem(context.Background(), itemRequest(v, "a", 0, 10)); err != nil {
		t.Fatal(err)
	}
	f.ackBag, f.ackResult = true, 1
	st, err := s.TakeItem(context.Background(), itemRequest(v, "b", 1, 10))
	if err != nil || len(st.TakeItemReceipts) != 2 {
		t.Fatal(st, err)
	}
	for _, r := range st.TakeItemReceipts {
		if r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || r.ServerError != 0 {
			t.Fatalf("unbound rejection assigned to %v", r)
		}
	}
}

func TestTakeItemRequiresNewExactInventoryEvidence(t *testing.T) {
	for _, tc := range []string{"unknown", "wrong_guid", "wrong_entry", "stale"} {
		t.Run(tc, func(t *testing.T) {
			s, f := bagRig(t)
			_, v := listedMail(t, s, 77)
			f.mutation = func(w *worldv1.SnapshotResponse) {
				i := w.InventoryBags[0].Slots[0]
				switch tc {
				case "unknown":
					w.InventoryKnown = false
				case "wrong_guid":
					i.ItemGuid = uint64(uint32(i.ItemGuid))
				case "wrong_entry":
					i.Entry++
				case "stale":
					w.InventoryRevision = 12
					i.MetadataKnown = false
				}
			}
			req := itemRequest(v, "item", 0, 10)
			st, err := s.TakeItem(context.Background(), req)
			if err != nil || st.LastTakeItem.InventoryConfirmed || st.LastTakeItem.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
				t.Fatalf("missing or unrelated inventory credited: %v %v", st.GetLastTakeItem(), err)
			}
			if tc == "stale" {
				f.w.InventoryRevision = 11
				f.w.InventoryBags[0].Slots[0].MetadataKnown = true
				st, err = s.GetState(context.Background(), &emptypb.Empty{})
				if err != nil || st.LastTakeItem.InventoryConfirmed {
					t.Fatal("older observation credited", err)
				}
			}
		})
	}
}

func TestTakeItemBindsInventoryRevisionAndRejectsExistingItem(t *testing.T) {
	s, f := bagRig(t)
	_, v := listedMail(t, s, 77)
	req := itemRequest(v, "item", 0, 10)
	if _, err := s.TakeItem(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	req.ExpectedInventoryRevision = f.w.InventoryRevision
	if _, err := s.TakeItem(context.Background(), req); status.Code(err) != codes.AlreadyExists {
		t.Fatal("changed replay returned", err)
	}
	req.RequestId = "new"
	if _, err := s.TakeItem(context.Background(), req); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("item already in baseline", err)
	}
	if len(f.sends) != 2 {
		t.Fatal("duplicate item packet")
	}
}

func TestTakeMoneyPartialListDoesNotSettleUnseenMail(t *testing.T) {
	s, f := rig(t)
	m, v := listedMail(t, s, 77)
	f.ack, f.walletDelta = false, 0
	if _, err := s.TakeMoney(context.Background(), takeMoneyRequest(v, "first", 77, m.Money)); err != nil {
		t.Fatal(err)
	}
	f.list = buildMailList(buildMailRow(92, 0, 0, 5, 0, 0, 0, "other", nil))
	binary.LittleEndian.PutUint32(f.list, 2)
	_, next := listedMail(t, s, 92)
	if next.LastTakeMoney.Reconciled {
		t.Fatal("absence on a partial page is not evidence that mail 77 disappeared")
	}
}

func TestGeneralMailFlagsAndMissingMoney(t *testing.T) {
	s, f := rig(t)
	row := buildMailRow(79, 0, 0, 0, 0, 61, 7, "Zero balance", nil)
	binary.LittleEndian.PutUint32(row[7+8+16:], 9)
	f.list = buildMailList(row)
	m, v := listedMail(t, s, 79)
	if m.Flags != 9 || m.Expiry != 7 {
		t.Fatal(m)
	}
	if _, err := s.TakeMoney(context.Background(), takeMoneyRequest(v, "zero", 79, 0)); status.Code(err) != codes.FailedPrecondition || len(f.sends) != 1 {
		t.Fatal("empty money take", err)
	}
}

func TestTakeItemFreshListReconcilesAttachmentWithinRetainedEnvelope(t *testing.T) {
	s, f := bagRig(t)
	_, v := listedMail(t, s, 77)
	f.ackBag, f.addBag = false, false
	req := itemRequest(v, "item", 0, 10)
	if _, err := s.TakeItem(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	f.list = buildMailList(buildMailRow(77, 0, 0, 0, 0, 61, 1, "Party bags", []mailAttachment{{itemLow: 1001, index: 0, entry: partyBagEntry, count: 1}}))
	_, v = listedMail(t, s, 77)
	r := v.LastTakeItem
	if !r.Reconciled || r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || r.Reason != "reconciled_attachment_absent" {
		t.Fatalf("lost or guessed evidence: %v", r)
	}
}

func TestLegacyAndGeneralClaimCannotShareOneReply(t *testing.T) {
	s, f := rig(t)
	m, v := listedMail(t, s, 77)
	f.walletDelta, f.ack = 0, false
	if _, err := s.TakeMoney(context.Background(), takeMoneyRequest(v, "uncertain", 77, m.Money)); err != nil {
		t.Fatal(err)
	}
	f.walletDelta, f.ack = m.Money, true
	st, err := s.ClaimStipend(context.Background(), &mailv1.ClaimRequest{SessionId: v.SessionId, ListRevision: v.ListRevision, MailboxGuid: v.MailboxGuid, MailId: 77})
	if err != nil || st.LastTakeMoney.ServerAcknowledged || st.LastClaim.ServerAcknowledged {
		t.Fatal("assigned an ambiguous response", st, err)
	}
}
