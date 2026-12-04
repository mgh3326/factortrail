package boarddata

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/gomodule/redigo/redis"
)

type fakeRedisConnection struct {
	redis.ConnWithContext
	command     string
	args        []any
	reply       any
	err         error
	closed      bool
	deadline    time.Time
	hasDeadline bool
}

func (f *fakeRedisConnection) DoContext(ctx context.Context, command string, args ...any) (any, error) {
	f.command, f.args = command, args
	f.deadline, f.hasDeadline = ctx.Deadline()
	return f.reply, f.err
}

func (f *fakeRedisConnection) Close() error {
	f.closed = true
	return nil
}

// Do serves redigo's pooled-connection health check on Close.
func (f *fakeRedisConnection) Do(command string, args ...any) (any, error) {
	return nil, nil
}

func (f *fakeRedisConnection) Err() error { return f.err }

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
			t.Cleanup(func() { reader.Close() })
			reader.pool.Dial = func() (redis.Conn, error) { return fake, nil }
			got, err := test.read(reader)
			if err != nil || !reflect.DeepEqual(got, test.reply) {
				t.Fatalf("read returned %v, %v", got, err)
			}
			if fake.command != test.command || !reflect.DeepEqual(fake.args, test.args) {
				t.Fatalf("sent %s %v", fake.command, fake.args)
			}
			if !fake.hasDeadline || time.Until(fake.deadline) > operationTimeout {
				t.Fatal("Redis operation has no bounded deadline")
			}
			if fake.closed {
				t.Fatal("pooled connection was closed instead of reused")
			}
		})
	}
}

// Reads check a pooled connection out and return it: three reads dial once.
func TestRedisReusesOneConnectionAcrossReads(t *testing.T) {
	var dials int
	reader, err := NewRedis("redis://cache.example.test/0", "streams:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	reader.pool.Dial = func() (redis.Conn, error) {
		dials++
		return &fakeRedisConnection{reply: []byte("12.00")}, nil
	}
	for range 3 {
		if _, err := reader.Get(context.Background(), "price"); err != nil {
			t.Fatal(err)
		}
	}
	if dials != 1 {
		t.Fatalf("three reads dialed %d connections, want 1", dials)
	}
}

func TestRedisXReadBlock(t *testing.T) {
	fake := &fakeRedisConnection{reply: []any{"stream"}}
	reader, err := NewRedis("rediss://reader:synthetic@cache.example.test/0", "streams:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	reader.pool.Dial = func() (redis.Conn, error) { return fake, nil }
	t.Cleanup(func() { reader.Close() })
	got, err := reader.XReadBlock(context.Background(), "price", "$", 12, 1500*time.Millisecond)
	if err != nil || !reflect.DeepEqual(got, []any{"stream"}) {
		t.Fatalf("blocking read returned %v, %v", got, err)
	}
	want := []any{"BLOCK", int64(1500), "COUNT", 12, "STREAMS", "streams:price", "$"}
	if fake.command != "XREAD" || !reflect.DeepEqual(fake.args, want) {
		t.Fatalf("sent %s %v", fake.command, fake.args)
	}
	if !fake.hasDeadline || time.Until(fake.deadline) < 1500*time.Millisecond ||
		time.Until(fake.deadline) > 1500*time.Millisecond+operationTimeout {
		t.Fatal("blocking Redis operation has no bounded deadline past the wait")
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
	reader, err := NewRedis("redis://cache.example.test/0", "streams:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	reader.pool.Dial = func() (redis.Conn, error) {
		t.Fatal("invalid request dialed Redis")
		return nil, nil
	}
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
	reader, err := NewRedis("redis://cache.example.test/0", "streams:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	reader.pool.Dial = func() (redis.Conn, error) { return fake, nil }
	if err := reader.Check(context.Background()); err != nil || fake.command != "GET" ||
		!reflect.DeepEqual(fake.args, []any{"keys:__health__"}) {
		t.Fatalf("missing health key: command=%s args=%v error=%v", fake.command, fake.args, err)
	}
	fake.err = errors.New("redis://reader:synthetic@cache.example.test")
	if err := reader.Check(context.Background()); err == nil || err.Error() != "board Redis unavailable" {
		t.Fatal("health failure must use a fixed error")
	}
}

// A quiet BLOCK must return its nil reply after the server waits past the
// ordinary operation timeout; the read deadline may not cut the wait short.
func TestRedisXReadBlockOutlastsOperationTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 512)
		_, _ = conn.Read(buf)
		time.Sleep(operationTimeout + time.Second)
		_, _ = conn.Write([]byte("*-1\r\n"))
	}()
	reader, err := NewRedis("redis://"+listener.Addr().String()+"/0", "mirror:", "keys:")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	got, err := reader.XReadBlock(context.Background(), "scoring:runs:kr", "1700000000000-0", 10, operationTimeout+3*time.Second)
	if err != nil || got != nil {
		t.Fatalf("quiet BLOCK returned %v, %v; want nil, nil", got, err)
	}
	if waited := time.Since(started); waited < operationTimeout+time.Second {
		t.Fatalf("BLOCK returned after %v, before the server replied", waited)
	}
}
