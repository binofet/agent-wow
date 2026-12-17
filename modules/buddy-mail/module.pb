
ä
google/protobuf/any.protogoogle.protobuf"6
Any
type_url (	RtypeUrl
value (RvalueBv
com.google.protobufBAnyProtoPZ,google.golang.org/protobuf/types/known/anypb¢GPBªGoogle.Protobuf.WellKnownTypesbproto3
¾
google/protobuf/empty.protogoogle.protobuf"
EmptyB}
com.google.protobufB
EmptyProtoPZ.google.golang.org/protobuf/types/known/emptypbø¢GPBªGoogle.Protobuf.WellKnownTypesbproto3
ö
api/module/v1/session.protoagentwow.module.v1google/protobuf/any.protogoogle/protobuf/empty.proto"Œ
WorldPacket
opcode (Ropcode
payload (RpayloadK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"’
SendPacketRequest
opcode (Ropcode
payload (RpayloadK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"
TransportScope#
connection_id (	RconnectionId
	self_guid (RselfGuid
visit_bound (R
visitBound%
visit_revision (RvisitRevision
map_id (RmapId'
motion_revision (RmotionRevision&
spline_id_known (RsplineIdKnown
	spline_id (RsplineId'
spline_revision	 (RsplineRevision4
spline_source_revision
 (RsplineSourceRevision#
spline_active (RsplineActive0
spline_source_opcode (RsplineSourceOpcodeP
world_transfer (2).agentwow.module.v1.ObservedWorldTransferRworldTransfer2
summon_offer_sequence (RsummonOfferSequence9
meeting_stone_target_guid (RmeetingStoneTargetGuid=
taxi_arrival_query_revision (RtaxiArrivalQueryRevision6
expected_selection_guid (RexpectedSelectionGuid" 	
ObservedWorldTransfer
revision (Rrevision
phase (	Rphase
known (Rknown#
connection_id (	RconnectionId
	self_guid (RselfGuid.
from_visit_revision (RfromVisitRevision
from_map_id (R	fromMapId0
from_motion_revision (RfromMotionRevision/
from_spline_id_known	 (RfromSplineIdKnown$
from_spline_id
 (RfromSplineId0
from_spline_revision (RfromSplineRevision=
from_spline_source_revision (RfromSplineSourceRevision9
from_spline_source_opcode (RfromSplineSourceOpcode,
from_spline_active (RfromSplineActive6
pending_motion_revision (RpendingMotionRevision"
target_map_id (RtargetMapId*
to_visit_revision (RtoVisitRevision
	to_map_id (RtoMapId2
entry_motion_revision (RentryMotionRevisionA
worldport_ack_motion_revision (RworldportAckMotionRevision2
worldport_ack_written (RworldportAckWritten2
worldport_ack_unknown (RworldportAckUnknown:
completion_report_written (RcompletionReportWrittenI
!completion_report_motion_revision (RcompletionReportMotionRevision
reason (	Rreason(
target_map_known (RtargetMapKnown"5
ClockResponse$
client_time_ms (RclientTimeMs"u
InvokeModuleRequest
module (	Rmodule
method (	Rmethod.
request (2.google.protobuf.AnyRrequest"D
InvokeModuleResponse,
result (2.google.protobuf.AnyRresult2€
SessionK

SendPacket%.agentwow.module.v1.SendPacketRequest.google.protobuf.EmptyE
GetClock.google.protobuf.Empty!.agentwow.module.v1.ClockResponsea
InvokeModule'.agentwow.module.v1.InvokeModuleRequest(.agentwow.module.v1.InvokeModuleResponseB5Z3github.com/agent-wow/agent-wow/pkg/modules/v1;modv1bproto3
Ó7
modules/buddy-mail/mail.protowarcraftbuddy.mail.v1api/module/v1/session.protogoogle/protobuf/empty.proto"0
ListRequest!
mailbox_guid (RmailboxGuid"Ž
ClaimRequest

session_id (	R	sessionId#
list_revision (RlistRevision!
mailbox_guid (RmailboxGuid
mail_id (RmailId">
StipendMail
mail_id (RmailId
copper (Rcopper"¸
ClaimReceipt
mail_id (RmailId:
status (2".warcraftbuddy.mail.v1.ClaimStatusRstatus+
transport_written (RtransportWritten/
server_acknowledged (RserverAcknowledged8
wallet_increase_observed (RwalletIncreaseObserved'
baseline_copper (RbaselineCopper'
observed_copper (RobservedCopper8
baseline_copper_revision (RbaselineCopperRevision8
observed_copper_revision	 (RobservedCopperRevision)
confirmed_copper
 (RconfirmedCopper!
server_error (RserverError'
equipment_error (RequipmentError"Š
BagAttachment)
attachment_index (RattachmentIndex"
item_guid_low (RitemGuidLow
entry (Rentry
count (Rcount"j
BagMail
mail_id (RmailIdF
attachments (2$.warcraftbuddy.mail.v1.BagAttachmentRattachments"ð
ClaimBagAttachmentRequest

session_id (	R	sessionId

request_id (	R	requestId#
list_revision (RlistRevision!
mailbox_guid (RmailboxGuid
mail_id (RmailId)
attachment_index (RattachmentIndex"
item_guid_low (RitemGuidLow%
expected_count (RexpectedCount>
expected_inventory_revision	 (RexpectedInventoryRevision"ø
BagClaimReceiptJ
request (20.warcraftbuddy.mail.v1.ClaimBagAttachmentRequestRrequest=
status (2%.warcraftbuddy.mail.v1.BagClaimStatusRstatus
reason (	Rreason/
transport_attempted (RtransportAttempted+
transport_written (RtransportWritten/
server_acknowledged (RserverAcknowledged/
inventory_confirmed (RinventoryConfirmed>
baseline_inventory_revision (RbaselineInventoryRevision>
observed_inventory_revision	 (RobservedInventoryRevision
	item_guid
 (RitemGuid
entry (Rentry
count (Rcount!
observed_bag (RobservedBag#
observed_slot (RobservedSlot!
server_error (RserverError'
equipment_error (RequipmentError%
lease_released (RleaseReleased"¿

ListedMail
mail_id (RmailId
sender_type (R
senderType
sender_guid (R
senderGuid
subject (	Rsubject
money (Rmoney
cod (Rcod

stationery (R
stationery
expiry (RexpiryF
attachments	 (2$.warcraftbuddy.mail.v1.BagAttachmentRattachments
flags
 (Rflags"Ú
TakeMoneyRequest

session_id (	R	sessionId

request_id (	R	requestId#
list_revision (RlistRevision!
mailbox_guid (RmailboxGuid
mail_id (RmailId'
expected_copper (RexpectedCopper"
TakeMoneyReceipt

request_id (	R	requestId
mail_id (RmailId:
status (2".warcraftbuddy.mail.v1.ClaimStatusRstatus+
transport_written (RtransportWritten/
server_acknowledged (RserverAcknowledged8
wallet_increase_observed (RwalletIncreaseObserved'
expected_copper (RexpectedCopper'
baseline_copper (RbaselineCopper'
observed_copper	 (RobservedCopper8
baseline_copper_revision
 (RbaselineCopperRevision8
observed_copper_revision (RobservedCopperRevision)
confirmed_copper (RconfirmedCopper!
server_error (RserverError
reason (	Rreason

reconciled (R
reconciled)
prior_unresolved (	RpriorUnresolvedA
request (2'.warcraftbuddy.mail.v1.TakeMoneyRequestRrequest"æ
TakeItemRequest

session_id (	R	sessionId

request_id (	R	requestId#
list_revision (RlistRevision!
mailbox_guid (RmailboxGuid
mail_id (RmailId)
attachment_index (RattachmentIndex"
item_guid_low (RitemGuidLow%
expected_count (RexpectedCount>
expected_inventory_revision	 (RexpectedInventoryRevision"‘
TakeItemReceipt

request_id (	R	requestId
mail_id (RmailId)
attachment_index (RattachmentIndex"
item_guid_low (RitemGuidLow:
status (2".warcraftbuddy.mail.v1.ClaimStatusRstatus+
transport_written (RtransportWritten/
server_acknowledged (RserverAcknowledged/
inventory_confirmed (RinventoryConfirmed%
expected_count	 (RexpectedCount>
baseline_inventory_revision
 (RbaselineInventoryRevision>
observed_inventory_revision (RobservedInventoryRevision!
server_error (RserverError'
equipment_error (RequipmentError
reason (	Rreason

reconciled (R
reconciled)
prior_unresolved (	RpriorUnresolved@
request (2&.warcraftbuddy.mail.v1.TakeItemRequestRrequest
entry (Rentry"ñ	
State

session_id (	R	sessionId
phase (	Rphase.
operation_in_flight (RoperationInFlight

list_known (R	listKnown!
list_current (RlistCurrent#
list_revision (RlistRevision!
mailbox_guid (RmailboxGuid
list_age_ms (R	listAgeMs*
listed_mail_count	 (RlistedMailCount>
stipends
 (2".warcraftbuddy.mail.v1.StipendMailRstipendsB

last_claim (2#.warcraftbuddy.mail.v1.ClaimReceiptR	lastClaim)
transport_writes (RtransportWrites+
malformed_packets (RmalformedPackets%
claim_reserved (RclaimReserved;
	bag_mails (2.warcraftbuddy.mail.v1.BagMailRbagMailsL
last_bag_claim (2&.warcraftbuddy.mail.v1.BagClaimReceiptRlastBagClaimE

bag_claims (2&.warcraftbuddy.mail.v1.BagClaimReceiptR	bagClaims.
bags_claim_reserved (RbagsClaimReserved!
bags_claimed (RbagsClaimed7
mails (2!.warcraftbuddy.mail.v1.ListedMailRmailsW
take_money_receipts (2'.warcraftbuddy.mail.v1.TakeMoneyReceiptRtakeMoneyReceiptsO
last_take_money (2'.warcraftbuddy.mail.v1.TakeMoneyReceiptRlastTakeMoneyT
take_item_receipts (2&.warcraftbuddy.mail.v1.TakeItemReceiptRtakeItemReceiptsL
last_take_item (2&.warcraftbuddy.mail.v1.TakeItemReceiptRlastTakeItem*–
ClaimStatus

CLAIM_NONE 
CLAIM_REQUESTED
CLAIM_CONFIRMED
CLAIM_UNCONFIRMED
CLAIM_SERVER_REJECTED
CLAIM_WRITE_UNCONFIRMED*È
BagClaimStatus
BAG_CLAIM_NONE 
BAG_CLAIM_REQUESTED
BAG_CLAIM_CONFIRMED
BAG_CLAIM_UNCONFIRMED
BAG_CLAIM_SERVER_REJECTED
BAG_CLAIM_WRITE_UNCONFIRMED
BAG_CLAIM_BLOCKED2û
	BuddyMailH
List".warcraftbuddy.mail.v1.ListRequest.warcraftbuddy.mail.v1.StateQ
ClaimStipend#.warcraftbuddy.mail.v1.ClaimRequest.warcraftbuddy.mail.v1.Stated
ClaimBagAttachment0.warcraftbuddy.mail.v1.ClaimBagAttachmentRequest.warcraftbuddy.mail.v1.StateR
	TakeMoney'.warcraftbuddy.mail.v1.TakeMoneyRequest.warcraftbuddy.mail.v1.StateP
TakeItem&.warcraftbuddy.mail.v1.TakeItemRequest.warcraftbuddy.mail.v1.State@
GetState.google.protobuf.Empty.warcraftbuddy.mail.v1.StateC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Empty>
BeforeLogout.google.protobuf.Empty.google.protobuf.EmptyB>Z<github.com/agent-wow/agent-wow/modules/buddy-mail/api;mailv1bproto3