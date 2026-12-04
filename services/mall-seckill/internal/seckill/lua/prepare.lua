-- prepare.lua — managed (policy2) promotion snapshot initialization.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 meta(hash), 4 pending(hash), 5 closed(marker)
-- ARGV: 1 activity_id, 2 goods_id, 3 seckill_price_cent, 4 face_cent,
--       5 bonus_cent, 6 item_type, 7 start_at_ms, 8 end_at_ms,
--       9 allocation_id, 10 allocation_source, 11 total, 12 promotion_version,
--       13 ordinary_price_cent, 14 effective_deadline_ms, 15 incarnation
--
-- Returns 1 when a fresh preparing snapshot was created, 0 when the same
-- promotion version is already preparing/active (idempotent retry), -1 corrupt
-- or partial state, -2 invalid arguments, -3 permanently closed activity,
-- -4 a different/stopped version owns the keys.
--
-- The script never overwrites an existing stock value, buyer mark or pending
-- event, and never restores returned budget. A stopped version is never
-- reopened by a delayed prepare retry. Every validation runs before the first
-- write because Lua does not roll back earlier commands on a later failure.

local MAX_EXACT = 9007199254740991
local MAX_CENT = 99999999999999
local MAX_TIMESTAMP = 253402300799999
local MAX_TOTAL = 1000000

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

local function decimal(n) return string.format('%.0f', n) end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash')
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'hash')
  or not expect(KEYS[5], 'string') then
  return -1
end

if redis.call('EXISTS', KEYS[5]) == 1 then return -3 end

local activity = int(ARGV[1], 1, MAX_EXACT)
local goods = int(ARGV[2], 1, MAX_EXACT)
local price = int(ARGV[3], 1, MAX_CENT)
local face = int(ARGV[4], 0, MAX_CENT)
local bonus = int(ARGV[5], 0, MAX_CENT)
local item = int(ARGV[6], 1, 2)
local start_at = int(ARGV[7], 0, MAX_TIMESTAMP)
local end_at = int(ARGV[8], 0, MAX_TIMESTAMP)
local allocation = int(ARGV[9], 1, MAX_EXACT)
local source = ARGV[10]
local total = int(ARGV[11], 1, MAX_TOTAL)
local version = int(ARGV[12], 1, MAX_EXACT)
local ordinary = int(ARGV[13], 1, MAX_CENT)
local effective = int(ARGV[14], 1, MAX_TIMESTAMP)
local incarnation = ARGV[15]
if activity == nil or goods == nil or price == nil or face == nil or bonus == nil
  or item == nil or start_at == nil or end_at == nil or allocation == nil
  or total == nil or version == nil or ordinary == nil or effective == nil then
  return -2
end
if source ~= 'finite_goods' and source ~= 'unlimited' then return -2 end
if incarnation == nil or #incarnation ~= 32 or not string.match(incarnation, '^[0-9a-f]+$') then return -2 end
if item == 2 and (face > MAX_CENT - bonus or (face == 0 and bonus == 0)) then return -2 end
if end_at <= start_at then return -2 end
-- Configure freezes the natural deadline; only a later stop may shorten it.
if effective ~= end_at then return -2 end
if price > ordinary then return -2 end

local metaExists = redis.call('EXISTS', KEYS[3]) == 1
if metaExists then
  local m = redis.call('HMGET', KEYS[3], 'policy_version', 'promotion_version', 'status')
  if m[1] ~= '2' then return -4 end
  local storedVersion = int(m[2], 1, MAX_EXACT)
  local status = int(m[3], 0, 255)
  if storedVersion == nil or status == nil then return -1 end
  if storedVersion ~= version then return -4 end
  if status == 3 then return -4 end
  if status ~= 1 and status ~= 2 then return -1 end
  -- The snapshot is already this promotion version: keep every existing
  -- stock/buyer/pending value exactly as it is.
  if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end
  return 0
end

-- No meta: a stock key, buyer mark or pending event without the managed
-- snapshot is partial/corrupt state, never a fresh activity.
if redis.call('EXISTS', KEYS[1]) == 1 then return -1 end
if redis.call('HLEN', KEYS[2]) > 0 or redis.call('HLEN', KEYS[4]) > 0 then return -1 end

redis.call('SET', KEYS[1], total)
redis.call('HSET', KEYS[3],
  'policy_version', '2',
  'promotion_version', decimal(version),
  'allocation_id', decimal(allocation),
  'allocation_source', source,
  'ordinary_price_cent', decimal(ordinary),
  'effective_deadline_ms', decimal(effective),
  'goods_id', decimal(goods),
  'price_cent', decimal(price),
  'face_cent', decimal(face),
  'bonus_cent', decimal(bonus),
  'item_type', decimal(item),
  'start_at_ms', decimal(start_at),
  'end_at_ms', decimal(end_at),
  'status', '1',
  'incarnation', incarnation)
return 1
