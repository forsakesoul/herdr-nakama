-- Nakama actions for Rex. Load this file from ~/.config/rex/init.lua and reload the config:
--
--   dofile("/path/to/nakama/rex/nakama.lua")   -- then: rex config reload
--
-- It uses bin/nakama next to this directory; set NAKAMA_BIN before dofile to use another binary.
-- Each action opens a floating terminal in the focused block's directory and runs nakama there with
-- the focused block as the anchor (for up and pick it becomes the Owner's block). The overlay closes when
-- the command completes. Non-pick actions wait for Enter first, so the output can be read; the wrapper
-- traps INT so a Ctrl-C from nakama does not close the overlay before that.

local here = debug.getinfo(1, "S").source:match("^@?(.*)/rex/[^/]*$")
local bin = NAKAMA_BIN or (here and here .. "/bin/nakama") or "nakama"
local terminal = "com.superlogical.terminal"

-- Same order as Nakama's own anchor check: the directory the shell reported, then the foreground program's.
local function cwd_of(block)
  local r = rex.block.call(terminal, "pwd", { block_id = block })
  local path = r and r.pwd and r.pwd:match("^file://[^/]*(/.*)$")
  if path then
    return (path:gsub("%%(%x%x)", function(h) return string.char(tonumber(h, 16)) end))
  end
  local p = rex.block.call(terminal, "process", { block_id = block })
  return p and p.foreground and p.foreground.cwd
end

-- Non-pick actions keep their output on screen until Enter. The pick action already waits for Enter on
-- its own exit paths, so it is not wrapped.
local wait_for_enter = 'trap : INT; "$@"; printf "\\nPress Enter to close..."; read -r _'

local function open(ctx, argv, wrap)
  if not ctx.block_id then error("Nakama: no focused block", 0) end
  local cwd = cwd_of(ctx.block_id)
  if not cwd or cwd == "" then error("Nakama: cannot read the focused block's working directory", 0) end
  local command = { "env", "NAKAMA_RUNTIME=rex", "NAKAMA_ANCHOR_PANE=" .. ctx.block_id,
    "NAKAMA_ANCHOR_CWD=" .. cwd, bin }
  for _, a in ipairs(argv(ctx.block_id, cwd)) do command[#command + 1] = a end
  if wrap then
    local wrapped = { "sh", "-c", wait_for_enter, "sh" }
    for _, c in ipairs(command) do wrapped[#wrapped + 1] = c end
    command = wrapped
  end
  local _, err = rex.session.new_layer{
    bounds = { 0.1, 0.1, 0.8, 0.8 },
    focus = true,
    layout = rex.layout.block{
      flavor = "com.superlogical.terminal.shell",
      options = { command = command, cwd = cwd, exit = { on_completion = true } },
    },
  }
  if err ~= nil then error(err, 0) end
end

for _, a in ipairs{
  { "nakama_pick", "Nakama: pick engines and create a team", function() return { "pick" } end, false },
  { "nakama_up", "Nakama: up", function(b, c) return { "up", "--pane", b, "--cwd", c } end, true },
  { "nakama_init", "Nakama: init", function(b, c) return { "init", "--pane", b, "--cwd", c } end, true },
  { "nakama_status", "Nakama: status", function() return { "status" } end, true },
  -- Like the Herdr action: without --team it only prints usage. Run the full command in a shell.
  { "nakama_rebind", "Nakama: rebind (explicit rebind after restart, needs --team)", function() return { "rebind" } end, true },
} do
  local argv, wrap = a[3], a[4]
  rex.action{
    name = a[1], title = a[2], category = "Nakama", keywords = "nakama team",
    run = function(ctx) open(ctx, argv, wrap) end,
  }
end
