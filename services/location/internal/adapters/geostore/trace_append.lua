-- trace_append.lua: one point onto a trip's trace (location TSD §5.3).
-- KEYS[1] trace:{trip}   KEYS[2] trace:{trip}:hi   (same slot)
-- ARGV[1] encoded point  ARGV[2] its seq  ARGV[3] TTL in ms
-- Returns {high seq, 1 if this point raised it}.
redis.call('RPUSH', KEYS[1], ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
local hi = tonumber(redis.call('GET', KEYS[2]) or '-1')
local seq = tonumber(ARGV[2])
local newest = 0
if seq > hi then
  redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
  hi, newest = seq, 1
else
  redis.call('PEXPIRE', KEYS[2], ARGV[3])
end
return {hi, newest}
