"""Generic party-teleport tool: party files, public-observation discovery,
restore-point round trip and the no-hard-coded-roster guard. Pure Python; the
Lua policy behaviour itself is covered by test_gm_actor_policy.py."""
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import gm_tasks as gm
import party_tele

ROOT = Path(gm.ROOT)
OLD_ROSTER = ('Eviljoel', 'Evilarlen', 'Evilmira', 'Evilrook', 'Evilnixwick', 'Evilglassik')
OLD_PORTS = ('8610', '8611', '8612', '8613', '8614', '8615')


def body(map_id=429, x=1.0, y=2.0, z=3.0, known=True, in_combat=False):
    return dict(present=True, mapKnown=True, mapId=map_id, x=x, y=y, z=z,
                positionKnown=known, aliveKnown=True, alive=True, inCombat=in_combat)


class RestorePointTests(unittest.TestCase):
    def test_round_trip_preserves_the_observed_pose(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'party-tele' / 'restore-point.json'
            point = party_tele.save_restore_point(path, body(map_id=429, x=-69.5, y=164.8, z=-3.47), 'observed pose of Tank')
            self.assertEqual(point['mapId'], 429)
            loaded = party_tele.load_restore_point(path)
            self.assertEqual((loaded['mapId'], loaded['x'], loaded['y'], loaded['z']),
                             (429, -69.5, 164.8, -3.47))
            self.assertIn('savedAt', loaded)
            self.assertEqual(loaded['source'], 'observed pose of Tank')

    def test_missing_or_incomplete_restore_point_is_an_explicit_refusal(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'restore-point.json'
            with self.assertRaisesRegex(party_tele.PartyTeleError, 'no restore point'):
                party_tele.load_restore_point(path)
            path.write_text(json.dumps(dict(mapId=429, x=1.0)))
            with self.assertRaisesRegex(party_tele.PartyTeleError, 'restore_point_incomplete_missing:y'):
                party_tele.load_restore_point(path)

    def test_unobserved_position_cannot_become_a_restore_point(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'restore-point.json'
            with self.assertRaises(party_tele.PartyTeleError):
                party_tele.save_restore_point(path, dict(mapId=None, x=1.0, y=2.0, z=3.0), 'x')


class PartyFileTests(unittest.TestCase):
    def test_object_and_bare_array_forms(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'party.json'
            path.write_text(json.dumps(dict(
                gm=dict(rpcUrl='http://127.0.0.1:9/rpc'),
                members=[dict(guid='91', name='Tank', rpcUrl='http://127.0.0.1:8/rpc'),
                         dict(guid='92', name='Healer')])))
            party = party_tele.load_party_file(path)
            self.assertEqual(party['gm_rpc'], 'http://127.0.0.1:9/rpc')
            self.assertEqual(party['members'][0], dict(guid='91', name='Tank', rpcUrl='http://127.0.0.1:8/rpc'))
            self.assertEqual(party['members'][1], dict(guid='92', name='Healer'))
            path.write_text(json.dumps([dict(guid='91', name='Tank')]))
            self.assertEqual(party_tele.load_party_file(path)['members'], [dict(guid='91', name='Tank')])

    def test_bad_member_rows_are_refused(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'party.json'
            for row, pattern in ((dict(guid='0', name='Tank'), 'member_identity_required'),
                                 (dict(guid='91', name=''), 'member_identity_required'),
                                 (dict(guid='91', name='Ta nk'), 'member_identity_required'),
                                 (dict(guid='91', name='Tank', rpcUrl='ftp://x'), 'member_rpc_url_must_be_http'),
                                 ('Tank', 'party_member_must_be_an_object')):
                path.write_text(json.dumps(dict(members=[row])))
                with self.assertRaisesRegex(party_tele.PartyTeleError, pattern):
                    party_tele.load_party_file(path)
            path.write_text(json.dumps(dict(members=[dict(guid='91', name='Tank'), dict(guid='91', name='Tank2')])))
            with self.assertRaisesRegex(party_tele.PartyTeleError, 'duplicate_party_member_guid'):
                party_tele.load_party_file(path)


class DiscoveryTests(unittest.TestCase):
    def fake_probe(self, urls):
        """A world where each listed member reports the same known party."""
        group = dict(known=True, inGroup=True, groupGuid='77', leaderGuid='91',
                     members=[dict(guid=g, name='M' + g) for g in urls])
        def probe(url, method, timeout=.75):
            guid = next((g for g, u in urls.items() if u == url), None)
            if guid is None:
                raise OSError('connection refused')
            if method == 'session.describe':
                return dict(characterGuid=guid, sessionId='aw-' + guid)
            if method == 'buddy-party.state':
                return dict(sessionId='aw-' + guid, group=group)
            raise ValueError('unexpected method ' + method)
        return probe

    def test_roster_and_rpcs_come_from_public_observations(self):
        urls = {'91': 'http://127.0.0.1:8610/rpc', '92': 'http://127.0.0.1:8611/rpc'}
        bindings = [dict(guid=g, name='M' + g, rpc_url=u) for g, u in urls.items()]
        with patch.object(gm, '_probe', self.fake_probe(urls)), \
             patch.object(gm, 'bindings', lambda root: bindings):
            members, group = party_tele.discover_party('96')
        self.assertEqual(group['leaderGuid'], '91')
        self.assertEqual({m['guid']: m['rpcUrl'] for m in members}, urls)
        self.assertTrue(all(m['name'] for m in members))

    def test_gm_inside_the_party_is_refused(self):
        urls = {'91': 'http://127.0.0.1:8610/rpc', '96': 'http://127.0.0.1:8615/rpc'}
        bindings = [dict(guid=g, name='M' + g, rpc_url=u) for g, u in urls.items()]
        probe = self.fake_probe(urls)
        def with_gm(url, method, timeout=.75):
            if method == 'buddy-party.state':
                group = dict(known=True, inGroup=True, groupGuid='77', leaderGuid='91',
                             members=[dict(guid=g, name='M' + g) for g in urls])
                return dict(sessionId='aw-96', group=group)
            return probe(url, method, timeout)
        with patch.object(gm, '_probe', with_gm), \
             patch.object(gm, 'bindings', lambda root: bindings):
            with self.assertRaisesRegex(party_tele.PartyTeleError, 'gm_already_in_party'):
                party_tele.discover_party('96')

    def test_no_companion_party_is_refused(self):
        def probe(url, method, timeout=.75):
            if method == 'buddy-party.state':
                return dict(sessionId='aw-91', group=dict(known=False, inGroup=False))
            raise OSError('refused')
        with patch.object(gm, '_probe', probe), \
             patch.object(gm, 'bindings', lambda root: [dict(guid='91', name='M91', rpc_url='http://127.0.0.1:8610/rpc')]):
            with self.assertRaisesRegex(party_tele.PartyTeleError, 'no_party_observed'):
                party_tele.discover_party('96')


class DestinationTests(unittest.TestCase):
    def test_save_anchor_prefers_the_named_member_then_the_leader(self):
        members = [dict(guid='91', name='Tank'), dict(guid='92', name='Healer')]
        bodies = {'91': body(), '92': body()}
        group = dict(leaderGuid='92')
        member, _ = party_tele.save_anchor(members, group, bodies, None)
        self.assertEqual(member['guid'], '92')
        member, _ = party_tele.save_anchor(members, group, bodies, 'Tank')
        self.assertEqual(member['guid'], '91')
        with self.assertRaisesRegex(party_tele.PartyTeleError, 'no such member'):
            party_tele.save_anchor(members, group, bodies, 'Nobody')
        with self.assertRaisesRegex(party_tele.PartyTeleError, 'anchor_position_unavailable'):
            party_tele.save_anchor(members, group, {'91': 'failed', '92': 'failed'}, 'Tank')

    def test_instance_flag_follows_an_observed_member_on_the_map(self):
        self.assertTrue(party_tele.member_on_destination_map({'91': body(map_id=429)}, 429))
        self.assertFalse(party_tele.member_on_destination_map({'91': body(map_id=0)}, 429))
        self.assertFalse(party_tele.member_on_destination_map({'91': body(map_id=429, known=False)}, 429))
        self.assertFalse(party_tele.member_on_destination_map({'91': 'failed'}, 429))

    def test_goal_shape_passes_host_container_validation(self):
        members = [dict(guid='91', name='Tank', rpcUrl='http://127.0.0.1:8/rpc'),
                   dict(guid='3', name='Joel')]
        goal = party_tele.build_goal('party-tele-test', members,
                                     dict(mapId=429, x=1.0, y=2.0, z=3.0, tolerance=7,
                                          label='at_Tank', provenance='test'),
                                     clearance=0, instance=True)
        gm.goal_containers(goal)
        self.assertEqual(goal['id'], 'party-tele-test')
        self.assertTrue(goal['destination']['instance'])
        self.assertEqual(goal['clearanceYards'], 0)
        self.assertEqual(goal['effectTimeoutSeconds'], party_tele.EFFECT_TIMEOUT_SECONDS)
        self.assertNotIn('rpcUrl', goal['members'][1])
        forced_off = party_tele.build_goal('t2', members, dict(mapId=1, x=0, y=0, z=0),
                                           clearance=20, instance=False)
        self.assertFalse(forced_off['destination']['instance'])


class NoHardcodedRunbookTests(unittest.TestCase):
    def test_source_carries_no_old_roster_names_ports_or_paths(self):
        source = (ROOT / 'dev/party_tele.py').read_text()
        for name in OLD_ROSTER:
            self.assertNotIn(name, source)
        for port in OLD_PORTS:
            self.assertNotIn(port, source)
        self.assertNotIn('.artifact-jobs', source)
        self.assertNotIn('gm-recovery-fixed', source)


if __name__ == '__main__':
    unittest.main()