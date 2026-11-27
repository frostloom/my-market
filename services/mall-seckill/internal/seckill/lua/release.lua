-- release.lua — compensate a reservation whose publish definitely failed.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 pending(hash)
-- ARGV: 1 tenant, 2 voucher
--
-- Returns 1 released, 0 not the owner, -1 stock key gone (activity ended: never
-- rebuild it), -2 the pending event is gone (stale producer: the reservation no
-- longer exists, so releasing would inflate stock), -3 corrupt stock value.
--
-- The stock value is validated BEFORE the first write: Lua does not roll back, so
-- a corrupt value would otherwise lose the buyer mark and pending event without
-- returning the unit.

local MAX_EXACT = 9007199254740991

local function ktype(k)
  return redis.call('TYPE', k)['ok']
end

local function expect(k, want)
  local t = ktype(k)
  return t == 'none' or t == want
end

local function int(v, lo, hi)
  if v == nil or v == false then return nil end
  local n = tonumber(v)
  if n == nil or n ~= math.floor(n) then return nil end
  if n < lo or n > hi then return nil end
  return n
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash') or not expect(KEYS[3], 'hash') then
  return -3
end
if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end

-- Everything below is read-only until the checks pass.
local stock = int(redis.call('GET', KEYS[1]), 0, MAX_EXACT - 1)
if stock == nil then return -3 end
if redis.call('HGET', KEYS[2], ARGV[1]) ~= ARGV[2] then return 0 end
if redis.call('HEXISTS', KEYS[3], ARGV[2]) == 0 then return -2 end

redis.call('HDEL', KEYS[2], ARGV[1])
redis.call('HDEL', KEYS[3], ARGV[2])
redis.call('SET', KEYS[1], stock + 1)
return 1
