package collectionusage

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gomodule/redigo/redis"
)

const redisRecordScript = `
local added = redis.call('SADD', KEYS[3], ARGV[1])
if added == 1 then
  redis.call('HINCRBY', KEYS[1], ARGV[2], 1)
end
local previous = redis.call('HGET', KEYS[2], ARGV[2])
if (not previous) or previous < ARGV[3] then
  redis.call('HSET', KEYS[2], ARGV[2], ARGV[3])
end
redis.call('EXPIRE', KEYS[1], ARGV[4])
redis.call('EXPIRE', KEYS[2], ARGV[4])
redis.call('EXPIRE', KEYS[3], ARGV[4])
return added
`

type Redis struct {
	dial   func(context.Context) (redis.Conn, error)
	prefix string
}

func NewRedis(dsn, prefix string) (*Redis, error) {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/" && u.Path != "/0") {
		return nil, errors.New("FACTORTRAIL_COLLECTION_USAGE_REDIS_DSN must be a Redis URL for database 0")
	}
	if prefix == "" || len(prefix) > 64 || strings.IndexFunc(prefix, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("_:.-", r))
	}) >= 0 {
		return nil, errors.New("invalid collection usage Redis key prefix")
	}
	port := u.Port()
	if port == "" {
		port = "6379"
	} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("FACTORTRAIL_COLLECTION_USAGE_REDIS_DSN must have a valid port")
	}
	address := net.JoinHostPort(u.Hostname(), port)
	options := []redis.DialOption{redis.DialConnectTimeout(200 * time.Millisecond), redis.DialReadTimeout(200 * time.Millisecond), redis.DialWriteTimeout(200 * time.Millisecond)}
	if u.Scheme == "rediss" {
		dialer := &tls.Dialer{}
		options = append(options, redis.DialContextFunc(dialer.DialContext))
	}
	if u.User != nil {
		password, ok := u.User.Password()
		if !ok || password == "" {
			return nil, errors.New("FACTORTRAIL_COLLECTION_USAGE_REDIS_DSN credentials require a password")
		}
		options = append(options, redis.DialUsername(u.User.Username()), redis.DialPassword(password))
	}
	return &Redis{
		prefix: prefix,
		dial: func(ctx context.Context) (redis.Conn, error) {
			return redis.DialContext(ctx, "tcp", address, options...)
		},
	}, nil
}

func (r *Redis) Record(ctx context.Context, hit Hit) error {
	if hit.Kind != "board" && hit.Kind != "mcp" || hit.Collection == "" || len(hit.Collection) > 256 || hit.LastUsed.IsZero() || hit.EventID == "" {
		return errors.New("invalid collection usage hit")
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	conn, err := r.dial(ctx)
	if err != nil {
		return errors.New("collection usage storage unavailable")
	}
	defer conn.Close()
	_, err = redis.DoContext(conn, ctx, "EVAL", redisRecordScript, 3,
		r.prefix+"hits:"+hit.Kind, r.prefix+"last:"+hit.Kind, r.prefix+"events:"+hit.Kind,
		hit.EventID, hit.Collection, encodeTimestamp(hit.LastUsed), 90*24*60*60)
	if err != nil {
		return errors.New("collection usage storage unavailable")
	}
	return nil
}

func (r *Redis) Snapshot(ctx context.Context) ([]Hit, error) {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	conn, err := r.dial(ctx)
	if err != nil {
		return nil, errors.New("collection usage storage unavailable")
	}
	defer conn.Close()
	var out []Hit
	for _, kind := range []string{"board", "mcp"} {
		counts, err := redis.StringMap(redis.DoContext(conn, ctx, "HGETALL", r.prefix+"hits:"+kind))
		if err != nil {
			return nil, errors.New("collection usage storage unavailable")
		}
		times, err := redis.StringMap(redis.DoContext(conn, ctx, "HGETALL", r.prefix+"last:"+kind))
		if err != nil {
			return nil, errors.New("collection usage storage unavailable")
		}
		for collection, rawCount := range counts {
			count, err := strconv.ParseUint(rawCount, 10, 64)
			if err != nil {
				continue
			}
			at, err := decodeTimestamp(times[collection])
			if err != nil {
				continue
			}
			out = append(out, Hit{Kind: kind, Collection: collection, LastUsed: at, Count: count})
		}
	}
	return out, nil
}

func encodeTimestamp(at time.Time) string { return fmt.Sprintf("%013d", at.UTC().UnixMilli()) }

func decodeTimestamp(raw string) (time.Time, error) {
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(ms).UTC(), nil
}
