-- register.lua: a new Subscribe takes the user's connection registration (gateway TSD §3.3).
-- KEYS[1] conn:{user}  KEYS[2] cep:{user} (epoch counter)
-- ARGV pod, device_id, proto, since_ms, ttl_ms
-- Returns {epoch, previous pod or "", previous epoch or ""}.
local epoch = redis.call('INCR', KEYS[2])
redis.call('PEXPIRE', KEYS[2], 604800000)
local prev = redis.call('HMGET', KEYS[1], 'pod', 'epoch')
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'pod', ARGV[1], 'epoch', epoch, 'device_id', ARGV[2], 'proto', ARGV[3], 'since', ARGV[4])
redis.call('PEXPIRE', KEYS[1], ARGV[5])
return {epoch, prev[1] or '', prev[2] or ''}
