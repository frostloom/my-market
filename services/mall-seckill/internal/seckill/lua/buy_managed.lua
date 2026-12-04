-- buy_managed.lua — atomic managed (policy2) S-voucher reservation.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 meta(hash), 4 pending(hash), 5 time-floor
-- ARGV: 1 tenant, 2 activity_id
--
-- The prefix and created_ms both come from ONE Redis TIME call; Go never passes
-- a historical prefix or a caller clock. The voucher is S + 14 UTC timestamp
-- digits + 6-digit sequence (1..999999).
--
-- The per-prefix sequence key carries a 48h TTL. The non-expiring floor key
-- remembers the last used Unix second: a lower second (host clock rollback) or
-- the same second with a missing sequence (the 48h key expired or was deleted)
-- refuses to restart at 1, which could reuse a live voucher.
--
-- Every key type, snapshot field, window and sequence check runs BEFORE the
-- first mutation; Lua does not roll back earlier commands on a later failure.
-- A rejected call leaves stock, buyer, pending, sequence, index and floor
-- untouched.
--
-- Returns {code, remain} and {1, remain, event_json} on success.
-- Codes: 1 ok, -1 sold out, -2 duplicate buyer, -3 not ready (no meta/stock),
-- -4 not open (preparing/stopped/window), -5 sequence exhausted/conflict,
-- -6 corrupt state, -7 unsafe prefix second (clock rollback / expired sequence).

local MAX_EXACT = 9007199254740991
local MAX_CENT = 99999999999999
local MAX_TIMESTAMP = 253402300799999
local SEQ_LIMIT = 999999
local SEQ_TTL_SECONDS = 48 * 60 * 60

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

-- civil_from_days (Howard Hinnant) — pure UTC arithmetic, no host timezone.
local function civil_from_days(z)
  z = z + 719468
  local era = math.floor(z / 146097)
  local doe = z - era * 146097
  local yoe = math.floor((doe - math.floor(doe / 1460) + math.floor(doe / 36524) - math.floor(doe / 146096)) / 365)
  local y = yoe + era * 400
  local doy = doe - (365 * yoe + math.floor(yoe / 4) - math.floor(yoe / 100))
  local mp = math.floor((5 * doy + 2) / 153)
  local d = doy - math.floor((153 * mp + 2) / 5) + 1
  local m = mp + (mp < 10 and 3 or -9)
  if m <= 2 then y = y + 1 end
  return y, m, d
end

local function utc_digits(seconds)
  local days = math.floor(seconds / 86400)
  local sod = seconds - days * 86400
  local y, mo, d = civil_from_days(days)
  local hh = math.floor(sod / 3600)
  local mm = math.floor((sod - hh * 3600) / 60)
  local ss = sod - hh * 3600 - mm * 60
  return string.format('%04d%02d%02d%02d%02d%02d', y, mo, d, hh, mm, ss)
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash')
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'hash')
  or not expect(KEYS[5], 'string') then
  return {-6, 0}
end

local tenant = int(ARGV[1], 1, MAX_EXACT)
local activity = int(ARGV[2], 1, MAX_EXACT)
if tenant == nil or activity == nil then return {-6, 0} end

-- One authoritative clock sample for both the prefix and created_ms.
local clock = redis.call('TIME')
local seconds = int(clock[1], 0, MAX_TIMESTAMP)
local micros = int(clock[2], 0, 999999)
if seconds == nil or micros == nil then return {-6, 0} end
local now = seconds * 1000 + math.floor(micros / 1000)
if now <= 0 or now > MAX_TIMESTAMP then return {-6, 0} end

local prefix = 'S' .. utc_digits(seconds)
local seqKey = 'seckill:voucher_seq:' .. prefix
local indexKey = 'seckill:voucher_index:' .. prefix

-- Dynamic per-prefix keys must also be well-typed before any decision.
if not expect(seqKey, 'string') or not expect(indexKey, 'hash') then return {-6, 0} end

-- Non-expiring floor: reject host clock rollback and expired-sequence reuse.
local floorRaw = redis.call('GET', KEYS[5])
local floorSec
if floorRaw then
  floorSec = int(floorRaw, 0, MAX_TIMESTAMP)
  if floorSec == nil then return {-6, 0} end
  if seconds < floorSec then return {-7, 0} end
end

local m = redis.call('HMGET', KEYS[3], 'policy_version', 'status', 'start_at_ms', 'end_at_ms',
                     'stop_at_ms', 'goods_id', 'price_cent', 'face_cent', 'bonus_cent', 'item_type',
                     'ordinary_price_cent', 'allocation_id', 'allocation_source', 'promotion_version',
                     'effective_deadline_ms')
if not m[1] then return {-3, 0} end  -- no meta: activity is not warmed up

