-- surge_write.lua: replace a surge map in one step (pricing TSD §5.4), so quoting never
-- reads half of one interval and half of the next.
-- KEYS[1] surge:{city}:{tier}
-- ARGV    field/value pairs: _ver, _at and cell -> multiplier x 10
redis.call('DEL', KEYS[1])
if #ARGV > 0 then
  redis.call('HSET', KEYS[1], unpack(ARGV))
end
return 1
