package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type sqliteTestGate struct {
	entered, release chan struct{}
	once             sync.Once
}

func newSQLiteTestGate(t *testing.T) *sqliteTestGate {
	g := &sqliteTestGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}
func (g *sqliteTestGate) open()  { g.once.Do(func() { close(g.release) }) }
func (g *sqliteTestGate) pause() { close(g.entered); <-g.release }
func waitSQLiteSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("SQLite lifecycle barrier not reached")
	}
}

// Barriers surround real driver operations, not simulated filesystem writes.
// The outer production wrapper must preserve the base driver's interfaces.
type gatedSQLiteConnector struct {
	driver.Connector
	opens              atomic.Int32
	opening, closing   *sqliteTestGate
	replacementContext chan context.Context
	closed             chan struct{}
	closeErr           error
}

func (c *gatedSQLiteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	replacement := c.opens.Add(1) == 2
	if replacement {
		c.replacementContext <- ctx
		c.opening.pause()
	}
	conn, err := c.Connector.Connect(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	return &observedSQLiteConn{sqliteConnection: conn.(sqliteConnection), owner: c, replacement: replacement}, nil
}

type observedSQLiteConn struct {
	sqliteConnection
	owner       *gatedSQLiteConnector
	replacement bool
}

func (c *observedSQLiteConn) Unwrap() driver.Conn { return c.sqliteConnection }
func (c *observedSQLiteConn) Close() error {
	if c.replacement {
		c.owner.closing.pause()
	}
	err := c.sqliteConnection.Close()
	if c.replacement {
		close(c.owner.closed)
		err = errors.Join(err, c.owner.closeErr)
	}
	return err
}

// A discarded connection with an already-queued caller starts database/sql's
// independent opener. Join the cancelled caller BEFORE closing the store.
func replacementSQLiteStore(t *testing.T, closeErr error) (*Store, *gatedSQLiteConnector) {
	t.Helper()
	base, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := &gatedSQLiteConnector{Connector: base, opening: newSQLiteTestGate(t), closing: newSQLiteTestGate(t), replacementContext: make(chan context.Context, 1), closed: make(chan struct{}), closeErr: closeErr}
	db := openSQLitePool(c)
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	// Unblock even on a fatal assertion; Close must not strand a pool worker.
	t.Cleanup(func() { c.opening.open(); c.closing.open(); _ = s.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	held, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	requestCtx, stopRequest := context.WithCancel(ctx)
	defer stopRequest()
	done := make(chan error, 1)
	go func() { done <- db.PingContext(requestCtx) }()
	for db.Stats().WaitCount == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("request did not queue")
		default:
			runtime.Gosched()
		}
	}
	if err := held.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("discard: %v", err)
	}
	waitSQLiteSignal(t, c.opening.entered)
	stopRequest()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("queued request: %v", err)
	}
	return s, c
}

func TestStoreCloseJoinsReplacementOpenAndPhysicalClose(t *testing.T) {
	failure := errors.New("physical replacement close failed")
	s, c := replacementSQLiteStore(t, failure)
	replacementCtx := <-c.replacementContext
	type result struct {
		err                   error
		physicalCloseFinished bool
	}
	first, second := make(chan result, 1), make(chan result, 1)
	closeStore := func(out chan result) {
		err := s.Close()
		finished := false
		select {
		case <-c.closed:
			finished = true
		default:
		}
		out <- result{err, finished}
	}
	go closeStore(first)
	// DB.Close cancels its opener before invoking the lifecycle join. Keep the
	// actual open blocked until shutdown has reached that observable boundary.
	waitSQLiteSignal(t, replacementCtx.Done())
	go closeStore(second)
	c.opening.open()
	waitSQLiteSignal(t, c.closing.entered)
	// The request is already gone, but a real physical close still owns files.
	c.closing.open()
	for _, ch := range []chan result{first, second} {
		select {
		case r := <-ch:
			if !r.physicalCloseFinished {
				t.Error("Store.Close returned before physical SQLite close finished")
			}
			if !errors.Is(r.err, failure) {
				t.Errorf("Store.Close lost asynchronous close error: %v", r.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Store.Close did not join")
		}
	}
	if !errors.Is(s.Close(), failure) {
		t.Fatal("later Close did not retain shutdown result")
	}
}

func TestSQLiteLifetimeRejectsLateOpenAndRetainsConnectError(t *testing.T) {
	failure := errors.New("open failed")
	base := &failingSQLiteConnector{err: failure}
	l := &sqliteLifetime{Connector: base}
	if _, err := l.Connect(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("open: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Connect(context.Background()); !errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("late open: %v", err)
	}
	if base.calls != 1 {
		t.Fatalf("late admission touched driver %d times", base.calls)
	}
}

type failingSQLiteConnector struct {
	driver.Connector
	err   error
	calls int
}

func (c *failingSQLiteConnector) Connect(context.Context) (driver.Conn, error) {
	c.calls++
	return nil, c.err
}

func TestOwnedSQLitePreservesDriverInterfacesAndCancellation(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.Raw(func(raw any) error {
		_, ok := raw.(sqliteConnection)
		if !ok {
			return errors.New("optional driver interfaces lost")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlite.Limit(conn, 0, -1); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	txCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	tx, err := s.db.BeginTx(txCtx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	cancel()
	if _, err := tx.ExecContext(txCtx, "SELECT 1"); err == nil {
		t.Fatal("cancelled transaction executed")
	}
	_ = tx.Rollback()
	if err := s.db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	// A pre-cancelled request is rejected, then the same pool remains usable.
	qctx, stop := context.WithCancel(ctx)
	stop()
	if _, err := s.db.ExecContext(qctx, "SELECT 1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled exec: %v", err)
	}
	if err := s.db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}

// The slot is released once, even if driver disposal is requested repeatedly.
func TestOwnedSQLiteCloseIsIdempotent(t *testing.T) {
	base, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	l := &sqliteLifetime{Connector: base}
	conn, err := l.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
