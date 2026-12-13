"""Move the whole party to one spot with the ordered GM recovery task.

Generic replacement for the ad-hoc party-teleport runbook: no hard-coded
character names, GUIDs or ports. The party comes from a --party JSON file or
from public observations of the configured companions; the transport config and
policy are located the way dev/gm_tasks.py tools() does.

usage:
  party-tele --rpc-url GM_RPC --save [NAME]     remember NAME's spot (default:
                                                the observed party leader) as
                                                the restore point
  party-tele --rpc-url GM_RPC --restore         everyone revived, refilled and
                                                put back on the restore point
  party-tele --rpc-url GM_RPC --to NAME         everyone goes to NAME's current
                                                spot
  party-tele --rpc-url GM_RPC --map M X Y Z     everyone goes to explicit
                                                coordinates on map M
  party-tele --rpc-url GM_RPC --status          inspect the last task
  party-tele --rpc-url GM_RPC --cancel          cancel the last task (the Lua
                                                policy restores the original
                                                party and frees the GM)
  party-tele --party PARTY.json ...             the same commands with an
                                                explicit party file

The optional party file names the GM body and/or the members:

  {"gm": {"rpcUrl": "http://127.0.0.1:PORT/rpc"},
   "members": [{"guid": "91", "name": "Tank",
                "rpcUrl": "http://127.0.0.1:PORT/rpc"}, ...]}

Without --party, the GM is the authenticated body behind --rpc-url and the
party is read from the companions' public party observations; member RPCs are
resolved from the configured client bindings, then local port probes. Members
may omit rpcUrl (a human player without a client); such members cannot be
position-checked or combat-checked by this tool.

Instance destinations (the normal case: the party is inside a dungeon): a GM
that entered an instance map alone holds a private copy and the realm then
refuses every group summon. When at least one companion is observed on the
destination map, the goal marks it as an instance and the Lua policy joins the
GM to that member's copy first (leave, .instance unbind all, .appear at the
member) and only moves once the GM observes that member. Use --no-instance for
a plain move, or --instance to force the copy join.

Rules (unchanged from the live runbook): nobody in combat (the tool refuses);
X Y Z must be ground a companion was observed on; at least one companion must
stand on the destination map; send no other commands to the party while it
runs; success is the printed final positions, not the command being sent.
After arrival, re-issue your own go_to / wait_for_pull tasks: the move cancels
follow holds it placed but not your plan.
"""
import argparse
import json
import re
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'dev'))
import gm_tasks as gm

DEFAULT_TIMEOUT = 360
ARRIVAL_YARDS = 20
EFFECT_TIMEOUT_SECONDS = 60
GUID_RE = re.compile(r'[1-9][0-9]{0,14}')


class PartyTeleError(ValueError):
    """A refusal with a fact the run leader can act on."""


def member_identity(guid, name):
    guid = str(guid or '')
    if not GUID_RE.fullmatch(guid) or not isinstance(name, str) or not name or any(c.isspace() for c in name):
        raise PartyTeleError('member_identity_required: guid %r name %r' % (guid, name))
    return guid, name


def load_party_file(path):
    """Explicit party: {"gm": {"rpcUrl": ...}, "members": [...]} or a bare member list."""
    try:
        data = json.loads(Path(path).read_text())
    except OSError as error:
        raise PartyTeleError('party_file_unreadable: %s' % error)
    except ValueError as error:
        raise PartyTeleError('party_file_not_json: %s' % error)
    if isinstance(data, list):
        data = dict(members=data)
    if not isinstance(data, dict):
        raise PartyTeleError('party_file_object_or_members_array_required')
    members = []
    seen = set()
    for row in data.get('members') or []:
        if not isinstance(row, dict):
            raise PartyTeleError('party_member_must_be_an_object')
        guid, name = member_identity(row.get('guid'), row.get('name'))
        if guid in seen:
            raise PartyTeleError('duplicate_party_member_guid:' + guid)
        seen.add(guid)
        member = dict(guid=guid, name=name)
        rpc = row.get('rpcUrl')
        if rpc is not None:
            if not isinstance(rpc, str) or not rpc.startswith(('http://', 'https://')):
                raise PartyTeleError('member_rpc_url_must_be_http:' + name)
            member['rpcUrl'] = rpc
        members.append(member)
    gm_rpc = (data.get('gm') or {}).get('rpcUrl')
    if gm_rpc is not None and not isinstance(gm_rpc, str):
        raise PartyTeleError('gm_rpc_url_must_be_a_string')
    return dict(members=members, gm_rpc=gm_rpc)


