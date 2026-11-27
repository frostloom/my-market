-- closing.lua — gate new reservations before any end-of-activity inspection.
-- KEYS: 1 meta(hash). Returns 1 gated, 0 when the activity was never warmed.
local t = redis.call('TYPE', KEYS[1])['ok']
if t == 'none' then return 0 end
if t ~= 'hash' then return -1 end
redis.call('HSET', KEYS[1], 'status', 3)
return 1
