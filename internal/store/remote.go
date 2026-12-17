package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/resp"
	"github.com/snclabs/splice-cache/internal/source"
)

// Remote keeps results in an external key-value server that speaks RESP2, so
// they survive restarts and are shared by several SpliceCache processes. The
// server must support server-side scripts, sorted sets and absolute expiry.
//
// Every key of a scope carries the scope in a hash tag:
//
//	<prefix>:{<scope>}:entry:<digest>    validated result, expires at its absolute deadline
//	<prefix>:{<scope>}:source:<id>       current revision and payload of a source
//	<prefix>:{<scope>}:rev:<source>      entries computed from a source
//	<prefix>:{<scope>}:parent:<digest>   entries built from an entry
//	<prefix>:{<scope>}:lease:<digest>    owner and fencing token of a computation in progress
//	<prefix>:{<scope>}:epoch             invalidation generation
//	<prefix>:{<scope>}:trace:<id>        sanitized request record, short lived
//
// plus bookkeeping (exp, val, size, refs, usage) that lets expired entries be
// cleaned up and budgets enforced without ever walking the key space.
type Remote struct {
	c      *rclient
	prefix string
	known  sync.Map // scopes already registered
	onPut  atomic.Uint64
}

// EvictedOnWrite implements WriteEvictions.
func (r *Remote) EvictedOnWrite() uint64 { return r.onPut.Load() }

// RemoteOptions configures the remote store.
type RemoteOptions struct {
	URL      string
	Prefix   string
	Timeout  time.Duration
	PoolSize int
	MaxEntry int
}

// NewRemote connects lazily; call Ping to verify the connection.
func NewRemote(o RemoteOptions) (*Remote, error) {
	c, err := parseStoreURL(o.URL)
	if err != nil {
		return nil, err
	}
	if o.PoolSize <= 0 {
		o.PoolSize = 32
	}
	if o.Timeout <= 0 {
		o.Timeout = 250 * time.Millisecond
	}
	c.timeout = o.Timeout
	c.maxReply = o.MaxEntry*2 + 1<<20
	c.poolSize = o.PoolSize
	return &Remote{c: c, prefix: o.Prefix}, nil
}

// Kind names the backend.
func (r *Remote) Kind() string { return "remote" }

// Close closes pooled connections.
func (r *Remote) Close() error { r.c.close(); return nil }

// Ping implements Store.
func (r *Remote) Ping(ctx context.Context) error {
	v, err := r.c.do(ctx, "", "PING")
	if err != nil {
		return err
	}
	if v.String() != "PONG" {
		return fmt.Errorf("%w: unexpected reply to PING", ErrUnavailable)
	}
	return nil
}

// Durability reports the persistence settings of the server.
func (r *Remote) Durability(ctx context.Context) (string, error) {
	vals, err := r.c.pipeline(ctx, "", [][]any{{"CONFIG", "GET", "appendonly"}, {"CONFIG", "GET", "appendfsync"}})
	if err != nil {
		return "", err
	}
	out := ""
	for i, name := range []string{"appendonly", "appendfsync"} {
		if vals[i].Kind == resp.Error || len(vals[i].Arr) < 2 {
			return "", fmt.Errorf("CONFIG GET is not permitted for this user")
		}
		out += name + "=" + vals[i].Arr[1].String() + " "
	}
	return out[:len(out)-1], nil
}

func (r *Remote) p(scope string) string {
	if _, ok := r.known.Load(scope); !ok {
		r.known.Store(scope, struct{}{})
		ctx, cancel := context.WithTimeout(context.Background(), r.c.timeout)
		r.c.do(ctx, r.prefix+":scopes", "SADD", r.prefix+":scopes", scope)
		cancel()
	}
	return r.prefix + ":{" + scope + "}:"
}

