"""Run the connected mage's accepted Lua supply policy through installed RPCs.

These are the existing worker's configured client identities, not recipient,
rank, stock, quantity, timing or trade-completion choices.
"""
import copy
import hashlib
import importlib.machinery
import importlib.util
import re
import time
from pathlib import Path

ROOT=Path(__file__).resolve().parent.parent
_loader=importlib.machinery.SourceFileLoader('party_mana_runtime',str(ROOT/'dev/task-runtime'))
_spec=importlib.util.spec_from_loader(_loader.name,_loader)
runtime=importlib.util.module_from_spec(_spec)
_loader.exec_module(runtime)
import os as _os
# Party wiring comes from the environment so the worker runs for any party;
# the defaults are the original realm's party.
MIRA=int(_os.environ.get('MANA_SUPPLY_MAGE_PORT','8087'))
MIRA_GUID=int(_os.environ.get('MANA_SUPPLY_MAGE_GUID','4'))
OWNER_GUID=int(_os.environ.get('MANA_SUPPLY_OWNER_GUID','3'))
RECIPIENTS={int(a):int(b) for a,b in (r.split(':') for r in
    _os.environ.get('MANA_SUPPLY_RECIPIENTS','8086:1,8402:8').split(','))}
VALUE_BYTES=32*1024*1024


def _identity(view,guid):
    actions=view.get('actions',{})
    sid=actions.get('sessionId')
    if (not isinstance(sid,str) or not re.fullmatch(r'[A-Za-z0-9._-]{1,128}',sid)
            or str(actions.get('selfGuid'))!=str(guid)):
        raise runtime.Error('current_supply_body_required')
    return dict(sessionId=sid,characterGuid=str(guid))


def _catalog(rpc,port,identity):
    catalog=rpc(port,'session.describe',{})
    if (catalog.get('sessionId')!=identity['sessionId']
            or str(catalog.get('characterGuid'))!=identity['characterGuid']
            or not isinstance(catalog.get('methods'),list)
            or not isinstance(catalog.get('messages'),dict)):
        raise runtime.Error('current_installed_supply_catalog_required')
    return catalog


def _trade_state_revision(view,catalog,identity):
    """Hydrate only a reflected proto3 zero in this detached current state."""
    trade=view.get('trade')
    if isinstance(trade,dict) and 'revision' in trade:return
    methods=[row for row in catalog['methods'] if isinstance(row,dict) and row.get('name')=='buddy-trade.state']
    schema=catalog['messages'].get(methods[0].get('outputType'),{}) if len(methods)==1 else {}
    fields=[row for row in schema.get('fields',[]) if isinstance(row,dict) and row.get('name')=='revision']
    if (not isinstance(trade,dict) or trade.get('sessionId')!=identity['sessionId']
            or not isinstance(trade.get('phase'),str) or not trade['phase']
            or len(fields)!=1 or fields[0].get('kind')!='uint64'
            or any(fields[0].get(key) is not False for key in ('repeated','map','optional','required'))
            or fields[0].get('hasDefault',False) is not False or fields[0].get('oneof')):
        raise runtime.Error('current_reflected_trade_state_revision_required')
    trade['revision']='0' # Canonical protobuf JSON representation of uint64 zero.


def _trade_counter_zeros(trade,catalog,identity,method='buddy-trade.state'):
    # Omitted proto3 counters are zero only under this exact reflected State.
    if (not isinstance(trade,dict) or trade.get('sessionId')!=identity['sessionId']
            or not isinstance(trade.get('phase'),str) or not trade['phase']):return
    methods=[row for row in catalog['methods'] if isinstance(row,dict) and row.get('name')==method]
    schema=catalog['messages'].get(methods[0].get('outputType'),{}) if len(methods)==1 else {}
    for name in ('transportWrites','completedTrades'):
        fields=[row for row in schema.get('fields',[]) if isinstance(row,dict) and row.get('name')==name]
        if (name not in trade and len(fields)==1 and fields[0].get('kind')=='uint64'
                and all(fields[0].get(key) is False for key in ('repeated','map','optional','required'))
                and fields[0].get('hasDefault',False) is False and not fields[0].get('oneof')):
            trade[name]='0'


