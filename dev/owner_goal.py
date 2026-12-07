"""Facts for an explicit external owner commission; no gameplay selection."""
import copy
import hashlib
import json
import re


class GoalError(ValueError):
    pass


class ExternalOwnerRequest(dict):
    """Private host provenance. A model/chat JSON object cannot construct this."""
    def __init__(self, *args, owned_goal_check=None, **kwargs):
        super().__init__(*args, **kwargs)
        self.owned_goal_check = owned_goal_check


def parse_goal(value, character_guid):
    if not isinstance(value, dict) or set(value) - {
            'version', 'id', 'sessionId', 'selfGuid', 'originalRequestRef', 'originalRequestSHA256', 'purpose', 'status', 'completion'}:
        raise GoalError('External owner goal schema is invalid')
    result = copy.deepcopy(value)
    if (type(result.get('version')) is not int or result['version'] != 1
            or not isinstance(result.get('id'), str) or re.fullmatch(r'[A-Za-z0-9_.:-]{1,80}', result['id']) is None
            or not isinstance(result.get('sessionId'), str) or re.fullmatch(r'[A-Za-z0-9._-]{1,128}', result['sessionId']) is None
            or result.get('selfGuid') != str(character_guid)
            or not isinstance(result.get('originalRequestRef'), str) or not 1 <= len(result['originalRequestRef']) <= 1024
            or not isinstance(result.get('originalRequestSHA256'), str) or re.fullmatch('[a-f0-9]{64}',result['originalRequestSHA256']) is None
            or not isinstance(result.get('purpose'), str) or not 1 <= len(result['purpose']) <= 4096
            or result.get('status') not in ('active', 'cancelled')):
        raise GoalError('External owner goal requires exact body and original human request reference')
    completion = result.get('completion')
    if completion is not None:
        ids = completion.get('targetGuids', []) if isinstance(completion, dict) else None
        entries = completion.get('creatureEntries', []) if isinstance(completion, dict) else None
        if (not isinstance(completion, dict) or set(completion) - {'kind', 'targetGuids', 'creatureEntries'}
                or completion.get('kind') != 'observed_deaths' or not isinstance(ids, list) or not isinstance(entries, list)
                or not 1 <= len(ids) + len(entries) <= 256
                or any(not isinstance(guid, str) or re.fullmatch(r'[1-9][0-9]{0,19}', guid) is None
                       or int(guid) >= 2**64 for guid in ids) or len(set(ids)) != len(ids)
                or any(type(entry) is not int or not 0 < entry < 2**32 for entry in entries)
                or len(set(entries)) != len(entries)):
            raise GoalError('External goal completion needs explicit observed-body death criteria')
    return result


def goal_identity(goal):
    return {key: copy.deepcopy(value) for key, value in goal.items() if key != 'status'}


def request_key(goal, planner_request):
    payload = json.dumps([goal_identity(goal), planner_request], sort_keys=True, separators=(',', ':')).encode()
    return hashlib.sha256(payload).hexdigest()
