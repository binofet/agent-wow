"""Run the maintained addon against CPU-only Lua 5.1 frame/event mocks."""

from pathlib import Path
import shutil
import subprocess
import unittest


MOCK_CLIENT = r'''
local frames, titles, buttons = {}, {}, {}
local zooms, starts, stops, screenshots, bindings = {}, {}, {}, 0, {}
local function frame(parent)
    local f = { parent = parent, visible = true, scripts = {}, events = {}, points = {} }
    function f:SetSize(width, height) self.width, self.height = width, height end
    function f:SetPoint(...) self.point = {...}; self.points[#self.points + 1] = self.point end
    function f:ClearAllPoints() self.points = {}; self.point = nil end
    function f:SetFrameStrata(value) self.strata = value end
    function f:SetText(value) self.text = value end
    function f:SetScale(value) self.scale = value end
    function f:SetClampedToScreen(value) self.clamped = value end
    function f:Show() self.visible = true end
    function f:Hide()
        self.visible = false
        if self.scripts.OnHide then self.scripts.OnHide(self) end
    end
    function f:RegisterEvent(event) self.events[event] = true end
    function f:UnregisterEvent(event) self.events[event] = nil end
    function f:SetScript(event, fn) self.scripts[event] = fn end
    function f:CreateFontString()
        local title = frame(self)
        titles[#titles + 1] = title
        return title
    end
    return f
end
UIParent = frame(nil)
function CreateFrame(kind, _, parent)
    local f = frame(parent)
    frames[#frames + 1] = f
    if kind == "Button" then buttons[#buttons + 1] = f end
    return f
end
function GetRealmName() return realm end
function UnitName() return "Observed" end
function GetBindingAction(key) return bindings[key] or "" end
function SetBinding(key, value) bindings[key] = value end
function CameraZoomOut(amount) zooms[#zooms + 1] = amount end
function CameraZoomIn() error("unexpected zoom-in input") end
function MoveViewLeftStart() starts[#starts + 1] = "left" end
function MoveViewLeftStop() stops[#stops + 1] = "left" end
function MoveViewRightStart() starts[#starts + 1] = "right" end
function MoveViewRightStop() stops[#stops + 1] = "right" end
function Screenshot() screenshots = screenshots + 1 end
local barToggles, barUpdates, combat = {}, 0, false
local now, combatLogClears = 100, 0
function GetTime() return now end
function CombatLogClearEntries() combatLogClears = combatLogClears + 1 end
function InCombatLockdown() return combat end
function SetActionBarToggles(...) barToggles[#barToggles + 1] = {...} end
function MultiActionBar_Update() barUpdates = barUpdates + 1 end

local chatGroups = {}
ChatFrame1 = frame(UIParent)
function ChatFrame1:IsEventRegistered(name) return self.events[name] == true end
function ChatFrame_AddMessageGroup(chat, group)
    chatGroups[#chatGroups + 1] = group
    chat.events["CHAT_MSG_" .. group] = true
end

local saved, window = 0, frame(UIParent)
window:SetSize(310, 220)
window:SetScale(0.8)
window:SetPoint("CENTER", UIParent, "CENTER", 30, 40)
function window:SavePosition() saved = saved + 1; self.savedPoint = self.point end
Recount = { MainWindow = window, untouchedHistory = { damage = 123 } }

local function event(name, arg)
    local startup = frames[1]
    startup.scripts.OnEvent(startup, name, arg)
end
local function shown(f)
    return f.visible and (not f.parent or shown(f.parent))
end
local function tick(elapsed)
    for _, f in ipairs(frames) do
        if shown(f) and f.scripts.OnUpdate then f.scripts.OnUpdate(f, elapsed) end
    end
end
local function enter()
    event("PLAYER_LOGIN")
    event("PLAYER_ENTERING_WORLD")
    tick(0.01)
end
local function settle()
    tick(4.1)
    tick(4.1)
end
'''


class SpectatorAddonTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.lua = shutil.which("lua5.1")
        if cls.lua is None:
            raise RuntimeError("the maintained addon test requires Lua 5.1")
        cls.addon = Path(__file__).resolve().parents[1] / "addons/WarcraftBuddySpectator/WarcraftBuddySpectator.lua"

    def run_addon(self, setup, assertions):
        program = MOCK_CLIENT + "\n" + setup + "\nassert(loadfile(arg[1]))()\n" + assertions
        result = subprocess.run([self.lua, "-", str(self.addon)], input=program, text=True,
                                capture_output=True, timeout=5)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_hidden_controls_preserve_orbit_settle_and_saved_recount_position(self):
        self.run_addon('''
realm = "Buddy Live"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 10, orbit = "right",
    captureScreenshot = false, openRecount = true, recountPlacement = "bottom-right" }
''', '''
enter()
assert(frames[2].visible, "hidden controls must not hide the orbit frame")
assert(not titles[1].visible and #buttons == 4)
for _, b in ipairs(buttons) do assert(not b.visible, "invisible controls must not stay clickable") end
assert(#zooms == 1 and zooms[1] == 10)
assert(#starts == 1 and starts[1] == "right" and #stops == 0)
tick(0.3); tick(0.3)
assert(#stops == 1 and stops[1] == "right")
assert(saved == 0, "placement must wait for world/camera settling")
tick(4.1)
assert(saved == 1 and window.clamped and window.visible)
assert(window.point[1] == "BOTTOMRIGHT" and window.point[2] == UIParent)
assert(window.point[3] == "BOTTOMRIGHT" and window.point[4] == -16 and window.point[5] == 200)
assert(window.savedPoint == window.point)
assert(window.width == 310 and window.height == 220 and window.scale == 0.8)
assert(Recount.untouchedHistory.damage == 123 and screenshots == 0)
tick(20); event("PLAYER_ENTERING_WORLD"); tick(20)
assert(saved == 1 and #starts == 1 and #stops == 1, "startup is one-shot")
''')

    def test_settings_for_a_character_chosen_after_the_client_started(self):
        self.run_addon('''
realm = "Buddy Live"
Recount.db = { profile = { ConfirmDeleteInstance = true, MainWindow = { Buttons = true, Position = { w = 140 } } },
    profiles = { Viewer = { AutoDeleteNewInstance = false, MainWindow = { Position = { x = 0, y = 0, w = 240, h = 150 } } } } }
function Recount:RestoreMainWindowPosition(x, y, w, h) restored = { x, y, w, h } end
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false,
    recountProfile = "Viewer", raidGroups = { ["1"] = { x = 140 } } }
''', '''
enter()
local profile = Recount.db.profile
assert(profile.AutoDeleteNewInstance == false and profile.ConfirmDeleteInstance)
assert(profile.MainWindow.Buttons and profile.MainWindow.Position.w == 240 and restored[3] == 240)
RAID_PULLOUT_POSITIONS = {}
event("ADDON_LOADED", "Blizzard_CombatText")
assert(next(RAID_PULLOUT_POSITIONS) == nil)
event("ADDON_LOADED", "Blizzard_RaidUI")
assert(RAID_PULLOUT_POSITIONS["1"].x == 140)
''')

    def test_visible_controls_default_and_unrequested_position_are_preserved(self):
        self.run_addon('''
realm = "Buddy Playback"
WarcraftBuddyRecorderCamera = { zoomOut = 0, orbit = "none", captureScreenshot = false, openRecount = true }
''', '''
enter(); settle()
assert(titles[1].visible and #buttons == 4)
for _, b in ipairs(buttons) do assert(b.visible) end
assert(window.point[1] == "CENTER" and saved == 0)
assert(window.width == 310 and window.height == 220 and window.scale == 0.8)
assert(#starts == 0 and screenshots == 0)
''')

    def test_real_realm_does_not_create_controls_move_camera_or_recount(self):
        self.run_addon('''
realm = "A Regular Realm"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 10, orbit = "left",
    captureScreenshot = false, openRecount = true, recountPlacement = "bottom-right" }
''', '''
enter(); settle()
assert(#frames == 1 and #titles == 0 and #buttons == 0)
assert(#starts == 0 and #stops == 0 and #zooms == 0 and screenshots == 0)
assert(saved == 0 and window.point[1] == "CENTER")
assert(next(bindings) == nil and Recount.untouchedHistory.damage == 123)
''')

    def test_live_viewer_shows_bottom_and_right_action_bars_after_combat(self):
        self.run_addon('''
realm = "Buddy Live (Party Chat)"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
''', '''
combat = true
enter()
assert(#barToggles == 0 and frames[1].events.PLAYER_REGEN_ENABLED, "protected bars wait for combat to end")
combat = false
SHOW_MULTI_ACTIONBAR_4, ALWAYS_SHOW_MULTIBARS = "1", "1"
event("PLAYER_REGEN_ENABLED")
local t = barToggles[1]
assert(#barToggles == 1 and t[1] == 1 and t[2] == 1 and t[3] == 1 and barUpdates == 1)
assert(t[4] == "1" and t[5] == "1", "right bar 2 and always-show keep their stored values")
assert(SHOW_MULTI_ACTIONBAR_1 == 1 and SHOW_MULTI_ACTIONBAR_2 == 1 and SHOW_MULTI_ACTIONBAR_3 == 1)
-- The stored toggles arrive after world entry and would hide the bars again.
SHOW_MULTI_ACTIONBAR_1, SHOW_MULTI_ACTIONBAR_2, SHOW_MULTI_ACTIONBAR_3 = nil, nil, nil
event("VARIABLES_LOADED")
assert(#barToggles == 2 and SHOW_MULTI_ACTIONBAR_1 == 1 and SHOW_MULTI_ACTIONBAR_3 == 1)
''')

    def test_chat_frame_gains_system_and_party_groups(self):
        expected = "PARTY PARTY_LEADER SYSTEM"
        for realm in ("Buddy Live", "Buddy Live (Party Chat)", "Buddy Playback"):
            with self.subTest(realm=realm):
                self.run_addon('''
realm = "%s"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
ChatFrame1.events.CHAT_MSG_SAY = true
''' % realm, '''
enter()
table.sort(chatGroups)
assert(table.concat(chatGroups, " ") == "%s", table.concat(chatGroups, " "))
event("PLAYER_ENTERING_WORLD")
assert(#chatGroups == %d, "registered groups are not added twice")
''' % (expected, len(expected.split())))

    def test_chat_lines_have_the_stock_colours(self):
        for realm, coloured in (("Buddy Live", "true"), ("Buddy Playback", "true"), ("A Regular Realm", "false")):
            with self.subTest(realm=realm):
                self.run_addon('''
realm = "%s"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
ChatTypeInfo = { PARTY = {}, LOOT = {} }
''' % realm, '''
enter()
local party = ChatTypeInfo.PARTY
assert((party.r == 170 / 255 and party.b == 1) == %s, "party talk is light blue")
if party.r then
    party.r = 1
    event("VARIABLES_LOADED")
    assert(party.r == 170 / 255, "stored settings that arrive later do not turn the lines white")
end
''' % coloured)

    def test_live_chat_is_large_enough_for_a_phone(self):
        for realm, large in (("Buddy Live", "true"), ("Buddy Live (Party Chat)", "true"), ("Buddy Playback", "false")):
            with self.subTest(realm=realm):
                self.run_addon('''
realm = "%s"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
cvars, shade = {}, nil
function SetCVar(name, value) cvars[name] = value end
function ChatFrame1:GetFont() return "font", self.fontSize or 14, "" end
function ChatFrame1:SetFont(_, size) self.fontSize = size end
function ChatFrame1:SetShadowOffset() end
function ChatFrame1:SetShadowColor() end
function FCF_SetWindowColor(_, _, _, _, unsaved) assert(unsaved) end
function FCF_SetWindowAlpha(_, alpha, unsaved) assert(unsaved); shade = alpha end
''' % realm, '''
enter()
assert((ChatFrame1.fontSize == 18 and shade > 0.5) == %s)
assert((cvars.chatBubbles == "1" and cvars.chatBubblesParty == "1") == %s)
''' % (large, large))

    def test_live_chat_frame_gains_what_is_heard_nearby(self):
        self.run_addon('''
realm = "Buddy Live"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
ChatTypeGroup = {}
for _, group in ipairs({ "SAY", "MONSTER_SAY", "LOOT", "PARTY" }) do
    ChatTypeGroup[group] = { "CHAT_MSG_" .. group }
end
''', '''
enter()
event("PLAYER_ENTERING_WORLD")
table.sort(chatGroups)
assert(table.concat(chatGroups, " ") == "LOOT MONSTER_SAY PARTY PARTY_LEADER SAY SYSTEM", table.concat(chatGroups, " "))
''')

    def test_viewer_does_not_say_that_it_is_away(self):
        for realm, filters in (("Buddy Live", 1), ("Buddy Playback", 1), ("A Regular Realm", 0)):
            with self.subTest(realm=realm):
                self.run_addon('''
realm = "%s"
MARKED_AFK, MARKED_AFK_MESSAGE = "You are now Away.", "You are now Away: %%s"
CLEARED_AFK = "You are no longer Away."
filters = {}
function ChatFrame_AddMessageEventFilter(name, fn) filters[#filters + 1] = { name, fn } end
''' % realm, '''
event("PLAYER_LOGIN"); event("PLAYER_LOGIN")
assert(#filters == %d)
if filters[1] then
    assert(filters[1][1] == "CHAT_MSG_SYSTEM")
    local drop = filters[1][2]
    for _, text in ipairs({ "You are now Away: Away", "You are now Away.", "You are no longer Away." }) do
        assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", text) == true, text)
    end
    for _, text in ipairs({ "You are now the group leader.", "Quest accepted: Away", "" }) do
        assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", text) == false, text)
    end
    assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", nil) == false)
end
''' % filters)

    def test_the_group_a_viewer_finds_is_not_told_as_news(self):
        self.run_addon('''
realm = "Buddy Live"
ERR_JOINED_GROUP_S, ERR_NEW_LOOT_METHOD_S = "%s joins the party.", "Looting changed to %s."
ERR_SET_LOOT_THRESHOLD_S = "Loot threshold set to %s."
function ChatFrame_AddMessageEventFilter(_, fn) drop = fn end
''', '''
event("PLAYER_LOGIN")
local news = { "Somebody joins the party.", "Looting changed to Group Loot.", "Loot threshold set to Uncommon." }
assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", news[1]) == false)
event("PLAYER_ENTERING_WORLD")
for _, text in ipairs(news) do
    assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", text) == true, text)
end
for _, text in ipairs({ "Somebody joins the partyX", "Somebody has died.", "Quest accepted: A Test" }) do
    assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", text) == false, text)
end
now = now + 11
for _, text in ipairs(news) do
    assert(drop(ChatFrame1, "CHAT_MSG_SYSTEM", text) == false, text)
end
''')

    def test_real_realm_chat_frame_is_untouched(self):
        self.run_addon('''
realm = "A Regular Realm"
WarcraftBuddyRecorderCamera = nil
''', '''
enter(); settle()
assert(#chatGroups == 0)
''')

    def test_real_realm_keeps_its_own_action_bars(self):
        self.run_addon('''
realm = "A Regular Realm"
WarcraftBuddyRecorderCamera = nil
''', '''
enter(); settle()
event("VARIABLES_LOADED")
assert(#barToggles == 0 and barUpdates == 0 and SHOW_MULTI_ACTIONBAR_1 == nil)
assert(INTERFACE_ACTION_BLOCKED_SHOWN == nil)
now = 200; tick(0.1)
assert(combatLogClears == 0, "a real realm's combat log is not touched")
''')

    def test_combat_log_never_stalls_for_recount(self):
        self.run_addon('''
realm = "Buddy Live (Party Chat)"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none", captureScreenshot = false }
''', '''
enter()
assert(INTERFACE_ACTION_BLOCKED_SHOWN == true, "no blocked-action line in a viewer's chat")
local clearer, before = frames[#frames], combatLogClears
tick(0.1); tick(0.1)
assert(combatLogClears == before + 2, "the log is cleared every frame")
-- A later world entry (loading screen) does not add a second one.
event("PLAYER_ENTERING_WORLD")
assert(frames[#frames] == clearer)
tick(0.1)
assert(combatLogClears == before + 3)
''')

    def test_missing_recount_and_optional_save_method_are_safe(self):
        for absent in ("Recount = nil", "Recount.MainWindow = nil", "window.SavePosition = nil"):
            with self.subTest(absent=absent):
                self.run_addon('''
realm = "Buddy Live (Party Chat)"
WarcraftBuddyRecorderCamera = { hideControls = true, zoomOut = 0, orbit = "none",
    captureScreenshot = false, openRecount = true, recountPlacement = "bottom-right" }
''' + absent, '''
enter(); settle()
assert(saved == 0 and screenshots == 0 and #starts == 0)
''')


if __name__ == "__main__":
    unittest.main()
