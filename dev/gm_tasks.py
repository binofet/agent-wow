"""Mechanical host for editable, observation-driven GM task policies."""
import argparse
import concurrent.futures
import contextlib
import hashlib
import importlib.machinery
import importlib.util
import json
import math
import os
from pathlib import Path
import re
import shlex
import signal
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
_loader = importlib.machinery.SourceFileLoader('gm_task_runtime', str(ROOT/'dev/task-runtime'))
_spec = importlib.util.spec_from_loader(_loader.name, _loader)
runtime = importlib.util.module_from_spec(_spec)
_loader.exec_module(runtime)

# Rich world frames and four saved encounter sources use explicit host budgets.
# Keep the shared runtime's defaults unchanged for unrelated task clients.
SOURCE_BYTES=8*1024*1024
VALUE_BYTES=8*1024*1024
EXECUTION_MS=1000
STATE_BYTES=64*1024*1024
RPC_BYTES=6*SOURCE_BYTES+64*1024
DEFAULT_GM_GUID='87'


def actor_guid(value):
    text=str(value)
    if isinstance(value,bool) or not re.fullmatch(r'[1-9][0-9]{0,14}',text) or int(text)>=2**48:
        raise ValueError('explicit authenticated GM player GUID required')
    return text


def actor_options(guid):
    return {} if guid==DEFAULT_GM_GUID else dict(gm_guid=guid)


def actor_name(value):
    if not isinstance(value,str) or not re.fullmatch(r'[A-Za-z]{2,12}',value):
        raise ValueError('confirmed native GM character name required')
    return value


def actor_config(config,guid=None):
    out=dict(config)
    configured=actor_guid(out.get('gmGuid',DEFAULT_GM_GUID))
    if guid is not None:
        guid=actor_guid(guid)
        if 'gmGuid' in out and configured!=guid:raise ValueError('configured GM actor binding conflicts')
        out['gmGuid']=guid
    if 'gmName' in out:out['gmName']=actor_name(out['gmName'])
    return out


def actor_folder(root,guid):
    guid=actor_guid(guid)
    return Path(root)/'data/converse'/('lotharen' if guid==DEFAULT_GM_GUID else 'gm-'+guid)


def reflected_actor(rpc,guid,sid):
    catalog=rpc.call('session.describe',{})
    if catalog.get('sessionId')!=sid or str(catalog.get('characterGuid'))!=guid:
        raise ValueError('authenticated GM reflected body changed')
    return catalog


COMMAND_FEEDBACK_SECONDS=.75
COMMAND_FEEDBACK_POLL_SECONDS=.05

def task_rpc(url):
    return runtime.RPC(url,request_bytes=RPC_BYTES,response_bytes=RPC_BYTES)

def task_store(folder):
    return runtime.Store(folder,max_bytes=STATE_BYTES)

def task_bridge(binary,modules):
    return runtime.Bridge(binary,modules,source_bytes=SOURCE_BYTES,value_bytes=VALUE_BYTES,execution_ms=EXECUTION_MS)

INSTRUCTIONS = '''You can directly execute ordered GM tasks with development.gmTasks.
For recovery/regroup requests, preserve the whole requested outcome, including destination,
full health/resources and original roster. Write a goal JSON, inspect/edit the shared Lua
policy, run the same task host available to Lothar, then inspect its observed completion.
For a dead or scattered party, gmTasks.reviveParty is one call: it builds the goal from
the live party roster and member RPCs, regroups on a living member (leader first) or an
explicit --destination MAP,X,Y,Z, creates a private task folder and starts the task.
Use gmTasks.inspect for current GM and per-binding public party/vitals observations.
Use gmTasks.execute for a direct native GM command. It accepts any native command
string; the realm decides permissions. For a command acting on the selected unit,
pass its exact observed GUID with --select-guid. The selection and command share
one writer reservation, so another task cannot change the selection between them.
Use --session-id from the current body to reject stale requests. A player name in
conversation is not an in-game selection. Use gmTasks.select for selection alone.
After execution, inspect the affected health, target, position or inventory before
claiming the requested effect. A command acknowledgement only proves transport.
Use gmTasks.addConsumables to hand a player a varied kit of the best consumables
for its class and level (potions, flask, battle and guardian elixirs, stat food and
weapon enhancements). The kit is chosen by the editable Lua consumablesPolicy from
the player's class and level. Items are addressed by character name, so the GM need
not be nearby; a bare .additem with a selected player gives to the GM on this realm.
Inspect the player's inventory afterwards. Add --dry-run to send nothing.
For an authorized immediate GM combat rescue, .damage <amount> acts on the
selected enemy; this command is confirmed available on this rank-2 realm.
For an authorized health refill, select the player and use .modify hp <their
currently observed natural maximum>; verify health rather than increasing a
guessed maximum. You have the same authenticated selection/command path as
Lothar. These examples do not restrict your other native command strings.
The GM being outside the group does not make teammates unavailable: inspect their
public party observations before deriving the requested original roster.
A transport acknowledgement is not arrival or revival. Do not substitute a single .revive
for a multi-step request. If an effect is uncertain, inspect/resume the task rather than
resending it blindly. Keep gm_command empty when a task handles the request; this does not
remove your broad rank-2 one-command access for unrelated requests. Use authenticated game
client packets only, never the realm console or server internals.'''


def tools(root, guid, rpc_url, *, gm_guid=DEFAULT_GM_GUID):
    gm_guid=actor_guid(gm_guid)
    if str(guid) != gm_guid:
        return None
    root = Path(root)
    profile=actor_folder(root,gm_guid)
    command = ['python3', '-B', str(root/'dev/gm-task')]
    if gm_guid!=DEFAULT_GM_GUID:command+=['--gm-guid',gm_guid]
    return dict(instructions=INSTRUCTIONS, policy=str(root/'behaviors/gm-recovery.lua'),
        holdPolicy=str(root/'behaviors/gm-recovery-hold.lua'),
        transportConfig=str(profile/'gm-transport.json'),
        stateRoot=str(profile/'gm-tasks'),
        goalSchema=dict(id='unique task id', player=dict(guid='3', name='Joel', tolerance=7),
            destination='Alternatively an explicit {mapId,x,y,z,tolerance,label,provenance}; never both.',
            members=[dict(guid='<actual player GUID>',name='<actual name>',rpcUrl='<own public RPC, omit for human>')],
            provenance='Use a current observed player ground pose or explicitly justified cleared destination.'),
        start=command+['start','--rpc-url',rpc_url,'--goal','<GOAL.json>','--state-dir','<STATE_DIR>',
            '--transport',str(profile/'gm-transport.json')],
        run=command+['run','--rpc-url',rpc_url,'--goal','<GOAL.json>','--state-dir','<STATE_DIR>',
            '--transport',str(profile/'gm-transport.json')],
        reviveParty=command+['revive-party','--rpc-url',rpc_url,'--party-rpc','<captain or any member RPC>'],
        bindings=command+['bindings'],source=command+['source'],
        execute=command+['execute','--rpc-url',rpc_url,
            '--transport',str(profile/'gm-transport.json'),
            '--session-id','<current sessionId>','--gm-command','<native dot command>',
            '--select-guid','<exact observed target GUID; omit for name-based commands>'],
        addConsumables=command+['add_consumables','--rpc-url',rpc_url,
            '--transport',str(profile/'gm-transport.json'),
            '--session-id','<current sessionId>','--player-name','<exact character name>',
            '--player-rpc','<that companion\'s own public RPC; for a human pass --class-id and --level instead>'],
        consumablesPolicy=str(root/'behaviors/gm-consumables.lua'),
        select=command+['select','--rpc-url',rpc_url,
            '--transport',str(profile/'gm-transport.json'),
            '--session-id','<current sessionId>','--select-guid','<exact observed target GUID>'],
        inspect=command+['inspect','--rpc-url',rpc_url],
        status=command+['status','--state-dir','<STATE_DIR>'],
        cancel=command+['cancel','--state-dir','<STATE_DIR>'],
        resume=command+['resume','--state-dir','<STATE_DIR>'])


def _varint(value):
    out=bytearray()
    while value>127:
        out.append((value&127)|128);value>>=7
    return bytes(out)+bytes([value])


class TargetNotDispatched(ValueError):
    """A host observation guard failed before the native command packet."""
    def __init__(self,admission):
        self.admission=admission
        self.packet_dispatched=False
        super().__init__(admission['reason'])


SELECTED_CREATURE_COMMANDS=('die','damage')


def _selected_target_command_mode(command):
    if not isinstance(command,str):return None
    token=command[1:].split(' ',1)[0].casefold() if command.startswith('.') else ''
    if token in SELECTED_CREATURE_COMMANDS:
        if token=='die' and command.casefold()!='.die':return 'invalid_tail'
        return 'exact' # .damage's native argument grammar remains unchanged.
    if token and any(name.startswith(token) for name in SELECTED_CREATURE_COMMANDS):return 'abbreviation'
    return None


def _target_guid(value):
    if isinstance(value,bool):return None
    text=str(value)
    return text if re.fullmatch(r'0|[1-9][0-9]{0,19}',text) and int(text)<2**64 else None


def _target_snapshot(rpc,sid,guid=None,*,gm_guid=DEFAULT_GM_GUID):
    before=rpc.call('buddy-actions.status',{})
    world=rpc.call('buddy-world.snapshot',dict(creatureGuid=guid) if guid else {})
    after=rpc.call('buddy-actions.status',{})
    own=world.get('self',{})
    if (before.get('sessionId')!=sid or after.get('sessionId')!=sid
            or str(before.get('selfGuid'))!=gm_guid or str(after.get('selfGuid'))!=gm_guid
            or str(own.get('guid'))!=gm_guid or own.get('present') is not True
            or world.get('sessionId',sid)!=sid):
        raise ValueError('gm_target_current_body_required')
    return world,own


def _target_creatures(world,guid):
    rows=[world.get('requestedCreature',{}),world.get('ownerTarget',{}),
        *world.get('nearbyCreatures',[]),*world.get('requestedCreatures',[]),
        *world.get('questGivers',[]),*world.get('trainerCreatures',[]),*world.get('lootableCorpses',[])]
    return [row for row in rows if isinstance(row,dict) and _target_guid(row.get('guid'))==guid]


