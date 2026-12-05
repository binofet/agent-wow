"""Bounded, read-only observation of one explicitly handed-off companion."""
import http.client
import ipaddress
import json
import math
import re
import time
from urllib.parse import urlsplit

from demonstration_ingest import NativeJournal, integer, utc_now
from recount_events import guid


METHODS = ("buddy-world.combat_events", "buddy-actions.encounter_observation", "buddy-party.state")
MAX_RESPONSE = 2 * 1024 * 1024
FACTS = set("guid entry present mapKnown mapId aliveKnown alive healthKnown health maxHealth "
            "classKnown classId raceKnown raceId levelKnown level powerKnown powerType power maxPower "
            "positionKnown positionRevision positionAgeKnown positionAgeMs positionInferred positionEstimated "
            "x y z orientation movementKnown moving combatKnown inCombat selectedTargetGuid "
            "unitFlagsKnown unitFlags observationAgeMs attackable victimKnown victimGuid attackAgeMs ageMs targetKnown targetGuid "
            "spellId castId remainingMs durationMs startedAtUnixMs known expiresAtUnixMs casterGuid "
            "stacks auraTypeKnown debuff harmful complete revision fullRevision slot flags casterLevel "
            "stacksOrCharges maxDurationMs positive negative durationKnown metadataKnown dispelType castCount".split())
FAILURES = {
    "explicit numeric loopback HTTP RPC required": "invalid_observer_endpoint",
    "observer RPC unavailable or response too large": "rpc_unavailable_or_response_too_large",
    "invalid observer RPC result": "invalid_rpc_result",
    "observer body replaced": "observer_body_replaced",
    "invalid required context schema": "invalid_required_context_schema",
    "installed read reflection required": "installed_read_reflection_required",
    "known different group observed": "known_different_group",
    "invalid observed actor roster": "invalid_actor_roster",
    "observer self marker mismatch": "observer_self_mismatch",
    "invalid observer player projection": "invalid_observer_player_projection",
    "known observer player GUID changed": "known_observer_guid_changed",
    "invalid target observation projection": "invalid_target_projection",
    "target observation bound exceeded": "target_observation_bound_exceeded",
    "visit regressed or map changed without transition": "invalid_visit_transition",
    "combat observer replaced": "combat_observer_replaced",
    "noncontiguous or regressing combat page": "combat_page_regressed_or_noncontiguous",
    "invalid reported combat gap": "invalid_reported_combat_gap",
}


def endpoint(url):
    value = urlsplit(url)
    if (value.scheme != "http" or value.username is not None or value.password is not None
            or value.query or value.fragment or value.path != "/rpc" or not value.port
            or not ipaddress.ip_address(value.hostname).is_loopback):
        raise ValueError("explicit numeric loopback HTTP RPC required")
    return value


def read(url, method, params):
    """No environment proxies, redirects, game writes or unbounded responses."""
    if method not in ("session.describe", *METHODS):
        raise ValueError("read-only observer method required")
    target = endpoint(url)
    connection = http.client.HTTPConnection(target.hostname, target.port, timeout=5)
    try:
        connection.request("POST", target.path, json.dumps(dict(jsonrpc="2.0", id=1, method=method, params=params)),
                           {"Content-Type": "application/json"})
        response = connection.getresponse()
        body = response.read(MAX_RESPONSE + 1)
        if response.status != 200 or len(body) > MAX_RESPONSE:
            raise ValueError("observer RPC unavailable or response too large")
        value = json.loads(body)
        if (not isinstance(value, dict) or value.get("jsonrpc") != "2.0" or value.get("id") != 1
                or "error" in value or not isinstance(value.get("result"), dict)):
            raise ValueError("invalid observer RPC result")
        return value["result"]
    finally:
        connection.close()


def facts(row):
    """Explicit semantic fields only; names and arbitrary source strings leave RAM here."""
    if not isinstance(row, dict):
        raise ValueError("semantic object required")
    out = {}
    for key, value in row.items():
        if key in FACTS and (isinstance(value, (bool, int, float)) or
                             isinstance(value, str) and re.fullmatch(r"0|[1-9][0-9]{0,19}", value)):
            if isinstance(value, float) and not math.isfinite(value):
                raise ValueError("invalid semantic number")
            out[key] = value
        elif key in ("attackObservation", "activeCast", "visibleAuras"):
            out[key] = facts(value)
        elif key in ("auras", "slots") and isinstance(value, list):
            if len(value) > 256:
                raise ValueError("semantic aura bound exceeded")
            out[key] = [facts(aura) for aura in value]
        elif key in ("clearedSlots", "auraTypes") and isinstance(value, list):
            if len(value) > 256 or any(integer(number) >= 2**32 for number in value):
                raise ValueError("invalid semantic aura number list")
            out[key] = list(value)
    return out


