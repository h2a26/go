-- inbox_remove.lua: drop acked or replaced envelopes; returns the envelopes removed.
-- KEYS[1] inbox:{user}  KEYS[2] inboxm:{user}; ARGV msg_ids
local out = {}
for i = 1, #ARGV do
  local v = redis.call('HGET', KEYS[2], ARGV[i])
  if v then
    redis.call('HDEL', KEYS[2], ARGV[i])
    redis.call('ZREM', KEYS[1], ARGV[i])
    out[#out + 1] = v
  end
end
return out
