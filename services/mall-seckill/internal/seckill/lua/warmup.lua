-- warmup.lua — idempotent activity warmup that never deletes and never resets.
--
-- KEYS: 1 stock, 2 buyer(hash), 3 meta(hash), 4 pending(hash), 5 closed(marker)
-- ARGV: 1 remain, 2 status, 3 start_at_ms, 4 end_at_ms, 5 goods_id,
--       6 price_cent, 7 face_cent, 8 bonus_cent, 9 item_type
--
-- Returns 1 when fresh keys were created, 0 when the activity was already warm.
-- Existing keys are refreshed only while no buyer/pending state exists; once a
-- reservation is in flight the price/window/inventory snapshot is immutable.
-- A missing stock key with live buyer/pending state is corruption, not a reset.
--
-- Two fences keep a warmup from undoing End (ruling 4):
--   - the closed marker is permanent and written by drop.lua, so a warmup that
--     resumes after End cannot recreate the snapshot;
--   - an existing meta whose status is not 2 (closing/ended) is never rewritten,
--     so a warmup retry cannot reopen a gate that MarkClosing closed.

local MAX_EXACT = 9007199254740991
local MAX_CENT = 99999999999999
local MAX_TIMESTAMP = 253402300799999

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
  or not expect(KEYS[3], 'hash') or not expect(KEYS[4], 'hash')
  or not expect(KEYS[5], 'string') then
  return -2
end

if redis.call('EXISTS', KEYS[5]) == 1 then return -3 end  -- ended: never rewarm

local remain = int(ARGV[1], 0, MAX_EXACT)
local status = int(ARGV[2], 0, 255)
local start_at = int(ARGV[3], 0, MAX_TIMESTAMP)
local end_at = int(ARGV[4], 0, MAX_TIMESTAMP)
local goods = int(ARGV[5], 1, MAX_EXACT)
local price = int(ARGV[6], 1, MAX_CENT)
local face = int(ARGV[7], 0, MAX_CENT)
local bonus = int(ARGV[8], 0, MAX_CENT)
local item = int(ARGV[9], 1, 2)
if remain == nil or status == nil or start_at == nil or end_at == nil or goods == nil
  or price == nil or face == nil or bonus == nil or item == nil then
  return -2
end
-- Match consumer/authority total credit ceiling before stock/meta writes.
if item == 2 and (face > MAX_CENT - bonus or (face == 0 and bonus == 0)) then return -2 end
if end_at <= start_at or status ~= 2 then return -2 end

-- Optional for legacy direct script callers; production always supplies a
-- random incarnation. A refresh changes it, invalidating delayed lifecycle CAS.
local incarnation = ARGV[10]
if incarnation and (#incarnation ~= 32 or not string.match(incarnation, '^[0-9a-f]+$')) then return -2 end

local function decimal(n) return string.format('%.0f', n) end
local function writeMeta()
  -- Explicit decimal strings also avoid implicit Lua number-to-string rounding
  -- while materializing high exact IDs or the DATETIME(3) timestamp ceiling.
  redis.call('HSET', KEYS[3], 'status', decimal(status), 'start_at_ms', decimal(start_at), 'end_at_ms', decimal(end_at),
             'goods_id', decimal(goods), 'price_cent', decimal(price), 'face_cent', decimal(face),
             'bonus_cent', decimal(bonus), 'item_type', decimal(item))
  if incarnation then redis.call('HSET', KEYS[3], 'incarnation', incarnation) end
end

-- currentStatus returns the stored status, nil when meta/status is absent and
-- false when it is present but not a valid status byte.
local function currentStatus()
  local raw = redis.call('HGET', KEYS[3], 'status')
  if not raw then return nil end
  local n = int(raw, 0, 255)
  if n == nil then return false end
  return n
end

local current = currentStatus()
if current == false then return -2 end
if current ~= nil and current ~= 2 then return -4 end  -- closing/ended: never reopen

if redis.call('EXISTS', KEYS[1]) == 1 then
  if redis.call('HLEN', KEYS[2]) == 0 and redis.call('HLEN', KEYS[4]) == 0 then
    writeMeta()
  end
  return 0
end

if redis.call('HLEN', KEYS[2]) > 0 or redis.call('HLEN', KEYS[4]) > 0 then
  return -1  -- live reservations without a stock key: refuse to resurrect stock
end

redis.call('SET', KEYS[1], remain)
writeMeta()
return 1