// View implements Store: one round trip for the generation and every source.
func (r *Remote) View(ctx context.Context, scope string, ids []string) (int64, []*source.Row, error) {
	p := r.p(scope)
	cmds := make([][]any, 0, len(ids)+1)
	cmds = append(cmds, []any{"GET", p + "epoch"})
	for _, id := range ids {
		cmds = append(cmds, []any{"HMGET", p + "source:" + id, "rev", "data"})
	}
	vals, err := r.c.pipeline(ctx, p, cmds)
	if err != nil {
		return 0, nil, err
	}
	epoch := int64(1)
	if n, ok := vals[0].AsInt(); ok {
		epoch = n
	}
	rows := make([]*source.Row, len(ids))
	for i, id := range ids {
		v := vals[i+1]
		if v.Kind == resp.Error {
			return 0, nil, fmt.Errorf("store: %s", v.Str)
		}
		if len(v.Arr) != 2 || v.Arr[0].Null {
			continue
		}
		rev, _ := v.Arr[0].AsInt()
		row, err := source.NewRow(id, rev, v.Arr[1].Str)
		if err != nil {
			return 0, nil, err
		}
		rows[i] = row
	}
	return epoch, rows, nil
}

// Get implements Store.
func (r *Remote) Get(ctx context.Context, scope string, keys []string) ([]*Entry, error) {
	out := make([]*Entry, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	p := r.p(scope)
	cmd := make([]any, 0, len(keys)+1)
	cmd = append(cmd, "MGET")
	for _, k := range keys {
		cmd = append(cmd, p+"entry:"+k)
	}
	v, err := r.c.do(ctx, p, cmd...)
	if err != nil {
		return nil, err
	}
	now := NowMs()
	for i, item := range v.Arr {
		if item.Null || i >= len(out) {
			continue
		}
		e := &Entry{}
		// A record this build cannot read is treated as absent, never as an error.
		if json.Unmarshal(item.Str, e) != nil || e.Key != keys[i] || e.State != StateReady || e.ExpiresMs <= now {
			continue
		}
		out[i] = e
	}
	return out, nil
}

// rmFn removes one entry and every reference to it. It works for entries the
// server already expired, because the references are kept beside the entry.
const rmFn = `
local function rm(P, key)
  local size = tonumber(db.call('HGET', P..'size', key) or '0')
  local refs = db.call('HGET', P..'refs', key)
  if refs then
    local r = cjson.decode(refs)
    for _, id in ipairs(r.s) do db.call('SREM', P..'rev:'..id, key) end
    for _, dk in ipairs(r.d) do db.call('SREM', P..'parent:'..dk, key) end
    db.call('HDEL', P..'refs', key)
  end
  local existed = db.call('DEL', P..'entry:'..key)
  db.call('ZREM', P..'exp', key)
  db.call('ZREM', P..'val', key)
  if size > 0 then
    db.call('HDEL', P..'size', key)
    db.call('HINCRBY', P..'usage', 'bytes', -size)
    db.call('HINCRBY', P..'usage', 'entries', -1)
    return 1
  end
  return existed
end
`

// ARGV: prefix, key, payload, expires_ms, epoch, size, priority, owner, token,
// max_bytes, max_entries, n_sources, (id, want, base)*, n_deps, (key, digest)*
var publishScript = newScript(rmFn + `
local P, key = ARGV[1], ARGV[2]
local epoch = tonumber(db.call('GET', P..'epoch') or '1')
if epoch ~= tonumber(ARGV[5]) then return 'epoch_changed' end
local i = 12
local ns = tonumber(ARGV[i]); i = i + 1
local srcs = {}
for s = 1, ns do
  local id, want, base = ARGV[i], tonumber(ARGV[i+1]), tonumber(ARGV[i+2]); i = i + 3
  local cur = tonumber(db.call('HGET', P..'source:'..id, 'rev') or base)
  if cur ~= want then return 'source_changed' end
  srcs[s] = id
end
if ARGV[8] ~= '' and db.call('GET', P..'lease:'..key) ~= ARGV[8]..':'..ARGV[9] then return 'lease_lost' end
local nd = tonumber(ARGV[i]); i = i + 1
local deps = {}
local expires = tonumber(ARGV[4])
for d = 1, nd do
  local dk, dg = ARGV[i], ARGV[i+1]; i = i + 2
  local raw = db.call('GET', P..'entry:'..dk)
  if not raw then return 'dependency_gone' end
  local dep = cjson.decode(raw)
  if dep.digest ~= dg then return 'dependency_gone' end
  if dep.expires_ms < expires then expires = dep.expires_ms end
  deps[d] = dk
end
local size = tonumber(ARGV[6])
local old = tonumber(db.call('HGET', P..'size', key) or '0')
local bytes = tonumber(db.call('HGET', P..'usage', 'bytes') or '0')
local count = tonumber(db.call('HGET', P..'usage', 'entries') or '0')
local maxb, maxe = tonumber(ARGV[10]), tonumber(ARGV[11])
local made = 0
if maxb > 0 and bytes - old + size > maxb then
  -- make room from up to 32 of the least valuable entries, but only if that
  -- is enough: never remove entries without storing the new one
  local low = db.call('ZRANGE', P..'val', 0, 31)
  local freeable = 0
  for _, k in ipairs(low) do
    if k ~= key then freeable = freeable + tonumber(db.call('HGET', P..'size', k) or '0') end
  end
  if bytes - old + size - freeable > maxb then return 'capacity' end
  for _, k in ipairs(low) do
    if bytes - old + size <= maxb then break end
    if k ~= key then
      local sz = tonumber(db.call('HGET', P..'size', k) or '0')
      if rm(P, k) == 1 and sz > 0 then bytes = bytes - sz; count = count - 1; made = made + 1 end
    end
  end
  if bytes - old + size > maxb then return 'capacity' end
end
if maxe > 0 and old == 0 and count + 1 > maxe then
  local low = db.call('ZRANGE', P..'val', 0, 3)
  local removable = 0
  for _, k in ipairs(low) do
    if k ~= key then removable = removable + 1 end
  end
  if count + 1 - removable > maxe then return 'capacity' end
  for _, k in ipairs(low) do
    if count + 1 <= maxe then break end
    if k ~= key then
      local sz = tonumber(db.call('HGET', P..'size', k) or '0')
      if rm(P, k) == 1 and sz > 0 then count = count - 1; made = made + 1 end
    end
  end
  if count + 1 > maxe then return 'capacity' end
end
if old > 0 then rm(P, key) end
db.call('SET', P..'entry:'..key, ARGV[3], 'PXAT', expires)
db.call('ZADD', P..'exp', expires, key)
db.call('ZADD', P..'val', ARGV[7], key)
db.call('HSET', P..'size', key, size)
db.call('HSET', P..'refs', key, cjson.encode({s = srcs, d = deps}))
db.call('HINCRBY', P..'usage', 'bytes', size)
db.call('HINCRBY', P..'usage', 'entries', 1)
for s = 1, ns do db.call('SADD', P..'rev:'..srcs[s], key) end
for d = 1, nd do db.call('SADD', P..'parent:'..deps[d], key) end
return 'ok:'..made
`)

var removeScript = newScript(rmFn + `
local n = 0
for i = 2, #ARGV do n = n + rm(ARGV[1], ARGV[i]) end
return n
`)

// ARGV: prefix, now_ms, max_bytes, batch. Returns {expired, evicted, more}.
var sweepScript = newScript(rmFn + `
local P, now, maxb, batch = ARGV[1], ARGV[2], tonumber(ARGV[3]), tonumber(ARGV[4])
local expired, evicted, more = 0, 0, 0
local due = db.call('ZRANGEBYSCORE', P..'exp', '-inf', now, 'LIMIT', 0, batch)
for _, key in ipairs(due) do rm(P, key); expired = expired + 1 end
if #due == batch then more = 1 end
if maxb > 0 then
  local bytes = tonumber(db.call('HGET', P..'usage', 'bytes') or '0')
  if bytes > maxb then
    local low = db.call('ZRANGE', P..'val', 0, batch - 1)
    for _, key in ipairs(low) do
      if bytes <= maxb then break end
      local size = tonumber(db.call('HGET', P..'size', key) or '0')
      rm(P, key); bytes = bytes - size; evicted = evicted + 1
    end
    if bytes > maxb and #low == batch then more = 1 end
  end
end
return {expired, evicted, more}
`)

var setSourceScript = newScript(`
local k = ARGV[1]..'source:'..ARGV[2]
local cur = tonumber(db.call('HGET', k, 'rev') or ARGV[4])
if cur < tonumber(ARGV[4]) then cur = tonumber(ARGV[4]) end
db.call('HSET', k, 'rev', cur + 1, 'data', ARGV[3])
return cur + 1
`)

var epochScript = newScript(`
local k = ARGV[1]..'epoch'
local cur = tonumber(db.call('GET', k) or '1') + 1
db.call('SET', k, cur)
return cur
`)

// ARGV: prefix, key, owner, ttl_ms. Returns {held, token}.
var acquireScript = newScript(`
local k = ARGV[1]..'lease:'..ARGV[2]
local cur = db.call('GET', k)
if cur and string.sub(cur, 1, #ARGV[3] + 1) ~= ARGV[3]..':' then
  return {0, tonumber(string.match(cur, ':(%d+)$') or '0')}
end
local token = db.call('INCR', ARGV[1]..'leaseseq')
db.call('SET', k, ARGV[3]..':'..token, 'PX', ARGV[4])
return {1, token}
`)

// ARGV: prefix, key, owner:token, ttl_ms. Extends the lease only for its holder.
var renewScript = newScript(`
local k = ARGV[1]..'lease:'..ARGV[2]
if db.call('GET', k) == ARGV[3] then return db.call('PEXPIRE', k, ARGV[4]) end
return 0
`)

var releaseScript = newScript(`
local k = ARGV[1]..'lease:'..ARGV[2]
if db.call('GET', k) == ARGV[3] then return db.call('DEL', k) end
return 0
`)

// Publish implements Store. The conditions and the write are one atomic step.
func (r *Remote) Publish(ctx context.Context, scope string, e *Entry, c Cond) (string, error) {
	e.State = StateReady
	payload, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	// The stored size is the size of what is actually stored.
	if e.Size != len(payload) {
		e.Size = len(payload)
		if payload, err = json.Marshal(e); err != nil {
			return "", err
		}
	}
	cost := float64(e.CostNs)
	if cost <= 0 {
		cost = 1000
	}
	priority := strconv.FormatFloat(cost/float64(len(payload)), 'g', 8, 64)
	args := []any{r.p(scope), e.Key, payload, e.ExpiresMs, c.Epoch, len(payload), priority, c.Owner, c.Token, c.MaxBytes, c.MaxEntries, len(c.Sources)}
	for _, s := range c.Sources {
		args = append(args, s.ID, s.Want, s.Base)
	}
	args = append(args, len(c.Deps))
	for _, d := range c.Deps {
		args = append(args, d.Key, d.Digest)
	}
	v, err := r.c.eval(ctx, r.p(scope), publishScript, args...)
	if err != nil {
		return "", err
	}
	s := v.String()
	if !strings.HasPrefix(s, "ok") {
		return s, nil
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(s, "ok:"), 10, 64); err == nil {
		r.onPut.Add(n)
	}
	return "", nil
}

// Delete implements Store.
func (r *Remote) Delete(ctx context.Context, scope string, keys []string) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(keys)+1)
	args = append(args, r.p(scope))
	for _, k := range keys {
		args = append(args, k)
	}
	v, err := r.c.eval(ctx, r.p(scope), removeScript, args...)
	if err != nil {
		return 0, err
	}
	n, _ := v.AsInt()
	return int(n), nil
}

