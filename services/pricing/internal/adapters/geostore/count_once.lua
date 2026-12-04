-- count_once.lua: count a demand event once (pricing TSD §3, dem7). Kafka redelivers, so
-- each event ID leaves a marker on the counter's slot and counts only the first time.
-- KEYS[1] marker  dem7:{cell}:seen:{event_id}
-- KEYS[2] counter dem7:{cell}:{minute}
-- ARGV[1] field (book:{tier} or nodrv:{tier})   ARGV[2] TTL in ms of both keys
-- Returns 1 when counted, 0 for a redelivery.
if not redis.call('SET', KEYS[1], '1', 'NX', 'PX', ARGV[2]) then
  return 0
end
redis.call('HINCRBY', KEYS[2], ARGV[1], 1)
redis.call('PEXPIRE', KEYS[2], ARGV[2])
return 1
