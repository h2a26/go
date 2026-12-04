-- inbox_add.lua: keep a must-see envelope until it is acked or expires (gateway TSD §3.3, §4.2).
-- KEYS[1] inbox:{user} (zset msg_id → seq)  KEYS[2] inboxm:{user} (msg_id → envelope)
-- KEYS[3] inboxc:{user} (collapse key → msg_id)
-- ARGV msg_id, seq, envelope, collapse key or "", expires_at_ms, max entries
-- A collapse key replaces the user's earlier envelope with that key (TripUpdated per trip).
-- Past max entries the lowest seqs are dropped. Each key lives until its latest expiry.
if ARGV[4] ~= '' then
  local old = redis.call('HGET', KEYS[3], ARGV[4])
  if old then
    redis.call('ZREM', KEYS[1], old)
    redis.call('HDEL', KEYS[2], old)
  end
  redis.call('HSET', KEYS[3], ARGV[4], ARGV[1])
end
redis.call('ZADD', KEYS[1], ARGV[2], ARGV[1])
redis.call('HSET', KEYS[2], ARGV[1], ARGV[3])
local over = redis.call('ZCARD', KEYS[1]) - tonumber(ARGV[6])
if over > 0 then
  local gone = redis.call('ZRANGE', KEYS[1], 0, over - 1)
  redis.call('ZREMRANGEBYRANK', KEYS[1], 0, over - 1)
  redis.call('HDEL', KEYS[2], unpack(gone))
end
local exp = tonumber(ARGV[5])
for i = 1, 3 do
  if redis.call('PEXPIRETIME', KEYS[i]) < exp then
    redis.call('PEXPIREAT', KEYS[i], exp)
  end
end
return 1
