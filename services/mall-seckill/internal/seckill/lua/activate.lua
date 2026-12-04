-- activate.lua — publish a managed promotion only after its SQL commit.
--
-- KEYS: 1 meta(hash)
-- ARGV: 1 promotion_version
--
-- Returns 1 activated, 0 already active, -1 corrupt/missing snapshot,
-- -4 stopped/foreign version. A version CAS makes a delayed activation unable
-- to reopen a newer stop decision.

local MAX_EXACT = 9007199254740991

local function int(v, lo, hi)
  if v == nil or v == false then return nil end
  local n = tonumber(v)
  if n == nil or n ~= math.floor(n) then return nil end
  if n < lo or n > hi then return nil end
  return n
end

if redis.call('TYPE', KEYS[1])['ok'] ~= 'hash' then return -1 end
local version = int(ARGV[1], 1, MAX_EXACT)
if version == nil then return -1 end
local m = redis.call('HMGET', KEYS[1], 'policy_version', 'promotion_version', 'status')
if m[1] ~= '2' then return -4 end
local stored = int(m[2], 1, MAX_EXACT)
local status = int(m[3], 0, 255)
if stored == nil or status == nil then return -1 end
if stored ~= version then return -4 end
if status == 2 then return 0 end
if status ~= 1 then return -4 end
redis.call('HSET', KEYS[1], 'status', '2')
return 1
