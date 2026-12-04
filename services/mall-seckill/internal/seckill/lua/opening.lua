-- opening.lua — reopen a gated activity after an aborted End.
-- KEYS: 1 meta(hash). Returns 1 reopened, 0 when the activity was never warmed,
-- 3 when the snapshot is permanently frozen (a legacy cutover), -1 corrupt.
-- A missing meta is never created: reopening must not fabricate a snapshot.
-- A frozen snapshot is never reopened: the legacy cutover freeze is permanent and
-- must survive a delayed open that resumes after it.
local t = redis.call('TYPE', KEYS[1])['ok']
if t == 'none' then return 0 end
if t ~= 'hash' then return -1 end
if redis.call('HGET', KEYS[1], 'frozen') == '1' then return 3 end
redis.call('HSET', KEYS[1], 'status', 2)
return 1
