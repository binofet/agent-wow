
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
û4
+modules/buddy-quest-items/quest_items.protowarcraftbuddy.questitems.v1api/module/v1/session.protogoogle/protobuf/empty.protomodules/buddy-world/world.proto"|
ItemBinding
bag (Rbag
slot (Rslot
	item_guid (RitemGuid
entry (Rentry
count (Rcount"‘
	Operation!
operation_id (	RoperationId

request_id (	R	requestId;
action (2#.warcraftbuddy.questitems.v1.ActionRaction;
status (2#.warcraftbuddy.questitems.v1.StatusRstatus
reason (	Rreason
quest_id (RquestId,
source_object_guid (RsourceObjectGuid0
target_creature_guid (RtargetCreatureGuid<
item	 (2(.warcraftbuddy.questitems.v1.ItemBindingRitem
spell_id
 (RspellId

cast_count (R	castCount+
transport_written (RtransportWritten+
write_unconfirmed (RwriteUnconfirmed5
own_cast_start_observed (RownCastStartObserved/
own_cast_go_observed (RownCastGoObserved3
own_item_push_observed (RownItemPushObserved8
inventory_added_observed (RinventoryAddedObserved>
inventory_consumed_observed (RinventoryConsumedObserved2
quest_credit_observed (RquestCreditObserved6
quest_complete_observed (RquestCompleteObserved4
before_objective_count (RbeforeObjectiveCount2
after_objective_count (RafterObjectiveCount>
baseline_inventory_revision (RbaselineInventoryRevision>
observed_inventory_revision (RobservedInventoryRevision=
baseline_quest_log_revision (RbaselineQuestLogRevision=
observed_quest_log_revision (RobservedQuestLogRevision!
failure_code (RfailureCode)
cancel_requested (RcancelRequested%
lease_released (RleaseReleased/
cleanup_unconfirmed (RcleanupUnconfirmed
age_ms (RageMs"ä
State

session_id (	R	sessionId
revision (Rrevision
	self_guid (RselfGuid
active (Ractive&
quest_log_known (RquestLogKnown,
quest_log_revision (RquestLogRevision'
inventory_known (RinventoryKnown-
inventory_revision (RinventoryRevision
quest_id	 (RquestId!
quest_active
 (RquestActive'
objective_count (RobjectiveCount%
required_count (RrequiredCount%
quest_complete (RquestCompleteA
barrels (2'.warcraftbuddy.world.v1.GameObjectStateRbarrels;
fires (2%.warcraftbuddy.world.v1.CreatureStateRfires@
bucket (2(.warcraftbuddy.questitems.v1.ItemBindingRbucket2
barrel_template_known (RbarrelTemplateKnown2
bucket_template_known (RbucketTemplateKnown
ready (Rready
reason (	RreasonD
	operation (2&.warcraftbuddy.questitems.v1.OperationR	operation)
transport_writes (RtransportWrites+
malformed_packets (RmalformedPackets
closing (Rclosing

limitation (	R
limitation"≥
AttemptRequest

session_id (	R	sessionId

request_id (	R	requestId
quest_id (RquestId;
action (2#.warcraftbuddy.questitems.v1.ActionRaction,
source_object_guid (RsourceObjectGuid0
target_creature_guid (RtargetCreatureGuid=
expected_quest_log_revision (RexpectedQuestLogRevision>
expected_inventory_revision (RexpectedInventoryRevision,
expected_item_guid	 (RexpectedItemGuid"Û
UseItemOnObjectRequest

session_id (	R	sessionId

request_id (	R	requestId
	self_guid (RselfGuid%
visit_revision (RvisitRevision@
source (2(.warcraftbuddy.questitems.v1.ItemBindingRsource>
expected_inventory_revision (RexpectedInventoryRevision
spell_id (RspellId
object_guid (R
objectGuid!
object_entry	 (RobjectEntryI
!expected_object_position_revision
 (RexpectedObjectPositionRevision+
interaction_token (	RinteractionToken"w
ItemOnObjectReceiptRequest

session_id (	R	sessionId
	self_guid (RselfGuid

request_id (	R	requestId"°
GlyphSocket8
expected_talent_revision (	RexpectedTalentRevision"

spec_index (H R	specIndexà"

slot_index (HR	slotIndexà;
expected_previous_glyph (HRexpectedPreviousGlyphà
glyph_id (RglyphIdB
_spec_indexB
_slot_indexB
_expected_previous_glyph"Ù
ApplyGlyphRequest

session_id (	R	sessionId

request_id (	R	requestId
	self_guid (RselfGuid%
visit_revision (RvisitRevision@
source (2(.warcraftbuddy.questitems.v1.ItemBindingRsource>
expected_inventory_revision (RexpectedInventoryRevision
spell_id (RspellId@
socket (2(.warcraftbuddy.questitems.v1.GlyphSocketRsocket"≤
ItemOnObjectReceiptM
request (23.warcraftbuddy.questitems.v1.UseItemOnObjectRequestRrequest
phase (	Rphase

cast_count (R	castCount/
transport_attempted (RtransportAttempted+
transport_written (RtransportWritten+
write_unconfirmed (RwriteUnconfirmed5
own_cast_start_observed (RownCastStartObserved/
own_cast_go_observed (RownCastGoObserved>
inventory_consumed_observed	 (RinventoryConsumedObserved>
observed_inventory_revision
 (RobservedInventoryRevision3
server_failure_code (H RserverFailureCodeà
reason (	RreasonK
glyph_socket (2(.warcraftbuddy.questitems.v1.GlyphSocketRglyphSocket8
requested_glyph_observed (RrequestedGlyphObserved8
observed_talent_revision (	RobservedTalentRevisionB
_server_failure_code"Q
CancelRequest

session_id (	R	sessionId!
operation_id (	RoperationId*C
Action
ACTION_UNSPECIFIED 
FILL_BUCKET
THROW_BUCKET*≥
Status
STATUS_UNSPECIFIED 
RESERVED
WAITING_SERVER
	COMPLETED
SERVER_REJECTED
	CANCELLED
OUTCOME_UNCONFIRMED
BLOCKED
NO_CREDIT_OBSERVED2¸
BuddyQuestItemsF
GetState.google.protobuf.Empty".warcraftbuddy.questitems.v1.Statex
UseItemOnObject3.warcraftbuddy.questitems.v1.UseItemOnObjectRequest0.warcraftbuddy.questitems.v1.ItemOnObjectReceiptÄ
ItemOnObjectReceipt7.warcraftbuddy.questitems.v1.ItemOnObjectReceiptRequest0.warcraftbuddy.questitems.v1.ItemOnObjectReceiptn

ApplyGlyph..warcraftbuddy.questitems.v1.ApplyGlyphRequest0.warcraftbuddy.questitems.v1.ItemOnObjectReceipty
GlyphReceipt7.warcraftbuddy.questitems.v1.ItemOnObjectReceiptRequest0.warcraftbuddy.questitems.v1.ItemOnObjectReceiptZ
Attempt+.warcraftbuddy.questitems.v1.AttemptRequest".warcraftbuddy.questitems.v1.StateX
Cancel*.warcraftbuddy.questitems.v1.CancelRequest".warcraftbuddy.questitems.v1.StateC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Empty>
BeforeLogout.google.protobuf.Empty.google.protobuf.EmptyBKZIgithub.com/agent-wow/agent-wow/modules/buddy-quest-items/api;questitemsv1bproto3