def identity_ready(value, session, observer=None, field="selfGuid"):
    """Unknown required identity can wait; known mismatches and bad types cannot."""
    if not isinstance(value, dict):
        raise ValueError("invalid required context schema")
    sid = value.get("sessionId")
    ready = sid not in (None, "")
    if ready:
        if not isinstance(sid, str):
            raise ValueError("invalid required context schema")
        if sid != session:
            raise ValueError("observer body replaced")
    if observer is not None:
        candidate = value.get(field)
        if candidate is not None and (isinstance(candidate, bool) or not isinstance(candidate, (str, int))):
            raise ValueError("invalid required context schema")
        if candidate in (None, "0", 0):
            ready = False
        elif guid(candidate) != observer:
            raise ValueError("observer body replaced")
    return ready


def observe(binding, write, once=False):
    """Start at a verified current watermark; never replay pre-handoff combat."""
    decoder = None
    try:
        url = binding["rpcUrl"]
        endpoint(url)
        decoder = NativeJournal(binding)
        group_id = guid(binding["groupGuid"])
        if len(decoder.actors) > 40:
            raise ValueError("actor bound exceeded")
        def inspect_catalog():
            catalog = read(url, "session.describe", {})
            ready = identity_ready(catalog, decoder.session, decoder.observer, "characterGuid")
            rows = catalog.get("methods", []) + catalog.get("hostMethods", [])
            methods = {row["name"]: row for row in rows}
            if len(methods) != len(rows) or any(methods.get(name, {}).get("effect") != "read" for name in METHODS):
                raise ValueError("installed read reflection required")
            return ready

        catalog_ready = inspect_catalog()
        visit = None
        started, binding_gap, recovery_gap, recovery_through = False, None, None, None

        def gap_sample(reason, before, after):
            return dict(type="binding_gap_sample", reason=reason, beforeUtc=before, afterUtc=after,
                        sessionId=decoder.session, selfGuid=decoder.observer, expectedGroupGuid=group_id,
                        stateSamples="unknown", humanControl="not_established_by_feed", intent="unavailable",
                        uninterruptedBenchmark=False)

        def sample():
            nonlocal visit, catalog_ready
            before = utc_now()
            if not catalog_ready:
                catalog_ready = inspect_catalog()
            party = read(url, "buddy-party.state", {})
            observation = read(url, "buddy-actions.encounter_observation", {})
            after = utc_now()
            identities_ready = [catalog_ready, identity_ready(party, decoder.session),
                                identity_ready(observation, decoder.session, decoder.observer)]
            players, targets = observation.get("players", {}), observation.get("targets", {})
            if not isinstance(players, dict) or not isinstance(players.get(decoder.observer, {}), dict):
                raise ValueError("invalid observer player projection")
            if not isinstance(targets, dict):
                raise ValueError("invalid target observation projection")
            if len(targets) > 4096:
                raise ValueError("target observation bound exceeded")
            own = players.get(decoder.observer, {})
            if own.get("present") is not None and not isinstance(own["present"], bool):
                raise ValueError("invalid observer player projection")
            own_guid = own.get("guid")
            if own_guid is not None and (isinstance(own_guid, bool) or not isinstance(own_guid, (str, int))):
                raise ValueError("invalid observer player projection")
            if own_guid not in (None, "0", 0):
                try:
                    own_guid = guid(own_guid)
                except ValueError:
                    raise ValueError("invalid observer player projection") from None
                if own_guid != decoder.observer:
                    raise ValueError("known observer player GUID changed")
            rosters = []
            unavailable = "observer_identity_unavailable" if not all(identities_ready) else None
            if own_guid in (None, "0", 0) or own.get("present") is not True:
                unavailable = unavailable or "observer_view_unavailable"
            for group in (party.get("group", {}), observation.get("party", {}).get("group", {})):
                if not isinstance(group, dict):
                    raise ValueError("invalid required context schema")
                if any(group.get(key) is not None and not isinstance(group[key], bool) for key in ("known", "inGroup")):
                    raise ValueError("invalid required context schema")
                reported = group.get("groupGuid")
                if reported is not None:
                    try:
                        reported = str(integer(reported))
                    except ValueError:
                        raise ValueError("invalid required context schema") from None
                if group.get("known") is True and reported not in (None, "0", 0) and str(reported) != group_id:
                    raise ValueError("known different group observed")
                members = group.get("members", [])
                identities = {guid(member["guid"]): member for member in members}
                if (len(identities) != len(members) or len(members) > 40 or
                        any(member.get("self") is not None and not isinstance(member["self"], bool)
                            for member in identities.values())):
                    raise ValueError("invalid observed actor roster")
                marked_self = {actor for actor, member in identities.items() if member.get("self") is True}
                if marked_self - {decoder.observer}:
                    raise ValueError("observer self marker mismatch")
                if decoder.observer not in marked_self:
                    unavailable = unavailable or "observer_self_marker_unavailable"
                if (group.get("known") is not True or group.get("inGroup") is not True
                        or reported in (None, "0", 0)):
                    unavailable = unavailable or "group_context_unavailable"
                elif not decoder.actors.issubset(identities):
                    unavailable = unavailable or "configured_actor_membership_unavailable"
                rosters.append(identities)
            visit_id = integer(0 if observation.get("visitId") is None else observation["visitId"])
            map_id = observation.get("mapId", 0)  # A positive bound visit establishes map context; map zero is valid.
            map_id = integer(map_id) if map_id is not None else None
            if visit is not None and visit_id and visit_id < int(visit[0]):
                raise ValueError("visit regressed or map changed without transition")
            current = (str(visit_id), map_id) if visit_id and map_id is not None else None
            if current is None:
                unavailable = unavailable or "observer_visit_or_map_unavailable"
            elif visit is not None and current != visit and int(current[0]) <= int(visit[0]):
                raise ValueError("visit regressed or map changed without transition")
            if unavailable:
                return gap_sample(unavailable, before, after)
            availability = {}
            for actor in decoder.actors:
                online = [roster[actor].get("online") for roster in rosters]
                online = [value if isinstance(value, bool) else None for value in online]
                availability[actor] = dict(partyOnline=online[0], encounterOnline=online[1],
                                           confirmedOnline=all(value is True for value in online))
            if visit is not None and current != visit:
                write(dict(type="visit_transition", fromVisitId=visit[0], fromMapId=visit[1], visitId=current[0], mapId=current[1]))
                decoder.related.clear()
            visit = current
            relevant = set(decoder.related)
            for actor in decoder.actors:
                selected = players.get(actor, {}).get("selectedTargetGuid")
                if selected not in (None, "0", 0):
                    relevant.add(guid(selected))
            for target, row in targets.items():
                attack = row.get("attackObservation", {})
                if attack.get("victimKnown") is True and str(attack.get("victimGuid")) in decoder.actors:
                    relevant.add(guid(target))
            result = dict(type="semantic_sample", observedAtUtc=after, beforeUtc=before, afterUtc=after,
                        sessionId=decoder.session,
                        selfGuid=decoder.observer, subjectGuid=decoder.subject, groupGuid=group_id,
                        visitId=visit[0], mapId=visit[1],
                        actorAvailability=availability,
                        subjectConfirmedOnline=availability[decoder.subject]["confirmedOnline"],
                        actors={actor: facts(players[actor]) for actor in decoder.actors if actor in players},
                        targets={target: facts(row) for target, row in targets.items() if target in relevant},
                        nearbyCreaturesComplete=observation.get("nearbyCreaturesComplete") is True,
                        positionEvidence="companion_observed_state; may_be_stale_inferred_or_estimated",
                        availabilityEvidence="sampled_group_flags; cached_state_does_not_establish_fresh_intent",
                        humanControl="not_established_by_feed", intent="unavailable", dungeonCompletion="not_inferred")
            support = observation.get("support", {})
            if "playerAuras" in support:
                auras = support["playerAuras"]
                if not isinstance(auras, list) or len(auras) > 40:
                    raise ValueError("player aura target bound exceeded")
                result["support"] = dict(playerAuras=[facts(row) for row in auras
                    if guid(row["targetGuid"]) in decoder.actors])
            return result

        def wait_for_context(row=None):
            nonlocal binding_gap, recovery_gap, recovery_through
            while True:
                row = sample() if row is None else row
                if row["type"] == "binding_gap_sample":
                    if binding_gap is None:
                        binding_gap = dict(fromUtc=row["beforeUtc"],
                                           afterSequence=str(decoder.sequence) if started else None)
                    write(dict(row, afterSequence=binding_gap["afterSequence"]))
                    if once:
                        return None
                    time.sleep(1)
                    row = None
                    continue
                if binding_gap is not None:
                    restored = dict(binding_gap, throughUtc=row["afterUtc"])
                    write(dict(restored, type="binding_restored", sessionId=decoder.session,
                               selfGuid=decoder.observer, groupGuid=group_id, uninterruptedBenchmark=False))
                    if started:
                        recovery_gap = dict(restored, **(dict(fromUtc=recovery_gap["fromUtc"],
                            afterSequence=recovery_gap["afterSequence"]) if recovery_gap else {}))
                        recovery_through = None
                    binding_gap = None
                return row

        initial = wait_for_context()
        if initial is None:
            return 2
        while True:
            before = utc_now()
            head = read(url, METHODS[0], dict(sessionId=decoder.session, afterSequence="0", limit=1))
            integer(head.get("latestSequence", 0))
            if identity_ready(head, decoder.session, decoder.observer):
                break
            initial = wait_for_context(gap_sample("combat_identity_unavailable", before, utc_now()))
            if initial is None:
                return 2
        watermark = integer(head.get("latestSequence", 0))
        decoder.sequence = watermark
        started = True
        write(dict(type="monitoring_start", sessionId=decoder.session, selfGuid=decoder.observer,
                   subjectGuid=decoder.subject, groupGuid=group_id, startAfterSequence=str(watermark),
                   humanControl="not_established_by_feed", humanControlEvidence=binding.get("humanControlEvidence")))
        write(initial)
        next_sample = time.monotonic() + 1
        while True:
            if time.monotonic() >= next_sample:
                current_sample = wait_for_context()
                if current_sample is None:
                    return 2
                write(current_sample)
                next_sample = time.monotonic() + 1
            after = decoder.sequence
            before = utc_now()
            page = read(url, METHODS[0], dict(sessionId=decoder.session, afterSequence=str(after), limit=128))
            page_ready = identity_ready(page, decoder.session, decoder.observer)
            head = integer(page.get("latestSequence", 0))
            events = page.get("events", [])
            end = integer(page.get("nextSequence", after))
            if (head < watermark or len(events) > 128 or end != after + len(events) or end > head
                    or bool(page.get("hasMore", False)) != (end < head)
                    or any(integer(event["sequence"], 1) != after + i + 1 for i, event in enumerate(events))):
                raise ValueError("noncontiguous or regressing combat page")
            gaps = page.get("gaps", [])
            if not isinstance(gaps, list):
                raise ValueError("invalid reported combat gap")
            reported_gaps = []
            for gap in gaps:
                first, last = integer(gap["fromSequence"], 1), integer(gap["throughSequence"], 1)
                if not after < first <= last <= end:
                    raise ValueError("invalid reported combat gap")
                reported_gaps.append((first, last))
            if not page_ready:
                current_sample = wait_for_context(gap_sample("combat_identity_unavailable", before, utc_now()))
                if current_sample is None:
                    return 2
                write(current_sample)
                next_sample = time.monotonic() + 1
                continue
            watermark = head
            if recovery_gap is not None and recovery_through is None:
                recovery_through = head
            for first, last in reported_gaps:
                write(dict(type="coverage_gap", reason="native_reported_durability_gap",
                           fromSequence=str(first), throughSequence=str(last)))
            for event in events:
                for row in decoder.parse(json.dumps(event)):
                    if recovery_gap is not None and integer(event["sequence"]) <= recovery_through:
                        row = dict(row, groupContextGap=dict(recovery_gap, throughSequence=str(recovery_through),
                                   eventGroupContext="unverified", stateSamples="unknown", uninterruptedBenchmark=False))
                    write(row)
            if recovery_gap is not None and end >= recovery_through:
                recovery_gap, recovery_through = None, None
            if once:
                write(dict(type="snapshot_end", throughSequence=str(decoder.sequence), remainingEvents=head - end))
                return 0
            if not page.get("hasMore"):
                time.sleep(0.25)
    except KeyboardInterrupt:
        write(dict(type="stopped", reason="operator_interrupt"))
        return 0
    except (OSError, ValueError, KeyError, TypeError, AttributeError, http.client.HTTPException) as error:
        reason = FAILURES.get(str(error)) if type(error) is ValueError else None
        write(dict(type="coverage_gap", reason=reason or "observer_unavailable_or_identity_changed", errorType=type(error).__name__,
                   throughSequence=str(decoder.sequence) if decoder else None))
        return 2