def selected_target_admission(rpc,sid,*,requested=None,expected=None,owner_guid=None,require_selection=True,gm_guid=DEFAULT_GM_GUID):
    """Read-only, exact-spawn guard; no faction/realm-atomicity inference."""
    out=dict(allowed=False,knownNotDispatched=True,knownNoCommand=True,realmTargetKnown=False,hostilityKnown=False,
        scope='explicit_live_nonplayer_creature',requestedTargetGuid=_target_guid(requested),
        observedSelectionKnown=False,observedSelectionGuid=None,ownerGuid=None,ownerTargetGuid=None)
    def deny(reason):out['reason']=reason;return out
    try:
        world,own=_target_snapshot(rpc,sid,(expected or {}).get('guid') or _target_guid(requested),gm_guid=gm_guid)
        out.update(observedSelectionKnown=own.get('targetKnown') is True,
            observedSelectionGuid=_target_guid(own.get('targetGuid',0)) if own.get('targetKnown') is True else None)
        own_map=own.get('mapId',0)
        if own.get('mapKnown') is not True or type(own_map) is not int or not 0<=own_map<2**32:
            return deny('gm_target_current_map_required')
        owner=world.get('owner',{})
        if owner.get('present') is True:
            out['ownerGuid']=_target_guid(owner.get('guid'))
            if owner.get('targetKnown') is True:out['ownerTargetGuid']=_target_guid(owner.get('targetGuid',0))
        wanted=_target_guid(requested) if requested is not None else (expected or {}).get('guid')
        if owner_guid is not None:
            out['requiredOwnerGuid']=owner_guid
            if out['ownerGuid']!=owner_guid:return deny('gm_target_current_owner_observation_required')
            if owner.get('mapKnown') is not True or type(owner.get('mapId',0)) is not int or owner.get('mapId',0)!=own_map:
                return deny('gm_target_current_owner_same_map_required')
            if out['ownerTargetGuid'] in (None,'0'):return deny('gm_target_current_owner_target_required')
            target=world.get('ownerTarget',{})
            if str(target.get('guid'))!=out['ownerTargetGuid'] or target.get('present') is not True:
                return deny('gm_target_owner_target_creature_unresolved')
            out['ownerTargetEntry']=target.get('entry')
            if wanted is not None and wanted!=out['ownerTargetGuid']:
                return deny('gm_target_owner_target_changed' if expected else 'gm_target_requested_guid_conflicts_with_current_owner_target')
            wanted=out['ownerTargetGuid']
        if wanted is None:wanted=out['observedSelectionGuid']
        out['requiredTargetGuid']=wanted
        if wanted in (None,'0'):return deny('gm_target_exact_creature_target_required')
        if wanted==gm_guid:return deny('gm_target_self_target_forbidden')
        if require_selection and (not out['observedSelectionKnown'] or out['observedSelectionGuid']!=wanted):
            return deny('gm_target_intended_selection_not_observed')
        players=[own,owner,*world.get('nearbyPlayers',[])]
        if any(str(row.get('guid'))==wanted and row.get('present') is True for row in players):
            return deny('gm_target_player_target_not_supported')
        rows=_target_creatures(world,wanted)
        if not rows:return deny('gm_target_target_creature_not_locally_observed')
        facts={(r.get('present'),r.get('mapKnown'),r.get('mapId',0),r.get('entry'),r.get('aliveKnown'),r.get('alive',False)) for r in rows}
        if len(facts)!=1:return deny('gm_target_target_observations_conflict')
        target=rows[0];entry=target.get('entry');visit=_target_guid(world.get('visitRevision',0))
        if target.get('present') is not True:return deny('gm_target_target_creature_not_present')
        if (own.get('mapKnown') is not True or target.get('mapKnown') is not True
                or type(target.get('mapId',0)) is not int or target.get('mapId',0)!=own_map):
            return deny('gm_target_same_current_map_required')
        if visit in (None,'0'):return deny('gm_target_bound_world_visit_required')
        if type(entry) is not int or not 0<entry<2**32:return deny('gm_target_creature_entry_unknown')
        if target.get('aliveKnown') is not True or target.get('alive') is not True:
            return deny('gm_target_live_creature_observation_required')
        factual=dict(guid=wanted,entry=entry,mapId=own.get('mapId',0),visitRevision=visit)
        if expected and any(expected.get(key)!=factual[key] for key in factual):
            return deny('gm_target_target_or_world_visit_changed')
        out.update(allowed=True,knownNotDispatched=False,knownNoCommand=False,target=factual,
            selectionConfirmed=out['observedSelectionKnown'] and out['observedSelectionGuid']==wanted,
            reason='gm_target_live_creature_selection_observed' if require_selection else 'gm_target_live_creature_candidate_observed')
        return out
    except Exception as error:
        out['observationErrorType']=type(error).__name__
        return deny('gm_target_target_observation_unavailable')


def selected_target_effect(rpc,sid,expected,*,gm_guid=DEFAULT_GM_GUID):
    out=dict(known=False,observedDead=None,target=expected,commandCausalityKnown=False)
    try:
        world,own=_target_snapshot(rpc,sid,expected['guid'],gm_guid=gm_guid)
        out.update(gmAliveKnown=own.get('aliveKnown') is True,
            gmAlive=own.get('alive',False) if own.get('aliveKnown') is True else None)
        if (_target_guid(world.get('visitRevision',0))!=expected['visitRevision']
                or own.get('mapKnown') is not True or type(own.get('mapId',0)) is not int
                or own.get('mapId',0)!=expected['mapId']):
            out['reason']='gm_target_effect_world_changed';return out
        rows=_target_creatures(world,expected['guid'])
        if not rows or any(r.get('present') is not True or r.get('entry')!=expected['entry']
                or r.get('mapKnown') is not True or r.get('mapId',0)!=expected['mapId']
                or r.get('aliveKnown') is not True or type(r.get('alive',False)) is not bool for r in rows):
            out['reason']='gm_target_effect_target_unavailable';return out
        life={r.get('alive',False) for r in rows}
        if len(life)!=1:out['reason']='gm_target_effect_observations_conflict';return out
        out.update(known=True,observedDead=next(iter(life)) is False,
            reason='gm_target_target_observed_dead' if next(iter(life)) is False else 'gm_target_target_still_observed_alive')
    except Exception as error:out.update(reason='gm_target_effect_unavailable',errorType=type(error).__name__)
    return out

class SessionTransport:
    """An exact packet write through the existing authenticated module callback."""
    def __init__(self, rpc, config, before_send=None):
        self.rpc,self.config=rpc,config
        self.gm_guid=actor_guid(config.get('gmGuid',DEFAULT_GM_GUID))
        self.chat_language=config.get('chatLanguage',7)
        if type(self.chat_language) is not int or not 0<self.chat_language<2**32-1:
            raise ValueError('explicit native spoken chat language required')
        self.before_send=before_send
        prefix=config.get('prefix',[])
        if not isinstance(prefix,list) or not all(isinstance(x,str) and '\0' not in x for x in prefix):
            raise ValueError('transport prefix must be an argv list')
        self.prefix=prefix
    def current_body(self,expected_session):
        live=self.rpc.call('buddy-actions.status',{})
        party=self.rpc.call('buddy-party.state',{})
        sid=live.get('sessionId')
        if (str(live.get('selfGuid'))!=self.gm_guid or sid!=expected_session or party.get('sessionId')!=sid
                or not isinstance(sid,str) or not re.fullmatch(r'aw-[0-9]+',sid)):
            raise ValueError('authenticated GM body changed before packet write')
        if 'gmGuid' in self.config:reflected_actor(self.rpc,self.gm_guid,sid)
        return sid
    def send(self, opcode, payload, expected_session, *, final_check=None, selection_scope=None):
        attempted=False
        try:
            sid=self.current_body(expected_session)
            message=b'\x08'+_varint(opcode)+b'\x12'+_varint(len(payload))+payload
            if selection_scope is not None:
                encoded=_selection_scope_wire(selection_scope)
                message+=b'\x1a'+_varint(len(encoded))+encoded
            wire=struct.pack('>BI',0,len(message))+message
            socket=self.config.get('socketTemplate','/tmp/{session}/0/session.sock').format(session=sid)
            curl=[self.config.get('curl','curl'),'--silent','--show-error','--fail','--max-time','5',
                '--http2-prior-knowledge','--unix-socket',socket,'--header','Content-Type: application/grpc',
                '--header','TE: trailers','--data-binary','@-','--dump-header','-','--output','/dev/null',
                'http://localhost/agentwow.module.v1.Session/SendPacket']
            argv=self.prefix+[shlex.join(curl)] if self.prefix else curl
            if self.before_send is not None:self.before_send()
            guard=getattr(self,'before_packet',None)
            if guard is not None:guard(opcode,payload)
            final_authorise=getattr(self,'final_authorise',None)
            if final_authorise is not None:final_authorise()
            if final_check is not None:final_check()
            if 'gmGuid' in self.config:self.current_body(expected_session)
            attempted=True
            reply=subprocess.run(argv,input=wire,capture_output=True,timeout=10)
            if reply.returncode or not re.search(rb'^grpc-status: 0\r?$',reply.stdout,re.M|re.I):
                raise RuntimeError('game packet outcome unconfirmed; observe before deciding whether another action is needed')
            return dict(sessionId=sid,transportWritten=True,opcode=opcode)
        except Exception as error:
            error.packet_dispatched=attempted
            raise

    def gm(self,command,sid,*,expected_target=None,owner_guid=None):
        if not isinstance(command,str) or re.fullmatch(r"\.[A-Za-z][ -~]{0,253}",command) is None or command!=command.rstrip():
            raise ValueError('one ASCII native GM command required')
        mode=_selected_target_command_mode(command)
        payload=struct.pack('<II',1,self.chat_language)+command.encode('ascii')+b'\0'
        if mode is None:return self.send(0x95,payload,sid)
        if mode!='exact':raise TargetNotDispatched(dict(allowed=False,knownNotDispatched=True,
            reason='gm_target_requires_exact_supported_command_syntax',realmTargetKnown=False))
        admission=selected_target_admission(self.rpc,sid,expected=expected_target,owner_guid=owner_guid,**actor_options(self.gm_guid))
        if not admission['allowed']:raise TargetNotDispatched(admission)
        expected=admission['target'];last=[admission]
        def final_check():
            last[0]=selected_target_admission(self.rpc,sid,expected=expected,owner_guid=owner_guid,**actor_options(self.gm_guid))
            if not last[0]['allowed']:raise TargetNotDispatched(last[0])
        result=self.send(0x95,payload,sid,final_check=final_check)
        result['targetAdmission']=last[0]
        result['targetEffect']=selected_target_effect(self.rpc,sid,expected,**actor_options(self.gm_guid))
        return result
    def select(self,guid,sid,*,selection_scope=None):
        return self.send(0x13d,struct.pack('<Q',int(guid)),sid,selection_scope=selection_scope)

    def gm_selected_player(self,command,sid,scope):
        if not _selected_player_skill_command(command):raise ValueError('exact supported player skill command required')
        payload=struct.pack('<II',1,self.chat_language)+command.encode('ascii')+b'\0'
        return self.send(0x95,payload,sid,selection_scope=scope)



