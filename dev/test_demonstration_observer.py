import copy
import json
import unittest
from unittest.mock import patch

import demonstration_observer as observer


BINDING = dict(rpcUrl="http://127.0.0.1:8086/rpc", sessionId="current", selfGuid="1", subjectGuid="3",
               groupGuid="7", observedAtUtc="2026-12-05T18:00:00+00:00", actorGuids=["1", "3", "4"])
GROUP = dict(known=True, inGroup=True, groupGuid="7", members=[dict(guid="1", self=True, online=True),
             dict(guid="3", online=True), dict(guid="4", online=True)])
SAMPLE = dict(sessionId="current", selfGuid="1", visitId="1", mapId=1, party=dict(group=GROUP),
              players={"1": dict(guid="1", present=True), "3": dict(guid="3", present=True, selectedTargetGuid="100",
              positionKnown=True, x=12, positionAgeMs="250", positionEstimated=True, name="PRIVATE")},
              targets={"100": dict(guid="100", present=True, name="PRIVATE", healthKnown=True, health=80),
                       "101": dict(guid="101", present=True)}, nearbyCreaturesComplete=True)
EVENT = dict(sequence="11", receivedAtUnixMs="1796490000000", kind="cast_go", spellId=3018,
             sourceGuid="3", targetGuid="100", rawPayload="PRIVATE")


