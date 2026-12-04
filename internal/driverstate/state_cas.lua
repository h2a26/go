-- state_cas.lua: compare-and-set of a driver's operational state on drv:{id} (ADR-0004,
-- context map §2). Every writer of drv:{id}.state goes through this script.
-- KEYS[1] drv:{id}
-- ARGV[1] allowed current states, comma-separated
-- ARGV[2] new state
-- ARGV[3] expected state_ver, or "" for any
-- ARGV[4] create TTL in ms: when > 0 and the hash is missing, it is created as if "offline"
-- ARGV[5] "1": a move to available honours pending_offline (goes offline and clears it)
-- ARGV[6] offer lock TTL in ms: a move to offered sets offer_until = now + TTL (ADR-0004);
--         an offered lock past offer_until counts as available (the dispatcher is gone)
-- ARGV[7..] attribute field/value pairs written with the state
-- Every state change records state_at, the server time of the change (dispatch's idle time).
-- Returns {1|0, state, state_ver}; on a miss, the current state ("" when missing) and version.
local key = KEYS[1]
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local cur = redis.call('HGET', key, 'state')
local ver = tonumber(redis.call('HGET', key, 'state_ver') or '0')
if cur == 'offered' then
  local lapse = tonumber(redis.call('HGET', key, 'offer_until') or '0')
  if lapse > 0 and now > lapse then cur = 'available' end
end
local created = false
if not cur then
  if redis.call('EXISTS', key) == 1 then
    cur = 'unknown'
  elseif tonumber(ARGV[4]) > 0 then
    cur, created = 'offline', true
  else
    return {0, '', 0}
  end
end
local allowed = false
for s in string.gmatch(ARGV[1], '[^,]+') do
  if s == cur then allowed = true end
end
if not allowed or (ARGV[3] ~= '' and tonumber(ARGV[3]) ~= ver) then
  return {0, cur, ver}
end
local new = ARGV[2]
if new == 'available' and ARGV[5] == '1' and redis.call('HGET', key, 'pending_offline') == '1' then
  new = 'offline'
  redis.call('HSET', key, 'pending_offline', '0')
end
ver = ver + 1
redis.call('HSET', key, 'state', new, 'state_ver', ver, 'state_at', now)
if new == 'offered' and tonumber(ARGV[6]) > 0 then
  redis.call('HSET', key, 'offer_until', now + tonumber(ARGV[6]))
end
for i = 7, #ARGV, 2 do
  redis.call('HSET', key, ARGV[i], ARGV[i + 1])
end
if created then
  redis.call('PEXPIRE', key, ARGV[4])
end
return {1, new, ver}
