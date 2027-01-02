package ratelimit

import (
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// admissionTTL is how long an admission, a settlement or a release is
// remembered, so that repeating it changes nothing: longer than go-redis
// takes over all the tries of one call, about 22 s by default (4 reads timing
// out after 5 s each and the backoff between them).
const admissionTTL = time.Minute

// admissionTTLMs is admissionTTL as the scripts take it.
var admissionTTLMs = strconv.FormatInt(admissionTTL.Milliseconds(), 10)

// segments is the prelude of every script, whose ARGV[1] is clock. A script
// reads all it needs before it writes.
//   - now is the time in ms of the whole script.
//   - span gives, for a window of w ms, the segment holding ms (default now),
//     the segment length and the TTL of the window's keys: the window and one
//     segment, as long as the newest segment counts.
//   - window adds up the segments of the hash key inside the window ending in
//     segment cur and deletes older ones, once per key and script. It returns
//     the total and the amounts by segment, from the oldest (1) to cur
//     (Segments+1).
//   - frees is the ms until at least over of those amounts has left the
//     window, a segment leaving whole: amount at leaves at segment cur+at.
//   - held is the segment the session was last seen in when that is inside
//     the window ending in cur, else false.
//   - add adds n to segment s of the hash key after window, drops the segment
//     when it falls to 0 or below, and renews the key's TTL.
var segments = `
local SEGMENTS=` + strconv.Itoa(Segments) + `
local now=tonumber(ARGV[1])
if now==0 then
  local t=redis.call('TIME')
  now=tonumber(t[1])*1000+math.floor(tonumber(t[2])/1000)
end
local function int(n) return string.format('%.0f',n) end
local function span(w,ms)
  local len=w/SEGMENTS
  return math.floor((ms or now)/len),len,w+len
end
local memo={}
local function window(key,cur)
  local w=memo[key]
  if w then return w[1],w[2] end
  local fields=redis.call('HGETALL',key)
  local total,by,stale=0,{},{}
  for i=1,#fields,2 do
    local s=tonumber(fields[i])
    local at=s-cur+SEGMENTS+1
    if at<1 then
      stale[#stale+1]=fields[i]
    else
      by[at]=tonumber(fields[i+1])
      total=total+by[at]
    end
  end
  if #stale>0 then redis.call('HDEL',key,unpack(stale)) end
  memo[key]={total,by}
  return total,by
end
local function frees(by,cur,len,over)
  local gone=0
  for at=1,SEGMENTS+1 do
    gone=gone+(by[at] or 0)
    if gone>=over then return (cur+at)*len-now end
  end
  return (cur+SEGMENTS+1)*len-now
end
local function held(key,session,cur)
  local s=tonumber(redis.call('ZSCORE',key,session))
  return s~=nil and s>=cur-SEGMENTS and s
end
local function add(key,cur,s,n,ttl)
  window(key,cur)
  if redis.call('HINCRBY',key,int(s),int(n))<=0 then redis.call('HDEL',key,int(s)) end
  redis.call('PEXPIRE',key,int(ttl))
end
`

// admit checks every set of caps and, when all pass, counts one request in
// each of them. KEYS: per set its requests, tokens, session counts and
// session members keys, then the key of this admission. ARGV: clock, rate
// window ms, session ("" = none), 1 when the session is remembered, then per
// set rpm, tpm, spm, session window ms and the tokens to reserve. A set passes
// RPM below its cap and TPM while its tokens plus the reservation (at least 1)
// fit the cap. A remembered session seen in the set's session window passes
// its spm and moves to the current segment; any other session passes while the
// set counts fewer sessions than spm. Without a session spm is not checked and
// no session is counted. It returns {1, the ms it was admitted at}; a refusal
// counts nothing in any set and returns {0, ms until every set would pass}:
// the longest of the waits, so a client that waited is not refused by another
// set. The admission's key remembers for admissionTTL when it was admitted: go-redis repeating a
// call whose answer was lost gets the same answer and is not counted twice.
var admit = redis.NewScript(segments + `
local admission=KEYS[#KEYS]
local sets=(#KEYS-1)/4
local before=redis.call('GET',admission)
if before then return {1,tonumber(before)} end
local cur,len,ttl=span(tonumber(ARGV[2]))
local session=ARGV[3]
local remember=ARGV[4]=='1'
local function last(k,scur) return remember and held(KEYS[k+4],session,scur) end
local wait=0
for i=0,sets-1 do
  local k,a=4*i,5+5*i
  local rpm,tpm,spm=tonumber(ARGV[a]),tonumber(ARGV[a+1]),tonumber(ARGV[a+2])
  if rpm>0 then
    local used,by=window(KEYS[k+1],cur)
    if used>=rpm then wait=math.max(wait,frees(by,cur,len,used-rpm+1)) end
  end
  if tpm>0 then
    local used,by=window(KEYS[k+2],cur)
    local need=math.max(tonumber(ARGV[a+4]),1)
    if used+need>tpm then wait=math.max(wait,frees(by,cur,len,used+need-tpm)) end
  end
  if spm>0 and session~='' then
    local scur,slen=span(tonumber(ARGV[a+3]))
    if not last(k,scur) then
      local active,by=window(KEYS[k+3],scur)
      if active>=spm then wait=math.max(wait,frees(by,scur,slen,active-spm+1)) end
    end
  end
end
if wait>0 then return {0,wait} end
for i=0,sets-1 do
  local k,a=4*i,5+5*i
  add(KEYS[k+1],cur,cur,1,ttl)
  local tokens=tonumber(ARGV[a+4])
  if tokens>0 then add(KEYS[k+2],cur,cur,tokens,ttl) end
  if session~='' then
    local scur,_,sttl=span(tonumber(ARGV[a+3]))
    local seen=last(k,scur)
    if seen~=scur then
      if seen then add(KEYS[k+3],scur,seen,-1,sttl) end
      add(KEYS[k+3],scur,scur,1,sttl)
    end
    if remember then
      redis.call('ZREMRANGEBYSCORE',KEYS[k+4],'-inf','('..int(scur-SEGMENTS))
      redis.call('ZADD',KEYS[k+4],scur,session)
      redis.call('PEXPIRE',KEYS[k+4],int(sttl))
    end
  end
end
redis.call('SET',admission,int(now),'PX',` + admissionTTLMs + `)
return {1,now}`)

// settle replaces reservations by what the request really used. KEYS: the
// tokens keys, then the key of this settlement, which remembers for
// admissionTTL that it was made: go-redis repeating a call whose answer was
// lost settles nothing twice. ARGV: clock, rate window ms, the ms the request
// was admitted at, actual tokens, then per key the tokens reserved there. A
// reservation still in the window is replaced in its own segment. One that
// already left (a stream longer than the window) was counted for the whole
// window, so only what the request used beyond it is added, in the current
// segment; the same goes for a key with no reservation.
var settle = redis.NewScript(segments + `
local settlement=KEYS[#KEYS]
if redis.call('GET',settlement) then return 1 end
local cur,_,ttl=span(tonumber(ARGV[2]))
local at=span(tonumber(ARGV[2]),tonumber(ARGV[3]))
local actual=tonumber(ARGV[4])
for i=1,#KEYS-1 do
  local reserved=tonumber(ARGV[4+i])
  if reserved>0 and at>=cur-SEGMENTS then
    if actual~=reserved then add(KEYS[i],cur,at,actual-reserved,ttl) end
  elseif actual>reserved then
    add(KEYS[i],cur,cur,actual-reserved,ttl)
  end
end
redis.call('SET',settlement,'1','PX',` + admissionTTLMs + `)
return 1`)

// readWindows returns, per set, the requests, tokens and sessions of its
// windows. KEYS: per set its requests, tokens and session counts keys. ARGV:
// clock, rate window ms, then per set its session window ms.
var readWindows = redis.NewScript(segments + `
local cur=span(tonumber(ARGV[2]))
local out={}
for i=0,#KEYS/3-1 do
  local k=3*i
  local scur=span(tonumber(ARGV[3+i]))
  out[#out+1]=window(KEYS[k+1],cur)
  out[#out+1]=window(KEYS[k+2],cur)
  out[#out+1]=window(KEYS[k+3],scur)
end
return out`)

// release forgets session in every set: the segment it was last seen in,
// while inside the window, counts one session less. A remembered session
// also leaves the members; one counted once was seen in the segment of the
// ms it was admitted at. KEYS: per set its session counts and members keys,
// then the key of this release, remembered as a settlement's. ARGV: clock,
// session, the ms a session counted once was admitted at (0 = remembered),
// then per set its session window ms.
var release = redis.NewScript(segments + `
local released=KEYS[#KEYS]
if redis.call('GET',released) then return 1 end
local session=ARGV[2]
local once=tonumber(ARGV[3])
for i=0,(#KEYS-1)/2-1 do
  local w=tonumber(ARGV[4+i])
  local cur,_,ttl=span(w)
  local seen
  if once>0 then
    seen=span(w,once)
    seen=seen>=cur-SEGMENTS and seen
  else
    seen=held(KEYS[2*i+2],session,cur)
    redis.call('ZREM',KEYS[2*i+2],session)
  end
  if seen then add(KEYS[2*i+1],cur,seen,-1,ttl) end
end
redis.call('SET',released,'1','PX',` + admissionTTLMs + `)
return 1`)