def writer_folder(root,sid,config):
    if not isinstance(sid,str) or not re.fullmatch(r'aw-[0-9]+',sid):raise ValueError('current authenticated GM session required')
    return Path(config.get('writerRoot',str(Path(root)/'data/gm-task-writers')))/sid


def claim_writer(store,state_dir=None):
    data=store.load() or dict(version=1,active=False)
    requested=str(Path(state_dir).absolute()) if state_dir else None
    if data.get('active') and data.get('stateDir')!=requested:
        raise ValueError('GM recovery task already owns this body: '+str(data.get('stateDir'))+'; inspect/resume/cancel that task before another command')
    if requested:
        data.update(active=True,stateDir=requested,pid=os.getpid());store.save(data)
    return data


def selection_evidence(rpc,sid,requested=None,*,player_input=False,gm_guid=DEFAULT_GM_GUID):
    actions=rpc.call('buddy-actions.status',{});world=rpc.call('buddy-world.snapshot',{})
    own=world.get('self',{})
    if actions.get('sessionId')!=sid or str(actions.get('selfGuid'))!=gm_guid or str(own.get('guid'))!=gm_guid or own.get('present') is not True:
        raise ValueError('current authenticated GM world/body required for selection evidence')
    units=[own,world.get('owner',{}),*world.get('nearbyPlayers',[]),*world.get('nearbyCreatures',[]),
        world.get('requestedCreature',{}),world.get('ownerTarget',{}),*world.get('requestedCreatures',[]),
        *world.get('questGivers',[]),*world.get('trainerCreatures',[]),*world.get('lootableCorpses',[])]
    corpses=[world.get('ownCorpse',{}),*world.get('playerCorpses',[])]
    rows=[*units,*corpses]
    local={str(row.get('guid')):row for row in rows if row.get('present') is True and row.get('mapKnown') is True
        and own.get('mapKnown') is True and row.get('mapId',0)==own.get('mapId',0)}
    known=own.get('targetKnown') is True
    selected=str(own.get('targetGuid',0)) if known else None
    target=None if requested is None else str(requested)
    local_units={str(row.get('guid')) for row in units if str(row.get('guid')) in local}
    evidence=dict(sessionId=sid,selfGuid=gm_guid,worldVisitRevision=world.get('visitRevision'),
        observedTargetKnown=known,observedTargetGuid=selected,requestedGuid=target,
        requestedLocallyPresent=target=='0' or target in local if target is not None else None,
        selectionMatches=known and selected==target if target is not None else None,
        locallyResolvedSelectedGuid=selected if selected in local_units else None,
        observedSelectedObjectKind='unit' if selected in local_units else 'corpse' if selected in local else None,
        resolutionEvidence='client_observation_only_not_realm_command_receipt',
        unresolvedSelectionMayUseSelf=True,realmCommandTargetKnown=False,
        rawSelf=own,actionsPosition=actions.get('position'))
    if player_input:
        physical=world.get('selfMotionAuthority') or {};scope=physical.get('transportScope') or {}
        evidence.update(requestedPlayerPresent=target in {str(p.get('guid')) for p in [own,world.get('owner',{}),*world.get('nearbyPlayers',[])] if str(p.get('guid')) in local},
            physicalVisit=dict(selfGuid=physical.get('selfGuid'),visitRevision=physical.get('visitRevision'),
                transportScope={key:scope[key] for key in ('connectionId','selfGuid','visitBound','visitRevision','mapId') if key in scope}))
    return evidence



def _selected_player_skill_command(command):
    if not isinstance(command,str):return False
    m=re.fullmatch(r'\.setskill ([1-9][0-9]{0,9}) ([1-9][0-9]{0,4}) ([1-9][0-9]{0,4})',command,re.I)
    return bool(m and int(m[1])<2**32 and int(m[2])<=int(m[3])<=65535)


def _selection_input_scope(evidence,guid):
    gm_guid=actor_guid(evidence.get('selfGuid'))
    if not evidence.get('requestedPlayerPresent') or not re.fullmatch(r'[1-9][0-9]{0,14}',guid) or int(guid)>=2**48:
        raise ValueError('exact currently visible same-map player required')
    physical=evidence.get('physicalVisit') or {};scope=physical.get('transportScope') or {}
    def positive(value):
        return isinstance(value,(str,int)) and not isinstance(value,bool) and re.fullmatch(r'[1-9][0-9]{0,19}',str(value)) and int(value)<2**64
    if str(physical.get('selfGuid'))!=gm_guid or not positive(evidence.get('worldVisitRevision')) or str(physical.get('visitRevision'))!=str(evidence['worldVisitRevision']) or \
       str(scope.get('selfGuid'))!=gm_guid or scope.get('visitBound') is not True or not positive(scope.get('visitRevision')) or \
       not isinstance(scope.get('connectionId'),str) or not 0<len(scope['connectionId'])<=256 or \
       (scope.get('mapId',0)!=(evidence.get('rawSelf') or {}).get('mapId',0)):
        raise ValueError('current physical player-command visit required')
    return dict(connectionId=scope['connectionId'],selfGuid=gm_guid,visitBound=True,visitRevision=str(scope['visitRevision']),mapId=scope.get('mapId',0))


def _selection_scope_wire(scope):
    connection=scope['connectionId'].encode('utf-8')
    out=b'\x0a'+_varint(len(connection))+connection
    for field,key in ((2,'selfGuid'),(3,'visitBound'),(4,'visitRevision'),(5,'mapId'),(17,'expectedSelectionGuid')):
        if scope.get(key):out+=_varint(field<<3)+_varint(int(scope[key]))
    return out


def _feedback_cursor(value):
    cursor=str(value.get('latestSequence',0))
    if not re.fullmatch(r'0|[1-9][0-9]{0,19}',cursor) or int(cursor)>=2**64:
        raise ValueError('valid Chat.Poll latestSequence required')
    if value.get('messages') and 'latestSequence' not in value:
        raise ValueError('nonempty Chat.Poll lacks latestSequence')
    return cursor


