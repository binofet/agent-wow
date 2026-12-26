"""Import local presentation settings into a freshly copied spectator client."""

import json
import re
import shutil
from pathlib import Path


ACCOUNT_UI_FILES = ("bindings-cache.wtf", "macros-cache.txt")
CHARACTER_UI_FILES = (*ACCOUNT_UI_FILES, "layout-local.txt")
ACCOUNT_DISPLAY = {"cameraDistanceMaxFactor", "profanityFilter"}
CHARACTER_DISPLAY = {"minimapZoom", "minimapInsideZoom", "showKeyring",
                     "playerStatLeftDropdown", "playerStatRightDropdown"}
ACCOUNT_ADDON_SETTINGS = ("AtlasLootFu.lua", "Bagnon.lua", "Blizzard_CombatLog.lua")
CHARACTER_ADDON_SETTINGS = ("Atlas.lua", "Bagnon.lua", "Blizzard_BattlefieldMinimap.lua",
                            "Blizzard_TimeManager.lua", "DBM-Core.lua")
RECOUNT_UI_KEYS = {"MainWindow", "MainWindowWidth", "MainWindowHeight", "MainWindowX", "MainWindowY",
                   "DetailWindowX", "DetailWindowY", "GraphWindowX", "GraphWindowY", "GraphWindowWidth",
                   "GraphWindowHeight", "Colors", "CurDataSet", "LockWindows", "Scaling"}
LUA_TOKENS = re.compile(r'--[^\r\n]*|"(?:[^"\\]|\\.)*"|[A-Za-z_]\w*|'
                        r'-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|\S')


def copy_settings(source, target, filenames):
    if source.is_symlink():
        raise RuntimeError("The source UI settings folder is a symbolic link")
    target.mkdir(mode=0o700, parents=True, exist_ok=True)
    for name in filenames:
        path = source / name
        if path.is_file() and not path.is_symlink():
            shutil.copyfile(path, target / name)


def copy_display_settings(source, target, allowed):
    path = source / "config-cache.wtf"
    if path.is_file() and not path.is_symlink():
        lines = []
        for line in path.read_text(errors="replace").splitlines():
            match = re.fullmatch(r'SET (\w+) "([0-9.]+)"', line)
            if match and match[1] in allowed:
                lines.append(line)
        if lines:
            (target / "config-cache.wtf").write_text("\n".join(lines) + "\n")


def copy_chat_layout(source, target):
    path = source / "chat-cache.txt"
    if not path.is_file() or path.is_symlink():
        return
    lines = []
    channel_list = False
    for line in path.read_text(errors="replace").splitlines():
        key = line.strip()
        if key in ("CHANNELS", "ZONECHANNELS"):
            channel_list = True
            lines.append(line)
        elif not channel_list or key == "END":
            channel_list = False
            lines.append(line)
    (target / path.name).write_text("\n".join(lines) + "\n")


def copy_addon_selection(source, target):
    path = source / "AddOns.txt"
    lines = []
    if path.is_file() and not path.is_symlink():
        lines = [line for line in path.read_text(errors="replace").splitlines()
                 if re.fullmatch(r'[A-Za-z0-9_-]+: (?:enabled|disabled)', line)
                 and not line.lower().startswith("warcraftbuddyspectator:")]
    lines.append("WarcraftBuddySpectator: enabled")
    (target / path.name).write_text("\n".join(lines) + "\n")


def read_recount_settings(config):
    # Stock SavedVariables are Lua literals. Parse the data without executing
    # Lua or copying the account file into the viewer.
    tokens = iter(token for token in LUA_TOKENS.findall(config) if not token.startswith("--"))
    current = next(tokens, None)

    def take(expected=None):
        nonlocal current
        if current is None or expected is not None and current != expected:
            raise ValueError("unexpected Recount setting")
        value = current
        current = next(tokens, None)
        return value

    def literal(depth=0):
        if depth > 24:
            raise ValueError("Recount table is too deeply nested")
        token = take()
        if token == "{":
            fields = {}
            array_index = 1
            while current != "}":
                if current == "[":
                    take("[")
                    key = literal(depth + 1)
                    if type(key) not in (int, str):
                        raise ValueError("unexpected Recount table key")
                    take("]")
                    take("=")
                else:
                    key = array_index
                    array_index += 1
                fields[key] = literal(depth + 1)
                if current != "}":
                    take(",")
            take("}")
            return fields
        if token in ("true", "false", "nil"):
            return {"true": True, "false": False, "nil": None}[token]
        return json.loads(token)

    try:
        take("RecountDB")
        take("=")
        data = literal()
    except ValueError as error:
        raise RuntimeError("The source Recount layout is not in the stock saved-variable format") from error
    if current is not None or not isinstance(data, dict):
        raise RuntimeError("The source Recount layout must contain one RecountDB table")
    return data


def lua_literal(value):
    if isinstance(value, dict):
        return "{" + ", ".join(f"[{lua_literal(k)}] = {lua_literal(v)}" for k, v in value.items()) + "}"
    if value is None:
        return "nil"
    return json.dumps(value, ensure_ascii=False, allow_nan=False)