// SetSource implements Store.
func (r *Remote) SetSource(ctx context.Context, scope, id string, data []byte, base int64) (int64, error) {
	if _, err := source.NewRow(id, 1, data); err != nil {
		return 0, err
	}
	v, err := r.c.eval(ctx, r.p(scope), setSourceScript, r.p(scope), id, data, base)
	if err != nil {
		return 0, err
	}
	rev, _ := v.AsInt()
	return rev, nil
}

func (r *Remote) members(ctx context.Context, key string, limit int) ([]string, error) {
	var out []string
	cursor := "0"
	for {
		v, err := r.c.do(ctx, key, "SSCAN", key, cursor, "COUNT", 500)
		if err != nil {
			return nil, err
		}
		if len(v.Arr) != 2 {
			return out, nil
		}
		for _, m := range v.Arr[1].Arr {
			out = append(out, m.String())
			if limit > 0 && len(out) >= limit {
				return out, nil
			}
		}
		if cursor = v.Arr[0].String(); cursor == "0" {
			return out, nil
		}
	}
}

// Dependents implements Store.
func (r *Remote) Dependents(ctx context.Context, scope, sourceID string, limit int) ([]string, error) {
	return r.members(ctx, r.p(scope)+"rev:"+sourceID, limit)
}

// Parents implements Store.
func (r *Remote) Parents(ctx context.Context, scope, key string) ([]string, error) {
	return r.members(ctx, r.p(scope)+"parent:"+key, 0)
}

