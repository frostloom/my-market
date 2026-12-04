-- freeze_legacy.lua — permanently freeze one legacy activity's reservation gate.
--
-- KEYS: 1 meta(hash)
-- ARGV: 1 owner (32 lowercase hex)
--
-- Returns 1 frozen by this call, 0 already frozen (idempotent retry), 2 no
-- snapshot exists (proof the activity was never warmed), -1 corrupt.
--
-- The `frozen` marker is what makes the freeze permanent: opening.lua and the
-- store's ownOpening CAS both refuse a frozen snapshot, so a delayed warmup/open
-- that resumes after this point cannot reopen the gate. Nothing is deleted:
-- stock, buyer, pending and the sequence stay exactly as accepted, because the
-- cutover still needs them as evidence for in-flight legacy events.

local t = redis.call('TYPE', KEYS[1])['ok']
if t == 'none' then return 2 end
if t ~= 'hash' then return -1 end

local owner = ARGV[1]
if owner == nil or #owner ~= 32 or not string.match(owner, '^[0-9a-f]+$') then return -1 end

local status = redis.call('HGET', KEYS[1], 'status')
if status == '3' and redis.call('HGET', KEYS[1], 'frozen') == '1' then
  return 0
end

redis.call('HSET', KEYS[1], 'status', '3', 'close_owner', owner, 'frozen', '1')
return 1