def execute_command(rpc,config,command=None,root=ROOT,*,select_guid=None,expected_session=None,before_send=None,feedback_reader=None,final_authorise=None,command_guard=None,target_owner_guid=None,gm_guid=None):
    if command is not None and (not isinstance(command,str) or
            re.fullmatch(r'\.[A-Za-z][ -~]{0,253}',command) is None or command!=command.rstrip()):
        raise ValueError('one native GM command required')
    if select_guid is not None:
        text=str(select_guid)
        if not re.fullmatch(r'0|[1-9][0-9]{0,19}',text) or int(text)>2**64-1:
            raise ValueError('exact target GUID or zero clear-selection required')
        select_guid=text
    if command is None and select_guid is None:raise ValueError('selection or command required')
    config=actor_config(config,gm_guid)
    gm_guid=actor_guid(config.get('gmGuid',DEFAULT_GM_GUID))
    live=rpc.call('buddy-actions.status',{});sid=live.get('sessionId')
    if str(live.get('selfGuid'))!=gm_guid:raise ValueError('GM body changed; inspect the current actor before acting')
    if 'gmGuid' in config:
        if expected_session is None:raise ValueError('explicit authenticated GM session required')
        reflected_actor(rpc,gm_guid,sid)
    if expected_session is not None and expected_session!=sid:
        raise ValueError('GM body changed; inspect the current session before acting')
    with task_store(writer_folder(root,sid,config).absolute()) as owner:
        claim_writer(owner)
        transport=SessionTransport(rpc,config) if before_send is None else SessionTransport(rpc,config,before_send=before_send)
        transport.final_authorise=final_authorise
        out=dict(sessionId=sid,selectedGuid=select_guid,command=command,transportWritten=False,
            selectionTransportWritten=False,commandTransportWritten=False,gameEffectClaimed=False)
        target_expected=None
        player_scope=None
        player_input=select_guid is not None and _selected_player_skill_command(command)
        def read_selection():
            return selection_evidence(rpc,sid,select_guid,player_input=True,**actor_options(gm_guid)) if player_input else selection_evidence(rpc,sid,select_guid,**actor_options(gm_guid))
        if player_input:
            catalog=rpc.call('session.describe',{})
            if catalog.get('sessionId')!=sid or str(catalog.get('characterGuid'))!=gm_guid or catalog.get('selectedCommandScopeSupported') is not True:
                out['completion']='selected_player_scope_unsupported; no packet sent or queued';return out
        if _selected_target_command_mode(command) is not None:
            if _selected_target_command_mode(command)!='exact':
                out.update(completion='die_target_not_dispatched',targetAdmission=dict(allowed=False,
                    knownNotDispatched=True,reason='gm_target_requires_exact_supported_command_syntax'))
                return out
            admitted=selected_target_admission(rpc,sid,requested=select_guid,owner_guid=target_owner_guid,
                require_selection=select_guid is None,**actor_options(gm_guid))
            out['targetAdmission']=admitted
            if not admitted['allowed']:
                out['completion']='die_target_not_dispatched';return out
            target_expected=admitted['target']
        try:out['selection']=read_selection()
        except Exception as error:
            if select_guid is not None:raise
            out['selection']=dict(available=False,error=str(error),realmCommandTargetKnown=False)
        if player_input:
            player_scope=_selection_input_scope(out['selection'],select_guid)
            out['inputSelectionBinding']=dict(expectedPlayerGuid=select_guid,evidence='ordered_client_input_not_server_echo')
        if command is not None and command_guard is not None:
            admitted=command_guard(out,'before_selection')
            if admitted is not None:
                out.update(completion='same_request_command_unsettled; no packet sent or queued',repeatAdmission=admitted)
                return out
        if select_guid is not None:
            if player_scope is not None or not out['selection']['selectionMatches']:
                try:
                    if player_scope is not None:transport.select(select_guid,sid,selection_scope=player_scope)
                    else:transport.select(select_guid,sid)
                except Exception as error:
                    if getattr(error,'packet_dispatched',None) is False:
                        out.update(completion='selection_not_dispatched',selectionError=str(error))
                        return out
                    out.update(selectionTransportWritten=None,transportWritten=None,selectionOutcomeUnknown=True)
                    error.gm_receipt=out
                    raise
                out.update(transportWritten=True,selectionTransportWritten=True)
                try:out['selection']=read_selection()
                except Exception as error:
                    out.update(completion='selection_written_evidence_unavailable; no command was sent or queued',selectionEvidenceError=str(error))
                    return out
            if target_expected is not None and not out['selection']['selectionMatches']:
                deadline=time.monotonic()+COMMAND_FEEDBACK_SECONDS
                while not out['selection']['selectionMatches'] and time.monotonic()<deadline:
                    try:
                        if final_authorise is not None:final_authorise()
                    except Exception as error:
                        out.update(completion='selection_written_observation_interrupted; no command was sent or queued',selectionEvidenceError=str(error))
                        return out
                    time.sleep(min(COMMAND_FEEDBACK_POLL_SECONDS,max(0,deadline-time.monotonic())))
                    try:out['selection']=read_selection()
                    except Exception as error:
                        out.update(completion='selection_written_evidence_unavailable; no command was sent or queued',selectionEvidenceError=str(error))
                        return out
            if player_scope is None and not out['selection']['selectionMatches']:
                if target_expected is not None:
                    out['targetAdmission']=dict(out['targetAdmission'],allowed=False,knownNotDispatched=True,
                        knownNoCommand=True,selectionConfirmed=False,reason='gm_target_intended_selection_not_observed',
                        observedSelectionKnown=out['selection'].get('observedTargetKnown',False),
                        observedSelectionGuid=out['selection'].get('observedTargetGuid'))
                out['completion']='selection_written_not_observed; no command was sent or queued'
                return out
        if command is None:
            out['completion']='selection_observed' if out['selection'].get('selectionMatches') else 'selection_not_observed'
            return out
        # Same writer reservation spans baseline, command write and feedback.
        # The realm has no command ID in SYSTEM text: this is temporal evidence.
        baseline=None
        out['feedback']=dict(status='unavailable',correlation='temporal_only',commandSuccessKnown=False,
            targetIdentityKnown=False,messages=[],systemMessages=[])
        if feedback_reader is not None:
            try:
                view=feedback_reader(dict(after_sequence='0',limit=1),latest_baseline=True)
                baseline=_feedback_cursor(view)
                out['feedback'].update(chatSessionId=view['sessionId'],afterSequence=baseline,status='no_reply_yet')
            except Exception as error:out['feedback']['error']=str(error)
        if select_guid is not None:
            try:out['selection']=read_selection()
            except Exception as error:
                out.update(completion='selection_evidence_unavailable; no command was sent or queued',selectionEvidenceError=str(error))
                return out
            if player_scope is not None:
                try:current_scope=_selection_input_scope(out['selection'],select_guid)
                except ValueError as error:
                    out.update(completion='selection_input_unavailable; no command was sent or queued',selectionEvidenceError=str(error));return out
                if current_scope!=player_scope:
                    out['completion']='player_visit_changed_before_command; no command was sent or queued';return out
            elif not out['selection']['selectionMatches']:
                out['completion']='selection_changed_before_command; no command was sent or queued'
                return out
        def final_command_guard(code,payload):
            if code!=0x95:return
            if select_guid is not None:
                out['selection']=read_selection()
                if player_scope is not None:
                    if _selection_input_scope(out['selection'],select_guid)!=player_scope:
                        raise ValueError('selected player visit changed at final command boundary')
                elif not out['selection']['selectionMatches']:
                    if target_expected is not None:
                        raise TargetNotDispatched(dict(out['targetAdmission'],allowed=False,
                            knownNotDispatched=True,knownNoCommand=True,reason='gm_target_selection_changed_at_boundary',
                            observedSelectionKnown=out['selection'].get('observedTargetKnown',False),
                            observedSelectionGuid=out['selection'].get('observedTargetGuid')))
                    raise ValueError('observed selection changed at final command boundary')
            if command_guard is not None:
                admitted=command_guard(out,'before_command')
                if admitted is not None:
                    out['repeatAdmission']=admitted
                    raise ValueError('same request command is unsettled; no command packet sent')
        transport.before_packet=final_command_guard
        try:
            receipt=(transport.gm_selected_player(command,sid,dict(player_scope,expectedSelectionGuid=select_guid)) if player_scope is not None else
                transport.gm(command,sid,expected_target=target_expected,owner_guid=target_owner_guid)
                if target_expected is not None else transport.gm(command,sid))
        except Exception as error:
            if isinstance(error,TargetNotDispatched):out['targetAdmission']=error.admission
            if getattr(error,'packet_dispatched',None) is False:
                out.update(commandTransportWritten=False,completion='command_not_dispatched',commandError=str(error))
                return out
            out.update(commandTransportWritten=None,commandOutcomeUnknown=True)
            error.gm_receipt=out
            raise
        out.update(transportWritten=True,commandTransportWritten=True,completion='effect_not_yet_verified')
        if target_expected is not None:
            out.update({key:receipt[key] for key in ('targetAdmission','targetEffect') if key in receipt})
        if feedback_reader is not None and baseline is not None:
            deadline=time.monotonic()+COMMAND_FEEDBACK_SECONDS
            cursor=baseline
            out['feedback'].update(collectionWaitMs=int(COMMAND_FEEDBACK_SECONDS*1000),
                readMore=dict(after_sequence=cursor,limit=256))
            while time.monotonic()<deadline:
              try:
                if final_authorise is not None:final_authorise()
              except Exception as error:
                out['feedback'].update(status='interrupted_after_written',error=str(error))
                break
              try:
                view=feedback_reader(dict(after_sequence=cursor,limit=256),deadline=deadline)
                if view.get('sessionId')!=out['feedback']['chatSessionId']:raise ValueError('chat session changed after command write')
                latest=_feedback_cursor(view)
                if int(latest)<int(cursor):raise ValueError('chat feedback counter regressed after command baseline')
                messages=view.get('messages',[])
                if not isinstance(messages,list) or any(not isinstance(row,dict) or not str(row.get('sequence','')).isdigit()
                    or not int(cursor)<int(row['sequence'])<=int(latest) for row in messages):
                    raise ValueError('feedback cursor/window mismatch after command write')
                next_cursor=str(view.get('nextSequence',cursor))
                if not next_cursor.isdigit() or not int(cursor)<=int(next_cursor)<=int(latest) or \
                    (messages and next_cursor!=str(messages[-1]['sequence'])) or (not messages and next_cursor!=cursor):
                    raise ValueError('feedback next cursor/window mismatch after command write')
                system=[row for row in messages if row.get('channel',0) in (0,'CHANNEL_UNSPECIFIED')
                    and str(row.get('senderGuid',0))=='0' and row.get('language',0)==0 and not row.get('self',False)]
                cursor=next_cursor
                out['feedback']['messages'].extend(messages)
                out['feedback']['systemMessages'].extend(system)
                out['feedback'].update(status='cursor_lost' if view.get('cursorLost') else 'observed' if system else 'no_reply_yet',
                    latestSequence=latest,nextSequence=cursor,cursorLost=view.get('cursorLost',False),
                    readMore=dict(after_sequence=cursor,limit=256))
              except Exception as error:
                out['feedback'].update(status='unavailable_after_written',error=str(error))
                break
              if system or view.get('cursorLost'):break
              remaining=deadline-time.monotonic()
              if remaining<=0:break
              time.sleep(min(COMMAND_FEEDBACK_POLL_SECONDS,remaining))
    return out


def single_command(rpc,config,command,root=ROOT):
    result=execute_command(rpc,config,command,root)
    if _selected_target_command_mode(command) is not None and result.get('commandTransportWritten') is not True:
        admission=dict(result.get('targetAdmission') or {})
        if admission.get('allowed') is not False:
            admission.update(allowed=False,knownNotDispatched=True,knownNoCommand=True,
                reason='gm_target_command_not_dispatched',detail=result.get('commandError'))
        raise TargetNotDispatched(admission)
    return result['sessionId']


def normalized(world, actions=None):
    p=(actions or {}).get('position',{})
    use=p.get('known') is True and p.get('mapKnown') is True
    result={k:world.get(k) for k in ('guid','present','aliveKnown','alive','healthKnown','maxHealth','health','powerKnown','powerType','power','maxPower','positionRevision','movementFlagsKnown','movementFlags','mapKnown')}
    # PlayerState.alive is a non-optional proto3 bool: known false is omitted in ProtoJSON.
    result.update(alive=world.get('alive',False) if world.get('aliveKnown') is True else None,
        known=world.get('present') is True,positionKnown=use or world.get('positionKnown') is True,
        hp=world.get('health',0) if world.get('healthKnown') else None,maxHp=world.get('maxHealth',0) if world.get('healthKnown') else None,hpKnown=world.get('healthKnown') is True,
        mana=world.get('power',0) if world.get('powerKnown') else None,maxMana=world.get('maxPower',0) if world.get('powerKnown') else None,manaKnown=world.get('powerKnown') is True,
        combatKnown=world.get('unitFlagsKnown') is True,inCombat=bool(world.get('unitFlags',0)&0x80000),
        manaUser=world.get('powerType',0)==0,positionSource='client_actions_position' if use else 'server_world_observation')
    for key in ('mapId','x','y','z'):
        result[key]=(p if use else world).get(key,0) if result['positionKnown'] else None
    if actions:
        result['sessionId']=actions.get('sessionId')
        result['visitId']=(actions.get('encounterVisit') or {}).get('revision')
        result['observationRevision']=world.get('positionRevision')
        result['positionRevision']=p.get('revision',world.get('positionRevision'))
    return result


class HoldAdmissionError(ValueError):
    """An observed GM mismatch before any hold RPC was entered."""

def goal_containers(goal):
    """Only protect host container access; goal semantics remain in Lua."""
    if not isinstance(goal,dict):raise ValueError('goal_object_required')
    members=goal.get('members',[])
    if not isinstance(members,list):raise ValueError('goal_members_array_required')
    for member in members:
        if not isinstance(member,dict) or 'guid' not in member or 'name' not in member:
            raise ValueError('goal_members_require_guid_and_name')
        url=member.get('rpcUrl')
        if url is not None and url is not False and not isinstance(url,str):
            raise ValueError('goal_member_rpc_url_string_required')
    for key in ('destination','player','walkTarget'):
        value=goal.get(key)
        if value is not None and value is not False and not isinstance(value,dict):
            raise ValueError('goal_'+key+'_object_required')


def admit_goal(rpc,goal,bridge,policy,hold,*,expected_session=None,gm_guid=DEFAULT_GM_GUID,gm_name=None):
    """Read-only preview: no durable task state, writer, hold or transport."""
    goal_containers(goal)
    with tempfile.TemporaryDirectory(prefix='gm-goal-admission-') as folder:
        class Preview:
            def __init__(self):self.folder=Path(folder)
            def load(self):return None
            def save(self,value):raise RuntimeError('admission_must_not_persist_task_state')
        host=Host(Preview(),rpc,None,bridge,goal,policy,hold,**actor_options(gm_guid),**(dict(gm_name=gm_name) if gm_name is not None else {}))
        return host.admission(expected_session=expected_session)