def _metadata(rpc,mage,observations):
    toolkit=mage.get('spell_toolkit')
    if toolkit is None:toolkit=rpc(MIRA,'buddy-actions.spell_toolkit',{})
    if (toolkit.get('sessionId')!=mage['actions']['sessionId']
            or str(toolkit.get('selfGuid'))!=str(MIRA_GUID)):
        raise runtime.Error('current_supply_spellbook_required')
    # Collect every projected creation entry. Lua owns family/rank/eligibility.
    entries={int(row['createdItemEntry']) for row in toolkit.get('spells',[])
        if isinstance(row,dict) and row.get('createdItemEntry')}
    for view in observations.values():
        entries.update(int(row['entry']) for bag in view.get('inventory',{}).get('inventoryBags',[])
            for row in bag.get('slots',[]) if isinstance(row,dict) and row.get('itemGuid') and row.get('entry'))
    entries=sorted(entries)
    rows={}
    for start in range(0,len(entries),6): # The existing lookup RPC admits six IDs.
        reply=rpc(MIRA,'buddy-trade.lookup_items',{'itemIds':entries[start:start+6]})
        if reply.get('sessionId')!=mage['actions']['sessionId']:
            raise runtime.Error('supply_template_body_changed')
        for row in reply.get('items',[]):
            if isinstance(row,dict) and row.get('itemId'):
                rows[str(int(row['itemId']))]=copy.deepcopy(row)
    return toolkit,rows


def _source(rpc,identity):
    view=rpc(MIRA,'session.policy_source',identity)
    source,revision,generation=view.get('source'),view.get('revision'),str(view.get('generation',''))
    limit=view.get('sourceLimitBytes',runtime.MAX_SOURCE)
    if (view.get('sessionId')!=identity['sessionId'] or str(view.get('characterGuid'))!=identity['characterGuid']
            or not isinstance(source,str) or not source or not re.fullmatch('[a-f0-9]{64}',str(revision))
            or hashlib.sha256(source.encode()).hexdigest()!=revision or not re.fullmatch('[1-9][0-9]*',generation)
            or type(limit) is not int or limit<=0 or len(source.encode())>limit):
        raise runtime.Error('current_accepted_supply_source_required')
    return source,dict(identity,revision=revision,generation=generation),limit


def _current_source(rpc,binding):
    identity={key:binding[key] for key in ('sessionId','characterGuid')}
    view=rpc(MIRA,'session.attach',identity)
    policy=view.get('policy',{})
    if (view.get('sessionId')!=binding['sessionId'] or str(view.get('characterGuid'))!=binding['characterGuid']
            or policy.get('revision')!=binding['revision'] or str(policy.get('generation'))!=binding['generation']):
        raise runtime.Error('supply_policy_changed_before_dispatch')


def _validate_action(action,catalog,identity):
    if (not isinstance(action,dict) or not isinstance(action.get('id'),str) or not action['id']
            or not isinstance(action.get('method'),str) or not isinstance(action.get('params'),dict)):
        raise runtime.Error('typed_supply_action_required')
    rows=[row for row in catalog['methods'] if row.get('name')==action['method']]
    if len(rows)!=1 or rows[0].get('effect') not in ('mutation','unspecified'):
        raise runtime.Error('supply_method_not_advertised')
    schema=catalog['messages'].get(rows[0].get('inputType'),{})
    fields={row['name']:row for row in schema.get('fields',[]) if isinstance(row,dict) and isinstance(row.get('name'),str)}
    params=action['params']
    if not fields or set(params)-set(fields) or params.get('sessionId')!=identity['sessionId']:
        raise runtime.Error('installed_supply_request_contract_required')
    if 'selfGuid' in params and str(params['selfGuid'])!=identity['characterGuid']:
        raise runtime.Error('supply_action_body_changed')
    for key,value in params.items():
        kind=fields[key].get('kind')
        if fields[key].get('repeated') or fields[key].get('map'):
            raise runtime.Error('unsupported_supply_request_shape')
        if kind=='string':valid=isinstance(value,str)
        elif kind in ('uint64','fixed64'):
            valid=isinstance(value,str) and re.fullmatch(r'0|[1-9][0-9]{0,19}',value) and int(value)<2**64
        elif kind in ('uint32','fixed32'):
            valid=type(value) in (int,float) and int(value)==value and 0<=value<2**32
        elif kind=='bool':valid=type(value) is bool
        else:valid=False
        if not valid:raise runtime.Error('installed_supply_field_type_required:'+key)


