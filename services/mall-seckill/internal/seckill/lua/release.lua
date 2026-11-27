-- release.lua — compensate a reservation whose publish definitely failed.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 pending(hash)
-- ARGV: 1 tenant, 2 voucher
--
-- Returns 1 released, 0 not the owner, -1 stock key gone (activity ended: never
-- rebuild it), -2 the pending event is gone (stale producer: the reservation no
-- longer exists, so releasing would inflate stock).

local function ktype(k)
  return redis.call('TYPE', k)['ok']
end

local function expect(k, want)
  local t = ktype(k)
  return t == 'none' or t == want
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash') or not expect(KEYS[3], 'hash') then
  return -3
end
if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end
if redis.call('HGET', KEYS[2], ARGV[1]) ~= ARGV[2] then return 0 end
if redis.call('HEXISTS', KEYS[3], ARGV[2]) == 0 then return -2 end

redis.call('HDEL', KEYS[2], ARGV[1])
redis.call('HDEL', KEYS[3], ARGV[2])
redis.call('INCR', KEYS[1])
return 1
