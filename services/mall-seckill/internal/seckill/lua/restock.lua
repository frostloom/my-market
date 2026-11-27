-- restock.lua — durable, exactly-once timeout restock.
--
-- KEYS: 1 stock, 2 restocked(set)
-- ARGV: 1 voucher
--
-- Returns 1 applied, 0 already applied (idempotent duplicate), -1 stock key gone
-- (never rebuild: an ended activity must not show a fresh remainder), -2 corrupt.
-- The buyer mark is deliberately untouched: one-purchase-per-person is a lifetime
-- rule, and clearing it would let a buyer re-enter while uk_activity_tenant still
-- rejects the resulting order.
--
-- The stock value is validated BEFORE SADD: Lua does not roll back, so poisoning
-- the idempotency anchor with a corrupt value would lose the unit permanently
-- (every retry would then see the voucher as already applied).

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

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'set') then return -2 end
if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end

local stock = int(redis.call('GET', KEYS[1]), 0, MAX_EXACT - 1)
if stock == nil then return -2 end
if redis.call('SISMEMBER', KEYS[2], ARGV[1]) == 1 then return 0 end

redis.call('SADD', KEYS[2], ARGV[1])
redis.call('SET', KEYS[1], stock + 1)
return 1
