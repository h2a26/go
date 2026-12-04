-- ping_update.lua: one driver ping into drv:{id} (location TSD §5.1, NFR invariant 6).
-- Run by the location indexer, and by the device gateway in break-glass mode (ADR-0001).
-- KEYS[1] drv:{id}
-- ARGV[1] seq          per device, strictly increasing
-- ARGV[2] device_id
-- ARGV[3] lat_e7       ARGV[4] lng_e7
-- ARGV[5] accuracy_m   ARGV[6] heading_deg   ARGV[7] speed_dmps
-- ARGV[8] ts           gateway receive time, epoch ms (freshness)
-- ARGV[9] rts          device time, epoch ms (speed between points); 0 when unknown
-- ARGV[10] cell9       H3 res-9 cell of the point
-- ARGV[11] ttl_ms      hash TTL, refreshed by every accepted ping
-- ARGV[12] mock        "1" when the device reported a mock location
-- ARGV[13] max_mps     speed above which the jump from the last point is suspect
-- ARGV[14] hold_ms     how long a suspect flag keeps the driver out of Nearby
-- Returns {status, old_cell9, suspect_reason}:
--   status "stale" (seq not newer: never moves the index backwards), "ok", or "new"
--   (the hash was missing, so state is unknown until the reconciler sets it).
local key = KEYS[1]
local seq, ts, rts = tonumber(ARGV[1]), tonumber(ARGV[8]), tonumber(ARGV[9])
local exists = redis.call('EXISTS', key) == 1
local cur = redis.call('HMGET', key, 'seq', 'dev', 'lat', 'lng', 'rts', 'cell9', 'ts')
if cur[1] then
  if cur[2] == ARGV[2] then
    if seq <= tonumber(cur[1]) then return {'stale', '', ''} end
  elseif ts <= tonumber(cur[7] or '0') then
    -- Another device's seq is not comparable: a new device wins only with a newer receive time.
    return {'stale', '', ''}
  end
end

local reason = ''
if ARGV[12] == '1' then
  reason = 'mock'
elseif cur[3] and rts > 0 and tonumber(cur[5] or '0') > 0 and rts > tonumber(cur[5]) then
  local r = math.pi / 180 / 1e7
  local la1, lo1, la2, lo2 = tonumber(cur[3]) * r, tonumber(cur[4]) * r, tonumber(ARGV[3]) * r, tonumber(ARGV[4]) * r
  local h = math.sin((la2 - la1) / 2) ^ 2 + math.cos(la1) * math.cos(la2) * math.sin((lo2 - lo1) / 2) ^ 2
  local d = 2 * 6371000 * math.asin(math.min(1, math.sqrt(h)))
  if d / ((rts - tonumber(cur[5])) / 1000) > tonumber(ARGV[13]) then reason = 'speed' end
end

redis.call('HSET', key, 'seq', ARGV[1], 'dev', ARGV[2], 'lat', ARGV[3], 'lng', ARGV[4], 'acc', ARGV[5],
  'hdg', ARGV[6], 'spd', ARGV[7], 'ts', ARGV[8], 'rts', ARGV[9], 'cell9', ARGV[10])
if reason ~= '' then
  redis.call('HSET', key, 'suspect_until', ts + tonumber(ARGV[14]))
end
local status = 'ok'
if not exists then
  redis.call('HSET', key, 'state', 'unknown', 'state_ver', 0, 'state_at', ts)
  status = 'new'
end
redis.call('PEXPIRE', key, ARGV[11])
return {status, cur[6] or '', reason}
