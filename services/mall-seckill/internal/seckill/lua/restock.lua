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

local function ktype(k)
  return redis.call('TYPE', k)['ok']
end

local function expect(k, want)
  local t = ktype(k)
  return t == 'none' or t == want
end

if not expect(KEYS[1], 'string') or not expect(KEYS[2], 'set') then return -2 end
if redis.call('EXISTS', KEYS[1]) == 0 then return -1 end
if redis.call('SADD', KEYS[2], ARGV[1]) == 0 then return 0 end
redis.call('INCR', KEYS[1])
return 1
