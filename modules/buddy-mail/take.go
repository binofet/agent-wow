package buddymail

// General mail takes: TakeMoney and TakeItem expose the money and attachments of
// any listed mail to Lua policy. Which mail to take is a Lua decision; Go only
// enforces the exact bindings (list revision, mailbox, expected amounts), refuses
// COD mail, and keeps a per-request-id receipt so an uncertain write is never
// auto-replayed. The legacy ClaimStipend and ClaimBagAttachment flows are unchanged.

import (
	"context"
	"math"
	"time"

	mailv1 "github.com/agent-wow/agent-wow/modules/buddy-mail/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const takeReceiptLimit = 128

func (s *Service) listedMailLocked(mailID uint32) *mailv1.ListedMail {
	for _, m := range s.state.Mails {
		if m.MailId == mailID {
			return m
		}
	}
	return nil
}

// validateTakeListLocked binds a take to the current list: fresh, same revision
// and mailbox, the mail is listed, it is not COD, and its money matches exactly.
func (s *Service) validateTakeListLocked(r *mailv1.TakeMoneyRequest) error {
	age := s.now().Sub(s.listAt)
	if r.SessionId != s.state.SessionId || !s.state.ListKnown || age < 0 || age >= 15*time.Second || r.ListRevision != s.state.ListRevision || r.MailboxGuid != s.state.MailboxGuid {
		return status.Error(codes.FailedPrecondition, "mail list changed, expired or mailbox mismatch")
	}
	mail := s.listedMailLocked(r.MailId)
	if mail == nil {
		return status.Error(codes.FailedPrecondition, "mail is not in the current list")
	}
	if mail.Cod != 0 {
		return status.Error(codes.FailedPrecondition, "cash-on-delivery mail is never paid")
	}
	if mail.Money != r.ExpectedCopper {
		return status.Error(codes.FailedPrecondition, "listed money does not equal expected copper")
	}
	return nil
}

func (s *Service) validateTakeItemListLocked(r *mailv1.TakeItemRequest) error {
	age := s.now().Sub(s.listAt)
	if r.SessionId != s.state.SessionId || !s.state.ListKnown || age < 0 || age >= 15*time.Second || r.ListRevision != s.state.ListRevision || r.MailboxGuid != s.state.MailboxGuid {
		return status.Error(codes.FailedPrecondition, "mail list changed, expired or mailbox mismatch")
	}
	mail := s.listedMailLocked(r.MailId)
	if mail == nil {
		return status.Error(codes.FailedPrecondition, "mail is not in the current list")
	}
	if mail.Cod != 0 {
		return status.Error(codes.FailedPrecondition, "cash-on-delivery mail is never paid")
	}
	for _, a := range mail.Attachments {
		if a.AttachmentIndex == r.AttachmentIndex && a.ItemGuidLow == r.ItemGuidLow && a.Count == r.ExpectedCount {
			return nil
		}
	}
	return status.Error(codes.FailedPrecondition, "attachment is not in the current list")
}

// applyTakeMoneyWalletLocked confirms a take once the server acknowledged it and
// the wallet actually rose by the expected copper above the baseline revision.
func (s *Service) applyTakeMoneyWalletLocked(w *worldv1.SnapshotResponse) {
	if !w.SelfCopperKnown {
		return
	}
	for _, r := range s.state.TakeMoneyReceipts {
		if r.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || r.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED || !r.TransportWritten {
			continue
		}
		if w.SelfCopperRevision < r.ObservedCopperRevision {
			continue
		}
		r.ObservedCopper = w.SelfCopper
		r.ObservedCopperRevision = w.SelfCopperRevision
		r.WalletIncreaseObserved = w.SelfCopperRevision > r.BaselineCopperRevision && uint64(w.SelfCopper) >= uint64(r.BaselineCopper)+uint64(r.ExpectedCopper)
		if r.ServerAcknowledged && r.WalletIncreaseObserved && r.Status != mailv1.ClaimStatus_CLAIM_SERVER_REJECTED {
			r.Status = mailv1.ClaimStatus_CLAIM_CONFIRMED
			r.ConfirmedCopper = r.ExpectedCopper
			r.Reason = "take_money_confirmed_by_server_and_wallet"
			s.state.Phase = "take_money_confirmed_by_server_and_wallet"
		}
	}
}

func (s *Service) applyTakeMoneyResultLocked(result mailResult) {
	if result.action != 1 {
		return
	}
	for _, r := range s.state.TakeMoneyReceipts {
		if r.MailId != result.id || r.Reconciled || r.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || r.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED {
			continue
		}
		r.ServerError = result.result
		if result.result == 0 {
			r.ServerAcknowledged = true
		} else {
			r.Status = mailv1.ClaimStatus_CLAIM_SERVER_REJECTED
			r.Reason = "take_money_rejected_by_server"
			s.state.Phase = "take_money_rejected_by_server"
		}
	}
}

func (s *Service) applyTakeItemResultLocked(result mailResult) {
	if result.action != 2 {
		return
	}
	for _, r := range s.state.TakeItemReceipts {
		if r.MailId != result.id || r.Reconciled || r.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || r.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED {
			continue
		}
		if result.result == 0 {
			if result.itemLow == r.ItemGuidLow && result.count == r.ExpectedCount {
				r.ServerAcknowledged = true
			}
		} else if !r.ServerAcknowledged {
			r.ServerError, r.EquipmentError = result.result, result.equip
			r.Status = mailv1.ClaimStatus_CLAIM_SERVER_REJECTED
			r.Reason = "take_item_rejected_by_server"
			s.state.Phase = "take_item_rejected_by_server"
		}
	}
}

func itemInInventory(w *worldv1.SnapshotResponse, itemLow, count uint32) bool {
	if w == nil {
		return false
	}
	for _, b := range w.InventoryBags {
		if b == nil {
			continue
		}
		for _, item := range b.Slots {
			if item == nil || item.ItemGuid == 0 {
				continue
			}
			if uint32(item.ItemGuid) == itemLow && item.StackCount == count {
				return true
			}
		}
	}
	return false
}

func (s *Service) applyTakeItemInventoryLocked(w *worldv1.SnapshotResponse) {
	for _, r := range s.state.TakeItemReceipts {
		if r.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || r.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED || !r.TransportWritten {
			continue
		}
		if w.InventoryRevision < r.ObservedInventoryRevision {
			continue
		}
		if w.InventoryRevision > r.BaselineInventoryRevision && itemInInventory(w, r.ItemGuidLow, r.ExpectedCount) {
			r.ObservedInventoryRevision = w.InventoryRevision
			r.InventoryConfirmed = true
		}
		if r.ServerAcknowledged && r.InventoryConfirmed {
			r.Status = mailv1.ClaimStatus_CLAIM_CONFIRMED
			r.Reason = "take_item_confirmed_by_server_and_inventory"
			s.state.Phase = "take_item_confirmed_by_server_and_inventory"
		}
	}
}

// reconcileTakeReceiptsLocked runs when a fresh mail list is observed. An
// uncertain (UNCONFIRMED/WRITE_UNCONFIRMED) receipt is reconciled by what the
// fresh list shows: the mail is gone (the take landed) or still listed (it did
// not). Reconciled receipts stop blocking a new, deliberately different take.
func (s *Service) reconcileTakeReceiptsLocked(entries []mailEntry) {
	present := make(map[uint32]bool, len(entries))
	for _, e := range entries {
		present[e.id] = true
	}
	for _, r := range s.state.TakeMoneyReceipts {
		if r.Reconciled || (r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED && r.Status != mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED) {
			continue
		}
		r.Reconciled = true
		if present[r.MailId] {
			r.Reason = "reconciled_mail_still_listed"
		} else {
			r.Reason = "reconciled_mail_gone"
		}
	}
	for _, r := range s.state.TakeItemReceipts {
		if r.Reconciled || (r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED && r.Status != mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED) {
			continue
		}
		r.Reconciled = true
		if present[r.MailId] {
			r.Reason = "reconciled_mail_still_listed"
		} else {
			r.Reason = "reconciled_mail_gone"
		}
	}
}

func (s *Service) TakeMoney(ctx context.Context, in *mailv1.TakeMoneyRequest) (out *mailv1.State, err error) {
	if in == nil || len(in.RequestId) == 0 || len(in.RequestId) > 128 || in.SessionId == "" || len(in.SessionId) > 128 || in.MailId == 0 || in.MailboxGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "take money request required")
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	r := proto.Clone(in).(*mailv1.TakeMoneyRequest)
	s.mu.Lock()
	for _, prior := range s.state.TakeMoneyReceipts {
		if prior.RequestId == r.RequestId {
			if prior.MailId != r.MailId || prior.ExpectedCopper != r.ExpectedCopper {
				s.mu.Unlock()
				return nil, status.Error(codes.AlreadyExists, "request id has another immutable payload")
			}
			out = s.snapshotLocked()
			out.LastTakeMoney = proto.Clone(prior).(*mailv1.TakeMoneyReceipt)
			s.mu.Unlock()
			return out, nil
		}
	}
	// AGENTS.md 6 Dec: Go never refuses a new Lua press because an earlier one is
	// pending or UNKNOWN. A new request id for the same mail is always admitted;
	// the earlier uncertain receipt keeps its own identity and is reported to Lua
	// via PriorUnresolved on the new receipt so nothing is conflated or guessed.
	var priorUnresolved []string
	for _, prior := range s.state.TakeMoneyReceipts {
		if prior.MailId == r.MailId && !prior.Reconciled && (prior.Status == mailv1.ClaimStatus_CLAIM_UNCONFIRMED || prior.Status == mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED) {
			priorUnresolved = append(priorUnresolved, prior.RequestId)
		}
	}
	if len(s.state.TakeMoneyReceipts) >= takeReceiptLimit {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "take money receipt history full")
	}
	if err := s.validateTakeListLocked(r); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := s.reserve(call); err != nil {
		return nil, err
	}
	defer s.finish()
	if _, _, err := s.gate(call, r.MailboxGuid); err != nil {
		return nil, err
	}
	token, err := s.lease(call)
	if err != nil {
		return nil, err
	}
	defer s.release(token)
	w, _, err := s.gate(call, r.MailboxGuid)
	if err != nil {
		return nil, err
	}
	if !w.SelfCopperKnown || w.SelfCopperRevision == 0 || uint64(w.SelfCopper)+uint64(r.ExpectedCopper) > math.MaxUint32 {
		return nil, status.Error(codes.FailedPrecondition, "known wallet and copper capacity required")
	}
	s.mu.Lock()
	if err := s.validateTakeListLocked(r); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	receipt := &mailv1.TakeMoneyReceipt{
		RequestId:              r.RequestId,
		MailId:                 r.MailId,
		Status:                 mailv1.ClaimStatus_CLAIM_REQUESTED,
		ExpectedCopper:         r.ExpectedCopper,
		BaselineCopper:         w.SelfCopper,
		BaselineCopperRevision: w.SelfCopperRevision,
		ObservedCopper:         w.SelfCopper,
		ObservedCopperRevision: w.SelfCopperRevision,
		Reason:                 "take_money_waiting_for_server_and_wallet",
		PriorUnresolved:        priorUnresolved,
	}
	s.state.TakeMoneyReceipts = append(s.state.TakeMoneyReceipts, receipt)
	s.state.LastTakeMoney = receipt
	s.state.Phase = "waiting_for_take_money_server_and_wallet"
	s.mu.Unlock()
	err = s.write(call, opcode.CMSGMailTakeMoney, takeMoneyPacket(r.MailboxGuid, r.MailId))
	s.mu.Lock()
	if err != nil {
		if receipt.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED && receipt.Status != mailv1.ClaimStatus_CLAIM_SERVER_REJECTED {
			receipt.Status = mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED
			receipt.Reason = "take_money_write_unconfirmed_no_retry"
			s.state.Phase = "take_money_write_unconfirmed_no_retry"
		}
	} else {
		receipt.TransportWritten = true
	}
	s.mu.Unlock()
	if err == nil {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			if observed, e := s.world(call); e == nil {
				s.mu.Lock()
				s.applyTakeMoneyWalletLocked(observed)
				s.mu.Unlock()
			}
			s.mu.Lock()
			done := s.closed || receipt.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || receipt.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED
			s.mu.Unlock()
			if done {
				break
			}
			select {
			case <-call.Done():
				goto complete
			case <-ticker.C:
			}
		}
	}
