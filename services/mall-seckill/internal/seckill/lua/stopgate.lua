-- stopgate.lua — close a managed promotion gate under an exact version CAS.
--
-- KEYS: 1 meta(hash)
-- ARGV: 1 expected_version, 2 new_version, 3 stop_at_ms, 4 owner
--
-- Returns 1 closed by this call, 0 already closed for this stop (idempotent
-- retry, including a retry after an ambiguous SQL commit), 2 no managed
-- snapshot exists (preparing cancel before prepare), -1 corrupt, -4 a foreign
-- version or a legacy snapshot. Closing never deletes keys and never reopens.

local MAX_EXACT = 9007199254740991
local MAX_TIMESTAMP = 253402300799999

local function int(v, lo, hi)
  if v == nil or v == false then return nil end
  local n = tonumber(v)
  if n == nil or n ~= math.floor(n) then return nil end
  if n < lo or n > hi then return nil end
  return n
end

local function decimal(n) return string.format('%.0f', n) end

local t = redis.call('TYPE', KEYS[1])['ok']
if t == 'none' then return 2 end
if t ~= 'hash' then return -1 end

local expected = int(ARGV[1], 1, MAX_EXACT)
local nextVersion = int(ARGV[2], 1, MAX_EXACT)
local stopAt = int(ARGV[3], 1, MAX_TIMESTAMP)
local owner = ARGV[4]
if expected == nil or nextVersion == nil or stopAt == nil or nextVersion ~= expected + 1 then return -1 end
if owner == nil or #owner ~= 32 or not string.match(owner, '^[0-9a-f]+$') then return -1 end

local m = redis.call('HMGET', KEYS[1], 'policy_version', 'promotion_version', 'status', 'stop_at_ms')
if m[1] ~= '2' then return -4 end
local stored = int(m[2], 1, MAX_EXACT)
local status = int(m[3], 0, 255)
if stored == nil or status == nil then return -1 end
if stored == expected then
  if status == 3 then
    -- A previous attempt closed the gate but did not commit the stop. Keep the
    -- earliest durable deadline; never move D forward on retry.
    local previous = int(m[4], 1, MAX_TIMESTAMP)
    if previous ~= nil and previous < stopAt then
      redis.call('HSET', KEYS[1], 'stop_at_ms', decimal(previous))
    else
      redis.call('HSET', KEYS[1], 'stop_at_ms', decimal(stopAt))
    end
    redis.call('HSET', KEYS[1], 'stop_owner', owner)
    return 0
  end
  if status ~= 1 and status ~= 2 then return -1 end
  redis.call('HSET', KEYS[1], 'status', '3', 'stop_owner', owner,
    'stop_at_ms', decimal(stopAt), 'promotion_version', decimal(nextVersion))
  return 1
end
if stored == nextVersion and status == 3 then return 0 end
return -4
