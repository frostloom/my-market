-- Shared reservation script for both the Go and Java benchmark adapters.
--
-- This is the ONLY copy. Both runtimes load this exact file, and the contract
-- test asserts its sha256 matches config/resources.yaml, so neither adapter can
-- quietly use a different script. The algorithm is intentionally the same shape
-- as the product's managed reserve: check open window, check duplicate, check
-- stock, then mint a voucher and decrement atomically.
--
-- KEYS: 1 stock, 2 buyer-hash, 3 meta-hash, 4 request-id-hash, 5 voucher-seq
-- ARGV: 1 tenant_id, 2 request_id, 3 now_ms
-- Returns: {code, remain, voucher, replayed}
--   code 1 OK, 2 SOLD_OUT, 3 DUPLICATE, 4 NOT_OPEN, 6 CORRUPT
--   replayed is 1 only when this request_id already produced a voucher

local code_ok = 1
local code_sold_out = 2
local code_duplicate = 3
local code_not_open = 4
local code_corrupt = 6

local function tonum(v)
  local n = tonumber(v)
  if n == nil or n ~= n or n == math.huge or n == -math.huge then
    return nil
  end
  if n ~= math.floor(n) or n < 0 then
    return nil
  end
  return n
end

local tenant = tonum(ARGV[1])
local request_id = ARGV[2]
local now_ms = tonum(ARGV[3])
if tenant == nil or request_id == nil or request_id == '' or now_ms == nil then
  return {code_corrupt, 0, '', 0}
end

local meta = redis.call('HMGET', KEYS[3], 'status', 'start_at_ms', 'end_at_ms')
local status = tonum(meta[1])
local start_at = tonum(meta[2])
local end_at = tonum(meta[3])
if status == nil or start_at == nil or end_at == nil then
  -- No meta at all means the activity was never prepared for this run.
  return {code_corrupt, 0, '', 0}
end
if end_at <= start_at then
  return {code_corrupt, 0, '', 0}
end
-- Only an active gate (status 2) admits; preparing/stopped never do.
if status ~= 2 then
  return {code_not_open, 0, '', 0}
end
if now_ms < start_at or now_ms >= end_at then
  return {code_not_open, 0, '', 0}
end

-- A repeated request_id returns the original voucher rather than reserving again.
local prior = redis.call('HGET', KEYS[4], request_id)
if prior then
  return {code_ok, tonum(redis.call('GET', KEYS[1])) or 0, prior, 1}
end

-- A buyer may hold at most one reservation for an activity.
local owned = redis.call('HGET', KEYS[2], tenant)
if owned then
  return {code_duplicate, tonum(redis.call('GET', KEYS[1])) or 0, '', 0}
end

local stock_raw = redis.call('GET', KEYS[1])
local stock = tonum(stock_raw)
if stock == nil then
  return {code_corrupt, 0, '', 0}
end
if stock <= 0 then
  return {code_sold_out, 0, '', 0}
end

local seq = redis.call('INCR', KEYS[5])
local voucher = 'B' .. string.format('%014d', math.floor(now_ms / 1000)) .. string.format('%06d', seq)

redis.call('DECR', KEYS[1])
redis.call('HSET', KEYS[2], tenant, voucher)
redis.call('HSET', KEYS[4], request_id, voucher)
return {code_ok, stock - 1, voucher, 0}