complete:
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt.Status == mailv1.ClaimStatus_CLAIM_REQUESTED {
		receipt.Status = mailv1.ClaimStatus_CLAIM_UNCONFIRMED
		receipt.Reason = "take_money_unconfirmed_no_retry"
		s.state.Phase = "take_money_unconfirmed_no_retry"
	}
	out = s.snapshotLocked()
	out.OperationInFlight = false
	out.LastTakeMoney = proto.Clone(receipt).(*mailv1.TakeMoneyReceipt)
	return out, nil
}

func (s *Service) TakeItem(ctx context.Context, in *mailv1.TakeItemRequest) (out *mailv1.State, err error) {
	if in == nil || len(in.RequestId) == 0 || len(in.RequestId) > 128 || in.SessionId == "" || len(in.SessionId) > 128 || in.MailId == 0 || in.MailboxGuid == 0 || in.ItemGuidLow == 0 || in.AttachmentIndex > 11 || in.ExpectedCount == 0 || in.ExpectedInventoryRevision == 0 {
		return nil, status.Error(codes.InvalidArgument, "take item request required")
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	r := proto.Clone(in).(*mailv1.TakeItemRequest)
	s.mu.Lock()
	for _, prior := range s.state.TakeItemReceipts {
		if prior.RequestId == r.RequestId {
			if prior.MailId != r.MailId || prior.AttachmentIndex != r.AttachmentIndex || prior.ItemGuidLow != r.ItemGuidLow || prior.ExpectedCount != r.ExpectedCount {
				s.mu.Unlock()
				return nil, status.Error(codes.AlreadyExists, "request id has another immutable payload")
			}
			out = s.snapshotLocked()
			out.LastTakeItem = proto.Clone(prior).(*mailv1.TakeItemReceipt)
			s.mu.Unlock()
			return out, nil
		}
	}
	// AGENTS.md 6 Dec: a new request id is a new deliberate press and is never
	// refused because an earlier take of the same attachment is unconfirmed. The
	// earlier uncertain receipt keeps its own identity; report it via PriorUnresolved.
	var priorUnresolved []string
	for _, prior := range s.state.TakeItemReceipts {
		if prior.MailId == r.MailId && prior.AttachmentIndex == r.AttachmentIndex && prior.ItemGuidLow == r.ItemGuidLow && !prior.Reconciled && (prior.Status == mailv1.ClaimStatus_CLAIM_UNCONFIRMED || prior.Status == mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED) {
			priorUnresolved = append(priorUnresolved, prior.RequestId)
		}
	}
	if len(s.state.TakeItemReceipts) >= takeReceiptLimit {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "take item receipt history full")
	}
	if err := s.validateTakeItemListLocked(r); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := s.reserve(call); err != nil {
		return nil, err
	}
	defer s.finish()
	if _, _, err := s.gate(call, r.MailboxGuid); err != nil {
		return nil, err
	}
	token, err := s.lease(call)
	if err != nil {
		return nil, err
	}
	defer s.release(token)
	w, _, err := s.gate(call, r.MailboxGuid)
	if err != nil {
		return nil, err
	}
	if !w.InventoryKnown || w.InventoryRevision == 0 || w.InventoryRevision != r.ExpectedInventoryRevision {
		return nil, status.Error(codes.FailedPrecondition, "observed inventory revision must match expected")
	}
	s.mu.Lock()
	if err := s.validateTakeItemListLocked(r); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	receipt := &mailv1.TakeItemReceipt{
		RequestId:                 r.RequestId,
		MailId:                    r.MailId,
		AttachmentIndex:           r.AttachmentIndex,
		ItemGuidLow:               r.ItemGuidLow,
		Status:                    mailv1.ClaimStatus_CLAIM_REQUESTED,
		ExpectedCount:             r.ExpectedCount,
		BaselineInventoryRevision: w.InventoryRevision,
		ObservedInventoryRevision: w.InventoryRevision,
		Reason:                    "take_item_waiting_for_server_and_inventory",
		PriorUnresolved:           priorUnresolved,
	}
	s.state.TakeItemReceipts = append(s.state.TakeItemReceipts, receipt)
	s.state.LastTakeItem = receipt
	s.state.Phase = "waiting_for_take_item_server_and_inventory"
	s.mu.Unlock()
	err = s.write(call, opcode.CMSGMailTakeItem, takeItemPacket(r.MailboxGuid, r.MailId, r.ItemGuidLow))
	s.mu.Lock()
	if err != nil {
		if receipt.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED && receipt.Status != mailv1.ClaimStatus_CLAIM_SERVER_REJECTED {
			receipt.Status = mailv1.ClaimStatus_CLAIM_WRITE_UNCONFIRMED
			receipt.Reason = "take_item_write_unconfirmed_no_retry"
			s.state.Phase = "take_item_write_unconfirmed_no_retry"
		}
	} else {
		receipt.TransportWritten = true
	}
	s.mu.Unlock()
	if err == nil {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			if observed, e := s.world(call); e == nil {
				s.mu.Lock()
				s.applyTakeItemInventoryLocked(observed)
				s.mu.Unlock()
			}
			s.mu.Lock()
			done := s.closed || receipt.Status == mailv1.ClaimStatus_CLAIM_CONFIRMED || receipt.Status == mailv1.ClaimStatus_CLAIM_SERVER_REJECTED
			s.mu.Unlock()
			if done {
				break
			}
			select {
			case <-call.Done():
				goto complete
			case <-ticker.C:
			}
		}
	}
complete:
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt.Status == mailv1.ClaimStatus_CLAIM_REQUESTED {
		receipt.Status = mailv1.ClaimStatus_CLAIM_UNCONFIRMED
		receipt.Reason = "take_item_unconfirmed_no_retry"
		s.state.Phase = "take_item_unconfirmed_no_retry"
	}
	out = s.snapshotLocked()
	out.OperationInFlight = false
	out.LastTakeItem = proto.Clone(receipt).(*mailv1.TakeItemReceipt)
	return out, nil
}
