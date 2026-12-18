
‰
google/protobuf/any.protogoogle.protobuf"6
Any
type_url (	RtypeUrl
value (RvalueBv
com.google.protobufBAnyProtoPZ,google.golang.org/protobuf/types/known/anypb¢GPB™Google.Protobuf.WellKnownTypesbproto3
æ
google/protobuf/empty.protogoogle.protobuf"
EmptyB}
com.google.protobufB
EmptyProtoPZ.google.golang.org/protobuf/types/known/emptypb¯¢GPB™Google.Protobuf.WellKnownTypesbproto3
ˆ
api/module/v1/session.protoagentwow.module.v1google/protobuf/any.protogoogle/protobuf/empty.proto"å
WorldPacket
opcode (Ropcode
payload (RpayloadK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"í
SendPacketRequest
opcode (Ropcode
payload (RpayloadK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"ç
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
expected_selection_guid (RexpectedSelectionGuid"†	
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
result (2.google.protobuf.AnyRresult2Ä
SessionK

SendPacket%.agentwow.module.v1.SendPacketRequest.google.protobuf.EmptyE
GetClock.google.protobuf.Empty!.agentwow.module.v1.ClockResponsea
InvokeModule'.agentwow.module.v1.InvokeModuleRequest(.agentwow.module.v1.InvokeModuleResponseB5Z3github.com/agent-wow/agent-wow/pkg/modules/v1;modv1bproto3
®ﬂ
modules/buddy-world/world.protowarcraftbuddy.world.v1api/module/v1/session.protogoogle/protobuf/empty.proto"”
PlayerState
guid (Rguid
present (Rpresent
	map_known (RmapKnown
map_id (RmapId%
position_known (RpositionKnown
x (Rx
y (Ry
z (Rz 
orientation	 (Rorientation&
position_age_ms
 (RpositionAgeMs+
position_revision (RpositionRevision0
movement_flags_known (RmovementFlagsKnown%
movement_flags (RmovementFlags0
extra_movement_flags (RextraMovementFlags#
movement_time (RmovementTime!
health_known (RhealthKnown
health (Rhealth

max_health (R	maxHealth
power_known (R
powerKnown
power (Rpower
	max_power (RmaxPower

power_type (R	powerType(
unit_flags_known (RunitFlagsKnown

unit_flags (R	unitFlags
alive_known (R
aliveKnown
alive (Ralive"
vitals_age_ms (RvitalsAgeMs!
speeds_known (RspeedsKnown

walk_speed (R	walkSpeed
	run_speed (RrunSpeed,
observation_age_ms (RobservationAgeMs!
player_flags  (RplayerFlags#
dynamic_flags! (RdynamicFlags!
target_known" (RtargetKnown
target_guid# (R
targetGuid)
faction_template$ (RfactionTemplate 
unit_flags_2% (R
unitFlags2
class_known& (R
classKnown
class_id' (RclassId
level_known( (R
levelKnown
level) (Rlevel&
base_mana_known* (RbaseManaKnown
	base_mana+ (RbaseMana,
combat_reach_known, (RcombatReachKnown!
combat_reach- (RcombatReach3
base_attack_time_known. (RbaseAttackTimeKnown-
base_attack_time_ms/ (RbaseAttackTimeMsB
mainhand0 (2&.warcraftbuddy.world.v1.EquippedWeaponRmainhand0
channel_object_known1 (RchannelObjectKnown.
channel_object_guid2 (RchannelObjectGuid.
channel_spell_known3 (RchannelSpellKnown(
channel_spell_id4 (RchannelSpellId2
shapeshift_form_known5 (RshapeshiftFormKnown'
shapeshift_form6 (RshapeshiftForm@
offhand7 (2&.warcraftbuddy.world.v1.EquippedWeaponRoffhand)
offhand_revision8 (RoffhandRevision

race_known9 (R	raceKnown
race_id: (RraceId(
aura_state_known; (RauraStateKnown

aura_state< (R	auraState+
position_inferred= (RpositionInferred-
position_inferenceA (	RpositionInference]
passenger_movement> (2..warcraftbuddy.world.v1.PassengerMovementFactsRpassengerMovementH

appearance? (2(.warcraftbuddy.world.v1.PlayerAppearanceR
appearanceV
movement_rates@ (2/.warcraftbuddy.world.v1.MovementRateObservationRmovementRates"◊
MovementTransportFacts
guid (Rguid
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
time (Rtime
seat (Rseat
time2_known (R
time2Known
time2	 (Rtime2"Ñ
MovementJumpFacts
velocity (Rvelocity
	sin_angle (RsinAngle
	cos_angle (RcosAngle
xy_speed (RxySpeed"Ï
MovementInfoFacts
flags (Rflags
extra_flags (R
extraFlags
time (Rtime
x (Rx
y (Ry
z (Rz 
orientation (RorientationL
	transport (2..warcraftbuddy.world.v1.MovementTransportFactsR	transport
pitch_known	 (R
pitchKnown
pitch
 (Rpitch
	fall_time (RfallTime=
jump (2).warcraftbuddy.world.v1.MovementJumpFactsRjump4
spline_elevation_known (RsplineElevationKnown)
spline_elevation (RsplineElevation"÷
PassengerMovementFacts=
info (2).warcraftbuddy.world.v1.MovementInfoFactsRinfo%
visit_revision (RvisitRevision
revision (Rrevision
age_ms (RageMs#
source_opcode (RsourceOpcode"£
OwnMovementFacts
known (Rknown
	self_guid (RselfGuid%
visit_revision (RvisitRevision
revision (Rrevision#
source_opcode (RsourceOpcode
age_ms (RageMs
	map_known (RmapKnown
map_id (RmapId=
info	 (2).warcraftbuddy.world.v1.MovementInfoFactsRinfo

wire_image
 (R	wireImageK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"œ
OwnSplineFacts
known (Rknown
	self_guid (RselfGuid%
visit_revision (RvisitRevision
revision (Rrevision#
source_opcode (RsourceOpcode
age_ms (RageMs
id_known (RidKnown
	spline_id (RsplineId
flags	 (Rflags
duration_ms
 (R
durationMs

elapsed_ms (R	elapsedMs+
destination_known (RdestinationKnown#
destination_x (RdestinationX#
destination_y (RdestinationY#
destination_z (RdestinationZ-
transport_relative (RtransportRelative%
transport_guid (RtransportGuid%
transport_seat (RtransportSeat
stopped (Rstopped
cyclic (Rcyclic
	map_known (RmapKnown
map_id (RmapId"∂
OwnMotionAuthority
known (Rknown
	self_guid (RselfGuid%
visit_revision (RvisitRevision
revision (Rrevision+
movement_revision (RmovementRevision'
spline_revision (RsplineRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope
reason (	Rreason2
duration_remaining_ms	 (RdurationRemainingMs(
unit_flags_known
 (RunitFlagsKnown

unit_flags (R	unitFlags.
unit_flags_revision (RunitFlagsRevision)
unit_flags_age_ms (RunitFlagsAgeMs7
unit_flags_source_opcode (RunitFlagsSourceOpcode;
unit_flags_motion_revision (RunitFlagsMotionRevisionA
natural_taxi_landing_revision (RnaturalTaxiLandingRevision5
taxi_on_motion_revision (RtaxiOnMotionRevision_
natural_taxi_endpoint (2+.warcraftbuddy.world.v1.NaturalTaxiEndpointRnaturalTaxiEndpointF
 taxi_body_origin_motion_revision (RtaxiBodyOriginMotionRevision"?
NaturalTaxiEndpoint
x (Rx
y (Ry
z (Rz"⁄
CompleteSplineRequest
	self_guid (RselfGuid%
visit_revision (RvisitRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision'
spline_revision (RsplineRevision+
expected_revision (RexpectedRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"ÿ
SplineCompletionOperation
revision (Rrevision
	self_guid (RselfGuid%
visit_revision (RvisitRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision'
spline_revision (RsplineRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope
pending (Rpending+
transport_written	 (RtransportWritten+
transport_unknown
 (RtransportUnknown
phase (	Rphase
error (	Rerror6
movement_image_inferred (RmovementImageInferred#
arrival_known (RarrivalKnown
	spline_id (RsplineId&
spline_id_known (RsplineIdKnown2
movement_image_source (	RmovementImageSource
retired (Rretired/
retirement_revision (RretirementRevision:
retired_movement_revision (RretiredMovementRevision=
retired_unit_flags_revision (RretiredUnitFlagsRevisionM
retirement_scope (2".agentwow.module.v1.TransportScopeRretirementScope"È
RetireSplineCompletionRequest
	self_guid (RselfGuid%
visit_revision (RvisitRevision+
expected_revision (RexpectedRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision.
unit_flags_revision (RunitFlagsRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope"…
SplineCompletionObservation
	self_guid (RselfGuid%
visit_revision (RvisitRevision
revision (RrevisionO
	operation (21.warcraftbuddy.world.v1.SplineCompletionOperationR	operation-
retirement_current (RretirementCurrent1
retirement_available (RretirementAvailable[
transfer_adoption (2..warcraftbuddy.world.v1.SplineTransferAdoptionRtransferAdoption:
transfer_adoption_current (RtransferAdoptionCurrent"ã

WorldTransferObservation
revision (Rrevision
known (Rknown
reason (	Rreason
	self_guid (RselfGuid.
from_visit_revision (RfromVisitRevision*
to_visit_revision (RtoVisitRevision=
core (2).agentwow.module.v1.ObservedWorldTransferRcoreh
predecessor_completion (21.warcraftbuddy.world.v1.SplineCompletionOperationRpredecessorCompletion_
predecessor_authority	 (2*.warcraftbuddy.world.v1.OwnMotionAuthorityRpredecessorAuthority3
predecessor_qualified
 (RpredecessorQualified-
continuation_known (RcontinuationKnownG
current_scope (2".agentwow.module.v1.TransportScopeRcurrentScope<
current_authority_revision (RcurrentAuthorityRevision:
current_movement_revision (RcurrentMovementRevision6
current_spline_revision (RcurrentSplineRevision=
current_unit_flags_revision (RcurrentUnitFlagsRevisionJ
"current_unit_flags_motion_revision (RcurrentUnitFlagsMotionRevision7
current_unit_flags_known (RcurrentUnitFlagsKnown,
current_unit_flags (RcurrentUnitFlags#
arrival_known (RarrivalKnown6
booking_causality_known (RbookingCausalityKnown:
passenger_transport_entry (RpassengerTransportEntry8
passenger_transport_guid (RpassengerTransportGuid"Ú
AdoptSplineTransferRequest
	self_guid (RselfGuid%
visit_revision (RvisitRevision+
expected_revision (RexpectedRevision+
transfer_revision (RtransferRevision4
core_transfer_revision (RcoreTransferRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision'
spline_revision (RsplineRevision.
unit_flags_revision	 (RunitFlagsRevisionK
transport_scope
 (2".agentwow.module.v1.TransportScopeRtransportScope"˚
SplineTransferAdoption
revision (Rrevision
	self_guid (RselfGuid.
from_visit_revision (RfromVisitRevision*
to_visit_revision (RtoVisitRevisionL
transfer (20.warcraftbuddy.world.v1.WorldTransferObservationRtransfer"v
ItemEnchantmentSlot
slot (Rslot
id (Rid!
duration_raw (RdurationRaw
charges (Rcharges"•
ItemEnhancementState"
id_known_mask (RidKnownMask.
duration_known_mask (RdurationKnownMask,
charges_known_mask (RchargesKnownMaskO
enchantments (2+.warcraftbuddy.world.v1.ItemEnchantmentSlotRenchantments.
property_seed_known (RpropertySeedKnown#
property_seed (RpropertySeed7
random_property_id_known (RrandomPropertyIdKnown,
random_property_id (RrandomPropertyId"Ì
EquipmentSlotState
slot (Rslot

slot_known (R	slotKnown
	item_guid (RitemGuid%
metadata_known (RmetadataKnown
entry (Rentry
stack_count (R
stackCount)
durability_known (RdurabilityKnown

durability (R
durability%
max_durability	 (RmaxDurability-
enhancements_known
 (RenhancementsKnown)
has_enhancements (RhasEnhancements]
enhancement_details (2,.warcraftbuddy.world.v1.ItemEnhancementStateRenhancementDetails"ñ
CorpseState
guid (Rguid

owner_guid (R	ownerGuid
present (Rpresent
	map_known (RmapKnown
map_id (RmapId%
position_known (RpositionKnown
x (Rx
y (Ry
z	 (Rz 
orientation
 (Rorientation+
position_revision (RpositionRevision&
position_age_ms (RpositionAgeMs,
observation_age_ms (RobservationAgeMs
flags_known (R
flagsKnown
flags (Rflags.
dynamic_flags_known (RdynamicFlagsKnown#
dynamic_flags (RdynamicFlags

race_known (R	raceKnown
race_id (RraceIdL
#owner_observed_alive_after_creation (RownerObservedAliveAfterCreation"˚
EquippedWeapon

slot_known (R	slotKnown
	item_guid (RitemGuid%
metadata_known (RmetadataKnown
entry (Rentry)
durability_known (RdurabilityKnown

durability (R
durability%
max_durability (RmaxDurability"∑
SnapshotRequest#
creature_guid (RcreatureGuid%
creature_entry (RcreatureEntry*
game_object_entry (RgameObjectEntry:
include_gathering_objects (RincludeGatheringObjects:
creature_faction_template (RcreatureFactionTemplate)
creature_entries (RcreatureEntries.
game_object_entries (RgameObjectEntries%
requested_only (RrequestedOnly2
include_party_members	 (RincludePartyMembers"É
ClientMovementRequest
	self_guid (RselfGuid
map_id (RmapId8
server_position_revision (RserverPositionRevision
sequence (Rsequence
valid (Rvalid
x (Rx
y (Ry
z (Rz 
orientation	 (Rorientation"ú
DiscoveryAnchor
	self_guid (RselfGuid
map_id (RmapId8
server_position_revision (RserverPositionRevision
sequence (Rsequence
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
	estimated	 (R	estimated
age_ms
 (RageMs"„
SpellGroundEffect
guid (Rguid
caster_guid (R
casterGuid
spell_id (RspellId!
radius_yards (RradiusYards
x (Rx
y (Ry
z (Rz8
first_observed_at_unix_ms (RfirstObservedAtUnixMs2
server_cast_time_ms	 (H RserverCastTimeMsà+
position_revision
 (RpositionRevisionB
_server_cast_time_ms"ù
GameObjectState
guid (Rguid
entry (Rentry
present (Rpresent
	map_known (RmapKnown
map_id (RmapId%
position_known (RpositionKnown
x (Rx
y (Ry
z	 (Rz 
orientation
 (Rorientation+
position_revision (RpositionRevision&
position_age_ms (RpositionAgeMs,
observation_age_ms (RobservationAgeMs

type_known (R	typeKnown(
game_object_type (RgameObjectType
flags_known (R
flagsKnown
flags (Rflags.
dynamic_flags_known (RdynamicFlagsKnown#
dynamic_flags (RdynamicFlags(
created_by_known (RcreatedByKnown&
created_by_guid (RcreatedByGuid
state_known (R
stateKnown
state (RstateD
creator_selected_target_guid (H RcreatorSelectedTargetGuidàW
moving_transport (2,.warcraftbuddy.world.v1.MovingTransportFactsRmovingTransportB
_creator_selected_target_guid"’
MovingTransportFacts"

display_id (H R	displayIdà
scale (HRscaleà 
	period_ms (HRperiodMsà-
path_progress_ms (HRpathProgressMsà,
packed_rotation (HRpackedRotationà+
movement_revision (RmovementRevision&
movement_age_ms (RmovementAgeMs#
source_opcode (RsourceOpcode+
position_revision	 (RpositionRevision(
path_fraction
 (HRpathFractionà4
path_fraction_revision (RpathFractionRevision/
path_fraction_age_ms (RpathFractionAgeMs=
path_fraction_source_opcode (RpathFractionSourceOpcodeK
template (2/.warcraftbuddy.world.v1.MovingTransportTemplateRtemplate'
object_revision (RobjectRevision0
template_query_phase (	RtemplateQueryPhaseB
_display_idB
_scaleB

_period_msB
_path_progress_msB
_packed_rotationB
_path_fraction"«
MovingTransportTemplate 
taxi_path_id (R
taxiPathId

move_speed (R	moveSpeed+
acceleration_rate (RaccelerationRate

display_id (R	displayId
entry (Rentry
guid (Rguid
	self_guid (RselfGuid%
visit_revision (RvisitRevision
revision	 (Rrevision
age_ms
 (RageMs"€
#QueryMovingTransportTemplateRequest

session_id (	R	sessionId
guid (Rguid
entry (Rentry
	self_guid (RselfGuid%
visit_revision (RvisitRevision'
object_revision (RobjectRevision"∂
$QueryMovingTransportTemplateResponse
phase (	Rphase+
transport_written (RtransportWrittenK
template (2/.warcraftbuddy.world.v1.MovingTransportTemplateRtemplate"ã
CreatureState
guid (Rguid
entry (Rentry
	npc_flags (RnpcFlags
present (Rpresent
	map_known (RmapKnown
map_id (RmapId%
position_known (RpositionKnown
x (Rx
y	 (Ry
z
 (Rz 
orientation (Rorientation&
position_age_ms (RpositionAgeMs+
position_revision (RpositionRevision,
observation_age_ms (RobservationAgeMs!
health_known (RhealthKnown
health (Rhealth

max_health (R	maxHealth
alive_known (R
aliveKnown
alive (Ralive

unit_flags (R	unitFlags#
dynamic_flags (RdynamicFlagsD
distance_to_self_observed_known (RdistanceToSelfObservedKnown9
distance_to_self_observed (RdistanceToSelfObservedF
 distance_to_owner_observed_known (RdistanceToOwnerObservedKnown;
distance_to_owner_observed (RdistanceToOwnerObserved%
movement_flags (RmovementFlags)
faction_template (RfactionTemplate!
target_known (RtargetKnown
target_guid (R
targetGuid 
unit_flags_2 (R
unitFlags2.
attack_victim_known (RattackVictimKnown,
attack_victim_guid  (RattackVictimGuid"
attack_age_ms! (RattackAgeMsJ

trajectory" (2*.warcraftbuddy.world.v1.CreatureTrajectoryR
trajectory,
combat_reach_known# (RcombatReachKnown!
combat_reach$ (RcombatReach
level_known% (R
levelKnown
level& (Rlevel(
unit_flags_known' (RunitFlagsKnown.
dynamic_flags_known( (RdynamicFlagsKnownE
active_cast) (2$.warcraftbuddy.world.v1.CreatureCastR
activeCast:
stationary_position_known* (RstationaryPositionKnown&
npc_flags_known+ (RnpcFlagsKnown4
faction_template_known, (RfactionTemplateKnown+
unit_flags_2_known- (RunitFlags2Known0
movement_flags_known. (RmovementFlagsKnownQ
visible_auras/ (2,.warcraftbuddy.world.v1.VisibleCreatureAurasRvisibleAuras"

display_id0 (H R	displayIdà/
native_display_id1 (HRnativeDisplayIdà-
mount_display_id2 (HRmountDisplayIdà
scale3 (HRscaleà%
unit_bytes_14 (HR
unitBytes1àB
_display_idB
_native_display_idB
_mount_display_idB
_scaleB
_unit_bytes_1"Ú
VisibleCreatureAuras
complete (Rcomplete
revision (RrevisionA
slots (2+.warcraftbuddy.world.v1.VisibleCreatureAuraRslots#
cleared_slots (RclearedSlots(
full_revision (H RfullRevisionàB
_full_revision"ë
VisibleCreatureAura
slot (Rslot
spell_id (RspellId
flags (Rflags!
caster_level (RcasterLevel*
stacks_or_charges (RstacksOrCharges$
caster_guid (H R
casterGuidà+
max_duration_ms (HRmaxDurationMsà&
remaining_ms (HRremainingMsà
positive	 (Rpositive
negative
 (RnegativeB
_caster_guidB
_max_duration_msB
_remaining_ms"®
CreatureCast
spell_id (RspellId

cast_count (R	castCount!
remaining_ms (RremainingMs
target_guid (R
targetGuid
revision (Rrevision"‡
CreatureTrajectory
known (Rknown
duration_ms (R
durationMs
age_ms (RageMs+
destination_known (RdestinationKnown#
destination_x (RdestinationX#
destination_y (RdestinationY#
destination_z (RdestinationZ
cyclic (Rcyclic-
transport_relative	 (RtransportRelative%
transport_guid
 (RtransportGuid%
transport_seat (RtransportSeat
stopped (Rstopped
flags (Rflags*
linear_path_known (RlinearPathKnownP
linear_path (2/.warcraftbuddy.world.v1.CreatureTrajectoryPointR
linearPath

node_count (R	nodeCount"C
CreatureTrajectoryPoint
x (Rx
y (Ry
z (Rz"‘
QuestLogEntry
slot (Rslot
quest_id (RquestId
state (Rstate
complete (Rcomplete
failed (Rfailed)
objective_counts (RobjectiveCounts
expire_time (R
expireTime"⁄
BackpackSlot
bag (Rbag
slot (Rslot
	item_guid (RitemGuid
entry (Rentry
stack_count (R
stackCount%
metadata_known (RmetadataKnown)
durability_known (RdurabilityKnown

durability (R
durability%
max_durability	 (RmaxDurability-
enhancements_known
 (RenhancementsKnown)
has_enhancements (RhasEnhancements]
enhancement_details (2,.warcraftbuddy.world.v1.ItemEnhancementStateRenhancementDetails"•
InventoryBag
bag (Rbag

slot_known (R	slotKnown%
container_guid (RcontainerGuid%
metadata_known (RmetadataKnown
entry (Rentry%
contents_known (RcontentsKnown

slot_count (R	slotCount:
slots (2$.warcraftbuddy.world.v1.BackpackSlotRslots"‘

SkillState
slot (Rslot
skill_id (RskillId
step (Rstep
value (Rvalue
	max_value (RmaxValue'
temporary_bonus (RtemporaryBonus'
permanent_bonus (RpermanentBonus"¶#
SnapshotResponse7
self (2#.warcraftbuddy.world.v1.PlayerStateRself9
owner (2#.warcraftbuddy.world.v1.PlayerStateRowner'
ignored_packets (RignoredPackets+
malformed_packets (RmalformedPackets
last_opcode (R
lastOpcode(
last_parse_error (	RlastParseError)
observed_packets (RobservedPacketsH
quest_givers (2%.warcraftbuddy.world.v1.CreatureStateRquestGivers/
self_quest_log_known	 (RselfQuestLogKnown5
self_quest_log_revision
 (RselfQuestLogRevisionK
self_quest_log (2%.warcraftbuddy.world.v1.QuestLogEntryRselfQuestLogP
lootable_corpses (2%.warcraftbuddy.world.v1.CreatureStateRlootableCorpses%
backpack_known (RbackpackKnown+
backpack_revision (RbackpackRevision@
backpack (2$.warcraftbuddy.world.v1.BackpackSlotRbackpackH
owner_target (2%.warcraftbuddy.world.v1.CreatureStateRownerTargetP
nearby_creatures (2%.warcraftbuddy.world.v1.CreatureStateRnearbyCreatures*
self_copper_known (RselfCopperKnown
self_copper (R
selfCopper0
self_copper_revision (RselfCopperRevisionE
	mailboxes (2'.warcraftbuddy.world.v1.GameObjectStateR	mailboxesL
quest_objects (2'.warcraftbuddy.world.v1.GameObjectStateRquestObjectsT
requested_creature (2%.warcraftbuddy.world.v1.CreatureStateRrequestedCreature*
self_skills_known (RselfSkillsKnown0
self_skills_revision (RselfSkillsRevisionC
self_skills (2".warcraftbuddy.world.v1.SkillStateR
selfSkills@
self_free_primary_slots_known (RselfFreePrimarySlotsKnown5
self_free_primary_slots (RselfFreePrimarySlotsF
 self_free_primary_slots_revision (RselfFreePrimarySlotsRevisionL
spell_focuses (2'.warcraftbuddy.world.v1.GameObjectStateRspellFocusesW
own_fishing_bobbers (2'.warcraftbuddy.world.v1.GameObjectStateRownFishingBobbersV
requested_creatures  (2%.warcraftbuddy.world.v1.CreatureStateRrequestedCreatures]
requested_game_objects! (2'.warcraftbuddy.world.v1.GameObjectStateRrequestedGameObjects'
inventory_known" (RinventoryKnown-
inventory_revision# (RinventoryRevisionK
inventory_bags$ (2$.warcraftbuddy.world.v1.InventoryBagRinventoryBagsR
skinnable_corpses% (2%.warcraftbuddy.world.v1.CreatureStateRskinnableCorpsesJ
nearby_players& (2#.warcraftbuddy.world.v1.PlayerStateRnearbyPlayersa
nearby_gathering_objects' (2'.warcraftbuddy.world.v1.GameObjectStateRnearbyGatheringObjectsR
trainer_creatures( (2%.warcraftbuddy.world.v1.CreatureStateRtrainerCreatures0
self_equipment_known) (RselfEquipmentKnown6
self_equipment_revision* (RselfEquipmentRevisionQ
self_equipment+ (2*.warcraftbuddy.world.v1.EquipmentSlotStateRselfEquipmentB

own_corpse, (2#.warcraftbuddy.world.v1.CorpseStateR	ownCorpseR
discovery_anchor- (2'.warcraftbuddy.world.v1.DiscoveryAnchorRdiscoveryAnchorJ
player_corpses. (2#.warcraftbuddy.world.v1.CorpseStateRplayerCorpses%
visit_revision/ (RvisitRevisionX
self_movement_facts0 (2(.warcraftbuddy.world.v1.OwnMovementFactsRselfMovementFactsR
self_spline_facts1 (2&.warcraftbuddy.world.v1.OwnSplineFactsRselfSplineFacts^
self_motion_authority2 (2*.warcraftbuddy.world.v1.OwnMotionAuthorityRselfMotionAuthority`
spline_completion3 (23.warcraftbuddy.world.v1.SplineCompletionObservationRsplineCompletionW
world_transfer4 (20.warcraftbuddy.world.v1.WorldTransferObservationRworldTransfer&
self_ammo_known5 (RselfAmmoKnown&
self_ammo_entry6 (RselfAmmoEntry,
self_ammo_revision7 (RselfAmmoRevision"
self_xp_known8 (RselfXpKnown
self_xp9 (RselfXp6
self_next_level_xp_known: (RselfNextLevelXpKnown+
self_next_level_xp; (RselfNextLevelXp(
self_xp_revision< (RselfXpRevisionP
ground_effects= (2).warcraftbuddy.world.v1.SpellGroundEffectRgroundEffects8
ground_effects_supported> (RgroundEffectsSupported6
ground_effects_overflow? (RgroundEffectsOverflow:
nearby_creatures_complete@ (RnearbyCreaturesCompleteT
summoning_objectsA (2'.warcraftbuddy.world.v1.GameObjectStateRsummoningObjects^
,requested_creature_stationary_position_knownB (R(requestedCreatureStationaryPositionKnownn
 selected_creature_outside_nearbyC (2%.warcraftbuddy.world.v1.CreatureStateRselectedCreatureOutsideNearbyT
moving_transportsD (2'.warcraftbuddy.world.v1.GameObjectStateRmovingTransportsP
party_membersE (2+.warcraftbuddy.world.v1.PartyMemberLocationRpartyMembers"À
PartyMemberLocation
guid (Rguid

zone_known (R	zoneKnown
zone_id (RzoneId
zone_age_ms (R	zoneAgeMs%
position_known (RpositionKnown
x (Rx
y (Ry&
position_age_ms (RpositionAgeMs!
status_known	 (RstatusKnown
living
 (Rliving"
status_age_ms (RstatusAgeMs"q
CombatEventsRequest

session_id (	R	sessionId%
after_sequence (RafterSequence
limit (Rlimit"Æ
CombatEvent
sequence (Rsequence-
received_at_unix_ms (RreceivedAtUnixMs
opcode (Ropcode
kind (	Rkind
source_guid (R
sourceGuid
target_guid (R
targetGuid
spell_id (RspellId!
amount_known (RamountKnown
amount	 (Ramount!
result_known
 (RresultKnown
result (Rresult
raw_payload (R
rawPayload
	malformed (R	malformed
detail (	Rdetail"x
CombatEventGap#
from_sequence (RfromSequence)
through_sequence (RthroughSequence
reason (	Rreason"€
CombatEventsResponse

session_id (	R	sessionId
	self_guid (RselfGuid%
first_sequence (RfirstSequence'
latest_sequence (RlatestSequence#
next_sequence (RnextSequence
has_more (RhasMore;
events (2#.warcraftbuddy.world.v1.CombatEventRevents:
gaps (2&.warcraftbuddy.world.v1.CombatEventGapRgaps"ü
PlayerVisibleItem
slot (Rslot
entry_id (H RentryIdà2
packed_enchantment (HRpackedEnchantmentàB
	_entry_idB
_packed_enchantment"≥
PlayerAppearance!
gender_known (RgenderKnown
gender (Rgender

display_id (R	displayId*
native_display_id (RnativeDisplayId.
mount_display_known (RmountDisplayKnown(
mount_display_id (RmountDisplayId/
customization_known (RcustomizationKnown
skin (Rskin
face	 (Rface

hair_style
 (R	hairStyle

hair_color (R	hairColor
facial_hair (R
facialHairN
visible_items (2).warcraftbuddy.world.v1.PlayerVisibleItemRvisibleItems&
player_flags (H RplayerFlagsàB
_player_flags"¬
MovementRateObservation
	move_type (RmoveType
rate (Rrate#
source_opcode (RsourceOpcode
age_ms (RageMs(
order_counter (H RorderCounteràB
_order_counter2î

BuddyWorldô
QueryMovingTransportTemplate;.warcraftbuddy.world.v1.QueryMovingTransportTemplateRequest<.warcraftbuddy.world.v1.QueryMovingTransportTemplateResponseÑ
RetireSplineCompletion5.warcraftbuddy.world.v1.RetireSplineCompletionRequest3.warcraftbuddy.world.v1.SplineCompletionObservation~
AdoptSplineTransfer2.warcraftbuddy.world.v1.AdoptSplineTransferRequest3.warcraftbuddy.world.v1.SplineCompletionObservationt
CompleteSpline-.warcraftbuddy.world.v1.CompleteSplineRequest3.warcraftbuddy.world.v1.SplineCompletionObservationi
CombatEvents+.warcraftbuddy.world.v1.CombatEventsRequest,.warcraftbuddy.world.v1.CombatEventsResponse]
Snapshot'.warcraftbuddy.world.v1.SnapshotRequest(.warcraftbuddy.world.v1.SnapshotResponse^
ObserveClientMovement-.warcraftbuddy.world.v1.ClientMovementRequest.google.protobuf.EmptyC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.EmptyB@Z>github.com/agent-wow/agent-wow/modules/buddy-world/api;worldv1bproto3
ó'
modules/buddy-party/party.protowarcraftbuddy.party.v1api/module/v1/session.protogoogle/protobuf/empty.proto"√
PendingInvite
sequence (Rsequence!
inviter_name (	RinviterNameF
decision (2*.warcraftbuddy.party.v1.InvitationDecisionRdecision+
transport_written (RtransportWritten"≈
Member
guid (Rguid
name (	Rname
self (Rself
online (Ronline
subgroup (Rsubgroup
flags (Rflags
roles (Rroles
wire_status (R
wireStatus"æ
Group
known (Rknown
in_group (RinGroup

group_guid (R	groupGuid
leader_guid (R
leaderGuid8
members (2.warcraftbuddy.party.v1.MemberRmembers

type_flags (R	typeFlags%
server_counter (RserverCounter8
dungeon_difficulty_known (RdungeonDifficultyKnown-
dungeon_difficulty	 (RdungeonDifficulty2
raid_difficulty_known
 (RraidDifficultyKnown'
raid_difficulty (RraidDifficulty"|
CommandResult
	operation (R	operation
member_name (	R
memberName
result (Rresult
value (Rvalue"b

RaidTarget
icon (Ricon
target_guid (R
targetGuid
setter_guid (R
setterGuid"«
RaidTargetState

group_guid (R	groupGuid
revision (Rrevision
complete (Rcomplete8
marks (2".warcraftbuddy.party.v1.RaidTargetRmarks#
list_revision (RlistRevision"’
ReadyCheckMember
guid (RguidE
answer (2-.warcraftbuddy.party.v1.ReadyCheckAnswerStateRanswer

wire_state (R	wireState
reported (Rreported+
reported_revision (RreportedRevision"è

ReadyCheck
sequence (Rsequence
active (Ractive
finished (Rfinished%
initiator_guid (RinitiatorGuid*
initiated_by_self (RinitiatedBySelf&
started_unix_ms (RstartedUnixMs
age_ms (RageMs)
started_revision (RstartedRevision+
finished_revision	 (RfinishedRevision(
finished_unix_ms
 (RfinishedUnixMsB
members (2(.warcraftbuddy.party.v1.ReadyCheckMemberRmembersL

own_answer (2-.warcraftbuddy.party.v1.ReadyCheckAnswerStateR	ownAnswer&
own_answer_sent (RownAnswerSent1
own_answer_request_id (	RownAnswerRequestId0
ended_without_finish (RendedWithoutFinish"„
StateResponse

session_id (	R	sessionId
revision (RrevisionL
pending_invite (2%.warcraftbuddy.party.v1.PendingInviteRpendingInvite3
group (2.warcraftbuddy.party.v1.GroupRgroupU
last_command_result (2%.warcraftbuddy.party.v1.CommandResultRlastCommandResult,
last_declined_name (	RlastDeclinedName(
action_in_flight (RactionInFlight+
malformed_packets (RmalformedPackets'
ignored_packets	 (RignoredPacketsJ
raid_targets
 (2'.warcraftbuddy.party.v1.RaidTargetStateRraidTargetsC
ready_check (2".warcraftbuddy.party.v1.ReadyCheckR
readyCheck"Ç
InviteDecisionRequest

session_id (	R	sessionId'
invite_sequence (RinviteSequence!
inviter_name (	RinviterName"#
InviteRequest
name (	Rname"]
LeaveRequest

session_id (	R	sessionId.
expected_group_guid (RexpectedGroupGuid"f
RaidTargetListRequest

session_id (	R	sessionId.
expected_group_guid (RexpectedGroupGuid"=
ActionResponse+
transport_written (RtransportWritten"V
StartReadyCheckRequest

session_id (	R	sessionId

request_id (	R	requestId"ó
StartReadyCheckResponse

request_id (	R	requestId+
transport_written (RtransportWritten0
prior_check_sequence (RpriorCheckSequence"î
AnswerReadyCheckRequest

session_id (	R	sessionId

request_id (	R	requestId
ready (Rready%
check_sequence (RcheckSequence"£
AnswerReadyCheckResponse

request_id (	R	requestId+
transport_written (RtransportWritten%
check_sequence (RcheckSequence
ready (Rready*N
InvitationDecision
PENDING 
ACCEPT_REQUESTED
DECLINE_REQUESTED*w
ReadyCheckAnswerState
READY_CHECK_ANSWER_UNKNOWN 
READY_CHECK_ANSWER_READY 
READY_CHECK_ANSWER_NOT_READY2‰

BuddyPartyF
State.google.protobuf.Empty%.warcraftbuddy.party.v1.StateResponse_
Accept-.warcraftbuddy.party.v1.InviteDecisionRequest&.warcraftbuddy.party.v1.ActionResponse`
Decline-.warcraftbuddy.party.v1.InviteDecisionRequest&.warcraftbuddy.party.v1.ActionResponseW
Invite%.warcraftbuddy.party.v1.InviteRequest&.warcraftbuddy.party.v1.ActionResponseU
Leave$.warcraftbuddy.party.v1.LeaveRequest&.warcraftbuddy.party.v1.ActionResponsek
RefreshRaidTargets-.warcraftbuddy.party.v1.RaidTargetListRequest&.warcraftbuddy.party.v1.ActionResponser
StartReadyCheck..warcraftbuddy.party.v1.StartReadyCheckRequest/.warcraftbuddy.party.v1.StartReadyCheckResponseu
AnswerReadyCheck/.warcraftbuddy.party.v1.AnswerReadyCheckRequest0.warcraftbuddy.party.v1.AnswerReadyCheckResponseC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.EmptyB@Z>github.com/agent-wow/agent-wow/modules/buddy-party/api;partyv1bproto3
∆ø
#modules/buddy-actions/actions.protowarcraftbuddy.actions.v1api/module/v1/session.protomodules/buddy-party/party.protomodules/buddy-world/world.protogoogle/protobuf/empty.proto"Ú
SpellCastTargets
mask (Rmask
object_guid (R
objectGuid
	item_guid (RitemGuidC
source (2+.warcraftbuddy.actions.v1.SpellCastLocationRsourceM
destination (2+.warcraftbuddy.actions.v1.SpellCastLocationRdestination#
string_target (	RstringTarget%
trade_revision (RtradeRevision,
trade_partner_guid (RtradePartnerGuid"d
SpellCastLocation%
transport_guid (RtransportGuid
x (Rx
y (Ry
z (Rz"é
SpellCastTrajectory
	elevation (R	elevation
speed (Rspeed'
movement_opcode (RmovementOpcode
movement (Rmovement"Ë
CastSpellRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
spell_id (RspellIdD
targets (2*.warcraftbuddy.actions.v1.SpellCastTargetsRtargetsM

trajectory (2-.warcraftbuddy.actions.v1.SpellCastTrajectoryR
trajectoryM
follow_mount (2*.warcraftbuddy.actions.v1.FollowMountGuardRfollowMount"‡
CancelSpellRequest

session_id (	R	sessionId
	self_guid (RselfGuid
spell_id (RspellId>
expected_operation_revision (RexpectedOperationRevision
visit_id (RvisitId
channel (Rchannel")
ToggleRequest
enabled (Renabled"H

TalentRank
	talent_id (RtalentId

rank_index (R	rankIndex"z

TalentSpec
index (Rindex>
talents (2$.warcraftbuddy.actions.v1.TalentRankRtalents
glyphs (Rglyphs"P
TalentStateRequest

session_id (	R	sessionId
	self_guid (RselfGuid"≤
TalentOperation

request_id (	R	requestId
phase (	Rphase+
transport_written (RtransportWritten:
transport_outcome_unknown (RtransportOutcomeUnknown6
requested_rank_observed (RrequestedRankObserved+
observed_revision (	RobservedRevision+
expected_revision (	RexpectedRevision
	talent_id (RtalentId

rank_index	 (R	rankIndex

spec_index
 (R	specIndex
error (	Rerror"Ç
TalentStateResponse

session_id (	R	sessionId
	self_guid (RselfGuid
known (Rknown
revision (	Rrevision
free_points (R
freePoints*
active_spec_index (RactiveSpecIndex:
specs (2$.warcraftbuddy.actions.v1.TalentSpecRspecsG
	operation (2).warcraftbuddy.actions.v1.TalentOperationR	operation+
observation_error	 (	RobservationError"˜
LearnTalentRequest

session_id (	R	sessionId
	self_guid (RselfGuid+
expected_revision (	RexpectedRevision

spec_index (R	specIndex
	talent_id (RtalentId

rank_index (R	rankIndex

request_id (	R	requestId"û
MovementOwnerRequest

session_id (	R	sessionId
	self_guid (RselfGuid
owner (	Rowner
token (	Rtoken
lease_ms (RleaseMsM
follow_mount (2*.warcraftbuddy.actions.v1.FollowMountGuardRfollowMount
visit_id (RvisitId
spell_id (RspellId"~
MovementOwnerRelease

session_id (	R	sessionId
	self_guid (RselfGuid
owner (	Rowner
token (	Rtoken"Å
MovementOwnerState
active (Ractive
owner (	Rowner!
remaining_ms (RremainingMs
revision (Rrevision"a
MovementOwnerLease
token (	Rtoken5
state (2.warcraftbuddy.actions.v1.StateRstate"–
SetRaidMarkRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId.
expected_group_guid (RexpectedGroupGuid
icon (Ricon
target_guid (R
targetGuid"¥
SendPartyMessageRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId.
expected_group_guid (RexpectedGroupGuid
body (	Rbody"Ø
PartySignalResponse

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId+
transport_written (RtransportWritten
phase (	Rphase"ì
PartyAddonMessage
sender_guid (R
senderGuid
sequence (Rsequence
body (	Rbody
age_ms (RageMs
fields (	Rfields"Ω
SelectTargetRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid.
expected_group_guid (RexpectedGroupGuid
visit_id (RvisitId"À
SelectTargetResponse

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid+
transport_written (RtransportWritten-
selection_observed (RselectionObserved2
observed_target_known (RobservedTargetKnown0
observed_target_guid (RobservedTargetGuid
phase (	Rphase"M
EngageNPCRequest
enabled (Renabled
target_guid (R
targetGuid"ç
EngageNPCState
active (Ractive
target_guid (R
targetGuid
phase (	Rphase,
lease_remaining_ms (RleaseRemainingMs"π
BehaviorReloadRequest

session_id (	R	sessionId
	self_guid (RselfGuid+
expected_revision (	RexpectedRevision
source (	Rsource
use_builtin (R
useBuiltin"‹
BehaviorStatus

session_id (	R	sessionId
	self_guid (RselfGuid
revision (	Rrevision,
last_good_revision (	RlastGoodRevision1
quarantined_revision (	RquarantinedRevision

last_error (	R	lastError 
evaluations (Revaluations
failures (Rfailures4
last_rejected_decision	 (	RlastRejectedDecision"◊
FargodeepEncounterRequest
enabled (Renabled
target_guid (R
targetGuid!
engager_guid (RengagerGuid=
expected_quest_log_revision (RexpectedQuestLogRevision

session_id (	R	sessionId"Æ
FargodeepEncounterState
active (Ractive
target_guid (R
targetGuid!
engager_guid (RengagerGuid
phase (	Rphase!
remaining_ms (RremainingMs"˜
ClientPosition
known (Rknown
	map_known (RmapKnown
map_id (RmapId
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
	estimated (R	estimated
age_ms	 (RageMs
revision
 (Rrevision"u
InteractionRequest
owner (	Rowner
token (	Rtoken
lease_ms (RleaseMs
harvest (Rharvest"∂
IdleInteractionRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
owner (	Rowner
token (	Rtoken
lease_ms (RleaseMs"ó
InteractionRelease
owner (	Rowner
token (	Rtoken

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId"D
InteractionObservation
owner (	Rowner
token (	Rtoken"v
ApproachLootRequest
token (	Rtoken
corpse_guid (R
corpseGuid(
game_object_guid (RgameObjectGuid"G
ApproachQuestRequest
token (	Rtoken
npc_guid (RnpcGuid"ã
TravelToRequest
token (	Rtoken
map_id (RmapId
x (Rx
y (Ry
z (Rz)
arrival_distance (RarrivalDistanceP
flightmaster (2,.warcraftbuddy.actions.v1.FlightmasterTargetRflightmaster$
move_in_combat (RmoveInCombat"–
PlanRouteLegRequest

session_id (	R	sessionId
	self_guid (RselfGuid<
expected_position_revision (RexpectedPositionRevision
map_id (RmapId
x (Rx
y (Ry
z (Rz"„
RouteLeg

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId>
start (2(.warcraftbuddy.actions.v1.ClientPositionRstartD
endpoint (2(.warcraftbuddy.actions.v1.ClientPositionRendpoint
path_length (R
pathLength
point_count (R
pointCount!
goal_reached (RgoalReached8
server_position_revision	 (RserverPositionRevisionN
planned_points
 (2'.warcraftbuddy.actions.v1.RouteLegPointRplannedPoints
visit_id (RvisitId'
guidance_status (	RguidanceStatusK
unwalked_edge (2&.warcraftbuddy.actions.v1.RouteLegEdgeRunwalkedEdge"™
RouteLegEdge;
from (2'.warcraftbuddy.actions.v1.RouteLegPointRfrom7
to (2'.warcraftbuddy.actions.v1.RouteLegPointRto
rise (Rrise
run (Rrun"©
GroundLayersRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId?
points (2'.warcraftbuddy.actions.v1.RouteLegPointRpoints"Ò
WalkablePointsRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId

min_radius (R	minRadius

max_radius (R	maxRadius

floor_band (R	floorBand
count (Rcount
seed (Rseed"Ü
WalkablePointsResponse

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitId=
start (2'.warcraftbuddy.actions.v1.RouteLegPointRstart?
points (2'.warcraftbuddy.actions.v1.RouteLegPointRpoints"„
NearestWalkableRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId?
points (2'.warcraftbuddy.actions.v1.RouteLegPointRpoints
radius (Rradius

floor_band (R	floorBand"È
NearestWalkableColumn=
point (2'.warcraftbuddy.actions.v1.RouteLegPointRpointA
nearest (2'.warcraftbuddy.actions.v1.RouteLegPointRnearest
distance (Rdistance
error (	Rerror
	truncated (R	truncated"“
NearestWalkableResponse

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitIdI
columns (2/.warcraftbuddy.actions.v1.NearestWalkableColumnRcolumns"Ç
GroundLayerColumn=
point (2'.warcraftbuddy.actions.v1.RouteLegPointRpoint
heights (Rheights
error (	Rerror"À
GroundLayersResponse

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitIdE
columns (2+.warcraftbuddy.actions.v1.GroundLayerColumnRcolumns"Å
	SightPair;
from (2'.warcraftbuddy.actions.v1.RouteLegPointRfrom7
to (2'.warcraftbuddy.actions.v1.RouteLegPointRto"¢
LineOfSightRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId9
pairs (2#.warcraftbuddy.actions.v1.SightPairRpairs"r
SightResult7
pair (2#.warcraftbuddy.actions.v1.SightPairRpair
clear (Rclear
error (	Rerror"ƒ
LineOfSightResponse

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitId?
results (2%.warcraftbuddy.actions.v1.SightResultRresults"(
ExitCryptRequest
token (	Rtoken"_
InteractionLease
token (	Rtoken5
state (2.warcraftbuddy.actions.v1.StateRstate"®
RecoveryState
enabled (Renabled
active (Ractive
phase (	Rphase
reason (	Rreason
death_epoch (R
deathEpoch+
release_attempted (RreleaseAttempted'
release_written (RreleaseWritten%
ghost_observed (RghostObserved,
corpse_query_known	 (RcorpseQueryKnown!
corpse_found
 (RcorpseFoundQ
corpse_location (2(.warcraftbuddy.actions.v1.ClientPositionRcorpseLocation"
corpse_map_id (RcorpseMapId
corpse_guid (R
corpseGuidW
graveyard_location (2(.warcraftbuddy.actions.v1.ClientPositionRgraveyardLocation.
reclaim_delay_known (RreclaimDelayKnown;
reclaim_delay_remaining_ms (RreclaimDelayRemainingMs+
reclaim_attempted (RreclaimAttempted'
reclaim_written (RreclaimWritten%
alive_observed (RaliveObserved
rested (Rrested1
movement_unconfirmed (RmovementUnconfirmed#
verified_legs (RverifiedLegs0
corpse_query_pending (RcorpseQueryPendingG

own_corpse (2(.warcraftbuddy.actions.v1.RecoveryCorpseR	ownCorpse8
ghost_movement_supported (RghostMovementSupported2
corpse_query_revision (RcorpseQueryRevision%
motion_pending (RmotionPendingZ
resurrection_offer (2+.warcraftbuddy.actions.v1.ResurrectionOfferRresurrectionOfferV
corpse_entrances (2+.warcraftbuddy.actions.v1.AreaTriggerVolumeRcorpseEntrances4
corpse_entry_attempted (RcorpseEntryAttempted0
corpse_entry_written (RcorpseEntryWritten0
corpse_entry_unknown  (RcorpseEntryUnknownI
!corpse_entry_destination_observed! (RcorpseEntryDestinationObserved&
combat_visit_id" (RcombatVisitId;
death_overkill_source_guid# (RdeathOverkillSourceGuid9
personal_kill_target_guid$ (RpersonalKillTargetGuid4
personal_kill_revision% (RpersonalKillRevision"Ñ
ResurrectionOffer
caster_guid (R
casterGuid
revision (Rrevision
death_epoch (R
deathEpoch
age_ms (RageMs-
response_attempted (RresponseAttempted)
response_written (RresponseWritten'
outcome_unknown (RoutcomeUnknown3
resurrection_sickness (RresurrectionSickness-
reclaim_delay_ms	 (H RreclaimDelayMsàB
_reclaim_delay_ms"⁄
RecoveryCorpse
guid (Rguid

owner_guid (R	ownerGuid
present (RpresentD
position (2(.warcraftbuddy.actions.v1.ClientPositionRposition
flags_known (R
flagsKnown
flags (Rflags"·
CorpseApproachRequest

session_id (	R	sessionId
	self_guid (RselfGuid
death_epoch (R
deathEpoch<
expected_position_revision (RexpectedPositionRevision2
corpse_query_revision (RcorpseQueryRevision
range_yards (R
rangeYards
stop (Rstop

trigger_id (R	triggerId%
enter_instance	 (RenterInstance"å
ReclaimCorpseRequest

session_id (	R	sessionId
	self_guid (RselfGuid
death_epoch (R
deathEpoch<
expected_position_revision (RexpectedPositionRevision
corpse_guid (R
corpseGuid8
expected_corpse_revision (RexpectedCorpseRevision"q
DeathActionRequest

session_id (	R	sessionId
	self_guid (RselfGuid
death_epoch (R
deathEpoch"˜

KnownSpell
spell_id (RspellId%
metadata_known (RmetadataKnown
name (	Rname
	family_id (RfamilyId
rank (Rrank!
mana_percent (RmanaPercent
range_yards (R
rangeYards
	self_only (RselfOnly8
automatic_buff_supported	 (RautomaticBuffSupported

capability
 (	R
capability
target_rule (	R
targetRule%
blocked_reason (	RblockedReason 
cast_time_ms (R
castTimeMs
	flat_cost (RflatCost

power_type (R	powerType.
required_item_class (RrequiredItemClass4
required_subclass_mask (RrequiredSubclassMask)
requires_stealth (RrequiresStealth'
requires_behind (RrequiresBehind,
created_item_entry (RcreatedItemEntry.
self_cast_supported (RselfCastSupported
	channeled (R	channeled4
generic_cast_supported (RgenericCastSupported3
classification_reason (	RclassificationReasonF
	mechanics (2(.warcraftbuddy.actions.v1.SpellMechanicsR	mechanics
passive (Rpassive"‡

SpellMechanics

attributes (R
attributes
stances (Rstances
stances_not (R
stancesNot
target_mask (R
targetMask
spell_focus (R
spellFocus
facing (Rfacing

conditions (R
conditions

family_set (R	familySet!
family_flags	 (RfamilyFlags$
cost_per_level
 (RcostPerLevel(
power_per_second (RpowerPerSecond
cast_min_ms (R	castMinMs$
cast_per_level (RcastPerLevel!
timing_known (RtimingKnown
range_known (R
rangeKnown*
min_hostile_yards (RminHostileYards,
min_friendly_yards (RminFriendlyYards*
max_hostile_yards (RmaxHostileYards,
max_friendly_yards (RmaxFriendlyYards
cooldown_ms (R
cooldownMs
category (Rcategory0
category_cooldown_ms (RcategoryCooldownMs
gcd_ms (RgcdMs%
duration_index (RdurationIndex6
required_inventory_mask (RrequiredInventoryMask
	rune_cost (RruneCostB
reagents (2&.warcraftbuddy.actions.v1.SpellReagentRreagents
totems (Rtotems?
effects (2%.warcraftbuddy.actions.v1.SpellEffectReffects2
requires_combo_points (RrequiresComboPoints-
interrupts_casting (RinterruptsCasting'
restores_health  (RrestoresHealth8
provides_water_breathing! (RprovidesWaterBreathing#
learned_level" (RlearnedLevel
dispel_type# (R
dispelType"=
SpellReagent
item_id (RitemId
count (Rcount"≤
SpellEffect
kind (Rkind*
target_selector_a (RtargetSelectorA*
target_selector_b (RtargetSelectorB
aura (Raura,
triggered_spell_id (RtriggeredSpellId
	period_ms (RperiodMs#
chain_targets (RchainTargets!
radius_index (RradiusIndex&
created_item_id	 (RcreatedItemId
points
 (Rpoints
dice (Rdice
misc (Rmisc(
points_per_level (RpointsPerLevel"·

SpellOperation
spell_id (RspellId
target_guid (R
targetGuid

capability (	R
capability
phase (	Rphase+
transport_written (RtransportWritten$
server_cast_go (RserverCastGo'
effect_observed (ReffectObserved,
created_item_entry (RcreatedItemEntry,
created_item_count	 (RcreatedItemCount,
item_push_observed
 (RitemPushObserved>
baseline_inventory_revision (RbaselineInventoryRevision>
observed_inventory_revision (RobservedInventoryRevision/
inventory_confirmed (RinventoryConfirmed'
channel_started (RchannelStarted#
channel_ended (RchannelEnded0
channel_remaining_ms (RchannelRemainingMs-
operation_revision (RoperationRevision
visit_id (RvisitId)
cancel_attempted (RcancelAttempted8
cancel_transport_written (RcancelTransportWritten4
cancel_outcome_unknown (RcancelOutcomeUnknown

cast_count (R	castCount(
cast_count_known (RcastCountKnown3
correlation_ambiguous (RcorrelationAmbiguous:
transport_outcome_unknown (RtransportOutcomeUnknown0
server_failure_known (RserverFailureKnown%
server_failure (RserverFailure*
server_cast_start (RserverCastStart,
requested_visit_id (RrequestedVisitId
opcode (Ropcode<
related_operation_revision (RrelatedOperationRevision"„
ObservedAura
slot (Rslot
spell_id (RspellId
caster_guid (R
casterGuid
positive (Rpositive%
duration_known (RdurationKnown!
remaining_ms (RremainingMs
revision (Rrevision
negative (Rnegative%
metadata_known	 (RmetadataKnown
dispel_type
 (R
dispelType

aura_types (R	auraTypes"§
PlayerAuras
target_guid (R
targetGuid
complete (Rcomplete
revision (Rrevision<
auras (2&.warcraftbuddy.actions.v1.ObservedAuraRauras"ú
BuffOperation
sequence (Rsequence
spell_id (RspellId
target_guid (R
targetGuid
phase (	Rphase+
transport_written (RtransportWritten$
server_cast_go (RserverCastGo%
aura_confirmed (RauraConfirmed#
aura_revision (RauraRevision"Ω
SpellToolkitState'
spellbook_known (RspellbookKnown-
spellbook_revision (RspellbookRevision<
spells (2$.warcraftbuddy.actions.v1.KnownSpellRspellsH
player_auras (2%.warcraftbuddy.actions.v1.PlayerAurasRplayerAurasD
	last_buff (2'.warcraftbuddy.actions.v1.BuffOperationRlastBuff

session_id (	R	sessionId
	self_guid (RselfGuidF
targeted_resurrection_supported (RtargetedResurrectionSupported"¡,
State
	following (R	following
moving (Rmoving*
known_lesser_heal (RknownLesserHeal!
cast_pending (RcastPending
reason (	Rreason)
transport_writes (RtransportWrites#
heal_attempts (RhealAttempts,
server_cast_starts	 (RserverCastStarts$
server_cast_go
 (RserverCastGo*
last_cast_failure (RlastCastFailure+
malformed_packets (RmalformedPackets9
follow_lease_remaining_ms (RfollowLeaseRemainingMs

limitation (	R
limitation-
motion_unconfirmed (RmotionUnconfirmedD
position (2(.warcraftbuddy.actions.v1.ClientPositionRposition+
interaction_owner (	RinteractionOwnerC
interaction_lease_remaining_ms (RinteractionLeaseRemainingMs
	assisting (R	assisting
known_smite (R
knownSmite'
assist_attempts (RassistAttempts9
assist_lease_remaining_ms (RassistLeaseRemainingMs+
last_cast_spell_id (RlastCastSpellId1
last_cast_target_guid (RlastCastTargetGuid0
server_assist_starts (RserverAssistStarts(
server_assist_go (RserverAssistGo#
assist_reason (	RassistReason.
smite_damage_events (RsmiteDamageEvents,
smite_damage_total (RsmiteDamageTotal
class_known (R
classKnown
class_id  (RclassId

class_name! (	R	className%
known_fireball" (RknownFireball2
known_sinister_strike# (RknownSinisterStrike*
known_auto_attack$ (RknownAutoAttack&
combat_spell_id% (RcombatSpellId!
combat_style& (	RcombatStyle0
assist_damage_events' (RassistDamageEvents.
assist_damage_total( (RassistDamageTotal4
fireball_damage_events) (RfireballDamageEvents2
fireball_damage_total* (RfireballDamageTotalA
sinister_strike_damage_events+ (RsinisterStrikeDamageEvents?
sinister_strike_damage_total, (RsinisterStrikeDamageTotal.
melee_damage_events- (RmeleeDamageEvents,
melee_damage_total. (RmeleeDamageTotal%
auto_attacking/ (RautoAttacking5
auto_attack_target_guid0 (RautoAttackTargetGuid2
auto_attack_requested1 (RautoAttackRequested6
auto_attack_unconfirmed2 (RautoAttackUnconfirmed=
sinister_strike_energy_cost3 (RsinisterStrikeEnergyCost8
mainhand_weapon_verified4 (RmainhandWeaponVerified
	traveling5 (R	traveling&
travel_npc_guid6 (RtravelNpcGuid#
nav_available7 (RnavAvailable

nav_reason8 (	R	navReason

practicing9 (R
practicing%
practice_phase: (	RpracticePhase0
practice_target_guid; (RpracticeTargetGuid=
practice_lease_remaining_ms< (RpracticeLeaseRemainingMs%
practice_pulls= (RpracticePulls%
practice_kills> (RpracticeKills*
known_shadow_bolt? (RknownShadowBolt9
shadow_bolt_damage_events@ (RshadowBoltDamageEvents7
shadow_bolt_damage_totalA (RshadowBoltDamageTotal/
interaction_harvestB (RinteractionHarvest.
harvest_guard_guidsC (RharvestGuardGuidsC
recoveryD (2'.warcraftbuddy.actions.v1.RecoveryStateRrecoveryO
	fargodeepE (21.warcraftbuddy.actions.v1.FargodeepEncounterStateR	fargodeepQ
%client_movement_observation_confirmedG (R"clientMovementObservationConfirmedO
$client_movement_observation_failuresH (R!clientMovementObservationFailures
buffingd (Rbuffing5
buff_lease_remaining_mse (RbuffLeaseRemainingMs
buff_reasonf (	R
buffReason#
buff_attemptsg (RbuffAttempts'
buffs_confirmedh (RbuffsConfirmedD
	last_buffi (2'.warcraftbuddy.actions.v1.BuffOperationRlastBuff

session_idj (	R	sessionId
	self_guidk (RselfGuidZ
last_spell_operationl (2(.warcraftbuddy.actions.v1.SpellOperationRlastSpellOperationG

engage_npcm (2(.warcraftbuddy.actions.v1.EngageNPCStateR	engageNpcV
protected_targetsn (2).warcraftbuddy.actions.v1.ProtectedTargetRprotectedTargets:
protected_target_revisiono (RprotectedTargetRevision<
target_protection_overflowp (RtargetProtectionOverflowG
 crowd_control_approach_supportedr (RcrowdControlApproachSupportedP
crowd_controls (2+.warcraftbuddy.actions.v1.CrowdControlStateRcrowdControlZ
last_melee_operationt (2(.warcraftbuddy.actions.v1.MeleeOperationRlastMeleeOperationV
target_movementu (2-.warcraftbuddy.actions.v1.TargetMovementStateRtargetMovementP
body_movementv (2+.warcraftbuddy.actions.v1.BodyMovementStateRbodyMovementS
movement_ownerw (2,.warcraftbuddy.actions.v1.MovementOwnerStateRmovementOwner`
last_transport_failurex (2*.warcraftbuddy.actions.v1.TransportFailureRlastTransportFailurel
last_follow_policy_failurey (2/.warcraftbuddy.actions.v1.PolicyDecisionFailureRlastFollowPolicyFailureV
movement_pointsz (2-.warcraftbuddy.actions.v1.MovementPointsStateRmovementPoints]
last_melee_withdrawal{ (2).warcraftbuddy.actions.v1.MeleeWithdrawalRlastMeleeWithdrawalM
spell_presses} (2(.warcraftbuddy.actions.v1.SpellOperationRspellPresses6
spell_presses_truncated~ (RspellPressesTruncated0
spell_press_revision (RspellPressRevisionB
spell_press_ambiguous_resultsÄ (RspellPressAmbiguousResults 
follow_planÅ (	R
followPlan=
follow_plan_next_attempt_msÇ (RfollowPlanNextAttemptMs>
follow_plan_failed_attemptsÉ (RfollowPlanFailedAttemptsN
melee_pressesÑ (2(.warcraftbuddy.actions.v1.MeleeOperationRmeleePresses7
melee_presses_truncatedÖ (RmeleePressesTruncatedB
melee_press_ambiguous_resultsÜ (RmeleePressAmbiguousResults^
last_movement_refusalá (2).warcraftbuddy.actions.v1.MovementRefusalRlastMovementRefusalM
#last_movement_accepted_monotonic_msà (RlastMovementAcceptedMonotonicMsJJJFGJIdJqrRhealingRhealing_lease_remaining_ms"Ò
MovementRefusal
method (	Rmethod
code (	Rcode
reason (	Rreason
binding (	Rbinding5
first_seen_monotonic_ms (RfirstSeenMonotonicMs3
last_seen_monotonic_ms (RlastSeenMonotonicMs
count (Rcount"Ö
TransportFailure
sequence (Rsequence
opcode (Ropcode
error (	Rerror'
outcome_unknown (RoutcomeUnknown"à
ProtectedTarget
target_guid (R
targetGuid
caster_guid (R
casterGuid
spell_id (RspellId%
duration_known (RdurationKnown!
remaining_ms (RremainingMs
revision (Rrevision
slot (Rslot

capability (	R
capability"´
CrowdControlState
active (Ractive
target_guid (R
targetGuid
spell_id (RspellId
phase (	Rphase,
lease_remaining_ms (RleaseRemainingMs"°
PolymorphRequest

session_id (	R	sessionId
spell_id (RspellId
target_guid (R
targetGuid
approach (Rapproach
cancel (Rcancel"õ

SapRequest

session_id (	R	sessionId
spell_id (RspellId
target_guid (R
targetGuid
approach (Rapproach
cancel (Rcancel"j
CreateItemRequest

session_id (	R	sessionId
	self_guid (RselfGuid
spell_id (RspellId"h
CastSelfRequest

session_id (	R	sessionId
	self_guid (RselfGuid
spell_id (RspellId"â
CastHealRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId"å
CastOffenseRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId"“
MeleeRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
stop (Rstop
visit_id (RvisitId6
expected_start_revision (RexpectedStartRevision"™
MeleeOperation
	self_guid (RselfGuid
target_guid (R
targetGuid
enabled (Renabled
phase (	Rphase+
transport_written (RtransportWritten
visit_id (RvisitId-
operation_revision (RoperationRevision3
correlation_ambiguous (RcorrelationAmbiguous"–
HealingRank
spell_id (RspellId
rank (H Rrankà
cost (HRcostà
amount (Ramount
cast_ms (HRcastMsà
level (HRlevelà 
	min_range (HRminRangeà 
	max_range (HRmaxRangeà
	self_only	 (RselfOnlyB
_rankB
_costB

_cast_msB
_levelB

_min_rangeB

_max_range"«
HealingPatient
guid (Rguid
health (Rhealth

max_health (R	maxHealth
distance (H Rdistanceà
is_owner (RisOwner!
under_attack (RunderAttackB
	_distance"[
HealingCaster
guid (Rguid
ready (Rready
mana (H RmanaàB
_mana"¥
HealingOptionsResponse

session_id (	R	sessionId?
caster (2'.warcraftbuddy.actions.v1.HealingCasterRcaster

host_owned (R	hostOwnedD
patients (2(.warcraftbuddy.actions.v1.HealingPatientRpatients=
spells (2%.warcraftbuddy.actions.v1.HealingRankRspells
reason (	Rreason"©
SelfManaCaster
guid (Rguid
present (Rpresent
alive_known (R
aliveKnown
alive (Ralive
	map_known (RmapKnown%
position_known (RpositionKnown
class_known (R
classKnown
class_id (RclassId
power_known	 (R
powerKnown"

power_type
 (H R	powerTypeà
power (HRpowerà 
	max_power (HRmaxPowerà!
combat_known (RcombatKnown 
	in_combat (HRinCombatà%
movement_known (RmovementKnown
moving (HRmovingà#
channel_known (RchannelKnown-
channel_spell_id (HRchannelSpellIdàB
_power_typeB
_powerB

_max_powerB

_in_combatB	
_movingB
_channel_spell_id"J
SelfManaActivity
known (Rknown
idle (H RidleàB
_idle"ß
SelfManaThreat
known (Rknown*
attacking_self (H RattackingSelfà,
attacking_party (HRattackingPartyàB
_attacking_selfB
_attacking_party"§
SelfManaSpell
spell_id (RspellId
	family_id (RfamilyId
rank (H Rrankà%
metadata_known (RmetadataKnown.
self_cast_supported (RselfCastSupported
	channeled (R	channeled
ready_known (R
readyKnown
ready (HRreadyàB
_rankB
_ready"Æ
SelfManaObservationResponse

session_id (	R	sessionId
	self_guid (RselfGuid'
spellbook_known (RspellbookKnown@
caster (2(.warcraftbuddy.actions.v1.SelfManaCasterRcasterF
activity (2*.warcraftbuddy.actions.v1.SelfManaActivityRactivity@
threat (2(.warcraftbuddy.actions.v1.SelfManaThreatRthreat?
spells (2'.warcraftbuddy.actions.v1.SelfManaSpellRspells

host_owned (R	hostOwned"”
EncounterObservationResponse

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
map_id (H RmapIdà"

host_owned (HR	hostOwnedà
reason (	Rreason>
party (2(.warcraftbuddy.actions.v1.EncounterPartyRparty]
players (2C.warcraftbuddy.actions.v1.EncounterObservationResponse.PlayersEntryRplayers]
targets	 (2C.warcraftbuddy.actions.v1.EncounterObservationResponse.TargetsEntryRtargetsf

engagement
 (2F.warcraftbuddy.actions.v1.EncounterObservationResponse.EngagementEntryR
engagementR
protected_auras (2).warcraftbuddy.actions.v1.ProtectedTargetRprotectedAuras<
target_protection_overflow (RtargetProtectionOverflowZ
spells (2B.warcraftbuddy.actions.v1.EncounterObservationResponse.SpellsEntryRspellsg
control_capabilities (24.warcraftbuddy.actions.v1.EncounterControlCapabilityRcontrolCapabilities0
observed_owner_focus (RobservedOwnerFocusJ
healing (20.warcraftbuddy.actions.v1.HealingOptionsResponseRhealing<
world_observation_revision (RworldObservationRevision-
spellbook_revision (RspellbookRevision'
spellbook_known (RspellbookKnown*
host_requested (HRhostRequestedà
melee_known (R
meleeKnown7
active_melee_target_guid (RactiveMeleeTargetGuidV
target_movement (2-.warcraftbuddy.actions.v1.TargetMovementStateRtargetMovementD
support (2*.warcraftbuddy.actions.v1.EncounterSupportRsupportO

navigation (2/.warcraftbuddy.actions.v1.NavigationObservationR
navigation`
last_transport_failure (2*.warcraftbuddy.actions.v1.TransportFailureRlastTransportFailureC
recovery (2'.warcraftbuddy.actions.v1.RecoveryStateRrecoveryR
interaction (20.warcraftbuddy.actions.v1.InteractionObservationRinteractionP
ground_effects (2).warcraftbuddy.world.v1.SpellGroundEffectRgroundEffects8
ground_effects_supported (RgroundEffectsSupported6
ground_effects_overflow (RgroundEffectsOverflow:
nearby_creatures_complete  (RnearbyCreaturesCompleteL
	summoning! (2..warcraftbuddy.actions.v1.SummoningObservationR	summoningT
summoning_objects" (2'.warcraftbuddy.world.v1.GameObjectStateRsummoningObjectsW

flightpath# (27.warcraftbuddy.actions.v1.FlightpathObservationResponseR
flightpath|
creature_templates$ (2M.warcraftbuddy.actions.v1.EncounterObservationResponse.CreatureTemplatesEntryRcreatureTemplatess
hostile_players% (2J.warcraftbuddy.actions.v1.EncounterObservationResponse.HostilePlayersEntryRhostilePlayers:
pet& (2(.warcraftbuddy.actions.v1.PetObservationRpet^
self_movement_health' (2,.warcraftbuddy.actions.v1.SelfMovementHealthRselfMovementHealthe
PlayersEntry
key (	Rkey?
value (2).warcraftbuddy.actions.v1.EncounterPlayerRvalue:8g
TargetsEntry
key (	RkeyA
value (2+.warcraftbuddy.actions.v1.EncounterCreatureRvalue:8l
EngagementEntry
key (	RkeyC
value (2-.warcraftbuddy.actions.v1.EncounterEngagementRvalue:8c
SpellsEntry
key (	Rkey>
value (2(.warcraftbuddy.actions.v1.EncounterSpellRvalue:8y
CreatureTemplatesEntry
key (	RkeyI
value (23.warcraftbuddy.actions.v1.EncounterCreatureTemplateRvalue:8l
HostilePlayersEntry
key (	Rkey?
value (2).warcraftbuddy.actions.v1.EncounterPlayerRvalue:8B	
_map_idB
_host_ownedB
_host_requested"ë
SelfMovementHealth
known (RknownL
held_orders (2+.warcraftbuddy.actions.v1.HeldMovementOrderR
heldOrders

ack_source (	R	ackSource
ack_resyncs (R
ackResyncs!
ack_releases (RackReleases&
own_flags_known (RownFlagsKnown
	own_flags (RownFlags(
own_frame_source (	RownFrameSource
own_falling	 (R
ownFalling$
own_falling_ms
 (RownFallingMs-
knockback_unlanded (RknockbackUnlanded,
server_flags_known (RserverFlagsKnown!
server_flags (RserverFlags"v
HeldMovementOrder
kind (	Rkind
pending (Rpending
held_ms (RheldMs
released (Rreleased"—
PetObservation
known (Rknown
pet_guid (RpetGuid
family (Rfamily
react_state (R
reactState#
command_state (RcommandState:
spells (2".warcraftbuddy.actions.v1.PetSpellRspells
revision (Rrevision

bar_age_ms (RbarAgeMsT
last_cast_failure	 (2(.warcraftbuddy.actions.v1.PetCastFailureRlastCastFailure#
last_feedback
 (RlastFeedback+
feedback_revision (RfeedbackRevision&
feedback_age_ms (RfeedbackAgeMsL
last_action (2+.warcraftbuddy.actions.v1.PetActionResponseR
lastAction
	supported (R	supported"n
PetSpell
spell_id (RspellId
autocast (Rautocast+
cooldown_ms_at_bar (RcooldownMsAtBar"v
PetCastFailure
spell_id (RspellId
result (Rresult
revision (Rrevision
age_ms (RageMs"È
PetActionRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
pet_guid (RpetGuid
kind (	Rkind
value (Rvalue
target_guid (R
targetGuid
enabled (Renabled"…
PetActionResponse

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
pet_guid (RpetGuid
kind (	Rkind
value (Rvalue
target_guid (R
targetGuid
enabled (Renabled+
transport_written	 (RtransportWritten
phase
 (	Rphase
sequence (Rsequence"á
BodyMovementRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
sequence_id (R
sequenceId'
bearing_radians (RbearingRadians
duration_ms (R
durationMs
jump (Rjump

idle_token (	R	idleToken
landing	 (	Rlanding>
respect_creature_clearances
 (RrespectCreatureClearances!
witness_pose (RwitnessPose"É
BodyMovementState
sequence_id (R
sequenceId
visit_id (RvisitId
phase (	Rphase+
transport_written (RtransportWritten-
position_estimated (RpositionEstimated
x (Rx
y (Ry
z (Rz
detail	 (	Rdetail"ﬂ
FollowFormationRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId

owner_guid (R	ownerGuid6
owner_position_revision (RownerPositionRevision
x (Rx
y (Ry
z (Rz 
orientation	 (Rorientation%
start_distance
 (RstartDistance#
stop_distance (RstopDistance
ready (Rready
hold (Rhold'
follow_revision (RfollowRevision
phase (	Rphase!
surface_mode (	RsurfaceMode%
transport_guid (RtransportGuid8
owner_passenger_revision (RownerPassengerRevision
jump (Rjump"‰

NavigationObservation6
body_movement_supported (RbodyMovementSupported
	following (R	following

owner_guid (R	ownerGuid
phase (	Rphase
detail (	Rdetail'
route_available (RrouteAvailable-
motion_unconfirmed (RmotionUnconfirmed

goal_known (R	goalKnown
goal_x	 (RgoalX
goal_y
 (RgoalY
goal_z (RgoalZP
body_movement (2+.warcraftbuddy.actions.v1.BodyMovementStateRbodyMovementS
movement_owner (2,.warcraftbuddy.actions.v1.MovementOwnerStateRmovementOwner<
follow_formation_supported (RfollowFormationSupported#
owner_arrival (RownerArrivalL
follow_owner (2).warcraftbuddy.actions.v1.EncounterPlayerRfollowOwner'
follow_revision (RfollowRevision@
ground_navigation_configured (RgroundNavigationConfiguredI
portal (21.warcraftbuddy.actions.v1.PortalFollowObservationRportal:
movement_points_supported (RmovementPointsSupportedV
movement_points (2-.warcraftbuddy.actions.v1.MovementPointsStateRmovementPoints4
body_landing_supported (RbodyLandingSupportedS
ground_mount (20.warcraftbuddy.actions.v1.FollowMountObservationRgroundMount 
independent (RindependentY
moving_surface (22.warcraftbuddy.actions.v1.MovingSurfaceObservationRmovingSurfaceB
creature_clearances_supported (RcreatureClearancesSupported"ì
MovingSurfaceObservation
	supported (R	supportedB
self (2..warcraftbuddy.world.v1.PassengerMovementFactsRselfD
owner (2..warcraftbuddy.world.v1.PassengerMovementFactsRownerG

transports (2'.warcraftbuddy.world.v1.GameObjectStateR
transports2
self_attachment_known (RselfAttachmentKnown.
self_transport_guid (RselfTransportGuid
phase (	Rphase#
jump_required (RjumpRequired(
self_write_known	 (RselfWriteKnown=
self_written_transport_guid
 (RselfWrittenTransportGuid"7
PortalPoint
x (Rx
y (Ry
z (Rz"ƒ
PortalFollowObservation)
witness_revision (RwitnessRevision&
source_visit_id (RsourceVisitId'
follow_revision (RfollowRevision

owner_guid (R	ownerGuid"
source_map_id (RsourceMapId,
destination_map_id (RdestinationMapId

trigger_id (R	triggerId=
ground (2%.warcraftbuddy.actions.v1.PortalPointRground>
start	 (2(.warcraftbuddy.actions.v1.ClientPositionRstart
catching_up
 (R
catchingUp
notified (Rnotified!
owner_absent (RownerAbsent,
sighting_age_known (RsightingAgeKnown&
sighting_age_ms (RsightingAgeMs6
disappearance_age_known (RdisappearanceAgeKnown0
disappearance_age_ms (RdisappearanceAgeMs"Á
PortalCatchupRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId

owner_guid (R	ownerGuid'
follow_revision (RfollowRevision)
witness_revision (RwitnessRevision>
start (2(.warcraftbuddy.actions.v1.ClientPositionRstartE

candidates (2%.warcraftbuddy.actions.v1.PortalPointR
candidates"ˆ
EncounterParty3
group (2.warcraftbuddy.party.v1.GroupRgroupJ
raid_targets (2'.warcraftbuddy.party.v1.RaidTargetStateRraidTargets
revision (RrevisionG
messages (2+.warcraftbuddy.actions.v1.PartyAddonMessageRmessages"ﬂ
EncounterPlayer
guid (Rguid
present (Rpresent
	map_known (RmapKnown
map_id (H RmapIdà
alive_known (R
aliveKnown
alive (HRaliveà!
health_known (RhealthKnown
health (Rhealth

max_health	 (R	maxHealth)
faction_template
 (RfactionTemplate%
position_known (RpositionKnown+
position_revision (RpositionRevision
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
class_known (R
classKnown
class_id (RclassId

race_known (R	raceKnown
race_id (RraceId
level_known (R
levelKnown
level (Rlevel
power_known (R
powerKnown

power_type (R	powerType
power (Rpower
	max_power (RmaxPower%
movement_known (RmovementKnown
moving (Rmoving!
combat_known (RcombatKnown
	in_combat (RinCombat
combo_known (R
comboKnown*
combo_target_guid  (RcomboTargetGuid!
combo_points! (RcomboPoints!
player_flags" (RplayerFlags&
position_age_ms# (RpositionAgeMs+
position_inferred$ (RpositionInferred-
position_estimated% (RpositionEstimated,
position_age_known& (RpositionAgeKnown,
combat_reach_known' (RcombatReachKnown!
combat_reach( (RcombatReach-
ground_run_speed) (HRgroundRunSpeedà5
selected_target_guid* (HRselectedTargetGuidà
swimming+ (RswimmingB
detected_range_aura_base_yards, (RdetectedRangeAuraBaseYards:
written_position_revision- (RwrittenPositionRevision
melee_ready. (R
meleeReadyJ
casting/ (2+.warcraftbuddy.actions.v1.EncounterSelfCastHRcastingà-
gcd_remaining_ms0 (HRgcdRemainingMsà5
melee_hit_self_age_ms1 (HRmeleeHitSelfAgeMsàB	
_map_idB
_aliveB
_ground_run_speedB
_selected_target_guidB

_castingB
_gcd_remaining_msB
_melee_hit_self_age_ms"à
EncounterSelfCast
spell_id (RspellId&
remaining_ms (H RremainingMsà
target_guid (R
targetGuidB
_remaining_ms"Ç
EncounterCreatureTemplate
entry (Rentry
name (	Rname
sub_name (	RsubName#
creature_type (RcreatureType"

type_flags (H R	typeFlagsà
family (HRfamilyà
rank (HRrankàB
_type_flagsB	
_familyB
_rank"„
EncounterCreature
guid (Rguid
entry (Rentry
present (Rpresent
	map_known (RmapKnown
map_id (H RmapIdà
alive_known (R
aliveKnown
alive (HRaliveà!
health_known (RhealthKnown
health	 (Rhealth

max_health
 (R	maxHealth

attackable (R
attackable
engaged (BRengaged
	protected (R	protected%
position_known (RpositionKnown+
position_revision (RpositionRevision
x (Rx
y (Ry
z (RzJ

trajectory (2*.warcraftbuddy.world.v1.CreatureTrajectoryR
trajectory(
unit_flags_known (RunitFlagsKnown

unit_flags (R	unitFlags)
faction_template (RfactionTemplate
melee_ready (R
meleeReady.
own_damage_families (RownDamageFamilies 
orientation (Rorientationc
attack_observation (24.warcraftbuddy.actions.v1.EncounterAttackObservationRattackObservation&
combat_reach (HRcombatReachàS
flightmaster (2/.warcraftbuddy.actions.v1.EncounterFlightmasterRflightmaster
level_known (R
levelKnown
level (HRlevelàE
active_cast (2$.warcraftbuddy.world.v1.CreatureCastR
activeCast 
	npc_flags  (HRnpcFlagsà%
unit_flags_2! (HR
unitFlags2à(
dynamic_flags" (HRdynamicFlagsà*
movement_flags# (HRmovementFlagsà+
position_age_ms$ (HRpositionAgeMsà,
observation_age_ms% (RobservationAgeMs>
distance_to_self_observed& (H	RdistanceToSelfObservedà@
distance_to_owner_observed' (H
RdistanceToOwnerObservedà4
faction_template_known( (RfactionTemplateKnown*
template_entry) (HRtemplateEntryàQ
visible_auras* (2,.warcraftbuddy.world.v1.VisibleCreatureAurasRvisibleAurasK
 faction_template_hostile_to_self+ (HRfactionTemplateHostileToSelfà>
detect_range_aura_base_yards, (RdetectRangeAuraBaseYards"

display_id- (HR	displayIdà/
native_display_id. (HRnativeDisplayIdà-
mount_display_id/ (HRmountDisplayIdà
scale0 (HRscaleà%
unit_bytes_11 (HR
unitBytes1àM
!faction_template_friendly_to_self2 (HRfactionTemplateFriendlyToSelfàB	
_map_idB
_aliveB
_combat_reachB
_levelB

_npc_flagsB
_unit_flags_2B
_dynamic_flagsB
_movement_flagsB
_position_age_msB
_distance_to_self_observedB
_distance_to_owner_observedB
_template_entryB#
!_faction_template_hostile_to_selfB
_display_idB
_native_display_idB
_mount_display_idB
_scaleB
_unit_bytes_1B$
"_faction_template_friendly_to_self"å
EncounterFlightmaster:
stationary_position_known (RstationaryPositionKnown&
position_age_ms (RpositionAgeMs,
observation_age_ms (RobservationAgeMs%
movement_flags (RmovementFlags:
faction_template_friendly (RfactionTemplateFriendly"÷
FlightmasterTarget
guid (Rguid+
position_revision (RpositionRevision'
follow_revision (RfollowRevision*
follow_owner_guid (RfollowOwnerGuid*
owner_range_yards (RownerRangeYards"ª
EncounterAttackObservation!
victim_known (RvictimKnown
victim_guid (R
victimGuid
age_ms (RageMs!
target_known (RtargetKnown
target_guid (R
targetGuid"M
EncounterEngagement
victim_guid (R
victimGuid
age_ms (RageMs"™
EncounterSpell
known (Rknown
ready (Rready

capability (	R
capability%
metadata_known (RmetadataKnown
	family_id (RfamilyId
rank (Rrank
level (Rlevel
name (	Rname 
cast_time_ms	 (R
castTimeMs
cost
 (Rcost

power_type (R	powerType
	min_range (RminRange
	max_range (RmaxRange#
direct_damage (RdirectDamageZ
periodic_damage (21.warcraftbuddy.actions.v1.EncounterPeriodicDamageRperiodicDamage
cooldown_ms (R
cooldownMs0
category_cooldown_ms (RcategoryCooldownMs,
global_cooldown_ms (RglobalCooldownMs
	available (R	available.
self_cast_supported (RselfCastSupported&
self_aura_known (RselfAuraKnown(
self_aura_active (RselfAuraActive#
weapon_strike (RweaponStrike'
requires_behind (RrequiresBehind)
requires_stealth (RrequiresStealth2
requires_combo_points (RrequiresComboPoints4
combo_points_generated (RcomboPointsGenerated8
weapon_damage_multiplier (RweaponDamageMultiplier.
weapon_bonus_damage (RweaponBonusDamage,
damage_model_known (RdamageModelKnown'
requires_facing (RrequiresFacing0
friendly_dispel_mask  (RfriendlyDispelMask
target_rule! (	R
targetRule

family_set" (R	familySet!
family_flags# (RfamilyFlagsP
aura_effects$ (2-.warcraftbuddy.actions.v1.EncounterAuraEffectRauraEffects;
ground_mount_speed_percent% (RgroundMountSpeedPercent7
cooldown_remaining_ms& (H RcooldownRemainingMsàB
_cooldown_remaining_ms"m
EncounterAuraEffect
kind (Rkind
a (Ra
b (Rb
aura (Raura
misc (Rmisc"^
EncounterPeriodicDamage&
damage_per_tick (RdamagePerTick
	period_ms (RperiodMs"Ñ
ApproachTargetRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
visit_id (RvisitId
range_yards (R
rangeYards
stop (Rstop
require_los (R
requireLos
behind (Rbehind&
min_range_yards	 (RminRangeYards4
clearance_target_guids
 (RclearanceTargetGuids'
clearance_yards (RclearanceYards"¡
TargetMovementState
target_guid (R
targetGuid
visit_id (RvisitId
range_yards (R
rangeYards
require_los (R
requireLos
behind (Rbehind
phase (	Rphase
ready (Rready&
min_range_yards (RminRangeYards4
clearance_target_guids	 (RclearanceTargetGuids'
clearance_yards
 (RclearanceYards'
clearance_block (	RclearanceBlock8
clearance_blocking_guids (RclearanceBlockingGuids"•
EncounterSupport(
caster_in_combat (RcasterInCombatR
resurrections (2,.warcraftbuddy.actions.v1.ResurrectionOptionRresurrectionsI

interrupts (2).warcraftbuddy.actions.v1.InterruptOptionR
interruptsH
player_auras (2%.warcraftbuddy.actions.v1.PlayerAurasRplayerAuras[
aura_spells (2:.warcraftbuddy.actions.v1.EncounterSupport.AuraSpellsEntryR
auraSpells_
control_recovery (24.warcraftbuddy.actions.v1.ControlRecoveryObservationRcontrolRecoveryW
equipped_use_items (2).warcraftbuddy.actions.v1.EquippedUseItemRequippedUseItemsg
AuraSpellsEntry
key (Rkey>
value (2(.warcraftbuddy.actions.v1.EncounterSpellRvalue:8"—
ControlRecoveryObservation#
fleeing_known (RfleeingKnown
fleeing (RfleeingE

fear_auras (2&.warcraftbuddy.actions.v1.ObservedAuraR	fearAurasJJRoptionsRattempted_aura_revisions"‰
EquippedUseItem
slot (Rslot
	item_guid (RitemGuid
entry (Rentry
spell_id (RspellId
cooldown_ms (R
cooldownMs0
category_cooldown_ms (RcategoryCooldownMs
	available (R	available"å
BreakControlRequest

session_id (	R	sessionId
	self_guid (RselfGuid
spell_id (RspellId
	item_guid (RitemGuid
	item_slot (RitemSlot
	aura_slot (RauraSlot#
aura_revision (RauraRevision"
aura_spell_id (RauraSpellId"÷
ResurrectionOption!
patient_guid (RpatientGuid(
cast_target_guid (RcastTargetGuid
spell_id (RspellId
ready (Rready!
can_approach (RcanApproach
range_yards (R
rangeYards"Ø
InterruptOption
target_guid (R
targetGuid
spell_id (RspellId$
enemy_spell_id (RenemySpellId#
cast_revision (RcastRevision!
remaining_ms (RremainingMs
healing (Rhealing
ready (Rready!
can_approach (RcanApproach
range_yards	 (R
rangeYards"≥
InterruptCastRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId#
cast_revision (RcastRevision"â
CastBuffRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId"Ú
CastCleanseRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId
	aura_slot (RauraSlot#
aura_revision (RauraRevision"
aura_spell_id (RauraSpellId"d
EncounterControlCapability
guid (Rguid
	technique (	R	technique
ready (Rready"Q
ActionBarButton
slot (Rslot
action (Raction
type (Rtype"Ç
ActionBarWrite
slot (Rslot
action (Raction
type (Rtype
outcome (	Routcome
detail (	Rdetail"N
ActionBarRequest

session_id (	R	sessionId
	self_guid (RselfGuid"ö
SetActionButtonsRequest

session_id (	R	sessionId
	self_guid (RselfGuidC
buttons (2).warcraftbuddy.actions.v1.ActionBarButtonRbuttons"Ô
ActionBarState

session_id (	R	sessionId
	self_guid (RselfGuid
observed (RobservedC
buttons (2).warcraftbuddy.actions.v1.ActionBarButtonRbuttons@
writes (2(.warcraftbuddy.actions.v1.ActionBarWriteRwrites"∏
ResurrectOnceRequest

session_id (	R	sessionId
	self_guid (RselfGuid
target_guid (R
targetGuid
spell_id (RspellId(
cast_target_guid (RcastTargetGuid"—
AcceptResurrectionRequest

session_id (	R	sessionId
	self_guid (RselfGuid
caster_guid (R
casterGuid
death_epoch (R
deathEpoch6
expected_offer_revision (RexpectedOfferRevision"Q
PickLockRequest

session_id (	R	sessionId
target_guid (R
targetGuid"Ä
PolicyDecisionFailure
mode (	Rmode
stage (	Rstage'
source_revision (	RsourceRevision
error (	Rerror"Õ
FlightpathQueryRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
token (	Rtoken
npc_guid (RnpcGuid
mode (	Rmode+
expected_revision (RexpectedRevision/
activation_revision (RactivationRevision/
completion_revision	 (RcompletionRevisionN
opportunity
 (2,.warcraftbuddy.actions.v1.FlightmasterTargetRopportunity8
natural_landing_revision (RnaturalLandingRevision"Ï
FlightpathOperation
revision (Rrevision

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
npc_guid (RnpcGuid
mode (	Rmode
pending (Rpending+
transport_written (RtransportWritten+
transport_unknown	 (RtransportUnknown!
status_known
 (RstatusKnown

node_known (R	nodeKnown8
learning_notice_observed (RlearningNoticeObserved
learned (Rlearned

menu_known (R	menuKnown
source_node (R
sourceNode
known_nodes (R
knownNodes
phase (	Rphase
error (	Rerror/
activation_revision (RactivationRevision/
completion_revision (RcompletionRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope8
natural_landing_revision (RnaturalLandingRevision3
correlation_ambiguous (RcorrelationAmbiguous"ê
FlightpathObservationResponse

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
revision (Rrevision
visit_bound (R
visitBoundK
	operation (2-.warcraftbuddy.actions.v1.FlightpathOperationR	operation/
activation_revision (RactivationRevisionW

activation (27.warcraftbuddy.actions.v1.FlightpathActivationOperationR
activationV
activation_menu	 (2-.warcraftbuddy.actions.v1.FlightpathOperationRactivationMenu^
transfer_attempt
 (23.warcraftbuddy.actions.v1.FlightpathTransferAttemptRtransferAttempt\
superseded_queries (2-.warcraftbuddy.actions.v1.FlightpathOperationRsupersededQueriesn
superseded_activations (27.warcraftbuddy.actions.v1.FlightpathActivationOperationRsupersededActivations"÷
FlightpathActivationRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
token (	Rtoken
npc_guid (RnpcGuid
source_node (R
sourceNode)
destination_node (RdestinationNode#
menu_revision (RmenuRevision+
expected_revision	 (RexpectedRevision8
expected_copper_revision
 (RexpectedCopperRevision'
expected_copper (RexpectedCopper.
accept_unknown_fare (RacceptUnknownFare"ˆ
FlightpathActivationOperation
revision (Rrevision

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
npc_guid (RnpcGuid#
menu_revision (RmenuRevision
source_node (R
sourceNode)
destination_node (RdestinationNode
pending	 (Rpending+
transport_written
 (RtransportWritten+
transport_unknown (RtransportUnknown
phase (	Rphase
error (	Rerror
reply_known (R
replyKnown

reply_code (R	replyCode/
activation_accepted (RactivationAccepted,
money_before_known (RmoneyBeforeKnown.
money_before_copper (RmoneyBeforeCopper2
money_before_revision (RmoneyBeforeRevision&
live_fare_known (RliveFareKnown(
live_route_known (RliveRouteKnown0
flight_started_known (RflightStartedKnown#
arrival_known (RarrivalKnownM
acceptance_scope (2".agentwow.module.v1.TransportScopeRacceptanceScope[
current_segment (22.warcraftbuddy.actions.v1.FlightpathCurrentSegmentRcurrentSegment)
arrival_evidence (	RarrivalEvidence3
correlation_ambiguous (RcorrelationAmbiguous"÷
FlightpathCurrentSegment
visit_id (RvisitIdE
source_scope (2".agentwow.module.v1.TransportScopeRsourceScope6
world_adoption_revision (RworldAdoptionRevision2
parent_lease_required (RparentLeaseRequired6
world_transfer_revision (RworldTransferRevision4
core_transfer_revision (RcoreTransferRevision"⁄
AdoptFlightpathTransferRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId/
activation_revision (RactivationRevision6
world_transfer_revision (RworldTransferRevision@
expected_completion_revision (RexpectedCompletionRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision'
spline_revision	 (RsplineRevision.
unit_flags_revision
 (RunitFlagsRevisionK
transport_scope (2".agentwow.module.v1.TransportScopeRtransportScope4
core_transfer_revision (RcoreTransferRevision"¿
FlightpathTransferAttemptR
request (28.warcraftbuddy.actions.v1.AdoptFlightpathTransferRequestRrequest
phase (	Rphase#
world_invoked (RworldInvoked
error (	Rerror"ä
SettleFlightpathRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId/
activation_revision (RactivationRevision#
menu_revision (RmenuRevision/
completion_revision (RcompletionRevision-
authority_revision (RauthorityRevision+
movement_revision (RmovementRevision.
unit_flags_revision	 (RunitFlagsRevisionK
transport_scope
 (2".agentwow.module.v1.TransportScopeRtransportScope8
natural_landing_revision (RnaturalLandingRevision"5
FlightpathReferenceRequest
node_id (RnodeId"∑
FlightpathReferenceNode
node_id (RnodeId
map_id (RmapId
x (Rx
y (Ry
z (Rz
name (	Rname.
map_reference_known (RmapReferenceKnown"è
FlightpathReferencePath
path_id (RpathId
source_node (R
sourceNode)
destination_node (RdestinationNode2
reference_base_copper (RreferenceBaseCopper2
reference_price_known (RreferencePriceKnown'
endpoints_known (RendpointsKnown"û
FlightpathReferenceInfo
format (Rformat#
claimed_build (RclaimedBuild
name_locale (	R
nameLocale

repository (	R
repository'
upstream_commit (	RupstreamCommit!
nodes_sha256 (	RnodesSha256!
paths_sha256 (	RpathsSha256

map_sha256 (	R	mapSha256
node_url	 (	RnodeUrl
path_url
 (	RpathUrl

map_source (	R	mapSource

node_count (R	nodeCount

path_count (R	pathCount#
unnamed_nodes (RunnamedNodes%
unmapped_nodes (RunmappedNodes4
invalid_endpoint_paths (RinvalidEndpointPaths8
duplicate_endpoint_pairs (RduplicateEndpointPairs(
zero_price_paths (RzeroPricePaths"ù
FlightpathReferenceResponse%
reference_only (RreferenceOnly

node_found (R	nodeFoundE
node (21.warcraftbuddy.actions.v1.FlightpathReferenceNodeRnodeX
outgoing_paths (21.warcraftbuddy.actions.v1.FlightpathReferencePathRoutgoingPathsE
info (21.warcraftbuddy.actions.v1.FlightpathReferenceInfoRinfo&
live_fare_known (RliveFareKnown(
live_route_known (RliveRouteKnown"¢
AreaTriggerReferenceRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId,
destination_map_id (RdestinationMapId"’
AreaTriggerVolume

trigger_id (R	triggerId"
source_map_id (RsourceMapId,
destination_map_id (RdestinationMapId
x (Rx
y (Ry
z (Rz
radius (Rradius
length (Rlength
width	 (Rwidth
height
 (Rheight 
orientation (Rorientation%
reference_only (RreferenceOnly"⁄
AreaTriggerReferences

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitIdE
volumes (2+.warcraftbuddy.actions.v1.AreaTriggerVolumeRvolumes#
source_commit (	RsourceCommit"Ω
NotifyAreaTriggerRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
token (	Rtoken

trigger_id (R	triggerId<
expected_position_revision (RexpectedPositionRevision+
expected_revision (RexpectedRevision*
client_request_id (	RclientRequestId"≠
AreaTriggerOperation
revision (Rrevision*
client_request_id (	RclientRequestId

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId

trigger_id (R	triggerId<
expected_position_revision (RexpectedPositionRevision
phase (	Rphase
pending	 (Rpending+
transport_written
 (RtransportWritten+
transport_unknown (RtransportUnknown%
not_dispatched (RnotDispatched,
destination_map_id (RdestinationMapId*
observed_visit_id (RobservedVisitId1
destination_observed (RdestinationObserved
error (	RerrorE
source_scope (2".agentwow.module.v1.TransportScopeRsourceScope"í
UseGameObjectRequest

session_id (	R	sessionId
	self_guid (RselfGuid
object_guid (R
objectGuid

request_id (	R	requestId"∂
UseGameObjectResponse

request_id (	R	requestId
object_guid (R
objectGuid
	transport (	R	transport
error (	Rerror)
transport_writes (RtransportWrites"ì
PressAreaTriggerRequest

session_id (	R	sessionId
	self_guid (RselfGuid

trigger_id (R	triggerId

request_id (	R	requestId"∑
PressAreaTriggerResponse

request_id (	R	requestId

trigger_id (R	triggerId
	transport (	R	transport
error (	Rerror)
transport_writes (RtransportWrites"∑
MovementPoint
x (Rx
y (Ry
z (Rz!
radius_yards (RradiusYards+
expires_at_unix_ms (RexpiresAtUnixMs,
ground_effect_guid (RgroundEffectGuid"á
MovementPointsRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitId?
points (2'.warcraftbuddy.actions.v1.MovementPointRpointsx
creature_clearances (2G.warcraftbuddy.actions.v1.MovementPointsRequest.CreatureClearancesEntryRcreatureClearancesE
CreatureClearancesEntry
key (Rkey
value (Rvalue:8"©
MovementPointsState
revision (Rrevision
point_count (R
pointCount
active (Ractive
reason (	Rreason%
creature_count (RcreatureCount"ÿ
MovementPointsStepRequest

session_id (	R	sessionId
	self_guid (RselfGuid
map_id (RmapId
visit_id (RvisitId
sequence_id (R
sequenceId%
movement_owner (	RmovementOwner%
movement_token (	RmovementToken^
target_constraints (2/.warcraftbuddy.actions.v1.ApproachTargetRequestRtargetConstraints"û
UseSummoningObjectRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId2
expected_use_revision (RexpectedUseRevision
object_guid (R
objectGuid2
expected_creator_guid (RexpectedCreatorGuid.
expected_group_guid (RexpectedGroupGuid0
selected_member_guid (RselectedMemberGuid?
expected_creator_target_guid	 (RexpectedCreatorTargetGuid"Ω
SummoningObjectUseM
request (23.warcraftbuddy.actions.v1.UseSummoningObjectRequestRrequest+
transport_written (RtransportWritten+
transport_unknown (RtransportUnknown"⁄
SummonOffer
sequence (Rsequence
visit_id (RvisitId#
summoner_guid (RsummonerGuid
zone_id (RzoneId

timeout_ms (R	timeoutMs
pending (Rpending.
requested_accept (H RrequestedAcceptà+
transport_written (RtransportWritten+
transport_unknown	 (RtransportUnknownB
_requested_accept"ñ
SummoningObservation

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId!
use_revision (RuseRevisionG
last_use (2,.warcraftbuddy.actions.v1.SummoningObjectUseRlastUse;
offer (2%.warcraftbuddy.actions.v1.SummonOfferRoffer"ì
RespondToSummonRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId%
offer_sequence (RofferSequence#
summoner_guid (RsummonerGuid
accept (H Racceptà.
expected_group_guid (RexpectedGroupGuidB	
_accept"å
FollowMountGuard

owner_guid (R	ownerGuid'
follow_revision (RfollowRevision0
owner_mount_revision (RownerMountRevision"ÿ
DismountGroundRequest

session_id (	R	sessionId
	self_guid (RselfGuid
visit_id (RvisitId
spell_id (RspellIdM
follow_mount (2*.warcraftbuddy.actions.v1.FollowMountGuardRfollowMount"Æ
FollowMountObservation&
self_mounted (H RselfMountedà(
owner_mounted (HRownerMountedà*
self_ground_spell (RselfGroundSpell,
owner_ground_spell (RownerGroundSpell0
owner_mount_revision (RownerMountRevision)
owner_dismounted (RownerDismounted)
self_run_speed (HRselfRunSpeedà+
owner_run_speed (HRownerRunSpeedà
ready	 (Rready#
follow_moving
 (RfollowMoving

last_phase (	R	lastPhase9
attempted_for_owner_state (RattemptedForOwnerState+
transport_written (RtransportWritten'
effect_observed (ReffectObservedB
_self_mountedB
_owner_mountedB
_self_run_speedB
_owner_run_speed"Ú
MeleeWithdrawal>
start (2(.warcraftbuddy.actions.v1.MeleeOperationRstart!
stop_written (RstopWritten4
stop_transport_unknown (RstopTransportUnknown0
server_stop_observed (RserverStopObserved
phase (	Rphase"9
RouteLegPoint
x (Rx
y (Ry
z (Rz2ëA
BuddyActionsy
PressAreaTrigger1.warcraftbuddy.actions.v1.PressAreaTriggerRequest2.warcraftbuddy.actions.v1.PressAreaTriggerResponsep
UseGameObject..warcraftbuddy.actions.v1.UseGameObjectRequest/.warcraftbuddy.actions.v1.UseGameObjectResponse~
AreaTriggerReference5.warcraftbuddy.actions.v1.AreaTriggerReferenceRequest/.warcraftbuddy.actions.v1.AreaTriggerReferencesw
NotifyAreaTrigger2.warcraftbuddy.actions.v1.NotifyAreaTriggerRequest..warcraftbuddy.actions.v1.AreaTriggerOperation`
AreaTriggerObservation.google.protobuf.Empty..warcraftbuddy.actions.v1.AreaTriggerOperationj
TalentState,.warcraftbuddy.actions.v1.TalentStateRequest-.warcraftbuddy.actions.v1.TalentStateResponsej
LearnTalent,.warcraftbuddy.actions.v1.LearnTalentRequest-.warcraftbuddy.actions.v1.TalentStateResponseX
	CastSpell*.warcraftbuddy.actions.v1.CastSpellRequest.warcraftbuddy.actions.v1.Stateb
DismountGround/.warcraftbuddy.actions.v1.DismountGroundRequest.warcraftbuddy.actions.v1.State\
CancelSpell,.warcraftbuddy.actions.v1.CancelSpellRequest.warcraftbuddy.actions.v1.StateÇ
FlightpathReference4.warcraftbuddy.actions.v1.FlightpathReferenceRequest5.warcraftbuddy.actions.v1.FlightpathReferenceResponseh
FlightpathObservation.google.protobuf.Empty7.warcraftbuddy.actions.v1.FlightpathObservationResponse|
QueryFlightpath0.warcraftbuddy.actions.v1.FlightpathQueryRequest7.warcraftbuddy.actions.v1.FlightpathObservationResponseÑ
ActivateFlightpath5.warcraftbuddy.actions.v1.FlightpathActivationRequest7.warcraftbuddy.actions.v1.FlightpathObservationResponse~
SettleFlightpath1.warcraftbuddy.actions.v1.SettleFlightpathRequest7.warcraftbuddy.actions.v1.FlightpathObservationResponseå
AdoptFlightpathTransfer8.warcraftbuddy.actions.v1.AdoptFlightpathTransferRequest7.warcraftbuddy.actions.v1.FlightpathObservationResponsem
SelectTarget-.warcraftbuddy.actions.v1.SelectTargetRequest..warcraftbuddy.actions.v1.SelectTargetResponsej
SetRaidMark,.warcraftbuddy.actions.v1.SetRaidMarkRequest-.warcraftbuddy.actions.v1.PartySignalResponset
SendPartyMessage1.warcraftbuddy.actions.v1.SendPartyMessageRequest-.warcraftbuddy.actions.v1.PartySignalResponsed
	PetAction*.warcraftbuddy.actions.v1.PetActionRequest+.warcraftbuddy.actions.v1.PetActionResponseb
ApproachTarget/.warcraftbuddy.actions.v1.ApproachTargetRequest.warcraftbuddy.actions.v1.StateZ
MoveBody-.warcraftbuddy.actions.v1.BodyMovementRequest.warcraftbuddy.actions.v1.State`
InterruptCast..warcraftbuddy.actions.v1.InterruptCastRequest.warcraftbuddy.actions.v1.State^
BreakControl-.warcraftbuddy.actions.v1.BreakControlRequest.warcraftbuddy.actions.v1.Statej
StepMovementPoints3.warcraftbuddy.actions.v1.MovementPointsStepRequest.warcraftbuddy.actions.v1.Statee
SetMovementPoints/.warcraftbuddy.actions.v1.MovementPointsRequest.warcraftbuddy.actions.v1.State^
SetFollowFormation0.warcraftbuddy.actions.v1.FollowFormationRequest.google.protobuf.EmptyZ
SetPortalCatchup..warcraftbuddy.actions.v1.PortalCatchupRequest.google.protobuf.EmptyR
Follow'.warcraftbuddy.actions.v1.ToggleRequest.warcraftbuddy.actions.v1.StateR
Assist'.warcraftbuddy.actions.v1.ToggleRequest.warcraftbuddy.actions.v1.StateX
	EngageNPC*.warcraftbuddy.actions.v1.EngageNPCRequest.warcraftbuddy.actions.v1.StateC
HealOnce.google.protobuf.Empty.warcraftbuddy.actions.v1.StateA
Status.google.protobuf.Empty.warcraftbuddy.actions.v1.StateQ
Buffs'.warcraftbuddy.actions.v1.ToggleRequest.warcraftbuddy.actions.v1.StateS
SpellToolkit.google.protobuf.Empty+.warcraftbuddy.actions.v1.SpellToolkitStatek
ReloadBehavior/.warcraftbuddy.actions.v1.BehaviorReloadRequest(.warcraftbuddy.actions.v1.BehaviorStatusL
Behavior.google.protobuf.Empty(.warcraftbuddy.actions.v1.BehaviorStatuso
AcquireMovement..warcraftbuddy.actions.v1.MovementOwnerRequest,.warcraftbuddy.actions.v1.MovementOwnerLeaseb
ReleaseMovement..warcraftbuddy.actions.v1.MovementOwnerRelease.warcraftbuddy.actions.v1.Staten
AcquireInteraction,.warcraftbuddy.actions.v1.InteractionRequest*.warcraftbuddy.actions.v1.InteractionLeasev
AcquireIdleInteraction0.warcraftbuddy.actions.v1.IdleInteractionRequest*.warcraftbuddy.actions.v1.InteractionLeasec
ReleaseInteraction,.warcraftbuddy.actions.v1.InteractionRelease.warcraftbuddy.actions.v1.State^
ApproachLoot-.warcraftbuddy.actions.v1.ApproachLootRequest.warcraftbuddy.actions.v1.State`
ApproachQuest..warcraftbuddy.actions.v1.ApproachQuestRequest.warcraftbuddy.actions.v1.State^
TravelQuest..warcraftbuddy.actions.v1.ApproachQuestRequest.warcraftbuddy.actions.v1.State`
TravelTrainer..warcraftbuddy.actions.v1.ApproachQuestRequest.warcraftbuddy.actions.v1.State_
TravelVendor..warcraftbuddy.actions.v1.ApproachQuestRequest.warcraftbuddy.actions.v1.StateV
TravelTo).warcraftbuddy.actions.v1.TravelToRequest.warcraftbuddy.actions.v1.Statea
PlanRouteLeg-.warcraftbuddy.actions.v1.PlanRouteLegRequest".warcraftbuddy.actions.v1.RouteLegm
GroundLayers-.warcraftbuddy.actions.v1.GroundLayersRequest..warcraftbuddy.actions.v1.GroundLayersResponses
WalkablePoints/.warcraftbuddy.actions.v1.WalkablePointsRequest0.warcraftbuddy.actions.v1.WalkablePointsResponsev
NearestWalkable0.warcraftbuddy.actions.v1.NearestWalkableRequest1.warcraftbuddy.actions.v1.NearestWalkableResponsej
LineOfSight,.warcraftbuddy.actions.v1.LineOfSightRequest-.warcraftbuddy.actions.v1.LineOfSightResponseX
	ExitCrypt*.warcraftbuddy.actions.v1.ExitCryptRequest.warcraftbuddy.actions.v1.StateT
Practice'.warcraftbuddy.actions.v1.ToggleRequest.warcraftbuddy.actions.v1.Statej
FargodeepEncounter3.warcraftbuddy.actions.v1.FargodeepEncounterRequest.warcraftbuddy.actions.v1.StateT
Recovery'.warcraftbuddy.actions.v1.ToggleRequest.warcraftbuddy.actions.v1.State^
ReleaseSpirit,.warcraftbuddy.actions.v1.DeathActionRequest.warcraftbuddy.actions.v1.State\
QueryCorpse,.warcraftbuddy.actions.v1.DeathActionRequest.warcraftbuddy.actions.v1.Stateb
ApproachCorpse/.warcraftbuddy.actions.v1.CorpseApproachRequest.warcraftbuddy.actions.v1.State`
ReclaimCorpse..warcraftbuddy.actions.v1.ReclaimCorpseRequest.warcraftbuddy.actions.v1.StateC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Empty>
BeforeLogout.google.protobuf.Empty.google.protobuf.Empty`
ResurrectOnce..warcraftbuddy.actions.v1.ResurrectOnceRequest.warcraftbuddy.actions.v1.Statea
	ActionBar*.warcraftbuddy.actions.v1.ActionBarRequest(.warcraftbuddy.actions.v1.ActionBarStateo
SetActionButtons1.warcraftbuddy.actions.v1.SetActionButtonsRequest(.warcraftbuddy.actions.v1.ActionBarStatej
AcceptResurrection3.warcraftbuddy.actions.v1.AcceptResurrectionRequest.warcraftbuddy.actions.v1.StateV
PickLock).warcraftbuddy.actions.v1.PickLockRequest.warcraftbuddy.actions.v1.StateZ

CreateItem+.warcraftbuddy.actions.v1.CreateItemRequest.warcraftbuddy.actions.v1.StateX
	Polymorph*.warcraftbuddy.actions.v1.PolymorphRequest.warcraftbuddy.actions.v1.StateL
Sap$.warcraftbuddy.actions.v1.SapRequest.warcraftbuddy.actions.v1.StateV
CastSelf).warcraftbuddy.actions.v1.CastSelfRequest.warcraftbuddy.actions.v1.StateZ
HealingOptions.google.protobuf.Empty0.warcraftbuddy.actions.v1.HealingOptionsResponsef
EncounterObservation.google.protobuf.Empty6.warcraftbuddy.actions.v1.EncounterObservationResponseV
CastHeal).warcraftbuddy.actions.v1.CastHealRequest.warcraftbuddy.actions.v1.State\
CastOffense,.warcraftbuddy.actions.v1.CastOffenseRequest.warcraftbuddy.actions.v1.State\
CastCleanse,.warcraftbuddy.actions.v1.CastCleanseRequest.warcraftbuddy.actions.v1.StateV
CastBuff).warcraftbuddy.actions.v1.CastBuffRequest.warcraftbuddy.actions.v1.StateP
Melee&.warcraftbuddy.actions.v1.MeleeRequest.warcraftbuddy.actions.v1.Stated
SelfManaObservation.google.protobuf.Empty5.warcraftbuddy.actions.v1.SelfManaObservationResponseZ
ObserveSummoning.google.protobuf.Empty..warcraftbuddy.actions.v1.SummoningObservationy
UseSummoningObject3.warcraftbuddy.actions.v1.UseSummoningObjectRequest..warcraftbuddy.actions.v1.SummoningObservations
RespondToSummon0.warcraftbuddy.actions.v1.RespondToSummonRequest..warcraftbuddy.actions.v1.SummoningObservationBDZBgithub.com/agent-wow/agent-wow/modules/buddy-actions/api;actionsv1bproto3
•G
modules/buddy-loot/loot.protowarcraftbuddy.loot.v1api/module/v1/session.protogoogle/protobuf/empty.protomodules/buddy-world/world.proto#modules/buddy-actions/actions.proto")
EnableRequest
enabled (Renabled"Y
ItemReceipt
item_id (RitemId
count (Rcount
	loot_slot (RlootSlot"©
GatherReceipt
id (Rid
object_guid (R
objectGuid!
object_entry (RobjectEntry
quest_id (RquestId
item_id (RitemId
count (Rcount;
status (2#.warcraftbuddy.loot.v1.GatherStatusRstatus:
opening_transport_written (RopeningTransportWritten0
loot_window_observed	 (RlootWindowObserved,
item_push_observed
 (RitemPushObserved!
slot_removed (RslotRemoved)
release_observed (RreleaseObserved=
baseline_quest_log_revision (RbaselineQuestLogRevision=
observed_quest_log_revision (RobservedQuestLogRevision=
own_quest_complete_observed (RownQuestCompleteObserved
reason (	Rreason"ò
State
enabled (Renabled
phase (	Rphase
reason (	Rreason.
pending_corpse_guid (RpendingCorpseGuid(
last_corpse_guid (RlastCorpseGuid)
transport_writes (RtransportWrites2
loot_windows_observed (RlootWindowsObserved4
items_stored_confirmed (RitemsStoredConfirmed,
loot_slots_removed	 (RlootSlotsRemoved4
money_awarded_notified
 (RmoneyAwardedNotified+
releases_observed (RreleasesObserved&
last_loot_error (RlastLootError0
last_inventory_error (RlastInventoryError+
malformed_packets (RmalformedPacketsE
recent_items (2".warcraftbuddy.loot.v1.ItemReceiptRrecentItems0
enabled_remaining_ms (RenabledRemainingMs7
pending_game_object_guid (RpendingGameObjectGuidE
last_gather (2$.warcraftbuddy.loot.v1.GatherReceiptR
lastGather

session_id (	R	sessionId)
inventory_paused (RinventoryPausedK
capacity_pause (2$.warcraftbuddy.loot.v1.CapacityPauseRcapacityPause0
new_releases_pressed (RnewReleasesPressed"ù
CapacityPause
source_guid (R
sourceGuid
	gather_id (RgatherId-
inventory_revision (RinventoryRevision
pause_token (	R
pauseToken"
ResumeSourceRequest

session_id (	R	sessionId
	self_guid (RselfGuid
source_guid (R
sourceGuid
	gather_id (RgatherId>
expected_inventory_revision (RexpectedInventoryRevision
pause_token (	R
pauseToken"˘
ResumeSourceReceipt

session_id (	R	sessionId
	self_guid (RselfGuid
source_guid (R
sourceGuid
	gather_id (RgatherId-
inventory_revision (RinventoryRevision
cleared (Rcleared
pause_token (	R
pauseToken"«
OpenCorpseRequest

session_id (	R	sessionId
	self_guid (RselfGuid
corpse_guid (R
corpseGuid

request_id (	R	requestId<
expected_position_revision (RexpectedPositionRevision8
expected_corpse_revision (RexpectedCorpseRevision>
expected_inventory_revision (RexpectedInventoryRevision"ê
OpenGatherRequest

session_id (	R	sessionId
	self_guid (RselfGuid
source_guid (R
sourceGuid
quest_id (RquestId
item_id (RitemId

open_spell (R	openSpell

request_id (	R	requestId
visit_id (RvisitId<
expected_position_revision	 (RexpectedPositionRevision8
expected_object_revision
 (RexpectedObjectRevision>
expected_inventory_revision (RexpectedInventoryRevision=
expected_quest_log_revision (RexpectedQuestLogRevision
approach (Rapproach"Ì
CloseCorpseRequest

session_id (	R	sessionId
	self_guid (RselfGuid
corpse_guid (R
corpseGuid-
retire_unconfirmed (RretireUnconfirmed
source_guid (R
sourceGuid*
press_new_release (RpressNewRelease"»
CorpseOperation

session_id (	R	sessionId
	self_guid (RselfGuid
corpse_guid (R
corpseGuid

request_id (	R	requestId
phase (	Rphase
reason (	Rreason>
opening_transport_attempted (RopeningTransportAttempted:
opening_transport_written (RopeningTransportWritten'
window_observed	 (RwindowObserved)
release_observed
 (RreleaseObserved
terminal (Rterminal
source_guid (R
sourceGuid"™
CorpseObservation

session_id (	R	sessionId
	self_guid (RselfGuid7
self (2#.warcraftbuddy.world.v1.PlayerStateRself9
actions (2.warcraftbuddy.actions.v1.StateRactions?
corpses (2%.warcraftbuddy.world.v1.CreatureStateRcorpsesP
nearby_creatures (2%.warcraftbuddy.world.v1.CreatureStateRnearbyCreatures'
inventory_known (RinventoryKnown-
inventory_revision (RinventoryRevision,
general_free_slots	 (RgeneralFreeSlots2
state
 (2.warcraftbuddy.loot.v1.StateRstateD
	operation (2&.warcraftbuddy.loot.v1.CorpseOperationR	operation'
retired_sources (RretiredSources9
owner (2#.warcraftbuddy.world.v1.PlayerStateRownerT
source_observation (2%.warcraftbuddy.world.v1.CreatureStateRsourceObservation9
window (2!.warcraftbuddy.loot.v1.LootWindowRwindow&
quest_log_known (RquestLogKnownB
	quest_log (2%.warcraftbuddy.world.v1.QuestLogEntryRquestLogZ
quest_requirements (2+.warcraftbuddy.loot.v1.QuestItemRequirementRquestRequirements*
item_counts_known (RitemCountsKnownF
item_counts (2%.warcraftbuddy.loot.v1.OwnedItemCountR
itemCountsL
source_object (2'.warcraftbuddy.world.v1.GameObjectStateRsourceObjectL
quest_objects (2'.warcraftbuddy.world.v1.GameObjectStateRquestObjectsJ
gather_recipes (2#.warcraftbuddy.loot.v1.GatherRecipeRgatherRecipes,
quest_log_revision (RquestLogRevision
visit_id (RvisitId8
gather_attempted_sources (RgatherAttemptedSources6
gather_candidates_known (RgatherCandidatesKnown"ö
GatherRecipe!
object_entry (RobjectEntry
quest_id (RquestId
item_id (RitemId
count (Rcount

open_spell (R	openSpell"`
QuestItemRequirement
quest_id (RquestId
item_id (RitemId
count (Rcount"?
OwnedItemCount
item_id (RitemId
count (Rcount"Ñ
LootSlot
slot (Rslot
item_id (RitemId
count (Rcount
	slot_type (RslotType
removed (Rremoved"ı

LootWindow
corpse_guid (R
corpseGuid&
open_request_id (	RopenRequestId
revision (Rrevision
observed (Robserved
money (Rmoney'
money_requested (RmoneyRequested#
money_cleared (RmoneyCleared5
slots (2.warcraftbuddy.loot.v1.LootSlotRslots?
mutation	 (2#.warcraftbuddy.loot.v1.LootMutationRmutation
source_guid
 (R
sourceGuid
source_kind (	R
sourceKind$
bound_quest_id (RboundQuestId"
bound_item_id (RboundItemId"§
TakeLootRequest

session_id (	R	sessionId
	self_guid (RselfGuid
corpse_guid (R
corpseGuid&
open_request_id (	RopenRequestId'
window_revision (RwindowRevision

request_id (	R	requestId
slot (Rslot(
expected_item_id (RexpectedItemId%
expected_count	 (RexpectedCount>
expected_inventory_revision
 (RexpectedInventoryRevision
source_guid (R
sourceGuid"œ
LootMutation

session_id (	R	sessionId
	self_guid (RselfGuid
corpse_guid (R
corpseGuid&
open_request_id (	RopenRequestId'
window_revision (RwindowRevision

request_id (	R	requestId
kind (	Rkind
slot (Rslot
item_id	 (RitemId
count
 (Rcount/
transport_attempted (RtransportAttempted+
transport_written (RtransportWritten!
slot_removed (RslotRemoved,
item_push_observed (RitemPushObserved#
money_cleared (RmoneyCleared'
server_rejected (RserverRejected'
inventory_error (RinventoryError
terminal (Rterminal8
inventory_delta_observed (RinventoryDeltaObserved
source_guid (R
sourceGuid*ó
GatherStatus
GATHER_NONE 
GATHER_REQUESTED
GATHER_ITEM_STORED
GATHER_CONFIRMED
GATHER_SERVER_REJECTED
GATHER_UNCONFIRMED2±
	BuddyLootL
Enable$.warcraftbuddy.loot.v1.EnableRequest.warcraftbuddy.loot.v1.State@
GetState.google.protobuf.Empty.warcraftbuddy.loot.v1.StateR
ObserveCorpses.google.protobuf.Empty(.warcraftbuddy.loot.v1.CorpseObservation^

OpenCorpse(.warcraftbuddy.loot.v1.OpenCorpseRequest&.warcraftbuddy.loot.v1.CorpseOperation^

OpenGather(.warcraftbuddy.loot.v1.OpenGatherRequest&.warcraftbuddy.loot.v1.CorpseOperation`
CloseCorpse).warcraftbuddy.loot.v1.CloseCorpseRequest&.warcraftbuddy.loot.v1.CorpseOperationX
	TakeMoney&.warcraftbuddy.loot.v1.TakeLootRequest#.warcraftbuddy.loot.v1.LootMutationW
TakeSlot&.warcraftbuddy.loot.v1.TakeLootRequest#.warcraftbuddy.loot.v1.LootMutationf
ResumeSource*.warcraftbuddy.loot.v1.ResumeSourceRequest*.warcraftbuddy.loot.v1.ResumeSourceReceiptC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Empty>
BeforeLogout.google.protobuf.Empty.google.protobuf.EmptyB>Z<github.com/agent-wow/agent-wow/modules/buddy-loot/api;lootv1bproto3