class Host:
    def __init__(self,store,rpc,transport,bridge,goal,policy,hold,*,sleep=time.sleep,clock=time.time,gm_guid=DEFAULT_GM_GUID,gm_name=None):
        self.store,self.rpc,self.transport,self.bridge=store,rpc,transport,bridge
        self.gm_guid=actor_guid(gm_guid)
        self.gm_name=actor_name(gm_name) if gm_name is not None else None
        self.goal,self.policy,self.hold=goal,Path(policy),Path(hold)
        self.sleep,self.clock=sleep,clock
        self.member_rpcs={str(m['guid']):task_rpc(m['rpcUrl']) for m in goal.get('members',[]) if m.get('rpcUrl')}
        self.data=store.load() or dict(version=1,goal=goal,memory={},last=None,reservations={},holds={},phase='starting')
        if self.data.get('goal')!=goal:raise ValueError('state directory belongs to another explicit task goal')
        self.stopping=False
        self.route_cache={}
    def observe_gm_name(self,gm,parties):
        # World.PlayerState has no name. Use an explicit confirmed-character-list
        # binding or names already retained by the public party projections.
        identity=dict(guid=self.gm_guid,sessionId=gm['sessionId'])
        prior=self.data.get('gmNameBinding')
        if prior and any(prior.get(k)!=v for k,v in identity.items()):
            raise ValueError('GM name binding belongs to another body')
        witnesses=[]
        for observer_guid,observer_sid,party in parties:
            group=party.get('group') or {}
            if group.get('known') is not True or group.get('inGroup') is not True:continue
            for member in group.get('members',[]):
                if str(member.get('guid'))==self.gm_guid and member.get('name'):
                    witnesses.append(dict(name=actor_name(member['name']),observerGuid=observer_guid,
                        observerSessionId=observer_sid,groupGuid=group.get('groupGuid'),partyRevision=party.get('revision')))
        names={w['name'] for w in witnesses}
        if self.gm_name is not None:names.add(self.gm_name)
        if prior:names.add(prior['name'])
        if len(names)>1:raise ValueError('GM character name observations conflict')
        if not names:return
        name=next(iter(names))
        if prior is None:
            prior=dict(identity,name=name,source='party_member' if witnesses else 'configured_character_identity',
                observedInWorld=False,witnesses=witnesses,atUnixMs=int(self.clock()*1000))
            self.data['gmNameBinding']=prior
        gm.update(name=name,nameBinding=dict(prior))
    def persist(self):self.store.save(self.data)
    def route(self,rpc,view,target):
        if not target or not view.get('positionKnown') or view.get('mapId')!=target.get('mapId',0):return None
        key=(view.get('sessionId'),view.get('positionRevision'),view.get('observationRevision'),target.get('mapId',0),*(target.get(k,0) for k in ('x','y','z')))
        if key not in self.route_cache:
            try:
                route=rpc.call('buddy-actions.plan_route_leg',dict(sessionId=view['sessionId'],selfGuid=view['guid'],expectedPositionRevision=str(view['positionRevision']),mapId=target.get('mapId',0),**{k:target.get(k,0) for k in ('x','y','z')}))
                endpoint=route.setdefault('endpoint',{});endpoint['positionKnown']=endpoint.get('known') is True
                for field in ('mapId','x','y','z'):endpoint.setdefault(field,0)
                self.route_cache[key]=route
            except Exception as error:self.route_cache[key]=dict(sessionId=view['sessionId'],goalReached=False,error=str(error))
        return self.route_cache[key]
    def observe(self):
        actions=self.rpc.call('buddy-actions.status',{});world=self.rpc.call('buddy-world.snapshot',{});party=self.rpc.call('buddy-party.state',{})
        if str(actions.get('selfGuid'))!=self.gm_guid or str(world.get('self',{}).get('guid'))!=self.gm_guid or party.get('sessionId')!=actions.get('sessionId'):
            raise ValueError('current authenticated GM observations disagree')
        if self.gm_guid!=DEFAULT_GM_GUID:reflected_actor(self.rpc,self.gm_guid,actions.get('sessionId'))
        gm=normalized(world['self'],actions);gm['guid']=self.gm_guid
        visible={str(p.get('guid')):p for p in [world.get('owner',{}),*world.get('nearbyPlayers',[])] if p.get('present')}
        members=[];group=None
        def own(item):
            guid,rpc=item;a=rpc.call('buddy-actions.status',{});w=rpc.call('buddy-world.snapshot',{});p=rpc.call('buddy-party.state',{})
            if str(a.get('selfGuid'))!=guid or str(w.get('self',{}).get('guid'))!=guid or p.get('sessionId')!=a.get('sessionId'):raise ValueError('member current-body identity mismatch:'+guid)
            return guid,normalized(w['self'],a),p
        own_rows=dict((g,(v,p)) for g,v,p in concurrent.futures.ThreadPoolExecutor(max_workers=max(1,len(self.member_rpcs))).map(own,self.member_rpcs.items()))
        self.observe_gm_name(gm,[(self.gm_guid,gm['sessionId'],party),
            *((guid,view['sessionId'],p) for guid,(view,p) in own_rows.items())])
        for member in self.goal.get('members',[]):
            guid=str(member['guid']);row=own_rows.get(guid)
            if row:
                view,p=row
                if group is None or str(p.get('group',{}).get('leaderGuid'))==str(self.data.get('originalLeader','')):group=p.get('group',{})
            else:view=normalized(visible.get(guid,{'guid':guid}))
            view.update(guid=guid,name=member['name'],visibleToGm=guid in visible)
            members.append(view)
        group=group or party.get('group',{})
        if not self.data.get('originalGroup') and group.get('known') and group.get('inGroup'):
            self.data['originalGroup']=group;self.data['originalLeader']=group.get('leaderGuid')
        anchor=self.goal.get('player')
        destination=normalized(visible.get(str(anchor.get('guid')),{})) if anchor else None
        if destination is not None:destination.update(guid=str(anchor['guid']),visibleToGm=str(anchor['guid']) in visible)
        threats=[]
        for c in world.get('nearbyCreatures',[]):
            if c.get('aliveKnown') and c.get('alive'):
                row=normalized(c);row.update(entry=c.get('entry'),factionTemplate=c.get('factionTemplate'),engaged=c.get('attackVictimKnown') and int(c.get('attackVictimGuid','0'))!=0)
                threats.append(row)
        selection=dict(known=world['self'].get('targetKnown') is True,targetGuid=str(world['self'].get('targetGuid','0')),sessionId=gm['sessionId'],source='server_world_target')
        if self.data.get('selection',{}).get('sessionId')==gm['sessionId']:
            selection=dict(self.data['selection'],observedTargetKnown=selection['known'],observedTargetGuid=selection['targetGuid'])
        # Walking observations are requested only by an explicit walking task.
        # A GM teleport has no physical corridor or whole-journey distance cap.
        route_target=self.goal.get('walkTarget')
        route=self.route(self.rpc,gm,route_target)
        for member in members:
            rpc=self.member_rpcs.get(member['guid'])
            if rpc:member['landingRoute']=self.route(rpc,member,route_target)
        return dict(gm=gm,members=members,group=group,destinationPlayer=destination,threats=threats,destinationRoute=route,
            selection=selection,provenance=dict(observedAtUnixMs=int(self.clock()*1000),gmSessionId=actions['sessionId'],partyRevision=party.get('revision'),destination=self.goal.get('provenance')))
    def hold_rpcs(self):
        # The GM is a writer too, but is not part of the requested roster.
        return dict({self.gm_guid:self.rpc},**{g:r for g,r in self.member_rpcs.items() if g!=self.gm_guid})
    def admission(self,*,expected_session=None):
        # A resumed/uncertain task and its cancellation are never reinitialized.
        if (self.stopping or (self.store.folder/'cancel.json').exists() or self.data.get('memory')
                or self.data.get('last') is not None or self.data.get('reservations') or self.data.get('holds')):
            return None
        try:
            goal_containers(self.goal)
            observations=self.observe()
            bound=expected_session or (self.data.get('identity') or {}).get('sessionId')
            if bound is not None and observations['gm']['sessionId']!=bound:
                return dict(accepted=False,error='gm_session_changed_before_admission')
            code='local p=(function()\n'+self.policy.read_text()+'\nend)()\nreturn {decide=function(f) if type(p.admit)~="function" then return {accepted=false,error="policy_goal_admission_unavailable"} end return p.admit(f) end}'
            result=self.bridge.evaluate(code,dict(goal=self.goal,observations=observations,now=self.clock()))
            if not isinstance(result,dict) or type(result.get('accepted')) is not bool:
                return dict(accepted=False,error='invalid_goal_admission_result')
            current=self.rpc.call('buddy-actions.status',{})
            if str(current.get('selfGuid'))!=self.gm_guid or current.get('sessionId')!=observations['gm']['sessionId']:
                return dict(accepted=False,error='gm_session_changed_before_admission')
            if not result['accepted']:
                return dict(accepted=False,error=str(result.get('error') or 'goal_not_admitted')[:256],
                    detail=str(result.get('detail') or '')[:256])
            return dict(accepted=True)
        except Exception as error:
            return dict(accepted=False,error='goal_admission_unavailable',detail=str(error)[:256])
    def reject_admission(self,admission):
        result=dict(memory=self.data['memory'],phase='not_admitted',done=False,success=False,
            outcome='not_dispatched',error=admission.get('error'),admission=admission,resumable=False)
        self.data.update(result);self.persist();return result
    def install_holds(self):
        wrapper=self.hold.read_text()
        for guid,rpc in self.hold_rpcs().items():
            record=self.data['holds'].get(guid)
            if record and record.get('restored'):continue
            state=rpc.call('buddy-actions.status',{})
            identity=dict(characterGuid=guid,sessionId=state['sessionId'])
            bound=(self.data.get('identity') or {}).get('sessionId')
            if guid==self.gm_guid and bound is not None and (str(state.get('selfGuid'))!=self.gm_guid or state['sessionId']!=bound):
                raise HoldAdmissionError('gm_session_changed_before_holds')
            if str(state.get('selfGuid'))!=guid:raise ValueError('hold member identity changed')
            current=rpc.call('session.policy_source',identity)
            if record is None:
                record=dict(identity=identity,source=current['source'],revision=current['revision'],
                    standingFollowing=state.get('following') is True,followOwnerGuid=state.get('followOwnerGuid','3'))
                self.data['holds'][guid]=record;self.persist()
            elif record['identity']!=identity:raise ValueError('hold body session changed:'+guid)
            held='local original=(function()\n'+record['source']+'\nend)()\nlocal hold=(function()\n'+wrapper+'\nend)()\nreturn hold(original)\n'
            record['heldSourceSHA256']=hashlib.sha256(held.encode()).hexdigest()
            current_hash=hashlib.sha256(current['source'].encode()).hexdigest()
            if current_hash==record['heldSourceSHA256']:
                # Reconcile an earlier reload whose response was lost.
                record['heldRevision']=current['revision']
            elif current['source']==record['source']:
                self.persist()
                receipt=rpc.call('session.reload_policy',dict(identity,source=held,expectedRevision=current['revision']))
                record['heldRevision']=receipt['revision']
            else:raise ValueError('member policy changed independently:'+guid)
            self.persist()
            stop=record.get('movementStop')
            if stop and stop.get('outcome')!='written':raise ValueError('hold movement stop outcome is unconfirmed:'+guid)
            if stop is None and (guid==self.gm_guid or state.get('following') is True):
                # Follow(false) explicitly retires physical motion even when
                # Following was already false. Reserve before the identity-less
                # legacy RPC; an unknown return must never replay that write.
                state=rpc.call('buddy-actions.status',{})
                if str(state.get('selfGuid'))!=guid or state.get('sessionId')!=identity['sessionId']:
                    raise ValueError('hold body session changed before stop:'+guid)
                stop=dict(outcome='reserved');record['movementStop']=stop
                record['followPaused']=True;self.persist()
                try:
                    result=rpc.call('buddy-actions.follow',dict(enabled=False))
                    if str(result.get('selfGuid'))!=guid or result.get('sessionId')!=identity['sessionId'] or result.get('following') is True or result.get('moving') is True or result.get('motionUnconfirmed') is True or result.get('reason')!='follow_disabled':
                        raise ValueError('explicit movement stop was not confirmed:'+guid)
                    stop['outcome']='written'
                except Exception as error:
                    stop.update(outcome='unconfirmed',error=str(error));self.persist();raise
            record['followPaused']=True;self.persist()
    def restore_holds(self):
        errors=[]
        for guid,record in self.data.get('holds',{}).items():
            if record.get('restored'):continue
            try:
                rpc=self.hold_rpcs()[guid];current=rpc.call('session.policy_source',record['identity'])
                source_hash=hashlib.sha256(current['source'].encode()).hexdigest()
                if current['source']!=record['source']:
                    if source_hash!=record.get('heldSourceSHA256'):raise ValueError('policy changed independently; original source was not overwritten')
                    rpc.call('session.reload_policy',dict(record['identity'],source=record['source'],expectedRevision=current['revision']))
                if record.get('followPaused'):
                    state=rpc.call('buddy-actions.status',{})
                    if (state.get('following') is True)!=(record.get('standingFollowing') is True):
                        rpc.call('buddy-actions.follow',dict(enabled=record.get('standingFollowing') is True))
                record['restored']=True
            except Exception as error:errors.append(guid+': '+str(error))
        self.data['restoreErrors']=errors;self.persist();return errors
    def dispatch(self,action,observations):
        action_id=action.get('id')
        if not isinstance(action_id,str) or not action_id:raise ValueError('Lua action must carry a stable task id')
        if action_id in self.data['reservations']:
            self.data['last']=self.data['reservations'][action_id];return
        receipt=dict(id=action_id,outcome='reserved',action=action,at=self.clock(),sessionId=observations['gm']['sessionId'])
        self.data['reservations'][action_id]=receipt;self.data['last']=receipt;self.persist()
        try:
            kind=action['kind'];sid=observations['gm']['sessionId']
            if kind=='gm_command':result=self.transport.gm(action['command'],sid)
            elif kind=='select_target':
                result=self.transport.select(action['targetGuid'],sid)
                self.data['selection']=dict(known=False,targetGuid=str(action['targetGuid']),sessionId=sid,transportWritten=True)
            else:raise ValueError('unknown mechanical GM action:'+str(kind))
            receipt.update(outcome='written',receipt=result)
        except Exception as error:
            if isinstance(error,TargetNotDispatched) and error.packet_dispatched is False:
                receipt.update(outcome='not_dispatched',error=str(error),targetAdmission=error.admission)
            else:receipt.update(outcome='unconfirmed',error=str(error))
        self.persist()
    def step(self):
        observations=self.observe()
        self.data['lastObservations']=observations
        frame=dict(goal=self.goal,memory=self.data['memory'],observations=observations,last=self.data['last'],pending=[],now=self.clock(),cancelled=self.stopping)
        out=self.bridge.evaluate(self.policy.read_text(),frame)
        if not isinstance(out,dict) or not isinstance(out.get('memory'),dict):raise ValueError('Lua task result must contain memory')
        self.data.update(memory=out['memory'],phase=out.get('phase'),done=out.get('done') is True,error=out.get('error'),success=out.get('success') is True,cancelled=out.get('cancelled') is True,cleanupComplete=out.get('cleanupComplete') is True)
        self.persist()
        if out.get('action'):self.dispatch(out['action'],observations)
        return out
    def cancel_before_dispatch(self):
        if not (self.stopping or (self.store.folder/'cancel.json').exists()):return None
        self.stopping=True
        # Before Lua has run or reserved a game action, only recorded policy
        # holds need cleanup. Do not install more holds or observe an unheld,
        # unavailable member merely to cancel the failed admission.
        if self.data.get('reservations') or self.data.get('last') is not None or self.data.get('memory'):return None
        identity=self.data.get('identity') or {}
        live=self.rpc.call('buddy-actions.status',{});party=self.rpc.call('buddy-party.state',{})
        if (str(live.get('selfGuid'))!=self.gm_guid or identity.get('guid')!=self.gm_guid
                or live.get('sessionId')!=identity.get('sessionId') or party.get('sessionId')!=identity.get('sessionId')):
            raise ValueError('current GM task body required before pre-dispatch cleanup')
        errors=self.restore_holds()
        out=dict(memory=self.data['memory'],phase='cancelled',cancelled=True,cleanupComplete=not errors,
            done=False,success=False,error='policy_restore_incomplete' if errors else None,resumable=bool(errors))
        self.data.update(out);self.persist();return out
    def run(self):
        try:
            out=self.cancel_before_dispatch()
            if out is not None:return out
            admission=self.admission()
            if admission is not None and not admission['accepted']:return self.reject_admission(admission)
            try:self.install_holds()
            except HoldAdmissionError as error:
                if self.data.get('memory') or self.data.get('last') is not None or self.data.get('reservations') or self.data.get('holds'):raise
                return self.reject_admission(dict(accepted=False,error=str(error)))
            except Exception:
                # An explicit abort can arrive during partial installation.
                out=self.cancel_before_dispatch()
                if out is not None:return out
                raise
            while True:
                if (self.store.folder/'cancel.json').exists():self.stopping=True
                out=self.step()
                if out.get('done') or out.get('cancelled') and out.get('cleanupComplete'):
                    errors=self.restore_holds()
                    if errors:
                        out.update(done=False,success=False,cleanupComplete=False,error='policy_restore_incomplete')
                        self.data.update(done=False,success=False,cleanupComplete=False,error=out['error'],resumable=True);self.persist()
                    return out
                if out.get('error'):
                    # A blocked phase is resumable, not permission to unpause a
                    # half-transported party. Keep the hold until observed Lua
                    # cleanup or a resumed task reaches its terminal barrier.
                    self.data['resumable']=True;self.persist();return out
                self.sleep(.15)
        except Exception as error:
            self.data.update(error=str(error),phase='host_error',resumable=True)
            self.persist();raise