def resolve_gm(rpc_url):
    """The GM is the authenticated body behind --rpc-url, not a fixed GUID."""
    if not rpc_url:
        raise PartyTeleError('gm_rpc_required: pass --rpc-url or --party with gm.rpcUrl')
    try:
        described = gm._probe(rpc_url, 'session.describe', timeout=5)
    except (OSError, ValueError) as error:
        raise PartyTeleError('gm_body_unreachable: %s' % error)
    guid = str(described.get('characterGuid') or '')
    if not GUID_RE.fullmatch(guid):
        raise PartyTeleError('gm_body_not_described: session.describe carried no characterGuid')
    return guid


def discover_party(gm_guid):
    """Party roster + member RPCs from public observations only.

    The roster is a companion's own party observation (the GM is normally
    outside the party); RPC bindings come from the configured client records,
    then local port probes.
    """
    rpc_by_guid = {}
    for row in gm.bindings(ROOT):
        guid = str(row.get('guid') or '')
        url = row.get('rpc_url')
        if guid and url and guid != str(gm_guid):
            rpc_by_guid[guid] = url
    group = None
    for guid, url in sorted(rpc_by_guid.items()):
        try:
            state = gm._probe(url, 'buddy-party.state', timeout=2)
        except (OSError, ValueError):
            continue
        party = state.get('group') or {}
        if party.get('known') is True and party.get('inGroup') is True:
            group = party
            break
    if group is None:
        raise PartyTeleError('no_party_observed: no companion reports a known party')
    members, missing = [], []
    for member in group.get('members') or []:
        if not isinstance(member, dict):
            raise PartyTeleError('party_member_must_be_an_object')
        guid, name = member_identity(member.get('guid'), member.get('name'))
        if guid == str(gm_guid):
            raise PartyTeleError('gm_already_in_party:' + name + '; cancel the running task first')
        url = rpc_by_guid.get(guid)
        if url is None:
            missing.append((guid, name))
        else:
            members.append(dict(guid=guid, name=name, rpcUrl=url))
    if missing:
        found = gm.discover_member_rpcs(['http://127.0.0.1:%d/rpc' % port for port in gm.PARTY_RPC_PORTS])
        for guid, name in missing:
            url = found.get(guid)
            if url is None:
                raise PartyTeleError('member_rpc_unresolved:' + name)
            members.append(dict(guid=guid, name=name, rpcUrl=url))
    return members, group


def read_body(rpc_url):
    """One body's public snapshot facts: position, life and combat state."""
    snap = gm._probe(rpc_url, 'buddy-world.snapshot', timeout=2)
    me = snap.get('self') or {}
    return dict(
        present=me.get('present') is True,
        mapKnown=me.get('mapKnown') is True,
        mapId=me.get('mapId'),
        x=me.get('x'), y=me.get('y'), z=me.get('z'),
        positionKnown=me.get('positionKnown') is True,
        aliveKnown=me.get('aliveKnown') is True,
        alive=me.get('alive') is True,
        inCombat=me.get('unitFlagsKnown') is True and bool((me.get('unitFlags') or 0) & 0x80000),
    )


def read_bodies(members):
    """Public snapshot facts per member; 'failed' when a bound client is unreachable."""
    bodies = {}
    for member in members:
        url = member.get('rpcUrl')
        if url:
            try:
                bodies[str(member['guid'])] = read_body(url)
            except (OSError, ValueError):
                bodies[str(member['guid'])] = 'failed'
    return bodies


def member_named(members, name):
    matches = [m for m in members if m['name'] == name]
    if not matches:
        raise PartyTeleError('no such member: %s (known: %s)' % (name, ', '.join(m['name'] for m in members)))
    return matches[0]


