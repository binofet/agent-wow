"""Derived "did this press start a cast?" labels for recorded presses.

A press's canonical outcome status (docs/policy-interface.md, section 5.5)
says what the transport did and what the server finally reported. Training
wants to know whether the server started the cast the press asked for: a
press rejected because a cast was already in progress definitely started
nothing, and a press whose bytes merely went out has no cast evidence at
all. The recording carries that evidence in the outcome payload:

  server_cast_start    the server began the cast
  server_cast_go       the cast ran to completion
  server_failure       SpellCastResult code, when server_failure_known is set
  server_failure_known

Five labels:

  started                     the server began the cast; the effect may or may
                              not have been verified
  rejected_cast_in_progress   result 105, SPELL_FAILED_SPELL_IN_PROGRESS: a
                              cast was already running, this press changed
                              nothing
  rejected_cooldown           result 67, SPELL_FAILED_NOT_READY: the spell or
                              the global cooldown was not ready
  rejected_other              another definitive server rejection (no power,
                              moving, line of sight, ...), or a press that was
                              never dispatched (status not_sent); in both
                              cases the cast definitively did not start
  unknown                     nothing definitive was recorded: the bytes went
                              out (status sent, phase transport_written) and
                              no server reply was ever reconciled

105 and 67 are AzerothCore SpellCastResult values
(src/server/shared/SharedDefines.h). A press whose server_failure is 40
(interrupted) or 12 (bad target) but whose server_cast_start is true DID
start its cast and is labelled started; the failure code stays in the
outcome record for whoever needs it.

The payload is the only direct cast evidence these recordings carry: the raw
observation feed has no per-unit cast state. Mana deltas and the next press's
result corroborate labels (and can resolve unknowns), but they are analysis
layered on top, not part of the label itself.

    import rows, castlabels
    for row in rows.rows(root):
        label = castlabels.label_press(row)
"""

CAST_IN_PROGRESS = 105  # SPELL_FAILED_SPELL_IN_PROGRESS
NOT_READY = 67          # SPELL_FAILED_NOT_READY

STARTED = "started"
REJECTED_CAST_IN_PROGRESS = "rejected_cast_in_progress"
REJECTED_COOLDOWN = "rejected_cooldown"
REJECTED_OTHER = "rejected_other"
UNKNOWN = "unknown"

LABELS = (STARTED, REJECTED_CAST_IN_PROGRESS, REJECTED_COOLDOWN, REJECTED_OTHER, UNKNOWN)


def cast_label(outcome):
    """The cast-start label of one joined final outcome record, or None.

    Expects what rows.rows() puts in row["outcome"]: the LAST outcome report
    for the press, which is the one that carries the reconciled payload.
    """
    if outcome is None:
        return UNKNOWN
    payload = outcome.get("payload") or {}
    if payload.get("server_cast_start") is True:
        return STARTED
    status = outcome.get("status")
    if status == "accepted":
        return STARTED  # a confirmed effect implies the cast ran
    if status == "failed" and payload.get("server_failure_known") is True:
        code = payload.get("server_failure")
        if code == CAST_IN_PROGRESS:
            return REJECTED_CAST_IN_PROGRESS
        if code == NOT_READY:
            return REJECTED_COOLDOWN
        return REJECTED_OTHER
    if status == "not_sent":
        return REJECTED_OTHER  # never dispatched; no cast could have started
    return UNKNOWN  # sent/transport_written, unknown status, or no evidence


def label_press(row):
    """The cast-start label of one row yielded by rows.rows()."""
    return cast_label(row.get("outcome"))