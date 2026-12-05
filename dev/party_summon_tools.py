"""Mechanical fan-out of one explicit Lua ritual plan to configured clients.

No role election, ritual decision, timer or retry lives here. Each accepted Lua
receives its own current binding; partially delivered batches are read-only.
"""
import copy
import hashlib
import json
import re


def _hash(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


def _clients(tools, guids):
    from direct_tools import DirectTools, GM_ACTOR_GUID, require
    gm = tools._helper('gm_tasks')
    rows = tools.helpers.get('party_bindings', lambda: gm.bindings(tools.root))()
    factory = tools.helpers.get('party_rpc', gm.task_rpc)
    result = {}
    for guid in guids:
        require(isinstance(guid, str) and re.fullmatch(r'[1-9][0-9]{0,19}', guid)
                and guid != GM_ACTOR_GUID, 'configured_nonhuman_party_role_required')
        matches = {row['rpc_url'] for row in rows if str(row.get('guid')) == guid and row.get('rpc_url')}
        require(len(matches) == 1, 'unique_configured_party_binding_required')
        rpc = factory(next(iter(matches)))
        catalog = rpc.call('session.describe', {})
        require(isinstance(catalog, dict) and str(catalog.get('characterGuid')) == guid,
                'configured_party_body_mismatch')
        child = DirectTools(rpc, catalog.get('sessionId'), guid, None, tools.root,
            owner_allowed=tools.owner_allowed, cancelled=tools.cancelled,
            request_id=tools.request_id, helpers=tools.helpers, receipt_root=tools.receipt_root,
            max_bytes=tools.max_bytes)
        child._ordinary_binding('gameplay_command')
        result[guid] = child
    return result


def _observe(child):
    from direct_tools import require
    view = child._read('buddy-actions.encounter_observation', {})
    require(isinstance(view, dict) and view.get('sessionId') == child.session_id
            and str(view.get('selfGuid')) == child.self_guid
            and isinstance(view.get('visitId'), str) and view['visitId'].isdigit(),
            'current_party_visit_required')
    # No peer URLs, chat, bulk NPCs or arbitrary remote RPCs are exposed.
    result = {key: copy.deepcopy(view[key]) for key in
              ('sessionId', 'selfGuid', 'visitId', 'mapId', 'party', 'summoning', 'navigation') if key in view}
    players = view.get('players') or {}
    own = players.get(child.self_guid) if isinstance(players, dict) else None
    require(isinstance(own, dict) and str(own.get('guid')) == child.self_guid, 'current_party_self_player_required')
    result['selfPlayer'] = copy.deepcopy(own)
    objects = view.get('summoningObjects') or []
    require(isinstance(objects, list), 'summoning_object_view_required')
    result['summoningObjects'] = copy.deepcopy(objects[:32])
    result['summoningObjectsOmitted'] = max(0, len(objects) - 32)
    return result


def observe(tools, args):
    from direct_tools import require
    tools._authorise_owner()
    guids = args.get('guids')
    require(isinstance(guids, list) and 1 <= len(guids) <= 4 and all(isinstance(g, str) for g in guids) and len(set(guids)) == len(guids),
            'one_to_four_explicit_party_roles_required')
    children = _clients(tools, guids)
    return dict(participants=[_observe(children[g]) for g in guids], gameEffectClaimed=False)


def _binding(view):
    group = (view.get('party') or {}).get('group') or {}
    return (view.get('sessionId'), view.get('selfGuid'), view.get('visitId'), view.get('mapId'),
            group.get('known'), group.get('inGroup'), group.get('groupGuid'),
            sorted((str(m.get('guid')), m.get('online') is True) for m in group.get('members', [])))


def submit(tools, args):
    from direct_tools import require
    tools._authorise_owner()
    keys = ('warlockGuid', 'helperOneGuid', 'helperTwoGuid', 'recipientGuid')
    plan = {key: args.get(key) for key in ('id', 'groupGuid', *keys)}
    require(isinstance(plan['id'], str) and re.fullmatch(r'[A-Za-z0-9._:-]{1,80}', plan['id']),
            'explicit_party_task_id_required')
    require(isinstance(plan['groupGuid'], str) and re.fullmatch(r'[1-9][0-9]{0,19}', plan['groupGuid']),
            'explicit_party_group_required')
    guids = [plan[k] for k in keys]
    require(all(isinstance(g, str) for g in guids) and len(set(guids)) == 4,
            'four_distinct_explicit_roles_required')
    require(tools.self_guid == plan['warlockGuid'], 'only_current_warlock_role_submits_plan')
    require(isinstance(tools.request_id, str) and tools.request_id, 'host_request_identity_required')
    tools._catalog()
    runtime = tools._helper('task_runtime')
    # Shared only for conflicting delivery of this exact task ID, not a scheduler.
    folder = tools.root / 'data/converse/party-inputs' / _hash(plan['id'])
    with runtime.Store(folder) as store:
        record = store.load()
        if record is not None:
            require(record.get('plan') == plan, 'party_task_id_already_bound')
            return dict(record, historicalReceipt=True, deliveryOnly=True, gameEffectClaimed=False)
        children = _clients(tools, guids)
        require(children[tools.self_guid].session_id == tools.session_id, 'initiating_body_changed')
        views = {g: _observe(children[g]) for g in guids}
        for g, view in views.items():
            group = (view.get('party') or {}).get('group') or {}
            require(group.get('known') is True and group.get('inGroup') is True
                    and str(group.get('groupGuid')) == plan['groupGuid'], 'same_observed_party_required')
            online = {str(m.get('guid')) for m in group.get('members', []) if m.get('online') is True}
            require(set(guids) <= online, 'all_explicit_roles_online_required')
        record = dict(plan=plan, requestId=tools.request_id, initiator=dict(selfGuid=tools.self_guid, sessionId=tools.session_id),
            participants=[dict(selfGuid=g, sessionId=children[g].session_id, visitId=views[g]['visitId'], outcome='not_attempted') for g in guids], deliveryOnly=True)
        def save():
            try:
                store.save(record)
            except Exception as error:
                if any(row['outcome'] in ('delivered', 'transport_unconfirmed') for row in record['participants']):
                    tools._unknown('party_summon', dict(stateDir=str(folder), taskId=plan['id']), error)
                raise
        save()
        for g, row in zip(guids, record['participants']):
            child, view = children[g], views[g]
            row['outcome'] = 'reserved'
            save()  # Before the only possible delivery; crash means UNKNOWN.
            try:
                tools._authorise_owner()
                fresh = _observe(child)
                require(_binding(fresh) == _binding(view), 'party_observation_changed_before_delivery')
                value = dict(plan, task='party_summon', selfGuid=g,
                             sessionId=child.session_id, visitId=view['visitId'])
                row['outcome'] = 'transport_unconfirmed'
                save()
                result = child._ordinary_control('gameplay_command', {'value': value},
                                                  'party-summon:' + plan['id'])
                row.update(outcome='delivered', receipt=result)
                save()
            except Exception as error:
                # A pre-dispatch read failure is distinct; an entered child owns its
                # own durable UNKNOWN. Never replay or continue a partial batch.
                if row['outcome'] == 'reserved': row['outcome'] = 'not_dispatched'
                row['errorType'] = type(error).__name__
                save()
                break
        return dict(record, gameEffectClaimed=False)