def bindings(root=ROOT):
    # These are the host's ordinary nonsecret worker identity records, not
    # account credentials, model prompts, or server-side records.
    folder=Path(root)/'data/converse'
    files=[folder/'status.json',*folder.glob('*/status.json')]
    result=[]
    for path in files:
        try:
            identity=json.loads(path.read_text()).get('character_identity',{})
            if not identity.get('guid') or not identity.get('name') or not identity.get('rpc_url'):continue
            task_rpc(identity['rpc_url'])
            result.append({k:identity[k] for k in ('guid','name','rpc_url')})
        except (OSError,ValueError,KeyError):continue
    return result



def inspect_clients(rpc_url,root=ROOT,*,rpc_factory=None,timeout=2,gm_guid=DEFAULT_GM_GUID):
    """Read configured public clients in parallel; never choose a party/task."""
    factory=rpc_factory or task_rpc
    configured=bindings(root)
    gm_guid=actor_guid(gm_guid)
    rows=[dict(guid=gm_guid,name='Lotharen' if gm_guid==DEFAULT_GM_GUID else 'GM '+gm_guid,rpc_url=rpc_url)]
    rows.extend(row for row in configured if row['rpc_url']!=rpc_url)
    def read(binding):
        row=dict(guid=str(binding['guid']),name=binding['name'],rpcUrl=binding['rpc_url'],errors=[],observations={})
        try:rpc=factory(binding['rpc_url'])
        except Exception as error:
            row['errors'].append(dict(method='client_binding',error=str(error)));return row
        for method,key in (('buddy-actions.status','actions'),('buddy-world.snapshot','world'),('buddy-party.state','party')):
            try:
                value=rpc.call(method,{},timeout=timeout)
                if key=='world':
                    value={k:value[k] for k in ('self','owner','nearbyPlayers','nearbyCreatures','visitRevision') if k in value}
                elif key=='actions':
                    value={k:value[k] for k in ('sessionId','selfGuid','position','following','moving','motionUnconfirmed','reason') if k in value}
                row['observations'][key]=value
            except Exception as error:row['errors'].append(dict(method=method,error=str(error)))
        observations=row['observations'];a=observations.get('actions',{});w=observations.get('world',{});party=observations.get('party',{})
        row['identityMatches']=str(a.get('selfGuid'))==row['guid']==str(w.get('self',{}).get('guid')) and bool(a.get('sessionId')) and a.get('sessionId')==party.get('sessionId')
        return row
    with concurrent.futures.ThreadPoolExecutor(max_workers=max(1,len(rows))) as pool:
        observed=list(pool.map(read,rows))
    return dict(observedAtUnixMs=int(time.time()*1000),gm=observed[0],bindings=observed[1:],
        semantics='Read-only public observations. Group membership belongs to each observed client; a groupless GM does not imply unavailable teammates. Errors are explicit and no recovery or game action was started.')


