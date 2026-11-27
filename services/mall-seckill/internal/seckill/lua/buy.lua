-- buy.lua — the single definition of reservation ordering, validation and stock mutation.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 meta(hash), 4 pending(hash), 5 prefix-scoped sequence
-- ARGV: 1 tenant, 2 now_ms, 3 activity_id, 4 voucher_prefix
--
-- Lua does not roll back writes when a later command fails, so every validation
-- (key types, snapshot fields, identifier precision, sequence bound) and the
-- event encoding happen BEFORE the first mutation. A rejected call leaves stock,
-- buyer, pending and the sequence untouched.
--
-- Failures return {code, remain}; success returns {1, remain, event_json} so Go
-- needs exactly one json.Unmarshal and never parses a bulk string.

local MAX_EXACT = 9007199254740991   -- 2^53-1: largest integer Lua numbers hold exactly
local MAX_CENT = 99999999999999      -- 14-digit cash ceiling (pkg/quota.MaxCashLua)
local SEQ_LIMIT = 999999             -- 6-digit voucher suffix

local function ktype(k)
  return redis.call('TYPE', k)['ok']
end

local function expect(k, want)
  local t = ktype(k)
  return t == 'none' or t == want
end

-- int parses an exact integer in [lo, hi]; anything else (nil, junk, float,
-- out-of-range) returns nil so callers can reject instead of doing nil arithmetic.
local function int(v, lo, hi)
  if v == nil or v == false then return nil end
  local n = tonumber(v)
  if n == nil or n ~= math.floor(n) then return nil end
  if n < lo or n > hi then return nil end
  return n
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'hash')
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'hash')
  or not expect(KEYS[5], 'string') then
  return {-6, 0}  -- corrupt: a key holds the wrong Redis type
end

local prefix = ARGV[4]
local tenant = int(ARGV[1], 1, MAX_EXACT)
local now = int(ARGV[2], 1, MAX_EXACT)
local activity = int(ARGV[3], 1, MAX_EXACT)
if tenant == nil or now == nil or activity == nil or #prefix ~= 15 or string.sub(prefix, 1, 1) ~= 'M' then
  return {-6, 0}
end

local m = redis.call('HMGET', KEYS[3], 'status', 'start_at_ms', 'end_at_ms', 'goods_id',
                     'price_cent', 'face_cent', 'bonus_cent', 'item_type')
if not m[1] then return {-3, 0} end  -- no meta: activity is not warmed up

local status = int(m[1], 0, 255)
local start_at = int(m[2], 0, MAX_EXACT)
local end_at = int(m[3], 0, MAX_EXACT)
local goods = int(m[4], 1, MAX_EXACT)
-- Free orders cannot be paid: reject even manually injected zero meta before mutation.
local price = int(m[5], 1, MAX_CENT)
local face = int(m[6], 0, MAX_CENT)
local bonus = int(m[7], 0, MAX_CENT)
local item = int(m[8], 1, 3)
if status == nil or start_at == nil or end_at == nil or goods == nil
  or price == nil or face == nil or bonus == nil or item == nil then
  return {-6, 0}  -- corrupt: missing or malformed snapshot field
end
-- Injected meta must obey the same credit total ceiling as warmup/consumer.
-- Subtraction stays exact and rejects BEFORE sequence, inventory or ticket writes.
if item == 2 and face > MAX_CENT - bonus then return {-6, 0} end
if end_at <= start_at then return {-6, 0} end
if status ~= 2 or now < start_at or now > end_at then return {-4, 0} end

local raw = redis.call('GET', KEYS[1])
if not raw then return {-3, 0} end
local stock = int(raw, 0, MAX_EXACT)
if stock == nil then return {-6, 0} end

-- Duplicate is decided before sold-out: a returning buyer sees MALL_40003, not MALL_40002.
if redis.call('HEXISTS', KEYS[2], ARGV[1]) == 1 then return {-2, stock} end
if stock <= 0 then return {-1, 0} end

local seq = 0
local seqRaw = redis.call('GET', KEYS[5])
if seqRaw then
  seq = int(seqRaw, 0, MAX_EXACT)
  if seq == nil then return {-6, 0} end
end
local nextSeq = seq + 1
-- Exhaustion fails here, before any mutation: wrapping modulo 1e6 would mint a
-- colliding voucher and overwrite another buyer's pending event.
if nextSeq > SEQ_LIMIT then return {-5, 0} end
local voucher = prefix .. string.format('%06d', nextSeq)
if redis.call('HEXISTS', KEYS[4], voucher) == 1 then return {-5, 0} end

local ev = cjson.encode({
  voucher=voucher, activity_id=activity, tenant_id=tenant, goods_id=goods,
  price_cent=price, face_cent=face, bonus_cent=bonus, item_type=item, created_ms=now})
if type(ev) ~= 'string' or #ev == 0 then return {-6, 0} end

-- First mutation happens only after every check above passed.
redis.call('SET', KEYS[5], nextSeq)
redis.call('DECR', KEYS[1])
redis.call('HSET', KEYS[2], ARGV[1], voucher)
redis.call('HSET', KEYS[4], voucher, ev)
return {1, stock - 1, ev}
