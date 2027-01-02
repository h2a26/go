-- trace_append.lua: one point onto a trip's trace (location TSD §5.3).
-- KEYS[1] trace:{trip}   KEYS[2] trace:{trip}:hi   KEYS[3] trace:{trip}:round   (same slot)
-- ARGV[1] encoded point  ARGV[2] its seq  ARGV[3] TTL in ms  ARGV[4] its round
-- Returns {high seq, 1 if this point raised it}.
-- The high seq is the newest round's: each driver's phone counts its own seq. A late point of
-- an earlier round joins the trace and raises nothing.
redis.call('RPUSH', KEYS[1], ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
local round, newestRound = tonumber(ARGV[4]), tonumber(redis.call('GET', KEYS[3]) or '0')
if round < newestRound then
  return {tonumber(redis.call('GET', KEYS[2]) or '0'), 0}
end
if round > newestRound then
  redis.call('DEL', KEYS[2])
end
redis.call('SET', KEYS[3], ARGV[4], 'PX', ARGV[3])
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
