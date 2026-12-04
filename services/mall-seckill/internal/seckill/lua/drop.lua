-- drop.lua — remove every live key of an ended activity.
-- KEYS: 1 stock, 2 buyer(hash), 3 meta(hash), 4 pending(hash), 5 restocked(set),
--       6 closed(marker)
-- Returns 1 dropped, 0 refused because pending recovery intents still exist, -1 corrupt.
-- Refusal is checked before the first DEL so no recovery state is ever lost. The
-- permanent closed marker is written in the same atomic step, so a warmup that
-- resumes after this point can never recreate the snapshot.
local function ktype(k)
  return redis.call('TYPE', k)['ok']
end

local function expect(k, want)
  local t = ktype(k)
  return t == 'none' or t == want
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash')
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'hash')
  or not expect(KEYS[5], 'set') or not expect(KEYS[6], 'string') then
  return -1
end
if redis.call('HLEN', KEYS[4]) > 0 then return 0 end
redis.call('DEL', KEYS[1], KEYS[2], KEYS[3], KEYS[4], KEYS[5])
redis.call('SET', KEYS[6], 1)
return 1
