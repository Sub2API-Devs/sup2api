package cluster

import "github.com/redis/go-redis/v9"

// acquireScript takes one slot of every key, or of none when one of them is
// at its limit: it drops expired members and checks each key before it adds
// the member to any. A member already there is go-redis repeating a call whose
// answer was lost: its slot is renewed, never refused for the place it takes
// itself.
// KEYS: the slot keys; ARGV: test clock, ttl ms, member, then the limit of
// each key (<= 0 = unlimited).
var acquireScript = redis.NewScript(redisTimeLua + `
local member = ARGV[3]
for i = 1, #KEYS do
  redis.call('ZREMRANGEBYSCORE', KEYS[i], '-inf', now)
  local limit = tonumber(ARGV[3+i])
  if limit > 0 and redis.call('ZCARD', KEYS[i]) >= limit and not redis.call('ZSCORE', KEYS[i], member) then
    return 0
  end
end
for i = 1, #KEYS do
  redis.call('ZADD', KEYS[i], now+tonumber(ARGV[2]), member)
  redis.call('PEXPIRE', KEYS[i], ARGV[2])
end
return 1`)

// A vanished or expired member is a lost lease, never a successful refresh:
// refresh puts it back with restoreSlotScript.
var refreshSlotScript = redis.NewScript(redisTimeLua + `
local old = redis.call('ZSCORE', KEYS[1], ARGV[2])
if not old or tonumber(old) <= now then return 0 end
redis.call('ZADD', KEYS[1], 'XX', now+tonumber(ARGV[3]), ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return 1`)

// restoreSlotScript counts a running request again whose member was lost, with
// no regard for the limit: the request is already running.
var restoreSlotScript = redis.NewScript(redisTimeLua + `
redis.call('ZADD', KEYS[1], now+tonumber(ARGV[3]), ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return 1`)

// reclaimScript removes members whose boot id is not alive in node:live.
// It refuses to run (returns -1) unless the calling node itself is alive,
// so a wiped or stale node:live never makes live nodes look dead.
// KEYS[1]=slot key, KEYS[2]=node:live; ARGV: test clock, node ttl, own boot.
var reclaimScript = redis.NewScript(redisTimeLua + `
local cutoff = now-tonumber(ARGV[2])
local own = redis.call('ZSCORE', KEYS[2], ARGV[3])
if not own or tonumber(own) < cutoff then
  return -1
end
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
local members = redis.call('ZRANGE', KEYS[1], 0, -1)
local alive = {}
local removed = 0
for _, m in ipairs(members) do
  local i = string.find(m, ':', 1, true)
  local boot = m
  if i then boot = string.sub(m, 1, i - 1) end
  local a = alive[boot]
  if a == nil then
    local sc = redis.call('ZSCORE', KEYS[2], boot)
    a = (sc and tonumber(sc) >= cutoff) and true or false
    alive[boot] = a
  end
  if not a then
    redis.call('ZREM', KEYS[1], m)
    removed = removed + 1
  end
end
return removed`)

var countSlotsScript = redis.NewScript(redisTimeLua + `
return redis.call('ZCOUNT',KEYS[1],'('..tostring(now),'+inf')`)
