package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"

	"modernc.org/sqlite"
)

// openSQLite keeps physical connection work owned by the pool until it ends.
// database/sql can open a replacement after its requesting query is cancelled;
// DB.Close alone does not join that opener or its eventual driver Close.
func openSQLite(dsn string) (*sql.DB, error) {
	base, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return openSQLitePool(base), nil
}

func openSQLitePool(base driver.Connector) *sql.DB {
	return sql.OpenDB(&sqliteLifetime{Connector: base})
}

type sqliteLifetime struct {
	driver.Connector
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	errs   []error
	once   sync.Once
	err    error
}

func (l *sqliteLifetime) Connect(ctx context.Context) (driver.Conn, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, sql.ErrConnDone
	}
	l.wg.Add(1)
	l.mu.Unlock()
	conn, err := l.Connector.Connect(ctx)
	if err != nil {
		l.wg.Done()
		return nil, err
	}
	supported, ok := conn.(sqliteConnection)
	if !ok {
		l.finished(conn.Close())
		return nil, errors.New("sqlite connection missing required driver interfaces")
	}
	return &ownedSQLiteConn{sqliteConnection: supported, owner: l}, nil
}

func (l *sqliteLifetime) finished(err error) {
	if err != nil {
		l.mu.Lock()
		l.errs = append(l.errs, err)
		l.mu.Unlock()
	}
	l.wg.Done()
}

// database/sql calls this after closing idle connections and cancelling its
// opener. Connections returned by an already-running open are disposed by the
// pool; their slots end only after the actual driver Close returns.
func (l *sqliteLifetime) Close() error {
	l.once.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		l.wg.Wait()
		l.mu.Lock()
		l.err = errors.Join(l.errs...)
		l.mu.Unlock()
	})
	return l.err
}

// Preserve every optional interface the pinned SQLite driver implements, plus
// Unwrap for sqlite.Limit. Embedding only driver.Conn would lose cancellation,
// transaction options and connection validation.
type sqliteConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type ownedSQLiteConn struct {
	sqliteConnection
	owner *sqliteLifetime
	once  sync.Once
	err   error
}

func (c *ownedSQLiteConn) Unwrap() driver.Conn { return c.sqliteConnection }
func (c *ownedSQLiteConn) Close() error {
	c.once.Do(func() { c.err = c.sqliteConnection.Close(); c.owner.finished(c.err) })
	return c.err
}
