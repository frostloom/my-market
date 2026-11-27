-- opening.lua — reopen a gated activity after an aborted End.
-- KEYS: 1 meta(hash). Returns 1 reopened, 0 when the activity was never warmed.
-- A missing meta is never created: reopening must not fabricate a snapshot.
local t = redis.call('TYPE', KEYS[1])['ok']
if t == 'none' then return 0 end
if t ~= 'hash' then return -1 end
redis.call('HSET', KEYS[1], 'status', 2)
return 1
