#!/usr/bin/env python3
"""Owner-triggered recovery at an explicitly saved in-instance point.

Run with --host-root selecting the existing installed GM helpers. `anchor` saves
Joel's living observed point; `recover` uses it. `watch` handles only fresh Joel
whispers `wb anchor`, `wb recover`, and `wb recovery status`. It never infers a
command, edits policy/checkpoints, changes the party, or resets an instance.
"""
import argparse
import fcntl
import json
import math
import os
from pathlib import Path
import sys
import time
import uuid

NAMES = {'3': 'Joel', '1': 'Arlen', '4': 'Mira', '5': 'Rook', '8': 'Nixwick'}
PORTS = {'87': 8090, '1': 8086, '4': 8087, '5': 8088, '8': 8402}


class RecoveryOriginRefusal(ValueError):
    """A positively observed displaced/ongoing GM origin, before a recovery cast."""


def require_origin(value, message):
    if not value:
        raise RecoveryOriginRefusal(message)


def require(value, message):
    if not value:
        raise ValueError(message)


def save(path, value):
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    temporary = path.with_name('.' + path.name + '-' + uuid.uuid4().hex)
    try:
        with temporary.open('x') as stream:
            json.dump(value, stream, allow_nan=False, indent=2)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        temporary.unlink(missing_ok=True)


def point(row, observed=False):
    require(row.get('mapKnown') and row.get('positionKnown' if observed else 'known'), 'Position not known')
    require(not row.get('positionInferred'), 'Inferred owner point cannot replace the saved point')
    values = [row.get(k) for k in ('x', 'y', 'z')]
    require(all(type(v) in (int, float) and math.isfinite(v) for v in values), 'Finite position required')
    return dict(mapId=int(row.get('mapId', 0)), **dict(zip(('x', 'y', 'z'), values)))


def close(a, b, distance=7):
    return a.get('mapId') == b.get('mapId') and math.dist([a[k] for k in ('x','y','z')], [b[k] for k in ('x','y','z')]) <= distance


def player(world, guid):
    return next((p for p in [world.get('self') or {}, world.get('owner') or {}, *world.get('nearbyPlayers', [])]
                 if str(p.get('guid')) == guid and p.get('present')), {})


def owner_whisper(row):
    return row.get('channel') in (7, 'WHISPER') and str(row.get('senderGuid')) == '3' and str(row.get('receiverGuid', '0')) in ('0', '3', '87') and not row.get('self')


