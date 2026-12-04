-- ratelimit.lua: token bucket (BFF TSD §5.6). KEYS[1] the bucket. ARGV capacity, refill period ms.
-- The bucket holds tk (tokens, fractional) and ts (last refill, ms, server clock).
-- Returns 0 when a token was taken, else the ms until one is back.
local cap = tonumber(ARGV[1])
local per = tonumber(ARGV[2])
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local v = redis.call('HMGET', KEYS[1], 'tk', 'ts')
local tk = tonumber(v[1]) or cap
local ts = tonumber(v[2]) or now
local rate = cap / per
tk = math.min(cap, tk + (now - ts) * rate)
local wait = 0
if tk >= 1 then
  tk = tk - 1
else
  wait = math.ceil((1 - tk) / rate)
end
redis.call('HSET', KEYS[1], 'tk', tostring(tk), 'ts', now)
redis.call('PEXPIRE', KEYS[1], per)
return wait