// BumpEpoch implements Store.
func (r *Remote) BumpEpoch(ctx context.Context, scope string) (int64, error) {
	v, err := r.c.eval(ctx, r.p(scope), epochScript, r.p(scope))
	if err != nil {
		return 0, err
	}
	n, _ := v.AsInt()
	return n, nil
}

// Acquire implements Store.
func (r *Remote) Acquire(ctx context.Context, scope, key, owner string, ttl time.Duration) (int64, bool, error) {
	v, err := r.c.eval(ctx, r.p(scope), acquireScript, r.p(scope), key, owner, ttl.Milliseconds())
	if err != nil {
		return 0, false, err
	}
	if len(v.Arr) != 2 {
		return 0, false, fmt.Errorf("%w: unexpected lease reply", ErrUnavailable)
	}
	held, _ := v.Arr[0].AsInt()
	token, _ := v.Arr[1].AsInt()
	return token, held == 1, nil
}

// ARGV: key, id, until_ms, now_ms, limit
var admitScript = newScript(`
local k, id, untilms, now, limit = ARGV[1], ARGV[2], tonumber(ARGV[3]), tonumber(ARGV[4]), tonumber(ARGV[5])
db.call('ZREMRANGEBYSCORE', k, '-inf', now)
if not db.call('ZSCORE', k, id) and db.call('ZCARD', k) >= limit then return 0 end
db.call('ZADD', k, untilms, id)
local keep = untilms - now + 1000
if db.call('PTTL', k) < keep then db.call('PEXPIRE', k, keep) end
return 1
`)

