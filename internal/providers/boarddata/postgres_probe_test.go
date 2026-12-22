package boarddata

import (
	"context"
	"errors"
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/puddle/v2"
)

func TestPostgresChecksWithSaturatedRequestPool(t *testing.T) {
	db, err := OpenPostgres(t.Context(), fakeProbeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i := int32(0); i < db.Pool().Config().MaxConns; i++ {
		conn, err := db.Pool().Acquire(ctx)
		if err != nil {
			t.Fatalf("hold request connection %d: %v", i, err)
		}
		t.Cleanup(conn.Release)
	}

	for name, check := range map[string]func(context.Context) error{
		"Check":                  db.Check,
		"CheckMockReads":         db.CheckMockReads,
		"CheckGetBarsReads":      db.CheckGetBarsReads,
		"CheckUpbitGetBarsReads": db.CheckUpbitGetBarsReads,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := check(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPostgresChecksWithUnreachableDatabase(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dsn := "postgres://reader:synthetic@" + listener.Addr().String() + "/board?sslmode=disable"
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := OpenPostgres(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	if err := db.Check(t.Context()); err == nil || err.Error() != "board PostgreSQL unavailable" {
		t.Errorf("Check error = %v", err)
	}
	if err := db.CheckMockReads(t.Context()); err == nil || err.Error() != "mock read probe could not acquire a connection" {
		t.Errorf("CheckMockReads error = %v", err)
	}
	for name, check := range map[string]func(context.Context) error{
		"CheckGetBarsReads":      db.CheckGetBarsReads,
		"CheckUpbitGetBarsReads": db.CheckUpbitGetBarsReads,
	} {
		err := check(t.Context())
		var readErr *ReadCheckError
		if !errors.As(err, &readErr) || readErr.Reason != ReadCheckConnect || readErr.Relation != "" {
			t.Errorf("%s error = %v, want connect without a relation", name, err)
		}
	}
}

func TestPostgresProbePoolSettings(t *testing.T) {
	db, err := OpenPostgres(t.Context(), "postgres://reader:synthetic@db.example.test/board?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	request, probe := db.Pool().Config(), db.probePool.Config()
	if probe.MaxConns != 2 || probe.MinConns != 0 || probe.MinIdleConns != 0 || probe.MaxConnIdleTime != time.Minute {
		t.Error("probe pool must allow two connections, open on demand and expire idle connections after one minute")
	}
	if !maps.Equal(request.ConnConfig.RuntimeParams, probe.ConnConfig.RuntimeParams) ||
		request.ConnConfig.ConnString() != probe.ConnConfig.ConnString() ||
		request.ConnConfig.ConnectTimeout != probe.ConnConfig.ConnectTimeout ||
		request.ConnConfig.DefaultQueryExecMode != probe.ConnConfig.DefaultQueryExecMode ||
		request.MaxConnLifetime != probe.MaxConnLifetime ||
		request.MaxConnLifetimeJitter != probe.MaxConnLifetimeJitter ||
		request.HealthCheckPeriod != probe.HealthCheckPeriod {
		t.Error("probe and request pools must share connection settings and other timeouts")
	}
}

func TestPostgresClosesBothPools(t *testing.T) {
	db, err := OpenPostgres(t.Context(), fakeProbeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.pool.Close)
	t.Cleanup(db.probePool.Close)
	if db.Pool() != db.pool || db.Pool() == db.probePool {
		t.Fatal("Pool() must return the request pool")
	}
	for _, pool := range []*pgxpool.Pool{db.Pool(), db.probePool} {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		conn.Release()
	}
	db.Close()
	for name, pool := range map[string]*pgxpool.Pool{"request": db.Pool(), "probe": db.probePool} {
		conn, err := pool.Acquire(t.Context())
		if err == nil {
			conn.Release()
		}
		if !errors.Is(err, puddle.ErrClosedPool) {
			t.Errorf("%s pool Acquire after Close = %v, want closed pool", name, err)
		}
	}
}

// fakeProbeDSN serves just the PostgreSQL wire messages used by the checks.
func fakeProbeDSN(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Go(func() {
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				serveProbeConn(conn)
			})
		}
	})
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		serving.Wait()
	})
	return "postgres://reader:synthetic@" + listener.Addr().String() + "/board?sslmode=disable"
}

func serveProbeConn(conn net.Conn) {
	backend := pgproto3.NewBackend(conn, conn)
	startup, err := backend.ReceiveStartupMessage()
	if err != nil {
		return
	}
	if _, ok := startup.(*pgproto3.StartupMessage); !ok {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	var query string
	var value string
	var oid uint32
	for backend.Flush() == nil {
		msg, err := backend.Receive()
		if err != nil {
			return
		}
		switch msg := msg.(type) {
		case *pgproto3.Parse:
			query = msg.Query
			backend.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Bind:
			backend.Send(&pgproto3.BindComplete{})
		case *pgproto3.Describe:
			switch {
			case query == "SELECT 1":
				value, oid = "1", pgtype.Int4OID
			case strings.HasPrefix(query, "SELECT pg_catalog.has_schema_privilege("):
				value, oid = "t", pgtype.BoolOID
			default:
				return
			}
			backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
				{Name: []byte("result"), DataTypeOID: oid},
			}})
		case *pgproto3.Execute:
			backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(value)}})
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
		case *pgproto3.Sync:
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		case *pgproto3.Query:
			switch {
			case msg.String == "-- ping":
				backend.Send(&pgproto3.EmptyQueryResponse{})
			case strings.HasPrefix(msg.String, "SELECT ") && strings.HasSuffix(msg.String, " LIMIT 0"):
				backend.Send(&pgproto3.RowDescription{})
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
			default:
				return
			}
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		default:
			return
		}
	}
}
