-- refresh.lua: keep or drop the registration of one stream.
-- KEYS[1] conn:{user}; ARGV epoch, ttl_ms ("0" deletes it). Acts only while the stream's epoch is
-- the registered one; returns 1 then, 0 when a newer stream took over (the caller closes its own).
if redis.call('HGET', KEYS[1], 'epoch') ~= ARGV[1] then
  return 0
end
if ARGV[2] == '0' then
  redis.call('DEL', KEYS[1])
else
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 1
