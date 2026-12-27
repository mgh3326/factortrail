package memo

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func counting(calls *atomic.Int32, value string, err error) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		calls.Add(1)
		return value, err
	}
}

func TestValueIsLoadedOnceUntilItExpires(t *testing.T) {
	clk := &clock{now: time.Unix(1000, 0)}
	c := &Cache[string, string]{TTL: 30 * time.Second, Now: clk.Now}
	var calls atomic.Int32
	for range 3 {
		if v, err := c.Get(context.Background(), "k", counting(&calls, "v", nil)); err != nil || v != "v" {
			t.Fatalf("Get = %q, %v", v, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("loads = %d, want 1 inside the TTL", calls.Load())
	}
	clk.advance(29 * time.Second)
	_, _ = c.Get(context.Background(), "k", counting(&calls, "v", nil))
	if calls.Load() != 1 {
		t.Fatalf("loads = %d, want 1 at 29 s", calls.Load())
	}
	clk.advance(time.Second)
	_, _ = c.Get(context.Background(), "k", counting(&calls, "v2", nil))
	if calls.Load() != 2 {
		t.Fatalf("loads = %d, want 2 once the TTL passed", calls.Load())
	}
}

func TestZeroTTLKeepsValuesForever(t *testing.T) {
	clk := &clock{now: time.Unix(1000, 0)}
	c := &Cache[string, string]{Now: clk.Now}
	var calls atomic.Int32
	_, _ = c.Get(context.Background(), "k", counting(&calls, "v", nil))
	clk.advance(1000 * time.Hour)
	_, _ = c.Get(context.Background(), "k", counting(&calls, "v", nil))
	if calls.Load() != 1 {
		t.Fatalf("loads = %d, want 1", calls.Load())
	}
}

func TestErrorsAreNotKeptUnlessAskedTo(t *testing.T) {
	boom, gone := errors.New("boom"), errors.New("gone")
	clk := &clock{now: time.Unix(1000, 0)}
	c := &Cache[string, string]{ErrTTL: time.Minute, KeepErr: func(err error) bool { return errors.Is(err, gone) }, Now: clk.Now}
	var calls atomic.Int32
	for range 2 {
		if _, err := c.Get(context.Background(), "a", counting(&calls, "", boom)); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("an unkept error loaded %d times, want 2", calls.Load())
	}
	calls.Store(0)
	for range 2 {
		if _, err := c.Get(context.Background(), "b", counting(&calls, "", gone)); !errors.Is(err, gone) {
			t.Fatalf("err = %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("a kept error loaded %d times, want 1", calls.Load())
	}
	clk.advance(time.Minute)
	_, _ = c.Get(context.Background(), "b", counting(&calls, "", gone))
	if calls.Load() != 2 {
		t.Fatalf("a kept error loaded %d times after ErrTTL, want 2", calls.Load())
	}
}

func TestConcurrentGetsShareOneLoad(t *testing.T) {
	c := &Cache[string, string]{TTL: time.Minute}
	var calls atomic.Int32
	release := make(chan struct{})
	load := func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return "v", nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := c.Get(context.Background(), "k", load); err != nil || v != "v" {
				t.Errorf("Get = %q, %v", v, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("loads = %d, want 1", calls.Load())
	}
}

func TestWaiterLeavesOnItsOwnContextAndLoadFinishes(t *testing.T) {
	c := &Cache[string, string]{TTL: time.Minute}
	release := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_, _ = c.Get(context.Background(), "k", func(context.Context) (string, error) {
			close(started)
			<-release
			return "v", nil
		})
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Get(ctx, "k", func(context.Context) (string, error) { return "x", nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter err = %v, want context.Canceled", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		var calls atomic.Int32
		if v, _ := c.Get(context.Background(), "k", counting(&calls, "other", nil)); v == "v" && calls.Load() == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader's value was not kept")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLoadSurvivesTheLeadersCancellation(t *testing.T) {
	c := &Cache[string, string]{TTL: time.Minute}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v, err := c.Get(ctx, "k", func(ctx context.Context) (string, error) { return "v", ctx.Err() })
	if err != nil || v != "v" {
		t.Fatalf("Get = %q, %v: the load must not see the caller's cancellation", v, err)
	}
}

func TestOldestEntryIsDroppedBeyondMax(t *testing.T) {
	c := &Cache[string, string]{Max: 2}
	var calls atomic.Int32
	for _, k := range []string{"a", "b", "c"} {
		_, _ = c.Get(context.Background(), k, counting(&calls, k, nil))
	}
	calls.Store(0)
	_, _ = c.Get(context.Background(), "b", counting(&calls, "b", nil))
	_, _ = c.Get(context.Background(), "c", counting(&calls, "c", nil))
	if calls.Load() != 0 {
		t.Fatalf("newest entries were dropped: %d loads", calls.Load())
	}
	_, _ = c.Get(context.Background(), "a", counting(&calls, "a", nil))
	if calls.Load() != 1 {
		t.Fatalf("oldest entry was kept: %d loads", calls.Load())
	}
}

func TestFailedLoadPreservesFullCache(t *testing.T) {
	c := &Cache[string, string]{Max: 2}
	c.Put("a", "first")
	c.Put("b", "second")
	var calls atomic.Int32
	boom := errors.New("busy")
	if _, err := c.Get(t.Context(), "c", counting(&calls, "", boom)); err != boom {
		t.Fatalf("load error = %v", err)
	}
	for key, want := range map[string]string{"a": "first", "b": "second"} {
		if got, err := c.Get(t.Context(), key, counting(&calls, "miss", nil)); got != want || err != nil {
			t.Fatalf("Get(%q) = %q, %v, want %q", key, got, err, want)
		}
	}
}

func TestConcurrentLoadsEvictOnlyOnStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{Max: 2, ErrTTL: time.Minute}
		c.Put("a", "first")
		c.Put("b", "second")
		check := func(want ...string) {
			t.Helper()
			if len(c.entries) != len(want) {
				t.Errorf("cache holds %d keys, want %v", len(c.entries), want)
			}
			for _, key := range want {
				if c.entries[key] == nil {
					t.Errorf("missing key %q, want %v", key, want)
				}
			}
		}
		start := func(key string, err error) chan struct{} {
			release := make(chan struct{})
			go func() {
				_, _ = c.Get(t.Context(), key, func(context.Context) (string, error) {
					<-release
					return key, err
				})
			}()
			synctest.Wait()
			return release
		}
		first := start("c", nil)
		second := start("d", errors.New("kept"))
		last := start("e", nil)
		check("a", "b", "c", "d", "e")
		close(first)
		synctest.Wait()
		check("b", "c", "d", "e")
		close(second)
		synctest.Wait()
		check("c", "d", "e")
		close(last)
		synctest.Wait()
		check("d", "e")
	})
}

func TestPanicInLoadReleasesTheKey(t *testing.T) {
	c := &Cache[string, string]{TTL: time.Minute}
	func() {
		defer func() { _ = recover() }()
		_, _ = c.Get(context.Background(), "k", func(context.Context) (string, error) { panic("x") })
	}()
	var calls atomic.Int32
	if v, err := c.Get(context.Background(), "k", counting(&calls, "v", nil)); err != nil || v != "v" || calls.Load() != 1 {
		t.Fatalf("Get after panic = %q, %v, %d loads", v, err, calls.Load())
	}
}

// TestWaitersOfAFailingLoadShareItsError: N concurrent Gets of one failing key
// run one load and all see its error (not N loads in turn), and the next Get
// after it still loads again.
func TestWaitersOfAFailingLoadShareItsError(t *testing.T) {
	boom := errors.New("boom")
	c := &Cache[string, string]{TTL: time.Minute}
	var calls atomic.Int32
	release := make(chan struct{})
	load := func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return "", boom
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Get(context.Background(), "k", load); !errors.Is(err, boom) {
				t.Errorf("err = %v, want boom", err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("loads = %d, want 1 shared by the waiters", calls.Load())
	}
	var again atomic.Int32
	if v, err := c.Get(context.Background(), "k", counting(&again, "v", nil)); err != nil || v != "v" || again.Load() != 1 {
		t.Fatalf("the failure was kept: %q, %v, %d loads", v, err, again.Load())
	}
}

// eventually waits for a background reload to reach the cache.
func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPutHoldsAValueWithoutALoad(t *testing.T) {
	c := &Cache[string, string]{}
	c.Put("k", "put")
	var calls atomic.Int32
	if v, err := c.Get(context.Background(), "k", counting(&calls, "loaded", nil)); err != nil || v != "put" || calls.Load() != 0 {
		t.Fatalf("Get after Put = %q, %v, loads %d", v, err, calls.Load())
	}
}

func TestRevalidateNeverBlocksAndKeepsTheValueOnFailure(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	c := &Cache[string, string]{Now: clock}
	get := func() string {
		v, _ := c.Get(context.Background(), "k", func(context.Context) (string, error) { return "first", nil })
		return v
	}
	get()

	var calls atomic.Int32
	release := make(chan struct{})
	slow := func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return "second", nil
	}
	c.Revalidate(context.Background(), "k", time.Minute, slow)
	if calls.Load() != 0 {
		t.Fatal("a value younger than the interval was reloaded")
	}
	advance(time.Minute)
	c.Revalidate(context.Background(), "k", time.Minute, slow)
	c.Revalidate(context.Background(), "k", time.Minute, slow)
	if got := get(); got != "first" {
		t.Fatalf("value during the reload = %q", got)
	}
	close(release)
	eventually(t, func() bool { return get() == "second" })
	if calls.Load() != 1 {
		t.Fatalf("reloads = %d, want one for concurrent calls", calls.Load())
	}

	advance(time.Minute)
	c.Revalidate(context.Background(), "k", time.Minute, counting(&calls, "", errors.New("offline")))
	eventually(t, func() bool { return calls.Load() == 2 })
	if got := get(); got != "second" {
		t.Fatalf("a failed reload replaced the value with %q", got)
	}
}

// TestRevalidateDropsResultOlderThanANewerStore: a Put that stores a newer
// value while a reload runs keeps its value and time; the finished check still
// clears the reload mark, and a later reload after the interval runs again.
func TestRevalidateDropsResultOlderThanANewerStore(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	c := &Cache[string, string]{Now: clock}
	if v, err := c.Get(context.Background(), "k", func(context.Context) (string, error) { return "first", nil }); err != nil || v != "first" {
		t.Fatalf("initial Get = %q, %v", v, err)
	}
	advance(time.Minute)

	calls := make(chan struct{})
	release := make(chan struct{})
	c.Revalidate(context.Background(), "k", time.Minute, func(context.Context) (string, error) {
		close(calls)
		<-release
		return "stale", nil
	})
	<-calls
	advance(time.Second)
	putAt := time.Unix(1061, 0)
	c.Put("k", "newer")
	advance(time.Second)
	close(release)

	eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		e := c.entries["k"]
		return e != nil && !e.revalidating && e.checked.Equal(time.Unix(1062, 0))
	})
	c.mu.Lock()
	e := c.entries["k"]
	gotValue, gotAt, gotChecked := e.value, e.at, e.checked
	c.mu.Unlock()
	if gotValue != "newer" || !gotAt.Equal(putAt) || !gotChecked.Equal(time.Unix(1062, 0)) {
		t.Fatalf("after reload: value=%q at=%v checked=%v; want newer at %v checked 1062", gotValue, gotAt, gotChecked, putAt)
	}
	var getCalls atomic.Int32
	if v, err := c.Get(context.Background(), "k", counting(&getCalls, "loaded", nil)); err != nil || v != "newer" || getCalls.Load() != 0 {
		t.Fatalf("Get after reload = %q, %v, loads %d; want newer", v, err, getCalls.Load())
	}

	var revalidated atomic.Int32
	second := make(chan struct{})
	c.Revalidate(context.Background(), "k", time.Minute, func(context.Context) (string, error) {
		revalidated.Add(1)
		close(second)
		return "newest", nil
	})
	if revalidated.Load() != 0 {
		t.Fatal("a reload ran before the interval since the check ended")
	}
	advance(time.Minute)
	c.Revalidate(context.Background(), "k", time.Minute, func(context.Context) (string, error) {
		revalidated.Add(1)
		close(second)
		return "newest", nil
	})
	<-second
	eventually(t, func() bool {
		v, _ := c.Get(context.Background(), "k", counting(&getCalls, "loaded", nil))
		return v == "newest"
	})
	if revalidated.Load() != 1 {
		t.Fatalf("later reloads = %d, want 1", revalidated.Load())
	}
}

func TestDeleteFuncDropsOnlyWhatItNames(t *testing.T) {
	var c Cache[int, int]
	c.Put(1, 1)
	c.Put(2, 2)
	c.DeleteFunc(func(k, _ int) bool { return k == 1 })
	load := func(context.Context) (int, error) { return 9, nil }
	one, _ := c.Get(context.Background(), 1, load)
	two, _ := c.Get(context.Background(), 2, load)
	if one != 9 || two != 2 {
		t.Errorf("after DeleteFunc: 1=%d 2=%d, want 9 and 2", one, two)
	}
}

func TestGetWithinPrefersCompletedLoadAfterEarly(t *testing.T) {
	const wait = time.Second
	boom := errors.New("load failed")
	for _, tc := range []struct {
		name      string
		loadErr   error
		loadPanic bool
		wantEarly bool
	}{
		{name: "load succeeds during early", wantEarly: false},
		{name: "load errors during early", loadErr: boom, wantEarly: true},
		{name: "load panics during early", loadPanic: true, wantEarly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &Cache[string, string]{TTL: time.Minute}
				started := make(chan struct{})
				release := make(chan struct{})
				leaderDone := make(chan struct{})
				go func() {
					defer close(leaderDone)
					defer func() { _ = recover() }()
					_, _ = c.Get(context.Background(), "k", func(context.Context) (string, error) {
						close(started)
						<-release
						if tc.loadPanic {
							panic("load panic")
						}
						return "loaded", tc.loadErr
					})
				}()
				<-started
				earlyCalls := 0
				got, err := c.GetWithin(context.Background(), "k", wait,
					func(context.Context) (string, error) {
						t.Error("caller started a load instead of using the shared one")
						return "", errors.New("unexpected load")
					},
					func(context.Context) (string, error, bool) {
						earlyCalls++
						close(release)
						<-leaderDone
						return "early", nil, true
					})
				if tc.wantEarly {
					if got != "early" || err != nil {
						t.Fatalf("GetWithin = %q, %v; want early answer", got, err)
					}
				} else if got != "loaded" || err != nil {
					t.Fatalf("GetWithin = %q, %v; want shared load value", got, err)
				}
				if earlyCalls != 1 {
					t.Fatalf("early calls = %d, want 1", earlyCalls)
				}
			})
		})
	}
}