def task_faults(root,guid,sid,url):
    """Observe only this GM body's stopped, resumable task; never run cleanup."""
    if _target_guid(guid) in (None,'0') or not isinstance(sid,str) or not re.fullmatch(r'aw-[0-9]+',sid):return []
    try:
        writer=task_store(Path(root)/'data/gm-task-writers'/sid).load()
        if not writer or writer.get('active') is not True or not writer.get('stateDir'):return []
        store=task_store(Path(writer['stateDir']))
        data=store.load()
        if not data or store.held() or data.get('done') or not data.get('resumable') or not data.get('error'):return []
        identity=data.get('identity') or dict(sessionId=data.get('lastObservations',{}).get('gm',{}).get('sessionId'),guid=DEFAULT_GM_GUID,rpcUrl=url)
        if identity!=dict(sessionId=sid,guid=str(guid),rpcUrl=url):return []
        invocation=load_invocation(store)
        source=Path(invocation['policy'])
        source_error=None
        try:revision=hashlib.sha256(source.read_bytes()).hexdigest()
        except OSError as error:
            source_error=str(error);revision=hashlib.sha256(('source_unavailable:'+str(source)).encode()).hexdigest()
        signature=['gm_task',str(store.folder),data.get('phase'),data['error']]
        key=hashlib.sha256(json.dumps([sid,revision,signature],separators=(',',':')).encode()).hexdigest()
        return [dict(key=key,kind='gm_task',sessionId=sid,sourceRevision=revision,sourcePath=str(source),
            signature=signature,task=data.get('phase'),reason=data['error'],error=data['error'],field='resumable_task',
            goalId=data.get('goal',{}).get('id'),taskStateDir=str(store.folder),
            evidence=dict(phase=data.get('phase'),last=data.get('last'),sourceError=source_error,heldMembers=public_status(data)['heldMembers']))]
    except (OSError,ValueError,TypeError,KeyError,RuntimeError,runtime.Error):return []


def task_identity_matches(guid,sid,url,fault):
    """The same repair turn may edit/resume and then observe its bound task."""
    try:
        data=task_store(Path(fault['taskStateDir'])).load()
        identity=data.get('identity') or dict(sessionId=data.get('lastObservations',{}).get('gm',{}).get('sessionId'),guid=DEFAULT_GM_GUID,rpcUrl=url)
        return identity==dict(sessionId=sid,guid=str(guid),rpcUrl=url) and data.get('goal',{}).get('id')==fault.get('goalId')
    except (OSError,ValueError,TypeError,KeyError,runtime.Error):return False


def invocation_from_args(args):
    return dict(rpcUrl=args.rpc_url,goal=str(args.goal.absolute()),transport=str(args.transport.absolute()),
        policy=str(args.policy.absolute()),policyBinary=str(args.policy_binary.absolute()),**(dict(gmGuid=args.gm_guid) if getattr(args,'gm_guid',None) is not None else {}),**(dict(sessionId=args.session_id) if getattr(args,'session_id',None) else {}))


def load_invocation(store):
    try:return runtime.decoded(runtime.read_file(store.folder/'invocation.json',runtime.MAX_INPUT,True))
    except FileNotFoundError:
        # Compatibility with already-running tasks started before this metadata
        # existed. Interpret only our maintained run argv, never execute it.
        process=runtime.decoded(runtime.read_file(store.folder/'process.json',runtime.MAX_INPUT,True))
        argv=process['argv']
        if not isinstance(argv,list) or len(argv)<4 or argv[2]!=str(ROOT/'dev/gm-task') or argv[3]!='run':
            raise ValueError('maintained task invocation unavailable')
        options=dict(zip(argv[4::2],argv[5::2]))
        if len(argv[4:])%2 or options.get('--state-dir')!=str(store.folder):raise ValueError('task invocation does not match state')
        return dict(rpcUrl=options['--rpc-url'],goal=options['--goal'],transport=options['--transport'],policy=options['--policy'],policyBinary=options['--policy-binary'],**(dict(gmGuid=options['--gm-guid']) if '--gm-guid' in options else {}),**(dict(sessionId=options['--session-id']) if '--session-id' in options else {}))


def launch_task(store,invocation):
    for field in ('rpcUrl','goal','transport','policy','policyBinary'):
        if not isinstance(invocation.get(field),str) or not invocation[field] or '\0' in invocation[field]:raise ValueError('task invocation unavailable: '+field)
    task_rpc(invocation['rpcUrl'])
    child=[sys.executable,'-B',str(ROOT/'dev/gm-task'),'run','--state-dir',str(store.folder),
        '--goal',invocation['goal'],'--transport',invocation['transport'],'--rpc-url',invocation['rpcUrl'],
        '--policy',invocation['policy'],'--policy-binary',invocation['policyBinary']]
    if 'gmGuid' in invocation:child+=['--gm-guid',actor_guid(invocation['gmGuid'])]
    if 'sessionId' in invocation:
        if not isinstance(invocation['sessionId'],str) or not re.fullmatch(r'aw-[0-9]+',invocation['sessionId']):raise ValueError('explicit authenticated GM session required')
        child+=['--session-id',invocation['sessionId']]
    store.write('invocation.json',json.dumps(invocation).encode(),runtime.MAX_INPUT)
    with (store.folder/'task.log').open('ab',buffering=0) as log:
        process=subprocess.Popen(child,cwd=ROOT,stdin=subprocess.DEVNULL,stdout=log,stderr=log,start_new_session=True)
    store.write('process.json',json.dumps(dict(pid=process.pid,argv=child,startedAt=time.time())).encode(),runtime.MAX_INPUT)
    return dict(started=True,pid=process.pid,stateDir=str(store.folder),completion='not_yet_observed')


def request_cancel(state_dir):
    store=task_store(Path(state_dir).absolute())
    data=store.load()
    if data is None:raise ValueError('existing task state required for cancellation')
    store.write('cancel.json',b'{}\n')
    if store.held():return dict(cancelRequested=True,cleanup='running_task_will_observe',completion='not_yet_observed')
    if (data.get('done') or data.get('cancelled') and data.get('cleanupComplete')) and all(r.get('restored') for r in data.get('holds',{}).values()):
        return dict(cancelRequested=True,cleanup='already_terminal',completion='observed_terminal')
    # Resume the same Lua runner in cancellation mode; it reconciles the actual
    # roster and restores held policies before releasing the shared body writer.
    result=launch_task(store,load_invocation(store))
    return dict(result,cancelRequested=True,cleanup='cleanup_runner_started')


def request_resume(state_dir):
    store=task_store(Path(state_dir).absolute());data=store.load()
    if data is None:raise ValueError('existing task state required for resume')
    if store.held():return dict(started=False,stateDir=str(store.folder),completion='runner_already_active')
    if data.get('done') or data.get('cancelled') and data.get('cleanupComplete'):
        return dict(started=False,stateDir=str(store.folder),completion='already_terminal')
    return launch_task(store,load_invocation(store))


def public_status(data):
    return dict({k:data.get(k) for k in ('version','goal','phase','done','success','error','memory','last','lastObservations','restoreErrors','updatedAt','resumable','cancelled','cleanupComplete')},**{k:data[k] for k in ('outcome','admission') if k in data},heldMembers=[dict(guid=g,heldRevision=r.get('heldRevision'),restored=r.get('restored',False),followPaused=r.get('followPaused',False)) for g,r in data.get('holds',{}).items()])


PARTY_RPC_PORTS=range(8600,8640)


def _probe(url,method,timeout=.75):
    raw=json.dumps(dict(jsonrpc='2.0',id=1,method=method,params={})).encode()
    request=urllib.request.Request(url,raw,{'Content-Type':'application/json'})
    with urllib.request.urlopen(request,timeout=timeout) as reply:
        body=json.loads(reply.read(RPC_BYTES))
    if body.get('error') or not isinstance(body.get('result'),dict):raise ValueError('rpc_error')
    return body['result']


def discover_member_rpcs(candidates):
    """Map character GUID -> public RPC URL from each body's own reflection."""
    found={}
    for url in candidates:
        try:described=_probe(url,'session.describe')
        except (OSError,ValueError):continue
        guid=str(described.get('characterGuid') or '')
        if re.fullmatch(r'[1-9][0-9]{0,14}',guid) and guid not in found:found[guid]=url
    return found


def party_revive_goal(captain_rpc,rpcs,*,anchor_guid=None,destination=None,now=None):
    """Build the ordinary recovery goal from the captain's current observed party.

    Roster, names and RPC bindings come from live public observations; the
    anchor is a currently observed living member (leader first) unless an
    explicit destination is supplied. The shared Lua policy still re-verifies
    everything before each dependent command."""
    view=_probe(captain_rpc,'buddy-actions.encounter_observation',timeout=5)
    self_guid=str(view.get('selfGuid') or '')
    group=(view.get('party') or {}).get('group') or {}
    if group.get('known') is not True or group.get('inGroup') is not True:raise ValueError('captain_party_not_observed')
    names={str(m.get('guid')):m.get('name') for m in group.get('members') or [] if isinstance(m,dict)}
    players=view.get('players') or {}
    if self_guid not in names:names[self_guid]=(players.get(self_guid) or {}).get('name')
    members=[]
    for guid,name in sorted(names.items(),key=lambda kv:(kv[0]!=str(group.get('leaderGuid')),int(kv[0]))):
        if not isinstance(name,str) or not re.fullmatch(r'[A-Za-z]{2,12}',name):raise ValueError('party_member_name_unobserved:'+guid)
        row=dict(guid=guid,name=name)
        if guid in rpcs:row['rpcUrl']=rpcs[guid]
        members.append(row)
    if not any('rpcUrl' in m for m in members):raise ValueError('no_party_member_rpc_discovered')
    goal=dict(id='revive-party-'+str(int(now if now is not None else time.time())),members=members,
        clearanceYards=20,effectTimeoutSeconds=45,
        provenance=dict(kind='captain_party_revive',captainGuid=self_guid,groupGuid=str(group.get('groupGuid')),
            leaderGuid=str(group.get('leaderGuid')),observedVia=captain_rpc))
    if destination is not None:
        map_id,x,y,z=destination
        goal['destination']=dict(mapId=int(map_id),x=float(x),y=float(y),z=float(z),tolerance=20,label='explicit_party_revive_destination',
            provenance='explicit destination supplied to gm-task revive-party')
        return goal
    def alive(guid):
        url=rpcs.get(guid)
        if not url:return False
        try:own=(_probe(url,'buddy-actions.encounter_observation',timeout=5).get('players') or {}).get(guid) or {}
        except (OSError,ValueError):return False
        return own.get('present') is True and own.get('aliveKnown') is True and own.get('alive') is True and own.get('positionKnown') is True
    order=[anchor_guid] if anchor_guid else [m['guid'] for m in members]
    for guid in order:
        if str(guid) in names and alive(str(guid)):
            goal['player']=dict(guid=str(guid),name=names[str(guid)],tolerance=20)
            return goal
    raise ValueError('no_living_party_anchor_observed; pass --destination MAP,X,Y,Z')


