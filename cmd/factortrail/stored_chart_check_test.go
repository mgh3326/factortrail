package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/mgh3326/factortrail/internal/config"
)

// wirePostgres speaks just enough of the PostgreSQL protocol for the get_bars
// read check, so the real pool and its real errors are exercised without a
// database. fail names the SQL that is refused and with which SQLSTATE; usage
// false denies schema USAGE; hang stops answering zero-row reads.
type wirePostgres struct {
	usage, hang bool
	fail, code  string
}

const wireSecret = "synthetic-secret"

func (p wirePostgres) listen(t *testing.T, current *atomic.Pointer[wirePostgres]) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if current == nil {
		current = new(atomic.Pointer[wirePostgres])
	}
	current.Store(&p)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveWire(conn, current)
		}
	}()
	return "postgres://chartlogin:" + wireSecret + "@" + ln.Addr().String() + "/chartdb?sslmode=disable"
}

func serveWire(conn net.Conn, current *atomic.Pointer[wirePostgres]) {
	defer conn.Close()
	b := pgproto3.NewBackend(conn, conn)
	if _, err := b.ReceiveStartupMessage(); err != nil {
		return
	}
	b.Send(&pgproto3.AuthenticationOk{})
	b.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	b.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if b.Flush() != nil {
		return
	}
	var sql string
	answer := func(extended bool) {
		p := current.Load()
		if p.fail != "" && strings.Contains(sql, p.fail) {
			// The server's text names the login and database; none of it may
			// reach the startup message.
			b.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: p.code, Message: "refused for chartlogin on chartdb"})
			return
		}
		if extended {
			b.Send(&pgproto3.ParseComplete{})
			b.Send(&pgproto3.BindComplete{})
		}
		if strings.Contains(sql, "has_schema_privilege") {
			value := "f"
			if p.usage {
				value = "t"
			}
			b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("usage"), DataTypeOID: 16, DataTypeSize: 1, TypeModifier: -1}}})
			b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(value)}})
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			return
		}
		if extended {
			b.Send(&pgproto3.NoData{})
		}
		b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
	}
	for {
		msg, err := b.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Query:
			sql = m.String
			if current.Load().hang && strings.Contains(sql, "LIMIT 0") {
				continue
			}
			answer(false)
		case *pgproto3.Parse:
			sql = m.Query
			continue
		case *pgproto3.Sync:
			if current.Load().hang && strings.Contains(sql, "LIMIT 0") {
				continue
			}
			answer(true)
		case *pgproto3.Terminate:
			return
		default:
			continue
		}
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if b.Flush() != nil {
			return
		}
	}
}

func dbModeEnv(dsn string) func(string) string {
	return envMap(config.EnvAutoTraderReads+"=db", config.EnvStoredChartPostgresDSN+"="+dsn)
}

func TestStoredChartCheckStopsStartupWithClosedReason(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "postgres://chartlogin:" + wireSecret + "@" + closed.Addr().String() + "/chartdb?sslmode=disable"
	closed.Close()

	for _, tc := range []struct {
		name string
		dsn  string
		pg   wirePostgres
		want string
	}{
		{name: "connect refused", dsn: refused, want: "get_bars read check failed: connect"},
		{name: "connect no answer within 3s", pg: wirePostgres{usage: true, hang: true},
			want: "get_bars read check failed: connect (public.kr_candles_1d)"},
		{name: "schema_usage_denied", pg: wirePostgres{},
			want: "get_bars read check failed: schema_usage_denied (public)"},
		{name: "select_denied", pg: wirePostgres{usage: true, fail: "FROM research.kr_auction_minute_revisions", code: "42501"},
			want: "get_bars read check failed: select_denied (research.kr_auction_minute_revisions)"},
		{name: "missing_relation", pg: wirePostgres{usage: true, fail: "FROM public.upbit_minute_collection_coverage", code: "42P01"},
			want: "get_bars read check failed: missing_relation (public.upbit_minute_collection_coverage)"},
		{name: "every read allowed", pg: wirePostgres{usage: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := tc.dsn
			if dsn == "" {
				dsn = tc.pg.listen(t, nil)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			listened := false
			var stdout, stderr bytes.Buffer
			started := time.Now()
			code := run(ctx, []string{"serve", "--profile", "retro", "--dev"}, dbModeEnv(dsn), &stdout, &stderr,
				func(string) (net.Listener, error) {
					listened = true
					return nil, errors.New("stop at listen")
				})
			if took := time.Since(started); took > 6*time.Second {
				t.Fatalf("startup check took %s, want at most its 3 s bound", took)
			}
			if tc.want == "" {
				if !listened || code != 1 {
					t.Fatalf("healthy check: exit=%d listened=%v stderr=%q", code, listened, &stderr)
				}
				return
			}
			want := "factortrail: refusing to start: " + config.EnvStoredChartPostgresDSN + ": " + tc.want
			got := strings.TrimSpace(stderr.String())
			if code != 2 || listened || got != want {
				t.Fatalf("exit=%d listened=%v stderr=%q, want %q", code, listened, got, want)
			}
			for _, secret := range []string{wireSecret, "chartlogin", "chartdb", "127.0.0.1", "postgres://"} {
				if strings.Contains(stdout.String()+stderr.String(), secret) {
					t.Errorf("output contains %q: %s%s", secret, &stdout, &stderr)
				}
			}
		})
	}
}

func TestStoredChartCheckFeedsHealth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		later  wirePostgres
		mock   string
		status int
	}{
		{name: "still allowed", later: wirePostgres{usage: true}, status: http.StatusOK},
		{name: "grant revoked after startup", status: http.StatusServiceUnavailable,
			later: wirePostgres{usage: true, fail: "FROM public.crypto_candles_1m", code: "42501"}},
		{name: "mock reads down", later: wirePostgres{usage: true}, status: http.StatusServiceUnavailable,
			mock: "postgres://reader:synthetic@127.0.0.1:1/board"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var current atomic.Pointer[wirePostgres]
			cfg := config.Config{Profile: "retro", AutoTraderReads: "db",
				StoredChartDSN: wirePostgres{usage: true}.listen(t, &current),
				BoardData:      config.BoardData{PostgresDSN: tc.mock}}
			mock, err := openRetroMockPostgres(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil, mock)
			if err != nil {
				t.Fatal(err)
			}
			current.Store(&tc.later)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if w.Code != tc.status || w.Body.Len() != 0 {
				t.Fatalf("healthz = %d body=%q, want empty %d", w.Code, w.Body.String(), tc.status)
			}
		})
	}
}
