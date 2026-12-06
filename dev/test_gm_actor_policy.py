"""Pure recovery-policy issuer binding, using the maintained Lua evaluator."""
import copy
import os
from pathlib import Path
import unittest

import gm_tasks as gm


@unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'compiled typed bridge not requested')
class GMActorPolicyTests(unittest.TestCase):
    def setUp(self):
        self.bridge = gm.task_bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'], gm.ROOT / 'modules')
        self.source = (gm.ROOT / 'behaviors/gm-recovery.lua').read_text()

    def frame(self, guid='96', actor_name='Evilglassik', full=False):
        names = [('1', 'Arlen'), ('3', 'Joel')]
        if full:
            names += [('8', 'Nixwick'), ('4', 'Mira'), ('5', 'Rook')]
        members = [dict(guid=g, name=n) for g, n in names]
        def player(g, n):
            return dict(guid=g, name=n, sessionId='aw-'+g, positionKnown=True,
                        mapId=349, x=1000, y=10, z=10, visibleToGm=True,
                        aliveKnown=True, alive=True, combatKnown=True, inCombat=False,
                        hp=100, maxHp=100, manaUser=False)
        issuer = player(guid, actor_name)
        issuer['x'] = 10
        if actor_name is None:
            issuer.pop('name')
        return dict(goal=dict(id='actor-check', members=members,
                              destination=dict(mapId=349, x=10, y=10, z=10)),
                    memory={}, last=None, pending=[], now=1,
                    observations=dict(gm=issuer, members=[player(g, n) for g, n in names],
                                      threats=[], group=dict(known=True, inGroup=True,
                                                            leaderGuid='1', members=copy.deepcopy(members))))

    def evaluate(self, frame):
        return self.bridge.evaluate(self.source, frame)

    def retain(self, frame, out):
        frame.update(memory=copy.deepcopy(out['memory']), now=frame['now']+1)
        if out.get('action'):
            frame['last'] = dict(id=out['action']['id'], outcome='written')

    def observe_command_effect(self, frame, command):
        """Supply actual changed observations separately from the write receipt."""
        obs = frame['observations']
        group = obs['group']
        issuer = obs['gm']
        issuer_name = issuer.get('name', 'Lotharen')
        identities = {p['name']: p for p in frame['goal']['members']}
        identities[issuer_name] = dict(guid=issuer['guid'], name=issuer_name)
        words = command.split()
        if words[:2] == ['.group', 'remove']:
            group['members'] = [p for p in group['members'] if p['name'] != words[2]]
        elif words[:2] == ['.group', 'join']:
            group['members'].append(copy.deepcopy(identities[words[3]]))
        elif words[:2] == ['.group', 'leader']:
            group['leaderGuid'] = identities[words[2]]['guid']
        elif words[0] == '.groupsummon':
            present = {p['guid'] for p in group['members']}
            for row in obs['members']:
                if row['guid'] in present:
                    row.update(x=10, y=10, z=10, mapId=349)
        else:
            self.fail('unexpected recovery command: '+command)

    def test_full_party_recovery_uses_bound_issuer_for_every_roster_command(self):
        for guid, actor_name in [('96', 'Evilglassik'), ('87', None)]:
            with self.subTest(guid=guid):
                frame = self.frame(guid, actor_name, full=True)
                commands = []
                for _ in range(12):
                    out = self.evaluate(frame)
                    if out.get('done'):
                        break
                    action = out.get('action', {})
                    self.assertEqual(action.get('kind'), 'gm_command', out)
                    commands.append(action['command'])
                    self.retain(frame, out)
                    self.observe_command_effect(frame, action['command'])
                self.assertTrue(out.get('success'), out)
                name = actor_name or 'Lotharen'
                self.assertEqual(commands, [
                    '.group remove Rook', '.group join Arlen '+name,
                    '.group leader '+name, '.groupsummon Arlen', '.group remove Mira',
                    '.group join '+name+' Rook', '.groupsummon Arlen',
                    '.group leader Arlen', '.group remove '+name, '.group join Arlen Mira'])
                self.assertEqual(out['memory']['gmGuid'], guid)
                self.assertEqual(out['memory']['gmName'], name)
                self.assertEqual(frame['observations']['group']['leaderGuid'], '1')
                self.assertEqual({p['guid'] for p in frame['observations']['group']['members']},
                                 {p['guid'] for p in frame['goal']['members']})

    def test_unknown_write_does_not_replay_or_accept_ack_as_roster_effect(self):
        frame = self.frame()
        first = self.evaluate(frame)
        self.assertEqual(first['action']['command'], '.group join Arlen Evilglassik')
        self.retain(frame, first)
        frame['last']['outcome'] = 'unconfirmed'
        for now in (2, 5, 20):
            frame['now'] = now
            out = self.evaluate(frame)
            self.assertNotIn('action', out)
            self.assertEqual(out['memory']['waiting']['id'], first['action']['id'])
            self.assertFalse(out['done'])

    def test_cancelled_cleanup_removes_only_bound_issuer_and_does_not_replay(self):
        frame = self.frame()
        first = self.evaluate(frame)
        self.retain(frame, first)
        self.observe_command_effect(frame, first['action']['command'])
        frame['cancelled'] = True
        cleanup = self.evaluate(frame)
        self.assertEqual(cleanup['action']['command'], '.group remove Evilglassik')
        self.retain(frame, cleanup)
        waiting = self.evaluate(frame)
        self.assertNotIn('action', waiting)
        self.assertEqual(waiting['error'], 'roster_restore_effect_not_observed')
        self.assertEqual(waiting['memory']['cleanupWaiting'], cleanup['memory']['cleanupWaiting'])
        self.observe_command_effect(frame, cleanup['action']['command'])
        done = self.evaluate(frame)
        self.assertTrue(done['cleanupComplete'])
        self.assertNotIn('action', done)

    def test_issuer_guid_name_or_session_change_preserves_cleanup_custody(self):
        frame = self.frame()
        first = self.evaluate(frame)
        self.retain(frame, first)
        self.observe_command_effect(frame, first['action']['command'])
        frame['cancelled'] = True
        cleanup = self.evaluate(frame)
        self.retain(frame, cleanup)
        for key, value in [('guid', '97'), ('name', 'Different'), ('sessionId', 'aw-new'), ('name', None)]:
            with self.subTest(key=key, value=value):
                changed = copy.deepcopy(frame)
                changed['observations']['gm'][key] = value
                before = copy.deepcopy(changed['memory'])
                out = self.evaluate(changed)
                self.assertEqual(out['error'], 'gm_session_changed')
                self.assertNotIn('action', out)
                self.assertEqual(out['memory'], before)

    def test_foreign_legacy_gm_in_roster_is_not_removed_during_new_issuer_cleanup(self):
        frame = self.frame()
        first = self.evaluate(frame)
        self.retain(frame, first)
        frame['cancelled'] = True
        frame['observations']['group']['members'].append(dict(guid='87', name='Lotharen'))
        out = self.evaluate(frame)
        self.assertEqual(out['error'], 'foreign_party_member_preserved')
        self.assertNotIn('action', out)

    def test_legacy_memory_can_only_migrate_under_same_lotharen_session(self):
        frame = self.frame('87', None)
        first = self.evaluate(frame)
        self.retain(frame, first)
        frame['memory'].pop('gmGuid')
        frame['memory'].pop('gmName')
        legacy = copy.deepcopy(frame)
        out = self.evaluate(frame)
        self.assertEqual(out['memory']['gmGuid'], '87')
        self.assertEqual(out['memory']['gmName'], 'Lotharen')
        self.assertEqual(out['memory']['waiting'], first['memory']['waiting'])
        self.assertNotIn('action', out)
        for key, value in [('guid', '96'), ('sessionId', 'aw-new')]:
            changed = copy.deepcopy(legacy)
            changed['observations']['gm'][key] = value
            changed['observations']['gm']['name'] = 'Evilglassik'
            out = self.evaluate(changed)
            self.assertEqual(out['error'], 'gm_session_changed')
            self.assertEqual(out['memory'], legacy['memory'])
            self.assertNotIn('action', out)

    def test_new_issuer_needs_usable_name_and_cannot_be_its_own_party_member(self):
        for actor_name in (None, '', 'Evilglassik .die'):
            with self.subTest(actor_name=actor_name):
                out = self.evaluate(self.frame(actor_name=actor_name))
                self.assertEqual(out['error'], 'verified_gm_session_required')
                self.assertNotIn('action', out)
        frame = self.frame()
        frame['goal']['members'].append(dict(guid='96', name='Evilglassik'))
        out = self.evaluate(frame)
        self.assertEqual(out['error'], 'invalid_member_identity')
        self.assertNotIn('action', out)


if __name__ == '__main__':
    unittest.main()