def private_task_folder(root,gm_guid,task_id):
    base=actor_folder(root,gm_guid)/'gm-tasks'
    base.mkdir(mode=0o700,parents=True,exist_ok=True)
    os.chmod(base,0o700)
    folder=base/task_id
    folder.mkdir(mode=0o700)
    return folder


def add_consumables(args,*,player_rpc=None,bridge=None,execute=None):
    """Give the named player the kit behaviors/gm-consumables.lua picks for its class and level."""
    import gm_consumables
    name=actor_name(args.player_name)
    own={}
    if args.player_rpc or player_rpc:
        own=(player_rpc or task_rpc(args.player_rpc)).call('buddy-world.snapshot',{}).get('self',{})
    facts=gm_consumables.target_facts(own,args.class_id,args.level)
    source=args.consumables_policy.read_text()
    items=gm_consumables.select(bridge or task_bridge(args.policy_binary,ROOT/'modules'),source,facts['classId'],facts['level'])
    out=dict(player=name,target=facts,policy=str(args.consumables_policy),
        policySha256=hashlib.sha256(source.encode()).hexdigest(),items=items,gameEffectClaimed=False)
    if args.dry_run:return dict(out,dryRun=True)
    if execute is None:
        config=actor_config(json.loads(args.transport.read_text()),args.gm_guid);rpc=task_rpc(args.rpc_url)
        execute=lambda command:execute_command(rpc,config,command,expected_session=args.session_id)
    out['sent']=gm_consumables.give(execute,items,name)
    out['allCommandsWritten']=len(out['sent'])==len(items) and all(r['commandTransportWritten'] for r in out['sent'])
    out['next']="Inspect the player's own inventory; a written command is not proof the items arrived."
    return out


def main(argv=None):
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('command',choices=('inspect','bindings','source','execute','select','start','run','status','cancel','resume','revive-party','add_consumables'))
    parser.add_argument('--state-dir',type=Path);parser.add_argument('--goal',type=Path);parser.add_argument('--transport',type=Path)
    parser.add_argument('--rpc-url');parser.add_argument('--policy',type=Path,default=ROOT/'behaviors/gm-recovery.lua')
    parser.add_argument('--policy-binary',type=Path,default=ROOT/'data/bin/luapolicy')
    parser.add_argument('--gm-command');parser.add_argument('--select-guid');parser.add_argument('--session-id')
    parser.add_argument('--gm-guid',type=actor_guid,help='explicit authenticated issuing GM player GUID (default: the --rpc-url body, else the transport gmGuid)')
    parser.add_argument('--party-rpc',help='revive-party: any living or dead party member RPC, normally the captain')
    parser.add_argument('--member-rpc',action='append',default=[],help='revive-party: member RPC URL (repeatable); default probes local ports 8600-8639')
    parser.add_argument('--anchor-guid',help='revive-party: living member to regroup on (default: leader, then any living member)')
    parser.add_argument('--destination',help='revive-party: MAP,X,Y,Z instead of a living anchor')
    parser.add_argument('--consumables-policy',type=Path,default=ROOT/'behaviors/gm-consumables.lua')
    parser.add_argument('--player-name',help='add_consumables: exact character name of the player to give to')
    parser.add_argument('--player-rpc',help="add_consumables: the player's own public RPC, read for its class and level")
    parser.add_argument('--class-id',type=int,help='add_consumables: native class id when the player has no RPC')
    parser.add_argument('--level',type=int,help='add_consumables: level when the player has no RPC')
    parser.add_argument('--dry-run',action='store_true',help='add_consumables: print the chosen kit and send nothing')
    args=parser.parse_args(argv)
    if args.command!='add_consumables' and (args.dry_run or args.player_name or args.player_rpc or args.class_id is not None or args.level is not None):
        parser.error('--dry-run, --player-name, --player-rpc, --class-id and --level apply only to add_consumables')
    if args.command=='add_consumables':
        if not args.player_name or args.gm_command or args.select_guid:
            parser.error('add_consumables requires --player-name and no command or selection')
        if not args.dry_run and (not args.rpc_url or not args.transport or not args.session_id):
            parser.error('add_consumables requires --rpc-url, --transport and --session-id (or --dry-run)')
        print(json.dumps(add_consumables(args)));return 0
    if args.command in ('execute','select'):
        if not args.rpc_url or not args.transport or not args.session_id:
            parser.error('direct GM actions require --rpc-url, --transport and --session-id')
        if args.command=='execute' and not args.gm_command:parser.error('execute requires --gm-command')
        if args.command=='select' and (not args.select_guid or args.gm_command):
            parser.error('select requires --select-guid and no command')
        config=actor_config(json.loads(args.transport.read_text()),args.gm_guid)
        result=execute_command(task_rpc(args.rpc_url),config,args.gm_command,
            select_guid=args.select_guid,expected_session=args.session_id)
        print(json.dumps(result));return 0
    if args.command in ('inspect','revive-party') and args.rpc_url and args.gm_guid is None:
        # The GM is the authenticated body behind --rpc-url, not a fixed GUID.
        try:args.gm_guid=actor_guid(task_rpc(args.rpc_url).call('session.describe',{}).get('characterGuid'))
        except ValueError:pass
    if args.command=='inspect':
        if not args.rpc_url:parser.error('inspect requires --rpc-url')
        print(json.dumps(inspect_clients(args.rpc_url,**actor_options(args.gm_guid or DEFAULT_GM_GUID))));return 0
    if args.command=='revive-party':
        if not args.rpc_url or not args.party_rpc:parser.error('revive-party requires --rpc-url (GM body) and --party-rpc (captain)')
        gm_guid=args.gm_guid or DEFAULT_GM_GUID
        if args.transport is None:args.transport=actor_folder(ROOT,gm_guid)/'gm-transport.json'
        config=actor_config(json.loads(args.transport.read_text()),gm_guid)
        candidates=args.member_rpc or ['http://127.0.0.1:%d/rpc'%port for port in PARTY_RPC_PORTS]
        rpcs={g:u for g,u in discover_member_rpcs([args.party_rpc]+candidates).items() if g!=config['gmGuid']}
        destination=None
        if args.destination:
            parts=args.destination.split(',')
            if len(parts)!=4:parser.error('--destination must be MAP,X,Y,Z')
            destination=(int(parts[0]),*map(float,parts[1:]))
        goal=party_revive_goal(args.party_rpc,rpcs,anchor_guid=args.anchor_guid,destination=destination)
        folder=private_task_folder(ROOT,config['gmGuid'],goal['id'])
        args.goal=folder.parent/(goal['id']+'.goal.json')
        fd=os.open(args.goal,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
        with os.fdopen(fd,'w') as out:json.dump(goal,out,indent=2)
        args.gm_guid=config['gmGuid']
        with task_store(folder.absolute()) as store:
            invocation=invocation_from_args(args)
        started=launch_task(store,invocation)
        print(json.dumps(dict(started,goal=goal,goalFile=str(args.goal),
            status=[sys.executable,'-B',str(ROOT/'dev/gm-task'),'status','--state-dir',str(folder)],
            cancel=[sys.executable,'-B',str(ROOT/'dev/gm-task'),'cancel','--state-dir',str(folder)])));return 0
    if args.command=='bindings':print(json.dumps(dict(bindings=bindings())));return 0
    if args.command=='source':print(json.dumps(dict(source=str(args.policy),sha256=hashlib.sha256(args.policy.read_bytes()).hexdigest())));return 0
    if args.state_dir is None:parser.error('this command requires --state-dir')
    if args.command=='start':
        if not args.goal or not args.transport or not args.rpc_url:parser.error('start requires --goal, --transport and --rpc-url')
        with task_store(args.state_dir.absolute()) as store:
            invocation=invocation_from_args(args)
        # The child acquires the same exclusive task lock; release it first.
        print(json.dumps(launch_task(store,invocation)));return 0
    if args.command=='resume':
        print(json.dumps(request_resume(args.state_dir)));return 0
    if args.command=='cancel':
        print(json.dumps(request_cancel(args.state_dir)));return 0
    if args.command=='status':
        try:data=json.loads((args.state_dir/'state.json').read_text())
        except FileNotFoundError:
            process=json.loads((args.state_dir/'process.json').read_text());print(json.dumps(dict(phase='starting',done=False,process=process)));return 0
        print(json.dumps(public_status(data)));return 0
    if not args.goal or not args.transport or not args.rpc_url:parser.error('run requires --goal, --transport and --rpc-url')
    goal=json.loads(args.goal.read_text());config=actor_config(json.loads(args.transport.read_text()),args.gm_guid)
    with task_store(args.state_dir.absolute()) as store:
        # Older tasks may own holds despite a malformed goal. Their exact
        # stored goal must still reach the maintained cancellation path.
        if store.load() is None:goal_containers(goal)
        rpc=task_rpc(args.rpc_url);sid=rpc.call('buddy-actions.status',{}).get('sessionId')
        gm_guid=actor_guid(config.get('gmGuid',DEFAULT_GM_GUID))
        if args.session_id is not None and args.session_id!=sid:raise ValueError('task belongs to another GM body; inspect current session before task execution')
        host=Host(store,rpc,SessionTransport(rpc,config),task_bridge(args.policy_binary,ROOT/'modules'),goal,args.policy,ROOT/'behaviors/gm-recovery-hold.lua',**actor_options(gm_guid),**(dict(gm_name=config['gmName']) if 'gmName' in config else {}))
        identity=dict(sessionId=sid,guid=gm_guid,rpcUrl=args.rpc_url)
        prior=host.data.get('identity')
        if prior is not None and prior!=identity:raise ValueError('task belongs to another GM body; inspect before recovery')
        admission=host.admission(expected_session=sid)
        if admission is not None and not admission['accepted']:
            host.reject_admission(admission);print(json.dumps(public_status(host.data)));return 1
        with task_store(writer_folder(ROOT,sid,config).absolute()) as owner:
            owned=claim_writer(owner,store.folder)
            store.write('invocation.json',json.dumps(invocation_from_args(args)).encode(),runtime.MAX_INPUT)
            host.data['identity']=identity;host.persist()
            for sig in (signal.SIGTERM,signal.SIGINT):signal.signal(sig,lambda *_:setattr(host,'stopping',True))
            result=host.run()
            rejected_empty=(result.get('phase')=='not_admitted' and result.get('outcome')=='not_dispatched'
                and not host.data.get('memory') and host.data.get('last') is None
                and not host.data.get('reservations') and not host.data.get('holds')
                and owned.get('stateDir')==str(store.folder.absolute()))
            if result.get('done') or result.get('cancelled') and result.get('cleanupComplete') or rejected_empty:
                owned['active']=False;owner.save(owned)
            print(json.dumps(public_status(host.data)));return 0 if result.get('success') else 1
