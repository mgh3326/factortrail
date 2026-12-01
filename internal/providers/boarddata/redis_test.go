package boarddata

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gomodule/redigo/redis"
)

type fakeRedisConnection struct {
	redis.ConnWithContext
	command string
	args    []any
	reply   any
	err     error
	closed  bool
}

func (f *fakeRedisConnection) DoContext(_ context.Context, command string, args ...any) (any, error) {
	f.command, f.args = command, args
	return f.reply, f.err
}

func (f *fakeRedisConnection) Close() error {
	f.closed = true
	return nil
}

func TestRedisReadOperations(t *testing.T) {
	for _, test := range []struct {
		command string
		args    []any
		reply   any
		read    func(*Redis) (any, error)
	}{
		{"XREAD", []any{"COUNT", 12, "STREAMS", "streams:price", "0-0"}, []any{"stream"}, func(r *Redis) (any, error) {
			return r.XRead(context.Background(), "price", "0-0", 12)
		}},
		{"XRANGE", []any{"streams:price", "-", "+", "COUNT", 12}, []any{"entry"}, func(r *Redis) (any, error) {
			return r.XRange(context.Background(), "price", "-", "+", 12)
		}},
		{"XREVRANGE", []any{"streams:price", "+", "-", "COUNT", 12}, []any{"entry"}, func(r *Redis) (any, error) {
			return r.XRevRange(context.Background(), "price", "+", "-", 12)
		}},
		{"GET", []any{"keys:price"}, []byte("12.00"), func(r *Redis) (any, error) {
			return r.Get(context.Background(), "price")
		}},
	} {
		t.Run(test.command, func(t *testing.T) {
			fake := &fakeRedisConnection{reply: test.reply}
			reader, err := NewRedis("rediss://reader:synthetic@cache.example.test/0", "streams:", "keys:")
			if err != nil {
				t.Fatal(err)
			}
			reader.dial = func(ctx context.Context) (redis.Conn, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > operationTimeout {
					t.Fatal("Redis operation has no bounded deadline")
				}
				return fake, nil
			}
			got, err := test.read(reader)
			if err != nil || !reflect.DeepEqual(got, test.reply) {
				t.Fatalf("read returned %v, %v", got, err)
			}
			if fake.command != test.command || !reflect.DeepEqual(fake.args, test.args) || !fake.closed {
				t.Fatalf("sent %s %v, closed=%v", fake.command, fake.args, fake.closed)
			}
		})
	}
}

func TestRedisXReadBlock(t *testing.T) {
	fake := &fakeRedisConnection{reply: []any{"stream"}}
	reader, err := NewRedis("rediss://reader:synthetic@cache.example.test/0", "streams:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	reader.dial = func(ctx context.Context) (redis.Conn, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 1500*time.Millisecond || time.Until(deadline) > 1500*time.Millisecond+operationTimeout {
			t.Fatal("blocking Redis operation has no bounded deadline past the wait")
		}
		return fake, nil
	}
	got, err := reader.XReadBlock(context.Background(), "price", "$", 12, 1500*time.Millisecond)
	if err != nil || !reflect.DeepEqual(got, []any{"stream"}) {
		t.Fatalf("blocking read returned %v, %v", got, err)
	}
	want := []any{"BLOCK", int64(1500), "COUNT", 12, "STREAMS", "streams:price", "$"}
	if fake.command != "XREAD" || !reflect.DeepEqual(fake.args, want) || !fake.closed {
		t.Fatalf("sent %s %v, closed=%v", fake.command, fake.args, fake.closed)
	}
	invalid := func() {
		t.Helper()
		if _, err := reader.XReadBlock(context.Background(), "price*", "$", 12, time.Second); err == nil {
			t.Error("accepted invalid stream")
		}
		if _, err := reader.XReadBlock(context.Background(), "price", "bad", 12, time.Second); err == nil {
			t.Error("accepted invalid cursor")
		}
		if _, err := reader.XReadBlock(context.Background(), "price", "$", 12, 0); err == nil {
			t.Error("accepted non-positive block")
		}
		if _, err := reader.XReadBlock(context.Background(), "price", "$", 12, time.Minute+time.Second); err == nil {
			t.Error("accepted excessive block")
		}
	}
	invalid()
}

func TestRedisRefusesInvalidRequestsBeforeDialing(t *testing.T) {
	reader := &Redis{dial: func(context.Context) (redis.Conn, error) {
		t.Fatal("invalid request dialed Redis")
		return nil, nil
	}}
	if _, err := reader.Get(context.Background(), "price*"); err == nil {
		t.Error("accepted invalid key")
	}
	if _, err := reader.XRead(context.Background(), "price", "0-0", 1001); err == nil {
		t.Error("accepted excessive count")
	}
	if _, err := reader.XRange(context.Background(), "price", "invalid", "+", 1); err == nil {
		t.Error("accepted invalid range")
	}
}

func TestRedisHealthAcceptsMissingKeyAndSanitizesErrors(t *testing.T) {
	fake := &fakeRedisConnection{}
	reader := &Redis{keyPrefix: "keys:", dial: func(context.Context) (redis.Conn, error) {
		return fake, nil
	}}
	if err := reader.Check(context.Background()); err != nil || fake.command != "GET" ||
		!reflect.DeepEqual(fake.args, []any{"keys:__health__"}) {
		t.Fatalf("missing health key: command=%s args=%v error=%v", fake.command, fake.args, err)
	}
	fake.err = errors.New("redis://reader:synthetic@cache.example.test")
	if err := reader.Check(context.Background()); err == nil || err.Error() != "board Redis unavailable" {
		t.Fatal("health failure must use a fixed error")
	}
}