class ObserverTests(unittest.TestCase):
    def run_observer(self, mutate=None, once=True):
        emitted, calls, count = [], [], 0
        def read(url, method, params):
            nonlocal count
            calls.append((method, params))
            if method == "session.describe":
                value = dict(sessionId="current", characterGuid="1", methods=[dict(name=name, effect="read") for name in observer.METHODS])
            elif method == "buddy-party.state":
                value = dict(sessionId="current", group=copy.deepcopy(GROUP))
            elif method == "buddy-actions.encounter_observation":
                value = copy.deepcopy(SAMPLE)
            else:
                count += 1
                value = dict(sessionId="current", selfGuid="1", latestSequence="10" if count == 1 else "11",
                             nextSequence="1" if count == 1 else "11", events=[] if count == 1 else [copy.deepcopy(EVENT)])
            if mutate:
                mutate(method, params, value, count)
            return value
        with patch.object(observer, "read", side_effect=read), patch.object(observer.time, "sleep") as sleeper, \
             patch.object(observer.time, "monotonic", side_effect=range(100)):
            code = observer.observe(BINDING, emitted.append, once=once)
            self.sleeps = sleeper.call_args_list
        return code, emitted, calls

    def test_current_watermark_skips_old_events_and_exports_sanitized_effect_semantics(self):
        code, rows, calls = self.run_observer()
        self.assertEqual(code, 0)
        start = next(row for row in rows if row["type"] == "monitoring_start")
        self.assertEqual(start["startAfterSequence"], "10")
        events = [row for row in rows if row["type"] == "observation"]
        self.assertEqual(len(events), 1)
        self.assertEqual((events[0]["sourceSequence"], events[0]["phase"]), ("11", "server_launch"))
        self.assertFalse(events[0]["effectConfirmed"])
        self.assertNotIn("PRIVATE", json.dumps(rows))
        self.assertTrue(all(method in ("session.describe", *observer.METHODS) for method, _ in calls))
        self.assertEqual([params for method, params in calls if method == observer.METHODS[0]],
                         [dict(sessionId="current", afterSequence="0", limit=1), dict(sessionId="current", afterSequence="10", limit=128)])

    def test_semantic_sample_preserves_uncertainty_and_ignores_unrelated_nearby(self):
        _, rows, _ = self.run_observer()
        row = next(row for row in rows if row["type"] == "semantic_sample")
        self.assertEqual(set(row["targets"]), {"100"})
        player = row["actors"]["3"]
        self.assertEqual((player["positionAgeMs"], player["positionEstimated"]), ("250", True))
        self.assertEqual(row["humanControl"], "not_established_by_feed")
        self.assertEqual(row["intent"], "unavailable")

    def test_actual_cast_attack_and_visible_aura_contracts_and_timing_bracket(self):
        attack = dict(victimKnown=True, victimGuid="3", ageMs="149", targetKnown=True, targetGuid="4")
        cast = dict(spellId=118, castCount=0, remainingMs=1200, targetGuid="3", revision="23")
        visible = dict(complete=True, revision="7", fullRevision="5", clearedSlots=[2, 3], slots=[
            dict(slot=1, spellId=18647, flags=31, casterLevel=55, stacksOrCharges=1, casterGuid="8",
                 maxDurationMs=30000, remainingMs=27800, positive=False, negative=True)])
        def mutate(method, params, value, count):
            if method == "buddy-actions.encounter_observation":
                value["targets"]["100"].update(attackObservation=attack, activeCast=cast, visibleAuras=visible)
                value["targets"]["100"]["visibleAuras"]["slots"][0]["name"] = "PRIVATE aura"
        with patch.object(observer, "utc_now", side_effect=["before-1", "after-1", "head-before", "before-2", "after-2", "page-before"]):
            code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        sample = next(row for row in rows if row["type"] == "semantic_sample")
        self.assertEqual((sample["beforeUtc"], sample["afterUtc"], sample["observedAtUtc"]),
                         ("before-1", "after-1", "after-1"))
        target = sample["targets"]["100"]
        self.assertEqual(target["attackObservation"], attack)
        self.assertEqual(target["activeCast"], cast)
        self.assertEqual(target["visibleAuras"], {**visible, "slots": [
            {key: value for key, value in visible["slots"][0].items() if key != "name"}]})
        self.assertNotIn("PRIVATE", json.dumps(rows))

    def test_player_drink_aura_contract_filtered_to_actors_preserves_partial_and_absent(self):
        aura = dict(slot=4, spellId=430, casterGuid="1", positive=True, negative=False, durationKnown=True,
                    remainingMs=18000, revision="9", metadataKnown=True, dispelType=0, auraTypes=[21, 24])
        complete = dict(targetGuid="1", complete=True, revision="10", auras=[aura])
        partial = dict(targetGuid="3", complete=False, revision="11", auras=[])
        def mutate(method, params, value, count):
            if method == "buddy-actions.encounter_observation":
                value["support"] = dict(playerAuras=[complete, partial, dict(targetGuid="999", complete=True,
                    revision="1", auras=[dict(aura, name="PRIVATE")])], resurrections=[dict(name="PRIVATE")])
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        sample = next(row for row in rows if row["type"] == "semantic_sample")
        self.assertEqual(sample["support"], dict(playerAuras=[complete, partial]))
        self.assertNotIn("PRIVATE", json.dumps(rows))
        _, absent, _ = self.run_observer()
        self.assertNotIn("support", next(row for row in absent if row["type"] == "semantic_sample"))

    def test_every_bound_actor_must_remain_in_both_group_projections(self):
        for projection in ("buddy-party.state", "buddy-actions.encounter_observation"):
            def mutate(method, params, value, count):
                if method == projection:
                    group = value["group"] if projection == "buddy-party.state" else value["party"]["group"]
                    group["members"] = [member for member in group["members"] if member["guid"] != "4"]
            with self.subTest(projection=projection):
                code, rows, _ = self.run_observer(mutate)
                self.assertEqual(code, 2)
                self.assertFalse(any(row["type"] == "monitoring_start" for row in rows))
                self.assertEqual(rows[-1]["reason"], "configured_actor_membership_unavailable")
                self.assertEqual(rows[-1]["type"], "binding_gap_sample")

    def test_untrusted_json_decode_failure_keeps_generic_safe_diagnostic(self):
        def mutate(method, params, value, count):
            if method == "session.describe":
                raise json.JSONDecodeError("PRIVATE", "PRIVATE", 0)
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["reason"], "observer_unavailable_or_identity_changed")
        self.assertNotIn("PRIVATE", json.dumps(rows))

    def test_missing_reflection_identity_and_group_binding_stop_before_monitoring(self):
        cases = [
            ("session.describe", lambda value: value.update(characterGuid="9")),
            ("session.describe", lambda value: value["methods"][0].update(effect="write")),
            ("buddy-party.state", lambda value: value["group"].update(groupGuid="8")),
            ("buddy-actions.encounter_observation", lambda value: value.update(sessionId="replacement")),
        ]
        for method, change in cases:
            def mutate(current, params, value, count):
                if current == method:
                    change(value)
            with self.subTest(method=method):
                code, rows, _ = self.run_observer(mutate)
                self.assertEqual(code, 2)
                self.assertFalse(any(row["type"] == "monitoring_start" for row in rows))
                self.assertEqual(rows[-1]["type"], "coverage_gap")

    def test_replaced_or_noncontiguous_pages_emit_gap_and_stop_without_event(self):
        for edit in (lambda value: value.update(sessionId="replacement"),
                     lambda value: value.update(latestSequence="9"),
                     lambda value: value["events"][0].update(sequence="12"),
                     lambda value: value.update(nextSequence="12")):
            def mutate(method, params, value, count):
                if method == observer.METHODS[0] and count == 2:
                    edit(value)
            code, rows, _ = self.run_observer(mutate)
            self.assertEqual(code, 2)
            self.assertFalse(any(row["type"] == "observation" for row in rows))

    def test_native_reported_gap_is_explicit_and_has_no_arbitrary_text(self):
        def mutate(method, params, value, count):
            if method == observer.METHODS[0] and count == 2:
                value["gaps"] = [dict(fromSequence="11", throughSequence="11", reason="PRIVATE")]
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        self.assertTrue(any(row.get("reason") == "native_reported_durability_gap" for row in rows))
        self.assertNotIn("PRIVATE", json.dumps(rows))

    def test_continuous_sample_rechecks_party_and_stops_before_more_combat(self):
        def mutate(method, params, value, count):
            if method == "buddy-party.state" and count >= 1:
                value["group"]["groupGuid"] = "8"
        code, rows, _ = self.run_observer(mutate, once=False)
        self.assertEqual(code, 2)
        self.assertTrue(any(row["type"] == "monitoring_start" for row in rows))
        self.assertFalse(any(row["type"] == "observation" for row in rows))
        self.assertEqual(rows[-1]["reason"], "known_different_group")

    def test_temporary_context_loss_restores_original_cursor_and_labels_recovered_events(self):
        edits = [lambda group: group.update(known=False), lambda group: group.update(inGroup=False),
                 lambda group: group.update(groupGuid="0"),
                 lambda group: group.update(members=group["members"][:-1])]
        for edit in edits:
            attempts = 0
            def mutate(method, params, value, count):
                nonlocal attempts
                if method == "buddy-party.state":
                    attempts += 1
                    if attempts == 2:
                        edit(value["group"])
                if method == observer.METHODS[0] and count == 3:
                    raise KeyboardInterrupt
            code, rows, calls = self.run_observer(mutate, once=False)
            self.assertEqual(code, 0)
            gaps = [row for row in rows if row["type"] == "binding_gap_sample"]
            self.assertEqual(len(gaps), 1)
            self.assertEqual(gaps[0]["afterSequence"], "10")
            self.assertEqual(gaps[0]["stateSamples"], "unknown")
            self.assertFalse(set(gaps[0]) & {"actors", "targets", "support", "position"})
            restored = next(row for row in rows if row["type"] == "binding_restored")
            self.assertEqual(restored["afterSequence"], "10")
            self.assertFalse(restored["uninterruptedBenchmark"])
            event = next(row for row in rows if row["type"] == "observation")
            self.assertEqual(event["sourceSequence"], "11")
            self.assertEqual(event["groupContextGap"]["afterSequence"], "10")
            self.assertEqual(event["groupContextGap"]["eventGroupContext"], "unverified")
            self.assertEqual([params["afterSequence"] for method, params in calls if method == observer.METHODS[0]],
                             ["0", "10", "11"])
            self.assertTrue(any(call.args == (1,) for call in self.sleeps))
            self.assertNotIn("PRIVATE", json.dumps(rows))

    def test_initial_context_waits_for_verification_before_first_watermark(self):
        attempts, head_attempts = 0, []
        def mutate(method, params, value, count):
            nonlocal attempts
            if method == "buddy-party.state":
                attempts += 1
                if attempts == 1:
                    value["group"].update(known=False, inGroup=False, groupGuid="0", members=[])
            if method == observer.METHODS[0]:
                head_attempts.append(attempts)
                if count == 3:
                    raise KeyboardInterrupt
        code, rows, _ = self.run_observer(mutate, once=False)
        self.assertEqual(code, 0)
        self.assertGreaterEqual(head_attempts[0], 2)
        self.assertEqual(rows[0]["type"], "binding_gap_sample")
        self.assertIsNone(rows[0]["afterSequence"])
        self.assertEqual(sum(row["type"] == "monitoring_start" for row in rows), 1)

    def test_unavailable_once_returns_without_sleep_or_event_read(self):
        def mutate(method, params, value, count):
            if method == "buddy-party.state":
                value["group"].update(known=False, inGroup=False, groupGuid="0", members=[])
        code, rows, calls = self.run_observer(mutate)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["type"], "binding_gap_sample")
        self.assertFalse(self.sleeps)
        self.assertFalse(any(method == observer.METHODS[0] for method, _ in calls))

    def test_changed_body_or_known_other_group_during_gap_cannot_auto_rebind(self):
        for failure in ("body", "group"):
            def mutate(method, params, value, count):
                if count == 1 and method == "buddy-party.state":
                    value["group"]["known"] = False
                if count == 1 and method == "buddy-actions.encounter_observation":
                    if failure == "body":
                        value["sessionId"] = "replacement"
                    else:
                        value["party"]["group"]["groupGuid"] = "8"
            code, rows, calls = self.run_observer(mutate, once=False)
            self.assertEqual(code, 2)
            self.assertEqual(rows[-1]["reason"], "observer_body_replaced" if failure == "body" else "known_different_group")
            self.assertFalse(any(row["type"] in ("binding_restored", "observation") for row in rows))
            self.assertFalse(self.sleeps)

    def test_temporary_missing_or_absent_own_view_restores_original_cursor(self):
        edits = [lambda players: players.pop("1"), lambda players: players["1"].pop("guid"),
                 lambda players: players["1"].update(guid="0"),
                 lambda players: players["1"].update(present=False)]
        for edit in edits:
            attempts = 0
            def mutate(method, params, value, count):
                nonlocal attempts
                if method == "buddy-actions.encounter_observation":
                    attempts += 1
                    if attempts == 2:
                        edit(value["players"])
                if method == observer.METHODS[0] and count == 3:
                    raise KeyboardInterrupt
            code, rows, calls = self.run_observer(mutate, once=False)
            self.assertEqual(code, 0)
            gap = next(row for row in rows if row["type"] == "binding_gap_sample")
            self.assertEqual((gap["reason"], gap["afterSequence"]), ("observer_view_unavailable", "10"))
            self.assertFalse(set(gap) & {"actors", "targets", "support", "position"})
            self.assertEqual(next(row for row in rows if row["type"] == "binding_restored")["afterSequence"], "10")
            event = next(row for row in rows if row["type"] == "observation")
            self.assertEqual((event["sourceSequence"], event["groupContextGap"]["afterSequence"]), ("11", "10"))
            self.assertEqual([params["afterSequence"] for method, params in calls if method == observer.METHODS[0]],
                             ["0", "10", "11"])

    def test_known_identity_and_group_failures_remain_fatal_when_own_view_unavailable(self):
        cases = [
            (lambda value: value["players"]["1"].update(guid="9", present=False), "known_observer_guid_changed"),
            (lambda value: value["players"]["1"].update(guid="PRIVATE"), "invalid_observer_player_projection"),
            (lambda value: value["players"]["1"].update(guid=False), "invalid_observer_player_projection"),
            (lambda value: value["players"]["1"].update(guid=0.0), "invalid_observer_player_projection"),
            (lambda value: value["players"].update({"1": None}), "invalid_observer_player_projection"),
            (lambda value: value.update(sessionId="replacement"), "observer_body_replaced"),
            (lambda value: value["party"]["group"].update(groupGuid="8"), "known_different_group"),
            (lambda value: value["party"]["group"]["members"].append(value["party"]["group"]["members"][0]), "invalid_actor_roster"),
            (lambda value: value["party"]["group"]["members"][1].update(self=True), "observer_self_mismatch"),
        ]
        for edit, reason in cases:
            def mutate(method, params, value, count):
                if method == "buddy-actions.encounter_observation":
                    value["players"]["1"]["present"] = False
                    edit(value)
            code, rows, _ = self.run_observer(mutate)
            self.assertEqual(code, 2)
            self.assertEqual(rows[-1]["reason"], reason)
            self.assertEqual(rows[-1]["type"], "coverage_gap")
            self.assertFalse(self.sleeps)
            self.assertNotIn("PRIVATE", json.dumps(rows))
        for failure in ("party_session", "party_group"):
            def mutate(method, params, value, count):
                if method == "buddy-actions.encounter_observation":
                    value["players"].pop("1")
                if method == "buddy-party.state":
                    if failure == "party_session":
                        value["sessionId"] = "replacement"
                    else:
                        value["group"]["groupGuid"] = "8"
            code, rows, _ = self.run_observer(mutate)
            self.assertEqual(code, 2)
            self.assertEqual(rows[-1]["reason"], "observer_body_replaced" if failure == "party_session" else "known_different_group")
            self.assertEqual(rows[-1]["type"], "coverage_gap")

    def test_target_bound_stays_fatal_with_exact_diagnostic_during_own_view_gap(self):
        def mutate(method, params, value, count):
            if method == "buddy-actions.encounter_observation":
                value["players"].pop("1")
                value["targets"] = {str(number): {} for number in range(4097)}
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["reason"], "target_observation_bound_exceeded")
        self.assertEqual(rows[-1]["type"], "coverage_gap")

    def test_required_identity_visit_map_and_self_marker_absence_share_cursor_recovery(self):
        edits = [
            lambda party, view: party.pop("sessionId"),
            lambda party, view: view.pop("sessionId"),
            lambda party, view: view.update(selfGuid="0"),
            lambda party, view: view.pop("visitId"),
            lambda party, view: view.update(visitId="0"),
            lambda party, view: view.update(mapId=None),
            lambda party, view: party["group"]["members"][0].pop("self"),
            lambda party, view: view["party"]["group"]["members"][0].update(self=False),
        ]
        for edit in edits:
            attempts, latest_party = 0, None
            def mutate(method, params, value, count):
                nonlocal attempts, latest_party
                if method == "buddy-party.state":
                    attempts += 1
                    latest_party = value
                if method == "buddy-actions.encounter_observation" and attempts == 2:
                    edit(latest_party, value)
                if method == observer.METHODS[0] and count == 3:
                    raise KeyboardInterrupt
            code, rows, calls = self.run_observer(mutate, once=False)
            self.assertEqual(code, 0)
            gap = next(row for row in rows if row["type"] == "binding_gap_sample")
            self.assertEqual(gap["afterSequence"], "10")
            self.assertFalse(set(gap) & {"actors", "targets", "support"})
            event = next(row for row in rows if row["type"] == "observation")
            self.assertEqual(event["groupContextGap"]["afterSequence"], "10")
            self.assertEqual([params["afterSequence"] for method, params in calls if method == observer.METHODS[0]],
                             ["0", "10", "11"])

    def test_bound_map_zero_can_be_omitted_and_sparse_vitals_are_not_context_gates(self):
        def mutate(method, params, value, count):
            if method == "buddy-actions.encounter_observation":
                value.pop("mapId")
                value["players"]["1"] = dict(guid="1", present=True)
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        sample = next(row for row in rows if row["type"] == "semantic_sample")
        self.assertEqual(sample["mapId"], 0)
        self.assertEqual(sample["actors"]["1"], dict(guid="1", present=True))
        self.assertFalse(any(row["type"] == "binding_gap_sample" for row in rows))

    def test_known_mismatches_and_bad_schema_are_not_hidden_by_unknown_context(self):
        cases = [
            (lambda party, view: view["party"]["group"].update(groupGuid="8"), "known_different_group"),
            (lambda party, view: party.update(sessionId="replacement"), "observer_body_replaced"),
            (lambda party, view: view["players"]["1"].update(guid="9"), "known_observer_guid_changed"),
            (lambda party, view: view["party"]["group"]["members"][1].update(self=True), "observer_self_mismatch"),
            (lambda party, view: view["party"]["group"]["members"].append(view["party"]["group"]["members"][0]), "invalid_actor_roster"),
            (lambda party, view: view.update(visitId=False), "observer_unavailable_or_identity_changed"),
        ]
        for edit, reason in cases:
            latest_party = None
            def mutate(method, params, value, count):
                nonlocal latest_party
                if method == "buddy-party.state":
                    latest_party = value
                if method == "buddy-actions.encounter_observation":
                    value.pop("sessionId")
                    value["selfGuid"] = "0"
                    edit(latest_party, value)
            code, rows, _ = self.run_observer(mutate)
            self.assertEqual(code, 2)
            self.assertEqual((rows[-1]["type"], rows[-1]["reason"]), ("coverage_gap", reason))
            self.assertFalse(self.sleeps)
        def regress(method, params, value, count):
            if method == "buddy-actions.encounter_observation":
                value["visitId"] = "2" if count == 0 else "1"
                if count:
                    value.update(mapId=None, selfGuid="0")
        code, rows, _ = self.run_observer(regress, once=False)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["reason"], "invalid_visit_transition")

    def test_missing_combat_identity_retries_original_cursor_without_exporting_unbound_rows(self):
        def mutate(method, params, value, count):
            if method == observer.METHODS[0] and count == 2:
                value.pop("sessionId")
            if method == observer.METHODS[0] and count == 4:
                raise KeyboardInterrupt
        code, rows, calls = self.run_observer(mutate, once=False)
        self.assertEqual(code, 0)
        self.assertEqual([params["afterSequence"] for method, params in calls if method == observer.METHODS[0]],
                         ["0", "10", "10", "11"])
        events = [row for row in rows if row["type"] == "observation"]
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["groupContextGap"]["afterSequence"], "10")
        def corrupt(method, params, value, count):
            if method == observer.METHODS[0] and count == 2:
                value.pop("sessionId")
                value["nextSequence"] = "12"
        code, rows, _ = self.run_observer(corrupt)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["reason"], "combat_page_regressed_or_noncontiguous")

    def test_missing_descriptor_identity_waits_for_same_bound_identity(self):
        catalogs = 0
        def mutate(method, params, value, count):
            nonlocal catalogs
            if method == "session.describe":
                catalogs += 1
                if catalogs <= 2:
                    value.pop("sessionId")
            if method == observer.METHODS[0] and count == 3:
                raise KeyboardInterrupt
        code, rows, _ = self.run_observer(mutate, once=False)
        self.assertEqual(code, 0)
        self.assertEqual(rows[0]["reason"], "observer_identity_unavailable")
        self.assertEqual(sum(row["type"] == "monitoring_start" for row in rows), 1)

    def test_false_online_then_true_continues_and_preserves_both_projection_flags(self):
        for projection in ("buddy-party.state", "buddy-actions.encounter_observation"):
            def mutate(method, params, value, count):
                if method == projection and count == 1:
                    group = value["group"] if projection == "buddy-party.state" else value["party"]["group"]
                    group["members"][1]["online"] = False
                if method == observer.METHODS[0] and count == 3:
                    raise KeyboardInterrupt
            with self.subTest(projection=projection):
                code, rows, _ = self.run_observer(mutate, once=False)
                self.assertEqual(code, 0)
                samples = [row for row in rows if row["type"] == "semantic_sample"]
                self.assertEqual([row["subjectConfirmedOnline"] for row in samples], [True, False, True])
                unavailable = samples[1]["actorAvailability"]["3"]
                self.assertEqual(unavailable["partyOnline"], projection != "buddy-party.state")
                self.assertEqual(unavailable["encounterOnline"], projection != "buddy-actions.encounter_observation")
                self.assertFalse(unavailable["confirmedOnline"])
                self.assertEqual(samples[1]["intent"], "unavailable")
                self.assertIn("cached_state", samples[1]["availabilityEvidence"])
                self.assertTrue(any(row["type"] == "observation" for row in rows))
                self.assertFalse(any(row["type"] == "coverage_gap" for row in rows))

    def test_missing_online_is_unknown_nonfatal_and_never_confirmed(self):
        def mutate(method, params, value, count):
            if method == "buddy-party.state":
                value["group"]["members"][1].pop("online")
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        sample = next(row for row in rows if row["type"] == "semantic_sample")
        self.assertEqual(sample["actorAvailability"]["3"],
                         dict(partyOnline=None, encounterOnline=True, confirmedOnline=False))
        self.assertFalse(sample["subjectConfirmedOnline"])

    def test_group_roster_and_observer_self_have_exact_separate_diagnostics(self):
        cases = [
            (lambda group: group.update(known=False), "group_context_unavailable"),
            (lambda group: group.update(groupGuid="8"), "known_different_group"),
            (lambda group: group.update(members=group["members"][:-1]), "configured_actor_membership_unavailable"),
            (lambda group: group["members"].append(group["members"][0]), "invalid_actor_roster"),
            (lambda group: group["members"][0].update(self=False), "observer_self_marker_unavailable"),
            (lambda group: group["members"][1].update(self=True), "observer_self_mismatch"),
        ]
        for projection in ("buddy-party.state", "buddy-actions.encounter_observation"):
            for edit, reason in cases:
                def mutate(method, params, value, count):
                    if method == projection:
                        edit(value["group"] if projection == "buddy-party.state" else value["party"]["group"])
                with self.subTest(projection=projection, reason=reason):
                    code, rows, _ = self.run_observer(mutate)
                    self.assertEqual(code, 2)
                    self.assertEqual(rows[-1]["reason"], reason)

    def test_visit_change_is_explicit_and_operator_interrupt_is_clean(self):
        def mutate(method, params, value, count):
            if method == "buddy-actions.encounter_observation" and count >= 1:
                value.update(visitId="2", mapId=429)
            if method == observer.METHODS[0] and count == 3:
                raise KeyboardInterrupt
        code, rows, _ = self.run_observer(mutate, once=False)
        self.assertEqual(code, 0)
        transitions = [row for row in rows if row["type"] == "visit_transition"]
        self.assertEqual(len(transitions), 1)
        self.assertEqual((transitions[0]["fromVisitId"], transitions[0]["visitId"], transitions[0]["mapId"]), ("1", "2", 429))
        self.assertEqual(rows[-1], dict(type="stopped", reason="operator_interrupt"))

    def test_empty_initial_combat_journal_uses_zero_watermark(self):
        def mutate(method, params, value, count):
            if method == observer.METHODS[0]:
                value.pop("latestSequence", None)
                value.update(events=[], nextSequence="0")
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 0)
        self.assertEqual(next(row for row in rows if row["type"] == "monitoring_start")["startAfterSequence"], "0")

    def test_loopback_and_rpc_allowlist_are_checked_before_transport(self):
        for url in ("http://example.com/rpc", "http://127.0.0.1/rpc", "http://127.0.0.1:8/rpc?secret=1",
                    "http://name:pass@127.0.0.1:8/rpc", "https://127.0.0.1:8/rpc"):
            with self.subTest(url=url), self.assertRaises(ValueError):
                observer.endpoint(url)
        with self.assertRaises(ValueError):
            observer.read(BINDING["rpcUrl"], "buddy-actions.follow", {})

    def test_transport_enforces_response_limit_and_no_rpc_error_text(self):
        for body in (b"x" * (observer.MAX_RESPONSE + 1), b'{"jsonrpc":"2.0","id":1,"error":{"message":"PRIVATE"}}'):
            with patch.object(observer.http.client, "HTTPConnection") as constructor:
                connection = constructor.return_value
                response = connection.getresponse.return_value
                response.status, response.read.return_value = 200, body
                with self.assertRaises(ValueError) as caught:
                    observer.read(BINDING["rpcUrl"], "session.describe", {})
                self.assertNotIn("PRIVATE", str(caught.exception))
                self.assertEqual(constructor.call_args.kwargs["timeout"], 5)
                response.read.assert_called_once_with(observer.MAX_RESPONSE + 1)
                connection.close.assert_called_once()

    def test_invalid_present_and_group_guid_types_are_fatal_not_unavailable(self):
        for present in (1, "bad"):
            def mutate(method, params, value, count):
                if method == "buddy-actions.encounter_observation":
                    value["players"]["1"]["present"] = present
            code, rows, _ = self.run_observer(mutate)
            self.assertEqual(code, 2)
            self.assertEqual((rows[-1]["type"], rows[-1]["reason"]),
                             ("coverage_gap", "invalid_observer_player_projection"))
            self.assertFalse(self.sleeps)
        for projection in ("buddy-party.state", "buddy-actions.encounter_observation"):
            for group_guid in (False, 0.0):
                def mutate(method, params, value, count):
                    if method == projection:
                        group = value["group"] if projection == "buddy-party.state" else value["party"]["group"]
                        group.update(known=False, groupGuid=group_guid)
                code, rows, _ = self.run_observer(mutate)
                self.assertEqual(code, 2)
                self.assertEqual((rows[-1]["type"], rows[-1]["reason"]),
                                 ("coverage_gap", "invalid_required_context_schema"))
                self.assertFalse(self.sleeps)

    def test_unavailable_page_identity_cannot_mask_invalid_reported_gap_range(self):
        def mutate(method, params, value, count):
            if method == observer.METHODS[0] and count == 2:
                value.pop("sessionId")
                value["gaps"] = [dict(fromSequence="12", throughSequence="11")]
        code, rows, _ = self.run_observer(mutate)
        self.assertEqual(code, 2)
        self.assertEqual(rows[-1]["reason"], "invalid_reported_combat_gap")
        self.assertFalse(any(row["type"] in ("binding_gap_sample", "observation") for row in rows))
        self.assertFalse(self.sleeps)


if __name__ == "__main__":
    unittest.main()