func TestGetWithinPrefersLoadEndingAtWaitLimit(t *testing.T) {
	const wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		for i := range 200 {
			c := &Cache[string, string]{TTL: time.Minute}
			started := make(chan struct{})
			leader := make(chan string, 1)
			go func() {
				v, err := c.Get(context.Background(), "k", func(context.Context) (string, error) {
					close(started)
					time.Sleep(wait)
					return "loaded", nil
				})
				if err != nil {
					v = "error: " + err.Error()
				}
				leader <- v
			}()
			<-started
			earlyCalls := 0
			got, err := c.GetWithin(context.Background(), "k", wait,
				func(context.Context) (string, error) {
					t.Errorf("iteration %d: caller started a load instead of using the shared one", i)
					return "", errors.New("unexpected load")
				},
				func(context.Context) (string, error, bool) {
					earlyCalls++
					return "early", nil, true
				})
			leaderValue := <-leader
			if leaderValue != "loaded" {
				t.Fatalf("iteration %d: leader value = %q, want loaded", i, leaderValue)
			}
			if got != "loaded" || err != nil {
				t.Fatalf("iteration %d: GetWithin = %q, %v; want shared load value", i, got, err)
			}
			if earlyCalls != 0 {
				t.Fatalf("iteration %d: early called %d times, want 0", i, earlyCalls)
			}
		}
	})
}

