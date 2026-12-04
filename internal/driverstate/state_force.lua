-- state_force.lua: the state reconciler's write (location TSD §5.5). Sets the state
-- whatever it is now, but only if state_ver still equals the version the reconciler read
-- before asking trip and driver-supply, so a concurrent CAS (dispatch's offer, the
-- applier) always wins and the reconciler tries again.
-- KEYS[1] drv:{id}
-- ARGV[1] new state
-- ARGV[2] expected state_ver (0 for a hash that was missing or never had a state)
-- ARGV[3] create TTL in ms: when > 0 and the hash is missing, it is created
-- ARGV[4] "1": a move to available honours pending_offline
-- ARGV[5..] attribute field/value pairs written with the state
-- Records state_at like state_cas.lua.
-- Returns {1|0, state, state_ver}; on a miss, the current state ("" when missing) and version.
local key = KEYS[1]
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local exists = redis.call('EXISTS', key) == 1
local cur = redis.call('HGET', key, 'state') or (exists and 'unknown' or '')
local ver = tonumber(redis.call('HGET', key, 'state_ver') or '0')
if (not exists and tonumber(ARGV[3]) <= 0) or tonumber(ARGV[2]) ~= ver then
  return {0, cur, ver}
end
for i = 5, #ARGV, 2 do
  redis.call('HSET', key, ARGV[i], ARGV[i + 1])
end
local new = ARGV[1]
if new == 'available' and ARGV[4] == '1' and redis.call('HGET', key, 'pending_offline') == '1' then
  new = 'offline'
  redis.call('HSET', key, 'pending_offline', '0')
end
ver = ver + 1
redis.call('HSET', key, 'state', new, 'state_ver', ver, 'state_at', now)
if not exists then
  redis.call('PEXPIRE', key, ARGV[3])
end
return {1, new, ver}