// ARGV: key, rate per second, burst, now_ms
var takeScript = newScript(`
local k, rate, burst, now = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3]), tonumber(ARGV[4])
local v = db.call('HMGET', k, 'tokens', 'at')
local tokens, at = tonumber(v[1]), tonumber(v[2])
if not tokens then tokens, at = burst, now end
if now > at then
  tokens = math.min(burst, tokens + (now - at) * rate / 1000)
  at = now
end
local ok = 0
if tokens >= 1 then tokens = tokens - 1; ok = 1 end
db.call('HSET', k, 'tokens', tostring(tokens), 'at', at)
db.call('PEXPIRE', k, math.ceil(burst / rate * 1000) + 1000)
return ok
`)

func (r *Remote) limitKey(key, kind string) string { return r.prefix + ":{" + key + "}:" + kind }

// Admit implements Store.
func (r *Remote) Admit(ctx context.Context, key, id string, limit int, untilMs int64) (bool, error) {
	k := r.limitKey(key, "admit")
	v, err := r.c.eval(ctx, k, admitScript, k, id, untilMs, NowMs(), limit)
	if err != nil {
		return false, err
	}
	n, _ := v.AsInt()
	return n == 1, nil
}

// Leave implements Store.
func (r *Remote) Leave(ctx context.Context, key, id string) error {
	k := r.limitKey(key, "admit")
	_, err := r.c.do(ctx, k, "ZREM", k, id)
	return err
}

// Take implements Store.
func (r *Remote) Take(ctx context.Context, key string, rate, burst float64) (bool, error) {
	k := r.limitKey(key, "rate")
	v, err := r.c.eval(ctx, k, takeScript, k, strconv.FormatFloat(rate, 'f', -1, 64), strconv.FormatFloat(burst, 'f', -1, 64), NowMs())
	if err != nil {
		return false, err
	}
	n, _ := v.AsInt()
	return n == 1, nil
}