def copy_recount_layout(source, target, from_key, to_key):
    config = source / "Recount.lua"
    data = {}
    if config.is_file() and not config.is_symlink():
        if config.stat().st_size > 128 << 10:
            raise RuntimeError("The source Recount account layout exceeds the UI import size limit")
        data = read_recount_settings(config.read_text())
    selected = data.get("profileKeys", {}).get(from_key, from_key)
    profile = data.get("profiles", {}).get(selected, {})
    layout = {key: value for key, value in profile.items() if key in RECOUNT_UI_KEYS}
    layout["MainWindowVis"] = True
    layout["AutoDeleteNewInstance"] = True
    layout["ConfirmDeleteInstance"] = False
    layout["ConfirmDeleteGroup"] = False
    layout["ConfirmDeleteRaid"] = False
    layout["DeleteNewInstanceOnly"] = True
    target_data = {"profileKeys": {to_key: "Copied UI"}, "profiles": {"Copied UI": layout}}
    (target / "Recount.lua").write_text("RecountDB = " + lua_literal(target_data) + "\n")


def raid_group_positions():
    # What the stock client saves when a player drags the eight raid groups
    # out. Two rows of four, right of the party frames, clear of the middle.
    return {str(n + 1): dict(point="TOPLEFT", relativePoint="TOPLEFT", x=140 + n % 4 * 92, y=-110 - n // 4 * 184,
                             settings={}) for n in range(8)}


def write_viewer_settings(work: Path, character: str | None, realm: str, *, recount=False, raid_groups=False):
    """Settings files the client and Recount read by themselves. Nothing is copied from a player.

    Both are stored by character. Without one, the spectator addon takes
    over this Recount profile and places the raid groups for whoever enters.
    """
    account = work / "WTF" / "Account" / "OBSERVER"
    if recount:
        # Every camera is a new client, so there is never old data to ask about.
        profile = dict(MainWindowVis=True, MainWindowMode=1, AutoDeleteNewInstance=False, DeleteJoinRaid=False,
                       DeleteJoinGroup=False, EnableSync=False,
                       MainWindow=dict(Position=dict(x=0, y=0, w=240, h=150)))
        folder = account / "SavedVariables"
        folder.mkdir(mode=0o700, parents=True, exist_ok=True)
        keys = {f"{character} - {realm}": "Viewer"} if character else {}
        (folder / "Recount.lua").write_text(
            "RecountDB = " + lua_literal(dict(profileKeys=keys, profiles=dict(Viewer=profile))) + "\n")
    if raid_groups and character:
        folder = account / realm / character / "SavedVariables"
        folder.mkdir(mode=0o700, parents=True, exist_ok=True)
        (folder / "Blizzard_RaidUI.lua").write_text(
            f"RAID_PULLOUT_POSITIONS = {lua_literal(raid_group_positions())}\nRAID_SINGLE_POSITIONS = {{}}\n")


def import_ui_profile(source: Path, work: Path, name: str, realm: str):
    source = source.resolve(strict=True)
    roots = (source / "WTF", source / "WTF" / "Account", source / "Interface")
    if any(path.is_symlink() for path in roots):
        raise RuntimeError("The source UI directories must stay inside the selected game directory")
    profiles = [path for path in (source / "WTF" / "Account").glob(f"*/*/{name}")
                if path.is_dir() and not any(part.is_symlink() for part in
                                             (path, path.parent, path.parent.parent))]
    if len(profiles) != 1:
        raise RuntimeError(f"Expected one regular-client UI profile for {name}; found {len(profiles)}")
    character = profiles[0]
    account = character.parent.parent
    addons = source / "Interface" / "AddOns"
    if not addons.is_dir() or addons.is_symlink() or any(path.is_symlink() for path in addons.rglob("*")):
        raise RuntimeError("The source AddOns directory is missing or contains a symbolic link")
    shutil.copytree(addons, work / "Interface" / "AddOns", dirs_exist_ok=True,
                    copy_function=shutil.copyfile,
                    ignore=shutil.ignore_patterns("WarcraftBuddySpectator", ".git", ".svn",
                                                 "*.bak", "*.old", "*.pre-*", "*.backup-*"))

    copied_account = work / "WTF" / "Account" / "OBSERVER"
    copied_character = copied_account / realm / name
    copy_settings(account, copied_account, ACCOUNT_UI_FILES)
    copy_settings(character, copied_character, CHARACTER_UI_FILES)
    copy_addon_selection(character, copied_character)
    copy_display_settings(account, copied_account, ACCOUNT_DISPLAY)
    copy_display_settings(character, copied_character, CHARACTER_DISPLAY)
    copy_chat_layout(character, copied_character)
    copied_account_addons = copied_account / "SavedVariables"
    copy_settings(account / "SavedVariables", copied_account_addons, ACCOUNT_ADDON_SETTINGS)
    copy_settings(character / "SavedVariables", copied_character / "SavedVariables", CHARACTER_ADDON_SETTINGS)
    copy_recount_layout(account / "SavedVariables", copied_account_addons,
                        f"{name} - {character.parent.name}", f"{name} - {realm}")