def _evaluate(rpc,observations,state,bridge,now_ms,query=None):
    mage=observations[MIRA];identity=_identity(mage,MIRA_GUID)
    source,binding,limit=_source(rpc,identity)
    views=copy.deepcopy({str(port):view for port,view in observations.items()})
    identities={MIRA:identity}
    for port,guid in RECIPIENTS.items():
        if port in observations:identities[port]=_identity(observations[port],guid)
    catalogs={str(port):_catalog(rpc,port,body) for port,body in identities.items()}
    for port,body in identities.items():
        _trade_state_revision(views[str(port)],catalogs[str(port)],body)
        _trade_counter_zeros(views[str(port)].get('trade'),catalogs[str(port)],body)
    toolkit,metadata=_metadata(rpc,mage,observations);views[str(MIRA)]['spell_toolkit']=toolkit
    wrapped=('local policy=(function()\n'+source+'\nend)()\nreturn {decide=function(input) '
        'if type(policy.mana_supply_plan)~="function" then return {available=false} end '
        'return {available=true,decision=policy.mana_supply_plan(input)} end}\n')
    evaluator=bridge or runtime.Bridge(ROOT/'data/bin/luapolicy',ROOT/'modules',
        source_bytes=max(limit,len(wrapped.encode())),value_bytes=VALUE_BYTES,execution_ms=1000)
    result=evaluator.evaluate(wrapped,dict(observations=views,metadata=metadata,
        catalogs={port:value['methods'] for port,value in catalogs.items()},
        catalogMessages={port:value['messages'] for port,value in catalogs.items()},
        bindings=dict(magePort=str(MIRA),mageGuid=str(MIRA_GUID),ownerGuid=str(OWNER_GUID),
            recipients=[dict(port=str(port),guid=str(guid)) for port,guid in RECIPIENTS.items()]),
        memory=copy.deepcopy(state.get('memory',{})),last=copy.deepcopy(state.get('last')),
        nowMs=time.monotonic()*1000 if now_ms is None else now_ms,query=query,request=copy.deepcopy(state.get('request'))))
    _current_source(rpc,binding)
    if not isinstance(result,dict) or result.get('available') is not True:
        raise runtime.Error('mana_supply_policy_export_unavailable')
    return result.get('decision'),binding,identities


def supply_space_pressure(rpc,observations,*,bridge=None):
    """Read the same Lua stock/capacity decision for the existing bag worker."""
    if MIRA not in observations:return {}
    try:
        decision,_,identities=_evaluate(rpc,observations,{},bridge,None,'space_pressure')
        pressure=decision.get('bagPressure') if isinstance(decision,dict) else None
        if (not isinstance(pressure,dict) or set(pressure)-{str(port) for port in identities}
                or any(type(value) is not bool for value in pressure.values())):
            raise runtime.Error('bounded_supply_space_decision_required')
        return pressure
    except (runtime.Error,OSError,ValueError,TypeError,KeyError):
        return {} # Unavailable policy never authorizes water-driven destruction.


class PersistenceUnconfirmed(runtime.Error):
    pass


class NotDispatched(runtime.Error):
    """Trusted caller signal ONLY before entering the selected client.call.

    Never derive this signal from a transport exception or server status.
    """
    def __init__(self,reason='supply_not_dispatched'):
        self.reason=reason if isinstance(reason,str) and re.fullmatch('[A-Za-z0-9_]{1,128}',reason) else 'supply_not_dispatched'
        super().__init__(self.reason)


def _not_dispatched(state,reason):
    state['last']=dict(id=state['last']['id'],outcome='not_dispatched',reason=reason)