// Renew implements Store.
func (r *Remote) Renew(ctx context.Context, scope, key, owner string, token int64, ttl time.Duration) (bool, error) {
	v, err := r.c.eval(ctx, r.p(scope), renewScript, r.p(scope), key, owner+":"+strconv.FormatInt(token, 10), ttl.Milliseconds())
	if err != nil {
		return false, err
	}
	n, _ := v.AsInt()
	return n == 1, nil
}

// Release implements Store.
func (r *Remote) Release(ctx context.Context, scope, key, owner string, token int64) error {
	_, err := r.c.eval(ctx, r.p(scope), releaseScript, r.p(scope), key, owner+":"+strconv.FormatInt(token, 10))
	return err
}

// PutBlob implements Store.
func (r *Remote) PutBlob(ctx context.Context, scope, kind, id string, data []byte, ttl time.Duration) error {
	_, err := r.c.do(ctx, r.p(scope), "SET", r.p(scope)+kind+":"+id, data, "PX", ttl.Milliseconds())
	return err
}

// GetBlob implements Store.
func (r *Remote) GetBlob(ctx context.Context, scope, kind, id string) ([]byte, error) {
	v, err := r.c.do(ctx, r.p(scope), "GET", r.p(scope)+kind+":"+id)
	if err != nil || v.Null {
		return nil, err
	}
	return v.Str, nil
}

// DelBlob implements Store.
func (r *Remote) DelBlob(ctx context.Context, scope, kind, id string) error {
	_, err := r.c.do(ctx, r.p(scope), "DEL", r.p(scope)+kind+":"+id)
	return err
}

// Usage implements Store.
func (r *Remote) Usage(ctx context.Context, scope string) (int64, int64, error) {
	v, err := r.c.do(ctx, r.p(scope), "HMGET", r.p(scope)+"usage", "bytes", "entries")
	if err != nil {
		return 0, 0, err
	}
	var bytes, entries int64
	if len(v.Arr) == 2 {
		bytes, _ = v.Arr[0].AsInt()
		entries, _ = v.Arr[1].AsInt()
	}
	return bytes, entries, nil
}

// Sweep implements Store in bounded batches, so no single script walks a
// large namespace.
func (r *Remote) Sweep(ctx context.Context, scope string, maxBytes int64) (int, int, error) {
	expired, evicted := 0, 0
	for round := 0; round < 50; round++ {
		v, err := r.c.eval(ctx, r.p(scope), sweepScript, r.p(scope), NowMs(), maxBytes, 200)
		if err != nil {
			return expired, evicted, err
		}
		if len(v.Arr) != 3 {
			break
		}
		a, _ := v.Arr[0].AsInt()
		b, _ := v.Arr[1].AsInt()
		more, _ := v.Arr[2].AsInt()
		expired, evicted = expired+int(a), evicted+int(b)
		if more == 0 {
			break
		}
	}
	return expired, evicted, nil
}

// Scan implements Store by paging through the expiry index.
func (r *Remote) Scan(ctx context.Context, scope, cursor string, n int) ([]*Entry, string, error) {
	if cursor == "" {
		cursor = "0"
	}
	v, err := r.c.do(ctx, r.p(scope), "ZSCAN", r.p(scope)+"exp", cursor, "COUNT", n)
	if err != nil {
		return nil, "", err
	}
	if len(v.Arr) != 2 {
		return nil, "", nil
	}
	var keys []string
	for i := 0; i+1 < len(v.Arr[1].Arr); i += 2 {
		keys = append(keys, v.Arr[1].Arr[i].String())
	}
	got, err := r.Get(ctx, scope, keys)
	if err != nil {
		return nil, "", err
	}
	var out []*Entry
	for _, e := range got {
		if e != nil {
			out = append(out, e)
		}
	}
	next := v.Arr[0].String()
	if next == "0" {
		next = ""
	}
	return out, next, nil
}

// Scopes implements Store.
func (r *Remote) Scopes(ctx context.Context) ([]string, error) {
	return r.members(ctx, r.prefix+":scopes", 0)
}