func TestGetWithinLoadErrorAtWaitLimitSkipsEarly(t *testing.T) {
	const wait = time.Second
	boom := errors.New("load failed")
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{TTL: time.Minute}
		started := make(chan struct{})
		leader := make(chan error, 1)
		go func() {
			_, err := c.Get(context.Background(), "k", func(context.Context) (string, error) {
				close(started)
				time.Sleep(wait)
				return "loaded", boom
			})
			leader <- err
		}()
		<-started
		earlyCalls := 0
		got, err := c.GetWithin(context.Background(), "k", wait,
			func(context.Context) (string, error) {
				t.Error("caller started a load instead of using the shared one")
				return "", errors.New("unexpected load")
			},
			func(context.Context) (string, error, bool) {
				earlyCalls++
				return "early", nil, true
			})
		if leaderErr := <-leader; !errors.Is(leaderErr, boom) {
			t.Fatalf("leader err = %v, want boom", leaderErr)
		}
		if got != "loaded" || !errors.Is(err, boom) {
			t.Fatalf("GetWithin = %q, %v; want loaded, boom", got, err)
		}
		if earlyCalls != 0 {
			t.Fatalf("early calls = %d, want 0", earlyCalls)
		}
	})
}

func TestGetWithinPanicAtWaitLimitLoadsAgain(t *testing.T) {
	const wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{TTL: time.Minute}
		started := make(chan struct{})
		leaderDone := make(chan struct{})
		go func() {
			defer close(leaderDone)
			defer func() { _ = recover() }()
			_, _ = c.Get(context.Background(), "k", func(context.Context) (string, error) {
				close(started)
				time.Sleep(wait)
				panic("load panic")
			})
		}()
		<-started
		earlyCalls := 0
		got, err := c.GetWithin(context.Background(), "k", wait,
			func(context.Context) (string, error) {
				return "reloaded", nil
			},
			func(context.Context) (string, error, bool) {
				earlyCalls++
				return "early", nil, true
			})
		<-leaderDone
		if got != "reloaded" || err != nil {
			t.Fatalf("GetWithin = %q, %v; want reloaded", got, err)
		}
		if earlyCalls != 0 {
			t.Fatalf("early calls = %d, want 0", earlyCalls)
		}
	})
}