class Recovery:
    def __init__(self, root, folder):
        self.root, self.folder = Path(root).resolve(), Path(folder).resolve()
        self.folder.mkdir(mode=0o700, parents=True, exist_ok=True)
        sys.path.insert(0, str(self.root / 'dev'))
        import gm_tasks
        self.gm = gm_tasks
        self.rpcs = {g: gm_tasks.task_rpc(f'http://127.0.0.1:{p}/rpc') for g, p in PORTS.items()}
        self.rpc = self.rpcs['87']
        self.config = json.loads(Path(gm_tasks.tools(self.root, 87, self.rpc.url)['transportConfig']).read_text())
        self.receipt = None
        self.lease = None
        self.chat = None
        self.origin_required = False

    def frame(self, guid='87'):
        rpc = self.rpcs[guid]
        a = rpc.call('buddy-actions.status', {})
        w = rpc.call('buddy-world.snapshot', {})
        require(str(a.get('selfGuid')) == guid == str(w.get('self', {}).get('guid')) and w['self'].get('present'), 'Current body required: ' + guid)
        require(a.get('sessionId') and int(w.get('visitRevision', 0)) > 0, 'Current session/visit required')
        return a, w

    def anchor(self):
        require(not (self.folder/'pending.json').exists(), 'An earlier recovery is pending; its original anchor stays intact')
        a, w = self.frame()
        owner = player(w, '3')
        require(owner.get('aliveKnown') and owner.get('alive'), 'Save the recovery point while Joel is alive; the old point stays intact')
        p = point(owner, True)
        require(p['mapId'] == w['self'].get('mapId'), 'Owner must be observed in the GM current scene')
        record = dict(at=time.time(), ownerGuid='3', gmSession=a['sessionId'], gmVisit=w['visitRevision'], position=p,
                      ownerPositionRevision=owner.get('positionRevision'))
        save(self.folder / 'anchor.json', record)
        return 'Recovery point saved. Use wb recover after a wipe; do not release if you can avoid it.'

    def validate_anchor(self):
        anchor = json.loads((self.folder / 'anchor.json').read_text())
        a, w = self.frame()
        require(a['sessionId'] == anchor['gmSession'] and w['visitRevision'] == anchor['gmVisit']
                and w['self'].get('mapId') == anchor['position']['mapId'],
                'GM changed body or instance visit. Save a new point beside living Joel; the old point is preserved')
        require(w['self'].get('aliveKnown') and w['self'].get('alive'), 'Lotharen must be alive')
        return anchor, a, w

    def persist(self):
        save(self.folder / 'requests' / (self.receipt['id'] + '.json'), self.receipt)

    def once(self, label, action):
        if label in self.receipt['steps']:
            old = self.receipt['steps'][label]
            require(old.get('phase') == 'returned', 'Previous operation retained; no repeated write: ' + label)
            return old['receipt']
        row = self.receipt['steps'][label] = dict(phase='entered', at=time.time())
        self.persist()
        try:
            result = action()
        except BaseException as error:
            row.update(phase='unknown_or_rejected', error=str(error))
            if hasattr(error, 'gm_receipt'):
                row['receipt'] = error.gm_receipt
            self.persist()
            raise
        row.update(phase='returned', receipt=result)
        self.persist()
        return result

    def feedback(self, args, latest_baseline=False, deadline=None):
        p = dict(afterSequence=args['after_sequence'], limit=args['limit'])
        if not latest_baseline:
            p['sessionId'] = self.chat
        result = self.rpc.call('buddy-chat.poll', p)
        if latest_baseline:
            self.chat = result['sessionId']
        require(result.get('sessionId') == self.chat, 'GM chat session changed')
        return result

    def lease_call(self, token=None, release=False):
        # Keep saved tokens with the RPC that issued them.
        kind = self.receipt.get('leaseType', 'interaction')
        require(kind in ('movement', 'interaction'), 'Unknown original lease type')
        if kind == 'movement':
            args = dict(sessionId=self.receipt['gmSession'], selfGuid='87',
                        owner='wipe-recovery:' + self.receipt['id'])
        else:
            args = dict(owner=self.receipt.get('leaseOwner', 'exploration'))
        if token is not None:
            args['token'] = token
        if not release:
            args['leaseMs'] = 30000
        method = ('release_' if release else 'acquire_') + kind
        return self.rpc.call('buddy-actions.' + method, args)

    def guard(self):
        anchor, a, w = self.validate_anchor()
        if self.origin_required:
            require(not a.get('motionUnconfirmed'), 'GM movement must settle at the saved point; transport remains unconfirmed')
            require_origin(close(point(w['self'], True), anchor['position'], 1), 'GM physical origin changed; no cast from an unverified point')
            # The finite recovery interaction holds the physical casting origin.
            require_origin(not (a.get('moving') or a.get('traveling')),
                    'GM movement must settle at the saved point')
            pose = a.get('position') or {}
            if pose.get('estimated'):
                require_origin(close(point(pose), anchor['position'], 1), 'GM written movement left the saved point')
        if self.lease:
            self.lease_call(self.lease)
        return anchor

    def command(self, label, text, select=None, wait_feedback=True):
        r = self.once(label, lambda: self.gm.execute_command(self.rpc, self.config, text, root=self.root,
            expected_session=self.receipt['gmSession'], select_guid=select,
            feedback_reader=self.feedback if wait_feedback else None, final_authorise=self.guard))
        require(r.get('commandTransportWritten') is True, 'Command was not dispatched: ' + str(r.get('completion')))
        return r

    def wait(self, read, description, seconds=20):
        end = time.monotonic() + seconds
        while True:
            if self.lease:
                self.guard()
            result = read()
            if result:
                return result
            require(time.monotonic() < end, description + '; receipt retained, no automatic retry')
            time.sleep(.25)

    def located(self, guid, anchor):
        a, w = self.frame()
        p = player(w, guid)
        if not p or not p.get('aliveKnown') or not p.get('alive'):
            return False
        try:
            if not close(point(p, True), anchor['position']):
                return False
        except ValueError:
            return False
        if guid != '3':
            other_a, other_w = self.frame(guid)
            own = other_w['self']
            if not own.get('aliveKnown') or not own.get('alive') or not close(point(own, True), anchor['position']):
                return False
            # Seeing the same GM here from the recipient proves receiving scene,
            # unlike map/XYZ or a transport acknowledgement alone.
            gm = player(other_w, '87')
            if not gm:
                # The GM may be invisible; actual Joel visibility is independent.
                gm = player(other_w, '3')
            if not gm:
                gm = next((peer for g in NAMES if g != guid for peer in [player(other_w, g)]
                           if peer.get('aliveKnown') and peer.get('alive') and player(w, g).get('present')
                           and close(point(peer, True), anchor['position'])), {})
            if not gm or not close(point(gm, True), anchor['position']):
                return False
        return dict(guid=guid, position=point(p, True), revision=p.get('positionRevision'), alive=True)

    def groups(self):
        result = {}
        for guid in ('1', '4', '5', '8'):
            try:
                a, w = self.frame(guid)
                p = self.rpcs[guid].call('buddy-party.state', {})
                require(p.get('sessionId') == a['sessionId'], 'Party body changed')
                g = p.get('group') or {}
                result[guid] = dict(known=g.get('known', False), inGroup=g.get('inGroup', False), groupGuid=g.get('groupGuid'), leaderGuid=g.get('leaderGuid'),
                    members=sorted([str(r['guid']), r['name']] for r in g.get('members', [])))
            except Exception:
                result[guid] = dict(known=False)
        return result

    def dead_target(self, guid, name, w):
        row = player(w, guid)
        if guid == '3':
            require(row.get('aliveKnown') and not row.get('alive'), name + ': current death not known')
            own = row
        else:
            own_a, own_w = self.frame(guid)
            own = own_w['self']
            require(own.get('aliveKnown') and not own.get('alive'), name + ': own current life is not dead; no resurrection guessed')
            offer = (own_a.get('recovery') or {}).get('resurrectionOffer') or {}
            if offer.get('revision') and str(offer.get('deathEpoch')) == str((own_a.get('recovery') or {}).get('deathEpoch')):
                return None  # Observe the original offer; never replace it.
            self.receipt.setdefault('deathEvidence', {})[guid] = dict(sessionId=own_a['sessionId'], visit=own_w['visitRevision'], deathEpoch=(own_a.get('recovery')or{}).get('deathEpoch'))
            self.persist()
        corpses = [c for c in w.get('playerCorpses', []) if str(c.get('ownerGuid')) == guid and c.get('present')
                   and c.get('mapKnown') and c.get('mapId', 0) == w['self'].get('mapId', 0) and not c.get('ownerObservedAliveAfterCreation')]
        require(len(corpses) <= 1, name + ': multiple corpse lifetimes remain; no guessed target')
        if corpses:
            if guid != '3':
                current_corpse = (own_a.get('recovery') or {}).get('ownCorpse') or {}
                require(not current_corpse.get('present') or not current_corpse.get('guid') or str(current_corpse['guid']) == str(corpses[0]['guid']), name + ': own current corpse conflicts with GM corpse lifetime')
            return dict(mask=32768, objectGuid=corpses[0]['guid'])
        require(row.get('aliveKnown') and not row.get('alive'), name + ': current corpse or dead body not observed')
        return dict(mask=2, objectGuid=guid)

    def observe_return_origin(self):
        anchor, a, w = self.validate_anchor()
        if a.get('moving') or a.get('traveling') or a.get('motionUnconfirmed'):
            return False
        if not close(point(w['self'], True), anchor['position'], 1):
            return False
        pose = a.get('position') or {}
        if pose.get('estimated') and not close(point(pose), anchor['position'], 1):
            return False
        self.receipt['returnObserved'] = dict(gmSession=a['sessionId'],
            gmVisit=w['visitRevision'], positionRevision=w['self'].get('positionRevision'))
        self.persist()
        return True

    def observe_named_revival(self, guid):
        _, a, w = self.validate_anchor()
        row = player(w, guid)
        if row.get('aliveKnown') is not True or row.get('alive') is not True:
            return False
        self.receipt.setdefault('revivalObserved', {})[guid] = dict(
            gmSession=a['sessionId'], gmVisit=w['visitRevision'], guid=guid,
            aliveKnown=True, alive=True)
        self.persist()
        return True

    def recover(self, request_id=None):
        anchor, a, w = self.validate_anchor()
        pending = self.folder / 'pending.json'
        previous = json.loads(pending.read_text()) if pending.exists() else None
        rid = previous['id'] if previous else request_id or uuid.uuid4().hex
        require(all(c.isalnum() or c in '-_' for c in rid) and len(rid) <= 160, 'Request identity invalid')
        if previous:
            self.receipt = json.loads((self.folder/'requests'/(rid+'.json')).read_text())
            require(self.receipt['gmSession'] == a['sessionId'] and self.receipt['anchor'] == anchor, 'Original recovery body or anchor changed; no replay')
        else:
            self.receipt = dict(id=rid, at=time.time(), gmSession=a['sessionId'], anchor=anchor, steps={}, complete=False,
                                leaseType='interaction', leaseOwner='recovery', phase='running')
            self.receipt['partyBefore'] = self.groups()
            self.persist()
            save(pending, dict(id=rid))
        self.origin_required = False
        self.lease = None  # Restore only the original journaled token below.
        self.receipt['phase'] = 'running'
        self.persist()
        known_origin_refusal = False
        try:
            self.wait(lambda: not self.frame()[0].get('castPending'), 'Existing GM cast is still pending')
            # Lease writes retain their original identity as well as spell writes.
            leases = [(k,v) for k,v in self.receipt['steps'].items() if k.startswith('lease-')]
            for key, value in leases:
                cleanup = self.receipt['steps'].get('release-' + key)
                require(value.get('phase') == 'returned' and (cleanup is None or cleanup.get('phase') == 'returned'),
                        'Original lease acquisition/cleanup is unconfirmed; no replacement lease')
            active = next(((k,v) for k,v in leases if 'release-' + k not in self.receipt['steps']), None)
            if active:
                self.lease_label, old = active
                self.lease = old['receipt']['token']
                self.guard()  # Renew only this exact returned token.
            else:
                self.lease_label = 'lease-' + str(len(leases))
                r = self.once(self.lease_label, self.lease_call)
                self.lease = r['token']
            p = anchor['position']
            origin_actions, origin_world = self.frame()
            written_pose = origin_actions.get('position') or {}
            observed_at_origin = close(point(origin_world['self'], True), p, 1)
            written_elsewhere = written_pose.get('estimated') and not close(point(written_pose), p, 1)
            if not observed_at_origin or written_elsewhere:
                self.command('return-to-point', '.go xyz {x:.7f} {y:.7f} {z:.7f} {mapId}'.format(**p))
            self.wait(self.observe_return_origin, 'GM settled server-observed return to saved point not yet observed')
            self.origin_required = True
            toolkit = self.rpc.call('buddy-actions.spell_toolkit', {})
            spells = toolkit.get('spells', [])
            ids = {int(s.get('spellId', 0)) for s in spells if s.get('known', True)}
            revive = 72423 if 72423 in ids else 51918
            require(revive in ids, 'Lotharen needs the verified resurrection spell')
            for guid, name in NAMES.items():
                if 'recover-' + guid in self.receipt['steps']:
                    continue  # Original cast, including UNKNOWN, is observation-only.
                self.wait(lambda: not self.frame()[0].get('castPending'), 'Existing exact GM cast not yet reconciled')
                self.guard()
                a, w = self.frame()
                row = player(w, guid)
                if row.get('aliveKnown') and row.get('alive'):
                    if guid != '3':
                        _, own_w = self.frame(guid)
                        require(own_w['self'].get('aliveKnown') and own_w['self'].get('alive'), name + ': own life contradicts the GM row; no living teleport')
                    if self.located(guid, anchor):
                        self.receipt.setdefault('arrivals', {})[guid] = self.located(guid, anchor)
                        self.persist()
                        continue
                    # Generic learned explicit unit target is verified by native
                    # current-visit transport; no UI selection/self fallback.
                    args = dict(sessionId=a['sessionId'], selfGuid='87', visitId=w['visitRevision'],
                                spellId=21463, targets=dict(mask=2, objectGuid=guid))
                    require(21463 in ids, 'Lotharen needs Teleport to Player 21463')
                else:
                    target = self.dead_target(guid, name, w)
                    if target is None:
                        continue
                    if guid == '3' and target['mask'] == 2:
                        require(21463 in ids, 'Lotharen needs Teleport to Player 21463 before any named revival')
                        # An unreleased player has no Corpse GO. The real realm
                        # refused a dead teleport and did not present the corpse-
                        # mask resurrection. Named revive + immediate living
                        # teleport is the proven path; do not wait for chat text.
                        self.command('revive-' + guid, '.revive ' + name, wait_feedback=False)
                        self.wait(lambda: self.observe_named_revival(guid), 'Named revival not yet observed', 3)
                        self.wait(lambda: not self.frame()[0].get('castPending'), 'Existing exact GM cast not yet reconciled')
                        self.guard()
                        a, w = self.frame()
                        alive = player(w, guid)
                        require(alive.get('aliveKnown') and alive.get('alive'), name + ': revival no longer observed')
                        args = dict(sessionId=a['sessionId'], selfGuid='87', visitId=w['visitRevision'],
                                    spellId=21463, targets=dict(mask=2, objectGuid=guid))
                        require(21463 in ids, 'Lotharen needs Teleport to Player 21463')
                    else:
                        args = dict(sessionId=a['sessionId'], selfGuid='87', visitId=w['visitRevision'],
                                    spellId=revive, targets=target)
                if 'recover-' + guid not in self.receipt['steps']:
                    self.guard()
                    self.once('recover-' + guid, lambda args=args: self.rpc.call('buddy-actions.cast_spell', args))
            # Send every eligible offer before waiting for the human acceptance.
            # A resumed request only observes previously entered casts.
            def all_arrivals():
                proofs = {g: self.located(g, anchor) for g in NAMES}
                return proofs if all(proofs.values()) else None
            # One fresh all-five pass, not five proofs collected minutes apart.
            self.receipt['arrivals'] = self.wait(all_arrivals, 'Awaiting all five alive at the saved point (accept Lotharen resurrection)', 45)
            self.persist()
            self.receipt['partyAfter'] = self.groups()
            before, after = self.receipt.get('partyBefore', {}), self.receipt['partyAfter']
            known = any(row.get('known') and after.get(guid, {}).get('known') for guid, row in before.items())
            self.receipt['partySameObserved'] = before == after if known else None
            self.receipt['arrivalsObserved'] = True
            self.persist()
        except Exception as error:
            known_origin_refusal = isinstance(error, RecoveryOriginRefusal)
            if known_origin_refusal:
                if 'return-to-point' in self.receipt['steps'] and not self.receipt.get('returnObserved'):
                    try:
                        self.observe_return_origin()
                    except Exception:
                        pass
                # The named command's returned transport is not proof of life.
                # A fresh positive life read may finish that original evidence,
                # but a missing/read-failed result must never authorize replay.
                for key, row in self.receipt['steps'].items():
                    if key.startswith('revive-') and row.get('phase') == 'returned':
                        guid = key[len('revive-'):]
                        if guid not in self.receipt.get('revivalObserved', {}):
                            try:
                                self.observe_named_revival(guid)
                            except Exception:
                                pass
            self.receipt['phase'] = 'held'
            self.receipt['error'] = str(error)
            self.persist()
            raise
        finally:
            if self.lease:
                self.once('release-' + self.lease_label, lambda: self.lease_call(self.lease, release=True))
                self.lease = None
            # Only a local refusal with every entered RPC returned, and no
            # recovery spell ever entered, can close without effect ambiguity.
            # Keep every original step/receipt; a later whisper is a NEW intent.
            if (known_origin_refusal and self.receipt.get('phase') == 'held'
                    and not any(k.startswith('recover-') for k in self.receipt['steps'])
                    and all(k[len('revive-'):] in self.receipt.get('revivalObserved', {})
                            for k in self.receipt['steps'] if k.startswith('revive-'))
                    and ('return-to-point' not in self.receipt['steps'] or self.receipt.get('returnObserved')
                         or any(k.startswith('revive-') and k[len('revive-'):] in self.receipt.get('revivalObserved', {})
                                for k in self.receipt['steps']))
                    and all(v.get('phase') == 'returned' for v in self.receipt['steps'].values())
                    and all(self.receipt['steps'].get('release-' + k, {}).get('phase') == 'returned'
                            for k in self.receipt['steps'] if k.startswith('lease-'))):
                self.receipt['phase'] = 'failed_before_recovery_cast'
                self.persist()
                save(self.folder/'last-result.json', {'id': rid})
                pending.unlink(missing_ok=True)
        self.receipt['complete'] = True
        self.receipt['phase'] = 'complete'
        self.persist()
        save(self.folder/'last-result.json', {'id': rid})
        pending.unlink()
        return 'Recovery verified: Joel and all four companions alive at the saved point. No party changes issued.'

    def status_message(self):
        pending = self.folder / 'pending.json'
        if pending.exists():
            rid = json.loads(pending.read_text())['id']
            receipt = json.loads((self.folder/'requests'/(rid+'.json')).read_text())
            return 'Recovery pending ' + rid + ': ' + receipt.get('error', receipt.get('phase', 'original receipts retained; no replay'))
        last = self.folder/'last-result.json'
        if last.exists():
            rid = json.loads(last.read_text())['id']
            receipt = json.loads((self.folder/'requests'/(rid+'.json')).read_text())
            if receipt.get('phase') == 'failed_before_recovery_cast':
                return 'Recovery failed ' + rid + ': ' + receipt['error'] + '; original receipts retained. A new wb recover is a new request.'
        return 'Recovery point saved; no pending operation.' if (self.folder/'anchor.json').exists() else 'No recovery point saved. Whisper wb anchor while alive.'

    def reply(self, text):
        self.rpc.call('buddy-chat.send', dict(channel='WHISPER', language='COMMON', recipient='Joel', text=text[:250]))

    def watch(self):
        statepath = self.folder / 'cursor.json'
        state = json.loads(statepath.read_text()) if statepath.exists() else {}
        while True:
            try:
                page = self.rpc.call('buddy-chat.poll', dict(afterSequence=state.get('cursor', '0'), limit=256,
                                                          **({'sessionId': state['session']} if state else {})))
                if not state:
                    state = dict(session=page['sessionId'], cursor=page['latestSequence'])
                    save(statepath, state)
                    continue  # No historical requests on first start.
                require(not page.get('cursorLost'), 'Chat cursor lost; old commands are not replayed')
                for row in page.get('messages', []):
                    state['cursor'] = row['sequence']
                    save(statepath, state)  # At-most-once across host restart.
                    if not owner_whisper(row):
                        continue
                    text = row.get('text', '').strip().lower()
                    if text not in ('wb anchor', 'wb recover', 'wb recovery status'):
                        continue
                    try:
                        if text == 'wb anchor':
                            message = self.anchor()
                        elif text == 'wb recover':
                            message = self.recover(page['sessionId'] + '-' + str(row['sequence']))
                        else:
                            message = self.status_message()
                        self.reply(message)
                    except Exception as error:
                        self.reply('Recovery stopped: ' + str(error))
                        print(json.dumps(dict(error=str(error))), flush=True)
                time.sleep(.5)
            except Exception as error:
                print(json.dumps(dict(watcherStopped=str(error))), flush=True)
                raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['anchor', 'recover', 'watch', 'status'])
    parser.add_argument('--host-root', required=True, type=Path)
    parser.add_argument('--state-dir', required=True, type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    r = Recovery(args.host_root, args.state_dir)
    with (r.folder/'writer.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.action == 'watch':
            r.watch()
        elif args.action == 'status':
            print(json.dumps(dict(anchor=json.loads((r.folder/'anchor.json').read_text()), pending=(r.folder/'pending.json').exists())))
        else:
            print(getattr(r, args.action)())


if __name__ == '__main__':
    main()
