-- set_attrs.lua: driver-supply's attributes on drv:{id} (tier_mask, cash_ok,
-- pending_offline). Never creates the hash: a driver without one is not online.
-- KEYS[1] drv:{id}; ARGV field/value pairs. Returns 1 when written, 0 when missing.
if redis.call('EXISTS', KEYS[1]) == 0 then return 0 end
for i = 1, #ARGV, 2 do
  redis.call('HSET', KEYS[1], ARGV[i], ARGV[i + 1])
end
return 1