def _create_item_refusal(error,port,method):
    # The public Actions CreateItem handler returns FailedPrecondition only
    # before castSupportLocked. Other methods/statuses carry no such proof.
    if not isinstance(error,runtime.RPCRejected) or method!='buddy-actions.create_item':return None
    data=error.data
    if (error.method!=method or error.url!=f'http://127.0.0.1:{port}/rpc' or error.code!=-32000
            or not isinstance(data,dict) or data.get('module')!='buddy-actions'
            or data.get('method')!='create_item' or data.get('grpc_status')!='FailedPrecondition'
            or not isinstance(data.get('grpc_message'),str)):
        return None
    return {key:copy.deepcopy(data[key]) for key in ('module','method','grpc_status','grpc_message')}


# These public WaterGift returns all precede sendGift. Nested dependency errors,
# generic FailedPrecondition and older private-handler messages prove nothing.
_GIFT_PREFLIGHT = {
    'FailedPrecondition': frozenset({
        'trading is disabled in independent mode',
        'trade session or revision changed',
        'trade or inventory operation already active',
        'current party and body visit required',
        'current stopped living party participants outside combat required',
        'party gift recipient outside observed trade range',
        'original whole carried stack or inventory revision changed',
        'party gift body, visit, lease or party changed',
    }),
    'InvalidArgument': frozenset({'exact party recipient, whole-stack terms and one source encoding required'}),
}

def _gift_admission_refusal(error,port,method):
    if not isinstance(error,runtime.RPCRejected) or method!='buddy-trade.water_gift':return None
    data=error.data
    if (error.method!=method or error.url!=f'http://127.0.0.1:{port}/rpc' or error.code!=-32000
            or not isinstance(data,dict) or data.get('module')!='buddy-trade'
            or data.get('method')!='water_gift' or not isinstance(data.get('grpc_status'),str)
            or not isinstance(data.get('grpc_message'),str)
            or data['grpc_message'] not in _GIFT_PREFLIGHT.get(data['grpc_status'],())):return None
    return {key:copy.deepcopy(data[key]) for key in ('module','method','grpc_status','grpc_message')}


def _persist(persist,state):
    if persist is None:return # Existing in-memory callers retain their API.
    try:
        if not callable(persist) or persist(copy.deepcopy(state)) is False:
            raise runtime.Error('supply_persistence_not_confirmed')
    except Exception as error:
        raise PersistenceUnconfirmed('supply_persistence_unconfirmed') from error


