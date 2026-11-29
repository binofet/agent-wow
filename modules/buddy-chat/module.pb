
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
²0
modules/buddy-chat/chat.protowarcraftbuddy.chat.v1api/module/v1/session.protogoogle/protobuf/empty.proto"c
EmoteRequest2
emote (2.warcraftbuddy.chat.v1.EmoteRemote
target_guid (R
targetGuid"0

EmoteEntry
id (Rid
name (	Rname"¡
EmoteCatalog

session_id (	R	sessionId
	self_guid (RselfGuid
revision (	Rrevision9
emotes (2!.warcraftbuddy.chat.v1.EmoteEntryRemotes"¶
SendRequest8
channel (2.warcraftbuddy.chat.v1.ChannelRchannel;
language (2.warcraftbuddy.chat.v1.LanguageRlanguage
text (	Rtext
	recipient (	R	recipient";
SendResponse+
transport_written (RtransportWritten"i
PollRequest%
after_sequence (RafterSequence
limit (Rlimit

session_id (	R	sessionId"„
Message
sequence (Rsequence8
channel (2.warcraftbuddy.chat.v1.ChannelRchannel
language (Rlanguage
sender_guid (R
senderGuid#
receiver_guid (RreceiverGuid
text (	Rtext
chat_tag (RchatTag
self (Rself"×
PollResponse:
messages (2.warcraftbuddy.chat.v1.MessageRmessages#
next_sequence (RnextSequence'
oldest_sequence (RoldestSequence'
latest_sequence (RlatestSequence
cursor_lost (R
cursorLost'
ignored_packets (RignoredPackets+
malformed_packets (RmalformedPackets

session_id (	R	sessionId"B
OwnerQuestState
quest_id (RquestId
state (Rstate"^
OwnerQuestEvent
quest_id (RquestId
npc_guid (RnpcGuid
age_ms (RageMs"Ð
OwnerEquipmentSlot
slot (Rslot

slot_known (R	slotKnown
entry (Rentry%
metadata_known (RmetadataKnown-
enhancements_known (RenhancementsKnown)
has_enhancements (RhasEnhancements)
durability_known (RdurabilityKnown

durability (R
durability%
max_durability	 (RmaxDurability"C
OwnerProficiency
skill_id (RskillId
known (Rknown"Þ
	OwnerGear
	available (R	available#
addon_session (	RaddonSession
revision (Rrevision
age_ms (RageMs

gear_known (R	gearKnown-
equipment_revision (RequipmentRevision
class_known (R
classKnown
class_id (RclassId

race_known	 (R	raceKnown
race_id
 (RraceId
level_known (R
levelKnown
level (Rlevel?
slots (2).warcraftbuddy.chat.v1.OwnerEquipmentSlotRslots/
proficiencies_known (RproficienciesKnownM
proficiencies (2'.warcraftbuddy.chat.v1.OwnerProficiencyRproficiencies!
skills_known (RskillsKnown"Ð
OwnerFeedResponse
	available (R	available&
body_session_id (	RbodySessionId#
addon_session (	RaddonSession
revision (Rrevision
age_ms (RageMs
level (Rlevel>
quests (2&.warcraftbuddy.chat.v1.OwnerQuestStateRquestsB
rewarded (2&.warcraftbuddy.chat.v1.OwnerQuestEventRrewardedB
accepted	 (2&.warcraftbuddy.chat.v1.OwnerQuestEventRaccepted)
received_packets
 (RreceivedPackets+
malformed_packets (RmalformedPackets'
ignored_packets (RignoredPackets-
incomplete_batches (RincompleteBatches

assembling (R
assembling.
completed_quest_ids (RcompletedQuestIds?

owner_gear (2 .warcraftbuddy.chat.v1.OwnerGearR	ownerGear"w
ManagementRequestsRequest

session_id (	R	sessionId%
after_sequence (RafterSequence
limit (Rlimit"±
ManagementRequest
sequence (Rsequence

request_id (	R	requestId#
addon_session (	RaddonSession)
request_sequence (RrequestSequence!
subject_guid (RsubjectGuid9
action (2!.warcraftbuddy.chat.v1.TeamActionRaction
age_ms (RageMs
	available (R	available"·
ManagementRequestsResponse

session_id (	R	sessionId
	self_guid (RselfGuidD
requests (2(.warcraftbuddy.chat.v1.ManagementRequestRrequests#
next_sequence (RnextSequence'
oldest_sequence (RoldestSequence'
latest_sequence (RlatestSequence
cursor_lost (R
cursorLost)
received_packets (RreceivedPackets'
ignored_packets	 (RignoredPackets+
malformed_packets
 (RmalformedPackets"š
TeamStatusRequest

session_id (	R	sessionId!
subject_guid (RsubjectGuid6
phase (2 .warcraftbuddy.chat.v1.TeamPhaseRphase2
request_addon_session (	RrequestAddonSession)
request_sequence (RrequestSequence,
observation_age_ms (RobservationAgeMs"ø
TeamStatusResponse+
transport_written (RtransportWritten
sequence (Rsequence
ttl_seconds (R
ttlSeconds

session_id (	R	sessionId!
subject_guid (RsubjectGuid6
phase (2 .warcraftbuddy.chat.v1.TeamPhaseRphase*i
Channel
CHANNEL_UNSPECIFIED 
SAY	
PARTY
WHISPER
WHISPER_INFORM	
PARTY_LEADER3*<
Language
LANGUAGE_UNSPECIFIED 

ORCISH

COMMON*<
Emote
EMOTE_UNSPECIFIED 
BOW	
CHEER
WAVEe*W

TeamAction
TEAM_ACTION_UNSPECIFIED 	
RESET
UNSTUCK
RECOVER_TO_OWNER*ˆ
	TeamPhase
TEAM_PHASE_UNSPECIFIED 

ONLINE
OFFLINE
	FOLLOWING
FIGHTING
HEALING
BUFFING
LOOTING
	GATHERING
MANAGING_SKILLS	
MANAGING_GEAR

SELLING_TRASH
MAIL
BUSY
	REQUESTED
DEFERRED_COMBAT
STOPPING
STARTING	
READY
UNSTUCK_ROUTING
NEEDS_GM_HELP

FAILED
OUTCOME_UNCONFIRMED
COMPLETE2À
	BuddyChatO
Send".warcraftbuddy.chat.v1.SendRequest#.warcraftbuddy.chat.v1.SendResponseQ
Emote#.warcraftbuddy.chat.v1.EmoteRequest#.warcraftbuddy.chat.v1.SendResponseE
Emotes.google.protobuf.Empty#.warcraftbuddy.chat.v1.EmoteCatalogO
Poll".warcraftbuddy.chat.v1.PollRequest#.warcraftbuddy.chat.v1.PollResponseM
	OwnerFeed.google.protobuf.Empty(.warcraftbuddy.chat.v1.OwnerFeedResponsey
ManagementRequests0.warcraftbuddy.chat.v1.ManagementRequestsRequest1.warcraftbuddy.chat.v1.ManagementRequestsResponseh
PublishTeamStatus(.warcraftbuddy.chat.v1.TeamStatusRequest).warcraftbuddy.chat.v1.TeamStatusResponseC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.EmptyB>Z<github.com/agent-wow/agent-wow/modules/buddy-chat/api;chatv1bproto3