if m[1] ~= '2' then return {-4, 0} end  -- a legacy snapshot is not managed ingress
local status = int(m[2], 0, 255)
local start_at = int(m[3], 0, MAX_TIMESTAMP)
local end_at = int(m[4], 0, MAX_TIMESTAMP)
local stop_at = 0
if m[5] then
  stop_at = int(m[5], 1, MAX_TIMESTAMP)
  if stop_at == nil then return {-6, 0} end
end
local goods = int(m[6], 1, MAX_EXACT)
local price = int(m[7], 1, MAX_CENT)
local face = int(m[8], 0, MAX_CENT)
local bonus = int(m[9], 0, MAX_CENT)
local item = int(m[10], 1, 2)
local ordinary = int(m[11], 1, MAX_CENT)
local allocation = int(m[12], 1, MAX_EXACT)
local source = m[13]
local version = int(m[14], 1, MAX_EXACT)
local effective = int(m[15], 1, MAX_TIMESTAMP)
if status == nil or start_at == nil or end_at == nil or goods == nil or price == nil
  or face == nil or bonus == nil or item == nil or ordinary == nil or allocation == nil
  or version == nil or effective == nil then
  return {-6, 0}
end
if source ~= 'finite_goods' and source ~= 'unlimited' then return {-6, 0} end
if item == 2 and (face > MAX_CENT - bonus or (face == 0 and bonus == 0)) then return {-6, 0} end
if end_at <= start_at then return {-6, 0} end
if price > ordinary then return {-6, 0} end
-- The frozen discount deadline is exactly the prepared end; a stop may only
-- shorten the effective deadline, never move it forward.
if effective ~= end_at then return {-6, 0} end
-- status 1 preparing / 3 stopped never admit; only an active gate is purchasable.
if status ~= 2 then return {-4, 0} end
local D = end_at
if stop_at > 0 and stop_at < D then D = stop_at end
if now < start_at or now >= D then return {-4, 0} end

local raw = redis.call('GET', KEYS[1])
if not raw then return {-3, 0} end
local stock = int(raw, 0, MAX_EXACT)
if stock == nil then return {-6, 0} end

-- Duplicate is decided before sold out so a returning buyer sees duplicate.
if redis.call('HEXISTS', KEYS[2], ARGV[1]) == 1 then return {-2, stock} end
if stock <= 0 then return {-1, 0} end

local seqRaw = redis.call('GET', seqKey)
local nextSeq
if seqRaw then
  local seq = int(seqRaw, 0, MAX_EXACT)
  if seq == nil then return {-6, 0} end
  nextSeq = seq + 1
else
  if floorSec ~= nil and seconds == floorSec then
    -- The sequence for this exact second is gone (48h expiry/deletion); restarting
    -- at 1 could re-mint a voucher still known to a buyer or the SQL ticket.
    return {-7, 0}
  end
  nextSeq = 1
end
if nextSeq > SEQ_LIMIT then return {-5, 0} end
local voucher = prefix .. string.format('%06d', nextSeq)

-- Never overwrite another reservation's pending event or index mapping.
if redis.call('HEXISTS', KEYS[4], voucher) == 1 then return {-5, 0} end
if redis.call('HEXISTS', indexKey, voucher) == 1 then return {-5, 0} end

-- cjson's default precision is 14 significant digits; fixed field names plus
-- decimal integer tokens keep accepted exact IDs/prices lossless.
local ev = '{"voucher":' .. cjson.encode(voucher)
  .. ',"activity_id":' .. decimal(activity) .. ',"tenant_id":' .. decimal(tenant)
  .. ',"goods_id":' .. decimal(goods) .. ',"price_cent":' .. decimal(price)
  .. ',"face_cent":' .. decimal(face) .. ',"bonus_cent":' .. decimal(bonus)
  .. ',"item_type":' .. decimal(item) .. ',"created_ms":' .. decimal(now)
  .. ',"event_id":' .. cjson.encode('seckill.reservation:' .. voucher)
  .. ',"transport_version":2,"policy_version":2'
  .. ',"ordinary_price_cent":' .. decimal(ordinary)
  .. ',"discount_deadline_ms":' .. decimal(end_at)
  .. ',"allocation_id":' .. decimal(allocation)
  .. ',"promotion_version":' .. decimal(version)
  .. ',"start_at_ms":' .. decimal(start_at)
  .. ',"end_at_ms":' .. decimal(end_at) .. '}'
if type(ev) ~= 'string' or #ev == 0 then return {-6, 0} end

-- First mutation happens only after every check above passed. The sequence TTL
-- is refreshed on each success; the floor never expires.
redis.call('SET', seqKey, nextSeq, 'EX', SEQ_TTL_SECONDS)
redis.call('SET', KEYS[5], decimal(seconds))
redis.call('DECR', KEYS[1])
redis.call('HSET', KEYS[2], ARGV[1], voucher)
redis.call('HSET', KEYS[4], voucher, ev)
redis.call('HSET', indexKey, voucher, decimal(activity))
return {1, stock - 1, ev}