def maintain_supply(rpc,observations,state,*,bridge=None,now_ms=None,persist=None):
    """One Lua turn and at most one selected mutation.

    A persistent host supplies its existing atomic profile writer as persist.
    It receives a detached FULL state and must return only after durable save,
    or raise/return False. None keeps the older in-memory API; it provides no
    restart guarantee. The host owns matching-state load and its single writer.
    """
    previous=copy.deepcopy(state)
    reserved=False
    rpc_entered=False
    state.pop('spacePort',None)
    try:
        if MIRA not in observations:
            state['phase']='waiting_for_current_mage';return state['phase']
        decision,binding,identities=_evaluate(rpc,observations,state,bridge,now_ms)
        if (not isinstance(decision,dict) or not isinstance(decision.get('memory'),dict)
                or not isinstance(decision.get('phase'),str) or not re.fullmatch('[A-Za-z0-9_]{1,128}',decision['phase'])):
            raise runtime.Error('bounded_supply_decision_required')
        if decision.get('spacePort') is not None and decision['spacePort'] not in {str(port) for port in identities}:
            raise runtime.Error('supply_space_observed_client_required')
        action=decision.get('action')
        if action is not None:
            port=int(action.get('port',0))
            if port not in identities:raise runtime.Error('supply_action_observed_client_required')
            current=rpc(port,'buddy-actions.status',{})
            if current.get('sessionId')!=identities[port]['sessionId'] or str(current.get('selfGuid'))!=identities[port]['characterGuid']:
                raise runtime.Error('supply_body_changed_before_dispatch')
            # Read the INSTALLED schema again at the actual mutation boundary.
            catalog=_catalog(rpc,port,identities[port]);_validate_action(action,catalog,identities[port])
            _current_source(rpc,binding)
        proposed=copy.deepcopy(state)
        proposed['memory']=decision['memory']
        proposed['phase']=decision['phase'];proposed.pop('error',None)
        proposed.pop('spacePort',None)
        if decision.get('spacePort') is not None:proposed['spacePort']=decision['spacePort']
        if action is not None:
            proposed['last']=dict(id=action['id'],outcome='transport_unconfirmed')
            state.clear();state.update(proposed)
            reserved=True
            _persist(persist,state) # Durable reservation/uncertainty BEFORE RPC.
            _current_source(rpc,binding)
            current=rpc(port,'buddy-actions.status',{})
            if current.get('sessionId')!=identities[port]['sessionId'] or str(current.get('selfGuid'))!=identities[port]['characterGuid']:
                raise NotDispatched('supply_body_changed_before_dispatch')
            rpc_entered=True
            try:
                reply=rpc(int(action['port']),action['method'],action['params'])
            except runtime.RPCRejected as error:
                refusal=_create_item_refusal(error,port,action['method'])
                reason='create_item_failed_precondition'
                if refusal is None:
                    refusal=_gift_admission_refusal(error,port,action['method'])
                    reason='water_gift_admission_rejected'
                if refusal is None:raise
                settled=copy.deepcopy(state)
                settled['last']=dict(id=action['id'],outcome='not_dispatched',
                    reason=reason,rejection=refusal)
                settled['phase']='water_supply_not_dispatched'
                _persist(persist,settled) # Failed storage retains original UNKNOWN.
                state.clear();state.update(settled)
                return state['phase']
            if action['method']=='buddy-trade.water_gift':
                _trade_counter_zeros(reply,catalog,identities[port],action['method'])
            settled=copy.deepcopy(state)
            settled['last']=dict(id=action['id'],outcome='rpc_result',result=reply)
            _persist(persist,settled) # Never use an unpersisted reply next turn.
            state.clear();state.update(settled)
        else:
            _persist(persist,proposed)
            state.clear();state.update(proposed)
        return state['phase']
    except PersistenceUnconfirmed:
        if not reserved:
            state.clear();state.update(previous) # Do not drop prior custody.
        elif not rpc_entered:
            # Storage may contain the conservative pre-send reservation, but
            # this process knows it never invoked the selected physical call.
            _not_dispatched(state,'supply_reservation_not_persisted')
        state['error']='supply_persistence_unconfirmed'
        state['phase']='water_supply_persistence_unconfirmed'
        return state['phase']
    except NotDispatched as error:
        if reserved:_not_dispatched(state,error.reason)
        state['error']=error.reason;state['phase']='water_supply_not_dispatched'
        if reserved:
            try:_persist(persist,state)
            except PersistenceUnconfirmed:
                state['error']='supply_persistence_unconfirmed';state['phase']='water_supply_persistence_unconfirmed'
        return state['phase']
    except Exception as error:
        # Admission/schema failures above commit no proposal and send nothing.
        # A failed write keeps the Lua-issued private uncertainty, never replay.
        if reserved and not rpc_entered:_not_dispatched(state,'supply_admission_changed_before_dispatch')
        pending=state.get('memory',{}).get('pending',{});last=state.get('last',{})
        if (reserved and rpc_entered and pending.get('kind')=='gift' and pending.get('stage')=='receiver'
                and last.get('id')==pending.get('actionId') and last.get('outcome')=='transport_unconfirmed'):
            last['rpcError']=dict(type=type(error).__name__[:80],message=str(error)[:1024])
            rejected=error if isinstance(error,runtime.RPCRejected) else error.__cause__
            if (isinstance(rejected,runtime.RPCRejected) and rejected.method==action['method']
                    and rejected.url==f'http://127.0.0.1:{port}/rpc' and type(rejected.code) is int):
                last['rpcError']['code']=rejected.code
        state['error']=str(error);state['phase']='water_supply_rpc_unconfirmed' if (state.get('last') or {}).get('outcome')=='transport_unconfirmed' else 'water_supply_unavailable'
        if reserved:
            try:_persist(persist,state) # The failed-write outcome remains unknown.
            except PersistenceUnconfirmed:
                state['error']='supply_persistence_unconfirmed';state['phase']='water_supply_persistence_unconfirmed'
        return state['phase']
