-- compensate.lua — release a reservation that can never be persisted.
--
-- This is the only script authorized to undo a BuyerConflict reservation. It is
-- driven by a durable, operator-created compensation intent (outbox kind 3), not
-- by a publish error or a timeout ticket: a timeout requires a ticket with
-- status=timeout, while this path requires the voucher to have NO ticket at all.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 pending(hash), 4 restocked(set),
--       5 optional voucher-index(hash; "" for a legacy M voucher)
-- ARGV: 1 tenant, 2 voucher, 3 exact original pending payload, 4 activity_id
--
-- Returns 1 applied, 0 already applied (idempotent replay), -1 stock key gone
-- (ended activity: never rebuild), -2 corrupt stock/key type, -3 the pending
-- snapshot is missing or is not this exact event (compare-delete ownership),
-- -4 the buyer mark does not point at this voucher.
--
-- When a managed S voucher is compensated, its per-prefix index field is removed
-- only if it still maps the voucher to this exact activity; a wrong/foreign
-- mapping is refused (return -2) rather than erased. Legacy M compensation
-- passes an empty index key and keeps its established behavior.
--
-- The buyer mark is deliberately kept: one-purchase-per-person is a lifetime
-- rule and the durable ticket that caused the conflict still enforces it. The
-- restocked Set is the stable voucher marker that makes the +1 exactly-once
-- across SQL-intent, Redis-apply and MarkDone crashes; it is written before the
-- increment so a crash can never double-count. Every check runs before the first
-- write because Lua does not roll back earlier commands on a later failure.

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

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash')
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'set') then
  return -2
end
local indexKey = KEYS[5]
if indexKey ~= '' and not expect(indexKey, 'hash') then return -2 end
if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end

local stock = int(redis.call('GET', KEYS[1]), 0, MAX_EXACT - 1)
if stock == nil then return -2 end

-- The index mapping must be ours before any write; a wrong mapping is corruption.
local indexOwned = false
if indexKey ~= '' then
  local mapped = redis.call('HGET', indexKey, ARGV[2])
  if mapped then
    if mapped ~= ARGV[4] then return -2 end
    indexOwned = true
  end
end

local pending = redis.call('HGET', KEYS[3], ARGV[2])
if redis.call('SISMEMBER', KEYS[4], ARGV[2]) == 1 then
  -- The unit was already returned; only finish the compare-delete if it is ours.
  if pending == ARGV[3] then
    redis.call('HDEL', KEYS[3], ARGV[2])
    if indexOwned then redis.call('HDEL', indexKey, ARGV[2]) end
  end
  return 0
end

if pending ~= ARGV[3] then return -3 end
if redis.call('HGET', KEYS[2], ARGV[1]) ~= ARGV[2] then return -4 end

redis.call('SADD', KEYS[4], ARGV[2])
redis.call('SET', KEYS[1], stock + 1)
redis.call('HDEL', KEYS[3], ARGV[2])
if indexOwned then redis.call('HDEL', indexKey, ARGV[2]) end
return 1