def save_anchor(members, group, bodies, name):
    """The member whose observed spot becomes the restore point."""
    if name:
        member = member_named(members, name)
    else:
        leader = str((group or {}).get('leaderGuid') or '')
        member = next((m for m in members if m['guid'] == leader), members[0])
    body = bodies.get(member['guid'])
    if not isinstance(body, dict) or not body['positionKnown']:
        raise PartyTeleError('anchor_position_unavailable:' + member['name'])
    return member, body


def save_restore_point(path, position, source):
    if not (isinstance(position.get('mapId'), int)
            and all(isinstance(position.get(k), (int, float)) for k in ('x', 'y', 'z'))):
        raise PartyTeleError('restore_point_requires_observed_position')
    point = dict(mapId=position['mapId'], x=position['x'], y=position['y'], z=position['z'],
                 savedAt=time.strftime('%d %b %T'), source=source)
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(point, indent=1))
    return point


def load_restore_point(path):
    try:
        point = json.loads(Path(path).read_text())
    except FileNotFoundError:
        raise PartyTeleError('no restore point; run party-tele --save at a cleared spot first')
    except ValueError as error:
        raise PartyTeleError('restore_point_not_json: %s' % error)
    for key in ('mapId', 'x', 'y', 'z'):
        if key not in point:
            raise PartyTeleError('restore_point_incomplete_missing:' + key)
    return point


def member_on_destination_map(bodies, map_id):
    return any(isinstance(body, dict) and body.get('positionKnown') and body.get('mapId') == map_id
               for body in bodies.values())


def build_goal(task_id, members, destination, *, clearance, instance):
    goal = dict(id=task_id,
                members=[{k: m[k] for k in ('guid', 'name', 'rpcUrl') if k in m} for m in members],
                destination=dict(destination, instance=bool(instance)),
                clearanceYards=clearance, effectTimeoutSeconds=EFFECT_TIMEOUT_SECONDS,
                provenance=dict(kind='owner_directed_gm_transport_for_pathing',
                                humanRequest='owner-directed party teleport via dev/party-tele'))
    gm.goal_containers(goal)
    return goal


def task_layout(gm_guid, state_dir=None):
    """State root, transport config and policy located the way gm_tasks.tools() does."""
    tools = gm.tools(ROOT, gm_guid, '', gm_guid=gm_guid)
    if tools is None:
        raise PartyTeleError('gm_tool_location_unavailable')
    transport = Path(tools['transportConfig'])
    if not transport.is_file():
        raise PartyTeleError('gm_transport_config_missing:' + str(transport))
    policy = Path(tools['policy'])
    binary = ROOT / 'data/bin/luapolicy'
    if not binary.is_file():
        raise PartyTeleError('luapolicy_binary_missing; build it: go build -o data/bin/luapolicy ./cmd/luapolicy')
    root = Path(state_dir) if state_dir else gm.actor_folder(ROOT, gm_guid) / 'party-tele'
    return dict(root=root, transport=transport, policy=policy, binary=binary)


def latest_task_dir(root):
    folders = sorted(Path(root).glob('task-*'))
    return folders[-1] if folders else None


def run_task_command(layout, gm_guid, gm_rpc, goal_file, task_dir):
    command = ['python3', '-B', str(ROOT / 'dev/gm-task')]
    if gm_guid != gm.DEFAULT_GM_GUID:
        command += ['--gm-guid', gm_guid]
    command += ['--policy', str(layout['policy']),
                'run', '--rpc-url', gm_rpc, '--goal', str(goal_file),
                '--state-dir', str(task_dir), '--transport', str(layout['transport'])]
    return command


def delegate_status(gm_command, root, timeout=120):
    task_dir = latest_task_dir(root)
    if task_dir is None:
        raise PartyTeleError('no task yet under ' + str(root))
    result = subprocess.run(['python3', '-B', str(ROOT / 'dev/gm-task'), gm_command,
                             '--state-dir', str(task_dir)], capture_output=True, text=True, timeout=timeout)
    print((result.stdout + result.stderr)[-1500:])
    return result.returncode


