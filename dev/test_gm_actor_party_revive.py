"""One-call party revive builds its goal from live party observations."""
import os
from pathlib import Path
import stat
import tempfile
import unittest
from unittest.mock import patch

import gm_tasks as gm

CAPTAIN = 'http://127.0.0.1:8610/rpc'
URLS = {g: 'http://127.0.0.1:%d/rpc' % (8610 + i) for i, g in enumerate(['91', '92', '93', '94', '95'])}
NAMES = dict(zip(['91', '92', '93', '94', '95'], ['Eviljoel', 'Evilarlen', 'Evilmira', 'Evilrook', 'Evilnixwick']))


def world(alive):
    def probe(url, method, timeout=.75):
        guid = next((g for g, u in URLS.items() if u == url), None)
        if url == 'http://127.0.0.1:8615/rpc':
            guid = '96'
        if guid is None:
            raise OSError('connection refused')
        if method == 'session.describe':
            return dict(characterGuid=guid, sessionId='aw-' + guid)
        members = [dict(guid=g, name=n) for g, n in NAMES.items() if g != guid]
        return dict(selfGuid=guid, party=dict(group=dict(known=True, inGroup=True, groupGuid='77', leaderGuid='91', members=members)),
                    players={guid: dict(name=NAMES.get(guid), present=True, aliveKnown=True, alive=guid in alive, positionKnown=True)})
    return probe


class PartyReviveGoalTests(unittest.TestCase):
    def test_roster_rpcs_and_living_leader_anchor(self):
        with patch.object(gm, '_probe', world({'91', '92'})):
            rpcs = gm.discover_member_rpcs(list(URLS.values()) + ['http://127.0.0.1:8699/rpc'])
            goal = gm.party_revive_goal(CAPTAIN, rpcs, now=5)
        self.assertEqual(rpcs, URLS)
        self.assertEqual(goal['id'], 'revive-party-5')
        self.assertEqual([m['guid'] for m in goal['members']], ['91', '92', '93', '94', '95'])
        self.assertTrue(all(m['rpcUrl'] == URLS[m['guid']] and m['name'] == NAMES[m['guid']] for m in goal['members']))
        self.assertEqual(goal['player'], dict(guid='91', name='Eviljoel', tolerance=20))
        self.assertNotIn('destination', goal)
        gm.goal_containers(goal)

    def test_dead_leader_falls_back_to_living_member_or_requires_destination(self):
        with patch.object(gm, '_probe', world({'93'})):
            self.assertEqual(gm.party_revive_goal(CAPTAIN, URLS, now=1)['player']['guid'], '93')
        with patch.object(gm, '_probe', world(set())):
            with self.assertRaisesRegex(ValueError, 'no_living_party_anchor_observed'):
                gm.party_revive_goal(CAPTAIN, URLS, now=1)
            goal = gm.party_revive_goal(CAPTAIN, URLS, destination=(429, -69, 164.8, -3.47), now=1)
        self.assertEqual(goal['destination']['mapId'], 429)
        self.assertNotIn('player', goal)

    def test_private_task_folder(self):
        with tempfile.TemporaryDirectory() as root:
            folder = gm.private_task_folder(Path(root), '96', 'revive-party-1')
            self.assertEqual(folder, Path(root) / 'data/converse/gm-96/gm-tasks/revive-party-1')
            for path in (folder, folder.parent):
                self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o700)
            with self.assertRaises(FileExistsError):
                gm.private_task_folder(Path(root), '96', 'revive-party-1')


if __name__ == '__main__':
    unittest.main()
