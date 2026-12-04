// Package boarddata owns the board's direct read-only data connections.
package boarddata

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/gomodule/redigo/redis"
)

// maxBlock bounds one XREAD BLOCK wait.
const maxBlock = time.Minute

// redisPoolSize bounds the idle connections kept between board reads. Reads
// check one out and return it, so the tape poller and the run tail share a
// few connections instead of dialing per command.
const redisPoolSize = 4

var redisName = regexp.MustCompile(`^[A-Za-z0-9_:.\-]+$`)

// Redis exposes the three board read commands over a small pooled set of
// connections.
type Redis struct {
	pool         *redis.Pool
	streamPrefix string
	keyPrefix    string
}

func NewRedis(dsn, streamPrefix, keyPrefix string) (*Redis, error) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") ||
		u.Hostname() == "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/" && u.Path != "/0") {
		return nil, errors.New("FACTORTRAIL_BOARD_REDIS_DSN must be a Redis URL for database 0")
	}
	if !redisName.MatchString(streamPrefix) || !redisName.MatchString(keyPrefix) {
		return nil, errors.New("FACTORTRAIL_BOARD_REDIS_STREAM_PREFIX and FACTORTRAIL_BOARD_REDIS_KEY_PREFIX must be nonempty literal prefixes")
	}
	port := u.Port()
	if port == "" {
		port = "6379"
	} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("FACTORTRAIL_BOARD_REDIS_DSN must have a valid port")
	}
	address := net.JoinHostPort(u.Hostname(), port)
	options := []redis.DialOption{
		// The read timeout must outlast the longest BLOCK wait. Redigo's
		// DoContext takes the shorter of this and the context deadline, so
		// ordinary reads still stop at operationTimeout.
		redis.DialReadTimeout(maxBlock + operationTimeout),
		redis.DialWriteTimeout(operationTimeout),
	}
	if u.Scheme == "rediss" {
		// Use a context-aware TLS dial so the TCP and TLS handshakes share
		// the command's deadline.
		dialer := &tls.Dialer{}
		options = append(options, redis.DialContextFunc(dialer.DialContext))
	}
	if u.User != nil {
		password, ok := u.User.Password()
		if !ok || password == "" {
			return nil, errors.New("FACTORTRAIL_BOARD_REDIS_DSN credentials require a password")
		}
		options = append(options, redis.DialUsername(u.User.Username()), redis.DialPassword(password))
	}

	return &Redis{
		pool: &redis.Pool{
			MaxIdle:     redisPoolSize,
			IdleTimeout: 4 * time.Minute,
			Dial: func() (redis.Conn, error) {
				ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
				defer cancel()
				return redis.DialContext(ctx, "tcp", address, options...)
			},
			TestOnBorrow: func(c redis.Conn, idle time.Time) error {
				if time.Since(idle) < time.Minute {
					return nil
				}
				return c.Send("PING")
			},
		},
		streamPrefix: streamPrefix,
		keyPrefix:    keyPrefix,
	}, nil
}

// Close releases the pooled connections.
func (r *Redis) Close() {
	_ = r.pool.Close()
}

// XRead returns the Redis stream reply after the supplied cursor, without blocking.
// A nil reply means there are no entries after the cursor.
func (r *Redis) XRead(ctx context.Context, stream, after string, count int) ([]any, error) {
	if !redisName.MatchString(stream) || !streamID(after) || count < 1 || count > 1000 {
		return nil, errors.New("invalid board Redis stream read")
	}
	return streamResult(r.read(ctx, "XREAD", "COUNT", count, "STREAMS", r.streamPrefix+stream, after))
}

// XReadBlock reads the Redis stream after the supplied cursor, waiting up to
// block for entries. after may be "$" to follow only entries that arrive
// after the call starts. A nil reply means the wait ended with no entries.
func (r *Redis) XReadBlock(ctx context.Context, stream, after string, count int, block time.Duration) ([]any, error) {
	if !redisName.MatchString(stream) || (after != "$" && !streamID(after)) || count < 1 || count > 1000 ||
		block <= 0 || block > maxBlock {
		return nil, errors.New("invalid board Redis stream read")
	}
	reply, err := r.readBlock(ctx, block, "XREAD", "BLOCK", int64(block/time.Millisecond), "COUNT", count, "STREAMS", r.streamPrefix+stream, after)
	return streamResult(reply, err)
}

// XRange returns the Redis entry reply for the given inclusive range.
func (r *Redis) XRange(ctx context.Context, stream, start, end string, count int) ([]any, error) {
	if !redisName.MatchString(stream) || (start != "-" && !streamID(start)) ||
		(end != "+" && !streamID(end)) || count < 1 || count > 1000 {
		return nil, errors.New("invalid board Redis stream range")
	}
	return streamResult(r.read(ctx, "XRANGE", r.streamPrefix+stream, start, end, "COUNT", count))
}

// XRevRange returns the Redis entry reply for the given inclusive range,
// newest first.
func (r *Redis) XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error) {
	if !redisName.MatchString(stream) || (start != "+" && !streamID(start)) ||
		(end != "-" && !streamID(end)) || count < 1 || count > 1000 {
		return nil, errors.New("invalid board Redis stream range")
	}
	return streamResult(r.read(ctx, "XREVRANGE", r.streamPrefix+stream, start, end, "COUNT", count))
}

// Get returns the prefixed key's value. A nil value means the key is absent.
func (r *Redis) Get(ctx context.Context, key string) ([]byte, error) {
	if !redisName.MatchString(key) {
		return nil, errors.New("invalid board Redis key")
	}
	reply, err := r.read(ctx, "GET", r.keyPrefix+key)
	if err != nil || reply == nil {
		return nil, err
	}
	value, ok := reply.([]byte)
	if !ok {
		return nil, errors.New("invalid board Redis value reply")
	}
	return value, nil
}

func (r *Redis) Check(ctx context.Context) error {
	_, err := r.Get(ctx, "__health__")
	return err
}

func streamResult(reply any, err error) ([]any, error) {
	if err != nil || reply == nil {
		return nil, err
	}
	entries, ok := reply.([]any)
	if !ok {
		return nil, errors.New("invalid board Redis stream reply")
	}
	return entries, nil
}

func streamID(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '-' {
			_, left := strconv.ParseUint(s[:i], 10, 64)
			_, right := strconv.ParseUint(s[i+1:], 10, 64)
			return left == nil && right == nil
		}
	}
	// XREAD and XRANGE also accept a timestamp without a sequence number.
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func (r *Redis) read(ctx context.Context, command string, args ...any) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	conn := r.pool.Get()
	defer conn.Close()
	reply, err := redis.DoContext(conn, ctx, command, args...)
	if err != nil {
		return nil, errors.New("board Redis unavailable")
	}
	return reply, nil
}

// readBlock runs one command with a deadline past the server-side BLOCK wait,
// so a healthy wait is never cut short and a stalled socket still ends.
func (r *Redis) readBlock(ctx context.Context, block time.Duration, command string, args ...any) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, block+operationTimeout)
	defer cancel()
	conn := r.pool.Get()
	defer conn.Close()
	reply, err := redis.DoContext(conn, ctx, command, args...)
	if err != nil {
		return nil, errors.New("board Redis unavailable")
	}
	return reply, nil
}