def main(argv=None):
    parser = argparse.ArgumentParser(prog='party-tele', description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--party', type=Path, help='explicit party JSON file (gm rpcUrl and/or members)')
    parser.add_argument('--rpc-url', help='the GM body RPC (default: --party gm.rpcUrl)')
    parser.add_argument('--save', nargs='?', const='', default=None, metavar='NAME',
                        help='save the restore point: NAME\'s observed spot, default the party leader')
    parser.add_argument('--restore', action='store_true', help='move everyone to the saved restore point')
    parser.add_argument('--to', metavar='NAME', help='move everyone to NAME\'s current spot')
    parser.add_argument('--map', type=int, help='map for X Y Z coordinates')
    parser.add_argument('--label', default=None, help='label for an X Y Z destination')
    parser.add_argument('--clearance', type=float,
                        help='refuse if a hostile is this close to the spot (default 20 for X Y Z, 0 for --to/--restore)')
    parser.add_argument('--instance', action='store_true', help='force instance copy-join handling')
    parser.add_argument('--no-instance', action='store_true', help='plain move; never join a member copy')
    parser.add_argument('--state-dir', type=Path, help='state root for task folders and the restore point')
    parser.add_argument('--status', action='store_true', help='print the last task status')
    parser.add_argument('--cancel', action='store_true', help='cancel the last task and restore the party')
    parser.add_argument('--timeout', type=int, default=DEFAULT_TIMEOUT, help='task run timeout in seconds')
    parser.add_argument('xyz', nargs='*', type=float, help='explicit destination X Y Z')
    args = parser.parse_args(argv)

    modes = [bool(args.save is not None), args.restore, bool(args.to), len(args.xyz) == 3, args.status, args.cancel]
    if sum(modes) != 1:
        parser.error('give exactly one of --save [NAME], --restore, --to NAME, X Y Z, --status or --cancel')
    if args.instance and args.no_instance:
        parser.error('--instance and --no-instance contradict')
    if len(args.xyz) not in (0, 3):
        parser.error('X Y Z takes exactly three coordinates')

    party = load_party_file(args.party) if args.party else dict(members=[], gm_rpc=None)
    members = party['members']
    group = None
    gm_guid = None
    if args.status or args.cancel:
        if args.state_dir:
            return delegate_status('cancel' if args.cancel else 'status', args.state_dir)
        gm_guid = resolve_gm(args.rpc_url or party['gm_rpc'])
        layout = task_layout(gm_guid, args.state_dir)
        return delegate_status('cancel' if args.cancel else 'status', layout['root'])

    gm_guid = resolve_gm(args.rpc_url or party['gm_rpc'])
    if not members:
        members, group = discover_party(gm_guid)
    if not members:
        raise PartyTeleError('party_empty: the observed party has no members')
    bodies = read_bodies(members)
    layout = task_layout(gm_guid, args.state_dir)
    root = layout['root']
    root.mkdir(parents=True, exist_ok=True)
    restore_path = root / 'restore-point.json'

    if args.save is not None:
        member, body = save_anchor(members, group, bodies, args.save or None)
        point = save_restore_point(restore_path, body, 'observed pose of ' + member['name'])
        print('restore point saved', point)
        return 0

    for member in members:
        body = bodies.get(member['guid'])
        if body is None:
            continue  # no client binding: cannot be checked here
        if not isinstance(body, dict):
            raise PartyTeleError('member_unreachable:' + member['name'] + '; combat state unknown, not moving anyone')
        if body['inCombat']:
            raise PartyTeleError('%s is in combat; not moving anyone' % member['name'])

    if args.restore:
        point = load_restore_point(restore_path)
        destination = dict(mapId=point['mapId'], x=point['x'], y=point['y'], z=point['z'],
                           tolerance=7, label='restore_point',
                           provenance='restore point saved %s (%s)' % (point.get('savedAt', '?'), point.get('source', '?')))
    elif args.to:
        member = member_named(members, args.to)
        body = bodies.get(member['guid'])
        if not isinstance(body, dict) or not body['positionKnown']:
            raise PartyTeleError('anchor_position_unavailable:' + args.to)
        destination = dict(mapId=body['mapId'], x=body['x'], y=body['y'], z=body['z'],
                           tolerance=7, label='at_' + args.to,
                           provenance='current observed pose of ' + args.to)
    else:
        if args.map is None:
            parser.error('X Y Z requires --map MAP')
        destination = dict(mapId=args.map, x=args.xyz[0], y=args.xyz[1], z=args.xyz[2],
                           tolerance=7, label=args.label or 'explicit_coordinates',
                           provenance='explicit coordinates supplied to dev/party-tele')

    instance = True if args.instance else False if args.no_instance else None
    if instance is None:
        if not member_on_destination_map(bodies, destination['mapId']):
            raise PartyTeleError('no_companion_on_destination_map:%d; get one inside first, then rerun '
                                 '(or pass --no-instance for a plain move)' % destination['mapId'])
        instance = True
    clearance = args.clearance if args.clearance is not None else (20 if not args.to and not args.restore else 0)

    task_id = time.strftime('party-tele-%m%d-%H%M%S')
    goal = build_goal(task_id, members, destination, clearance=clearance, instance=instance)
    goal_file = root / (task_id + '.json')
    task_dir = root / ('task-' + task_id)
    goal_file.write_text(json.dumps(goal, indent=1))
    print(time.strftime('%T'), 'destination', goal['destination'], 'members', len(goal['members']), flush=True)

    command = run_task_command(layout, gm_guid, args.rpc_url or party['gm_rpc'], goal_file, task_dir)
    try:
        result = subprocess.run(command, capture_output=True, text=True, timeout=args.timeout, cwd=str(ROOT))
        tail = (result.stdout + result.stderr)[-1200:]
        returncode = result.returncode
    except subprocess.TimeoutExpired:
        tail = 'TIMEOUT: task still owns the GM; run party-tele --status, then --cancel if stuck'
        returncode = 124
    try:
        state = json.loads((task_dir / 'state.json').read_text())
        print('task done', state.get('done'), 'error', state.get('error'),
              'stage', (state.get('memory') or {}).get('stage'), 'cancelled', state.get('cancelled'))
    except (OSError, ValueError):
        state = {}
        print('no state file yet')
    if state.get('error') and not state.get('done'):
        if 'destination_' in str(state.get('error')):
            print('REFUSED near the landing spot; last observed threats:')
            for threat in (state.get('lastObservations') or {}).get('threats') or []:
                if 'x' in threat and threat.get('alive') is not False:
                    print('  ', threat.get('entry'), round(threat['x']), round(threat['y']), round(threat['z']))
            print('Pick a spot farther from them, wait for a patrol to pass, or lower --clearance.')
        subprocess.run(['python3', '-B', str(ROOT / 'dev/gm-task'), 'cancel', '--state-dir', str(task_dir)],
                       capture_output=True, text=True, timeout=120)
        time.sleep(12)
        print('task cancelled and GM freed')
    else:
        print(tail[-300:])

    after = {}
    for member in members:
        url = member.get('rpcUrl')
        if not url:
            after[member['guid']] = ('unverified', None)
        else:
            try:
                after[member['guid']] = ('observed', read_body(url))
            except (OSError, ValueError):
                after[member['guid']] = ('failed', None)
    positions, unverified, unreachable = {}, [], []
    for member in members:
        status, body = after[member['guid']]
        if status == 'unverified':
            positions[member['name']] = 'unverified'
            unverified.append(member['name'])
        elif status != 'observed' or not (body or {}).get('positionKnown'):
            positions[member['name']] = 'unreachable'
            unreachable.append(member['name'])
        else:
            positions[member['name']] = (body['mapId'], round(body['x'] or 0, 1),
                                         round(body['y'] or 0, 1), round(body['z'] or 0, 1))
    print(time.strftime('%T'), 'after', positions)
    arrived = all(isinstance(row, tuple) and row[0] == destination['mapId']
                  and abs(row[1] - destination['x']) + abs(row[2] - destination['y']) < ARRIVAL_YARDS
                  for row in positions.values())
    notes = []
    if unverified:
        notes.append('unverified:' + ','.join(unverified))
    if unreachable:
        notes.append('unreachable:' + ','.join(unreachable))
    print('RESULT', 'ALL_ARRIVED' if arrived else 'NOT_ALL_ARRIVED', *notes)
    return 0 if arrived and not unreachable else 1


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except PartyTeleError as error:
        print('REFUSED:', error)
        raise SystemExit(2)