func TestGetWithinStillRunningUsesEarly(t *testing.T) {
	const wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{TTL: time.Minute}
		started := make(chan struct{})
		release := make(chan struct{})
		leader := make(chan string, 1)
		go func() {
			v, _ := c.Get(context.Background(), "k", func(context.Context) (string, error) {
				close(started)
				<-release
				return "loaded", nil
			})
			leader <- v
		}()
		<-started
		earlyCalls := 0
		got, err := c.GetWithin(context.Background(), "k", wait,
			func(context.Context) (string, error) {
				t.Error("caller started a load instead of using the shared one")
				return "", errors.New("unexpected load")
			},
			func(context.Context) (string, error, bool) {
				earlyCalls++
				return "early", nil, true
			})
		if got != "early" || err != nil {
			t.Fatalf("GetWithin = %q, %v; want early answer", got, err)
		}
		if earlyCalls != 1 {
			t.Fatalf("early calls = %d, want 1", earlyCalls)
		}
		close(release)
		if leaderValue := <-leader; leaderValue != "loaded" {
			t.Fatalf("leader value = %q, want loaded", leaderValue)
		}
	})
}

func TestGetWithinDecliningEarlyKeepsWaiting(t *testing.T) {
	const wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{TTL: time.Minute}
		started := make(chan struct{})
		release := make(chan struct{})
		leader := make(chan string, 1)
		go func() {
			v, _ := c.Get(context.Background(), "k", func(context.Context) (string, error) {
				close(started)
				<-release
				return "loaded", nil
			})
			leader <- v
		}()
		<-started
		earlyCalls := 0
		got, err := c.GetWithin(context.Background(), "k", wait,
			func(context.Context) (string, error) {
				t.Error("caller started a load instead of using the shared one")
				return "", errors.New("unexpected load")
			},
			func(context.Context) (string, error, bool) {
				earlyCalls++
				close(release)
				return "", nil, false
			})
		if got != "loaded" || err != nil {
			t.Fatalf("GetWithin = %q, %v; want shared load value", got, err)
		}
		if earlyCalls != 1 {
			t.Fatalf("early calls = %d, want 1", earlyCalls)
		}
		if leaderValue := <-leader; leaderValue != "loaded" {
			t.Fatalf("leader value = %q, want loaded", leaderValue)
		}
	})
}

func TestGetWithinNilEarlyKeepsWaiting(t *testing.T) {
	const wait = time.Second
	synctest.Test(t, func(t *testing.T) {
		c := &Cache[string, string]{TTL: time.Minute}
		started := make(chan struct{})
		release := make(chan struct{})
		leader := make(chan string, 1)
		go func() {
			v, _ := c.Get(context.Background(), "k", func(context.Context) (string, error) {
				close(started)
				<-release
				return "loaded", nil
			})
			leader <- v
		}()
		<-started
		go func() {
			time.Sleep(2 * wait)
			close(release)
		}()
		got, err := c.GetWithin(context.Background(), "k", wait,
			func(context.Context) (string, error) {
				t.Error("caller started a load instead of using the shared one")
				return "", errors.New("unexpected load")
			}, nil)
		if got != "loaded" || err != nil {
			t.Fatalf("GetWithin = %q, %v; want shared load value", got, err)
		}
		if leaderValue := <-leader; leaderValue != "loaded" {
			t.Fatalf("leader value = %q, want loaded", leaderValue)
		}
	})
}
