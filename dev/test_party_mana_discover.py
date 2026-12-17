"""The mana worker wires itself from what the connected clients report."""
import fcntl
import importlib.machinery
import importlib.util
import sys
import tempfile
import unittest
from unittest.mock import patch
from pathlib import Path

DEV = Path(__file__).resolve().parent
sys.path.insert(0, str(DEV))
_loader = importlib.machinery.SourceFileLoader('party_mana_worker', str(DEV / 'party-mana'))
_spec = importlib.util.spec_from_loader(_loader.name, _loader)
worker = importlib.util.module_from_spec(_spec)
_loader.exec_module(worker)

BODIES = {  # warrior, priest, mage, rogue, warlock
    8610: dict(guid='91', classId=1, powerType=1, maxPower=1000),
    8611: dict(guid='92', classId=5, maxPower=4471),
    8612: dict(guid='93', classId=8, maxPower=4863),
    8613: dict(guid='94', classId=4, powerType=3, maxPower=100),
    8614: dict(guid='95', classId=9, maxPower=4348),
}


class WorkerOwnership(unittest.TestCase):
    def test_duplicate_never_polls_or_touches_party_state(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            with (root / 'worker.lock').open('a') as owner, \
                    patch.object(worker, 'discover', side_effect=AssertionError('duplicate polled')), \
                    patch.object(worker.runtime, 'Store', side_effect=AssertionError('duplicate opened state')):
                fcntl.flock(owner, fcntl.LOCK_EX | fcntl.LOCK_NB)
                worker.run(root, [8610])
                worker.run(root)
            self.assertFalse((root / 'party.json').exists())

    def test_waiting_owner_holds_lock_and_releases_it_on_exit(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            with (root / 'worker.lock').open('a') as probe:
                def unavailable(ports):
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    return None

                with patch.object(worker, 'discover', side_effect=unavailable) as discover, \
                        patch.object(worker.time, 'sleep', side_effect=[None, KeyboardInterrupt]):
                    with self.assertRaises(KeyboardInterrupt):
                        worker.run(root, [8610])
                self.assertEqual(discover.call_count, 2)
                fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)


class Discover(unittest.TestCase):
    def setUp(self):
        self.bodies = {port: dict(body, present=True, classKnown=True) for port, body in BODIES.items()}
        self.real = worker.rpc
        worker.rpc = lambda port, method, params=None: (
            dict(self=self.bodies[port]) if method == 'buddy-world.snapshot' else dict(group=dict(leaderGuid='91')))

    def tearDown(self):
        worker.rpc = self.real

    def test_mage_casters_and_leader_come_from_the_clients(self):
        found = worker.discover(list(BODIES))
        self.assertEqual(found['mage'], 8612)
        self.assertEqual(found['owner'], 91)
        self.assertEqual(found['casters'], {8611: '92', 8612: '93', 8614: '95'})
        # wire installs the discovered party in the shared adapters. Preserve
        # their defaults for other tests running in the same interpreter.
        for module, fields in (
            (worker.party_mana_drink, ('CASTERS',)),
            (worker.party_bag_pressure, ('PARTY',)),
            (worker.party_mana_supply, ('MIRA', 'MIRA_GUID', 'OWNER_GUID', 'RECIPIENTS')),
        ):
            for field in fields:
                self.addCleanup(setattr, module, field, getattr(module, field))
        with patch.dict(worker.CASTERS), patch.dict(worker.PARTY):
            worker.wire(found)
        self.assertEqual(worker.party_mana_supply.RECIPIENTS, {8611: 92, 8614: 95})
        self.assertEqual((worker.party_mana_supply.MIRA, worker.party_mana_supply.MIRA_GUID), (8612, 93))
        self.assertEqual(worker.party_bag_pressure.PARTY, {port: int(body['guid']) for port, body in BODIES.items()})

    def test_waits_for_every_client_and_a_mage(self):
        self.bodies[8611]['present'] = False
        self.assertIsNone(worker.discover(list(BODIES)))
        self.bodies[8611]['present'] = True
        self.bodies[8612]['classId'] = 5
        self.assertIsNone(worker.discover(list(BODIES)))


if __name__ == '__main__':
    unittest.main()
