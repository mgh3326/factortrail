package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRunWritesOwnerOnlyFilesAndKeepsTheInput(t *testing.T) {
	const input = "account,order_id,date,time,symbol,name,side,order_qty,fill_qty,fill_price,fee,tax\n" +
		"1111,0001,2026-12-01,09:00:00,005930,A,buy,1,1,100,0,0\n"
	dir := t.TempDir()
	trades := filepath.Join(dir, "trades.csv")
	if err := os.WriteFile(trades, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	// A file left by an earlier run may be readable by others.
	if err := os.WriteFile(filepath.Join(out, "review.html"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(out, "review.html"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-trades", trades, "-out", out}, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"review.html", "review.json"} {
		info, err := os.Stat(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || info.Size() == 0 {
			t.Errorf("%s: mode %v, size %d", name, info.Mode().Perm(), info.Size())
		}
	}
	if got, err := os.ReadFile(trades); err != nil || string(got) != input {
		t.Errorf("input changed: %v", err)
	}
}

func TestRunWritesNothingForBadInput(t *testing.T) {
	dir := t.TempDir()
	trades := filepath.Join(dir, "trades.csv")
	if err := os.WriteFile(trades, []byte("unknown\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := run([]string{"-trades", trades, "-out", out}, io.Discard); err == nil {
		t.Fatal("bad input was accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("output directory exists: %v", err)
	}
}
