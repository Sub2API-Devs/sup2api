package gormpg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// The errors of a statement are the driver's: the *pgconn.PgError the
// server sent, wrapped. Its SQLSTATE and constraint name are only on that
// type, so the core, the gateway and the plugin SDK read them through the
// functions below.

// IsNoRows reports a read that found no row: GORM's gorm.ErrRecordNotFound
// (First, Take, Last) and database/sql's sql.ErrNoRows (Row().Scan).
func IsNoRows(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, sql.ErrNoRows)
}

// IsUniqueViolation reports a unique violation (SQLSTATE 23505) in err's
// chain, on the constraint named constraint unless that is "". GORM's
// translated gorm.ErrDuplicatedKey is not enough: Raw(...).Row() and Rows()
// errors are never translated.
func IsUniqueViolation(err error, constraint string) bool {
	return SQLState(err) == "23505" && (constraint == "" || ConstraintName(err) == constraint)
}

// IsForeignKeyViolation reports a write that refers to a row that is not
// there (any more), SQLSTATE 23503.
func IsForeignKeyViolation(err error) bool { return SQLState(err) == "23503" }

// IsDeadlock reports a transaction the server aborted to break a deadlock
// (40P01); nothing of it was applied.
func IsDeadlock(err error) bool { return SQLState(err) == "40P01" }

// IsTransient reports an error of the database's availability rather than
// of the statement: what the same statement may well not meet when run
// again later. That is a deadline or cancellation, a lost or refused
// connection (no SQLSTATE at all, or class 08), an exhausted server
// (class 53: too many connections, out of memory or disk), an operator
// intervention or statement timeout (class 57: 57014, 57P01...), a
// transaction rollback (class 40: serialization failure, deadlock 40P01)
// and a lock not available (55P03). Every other SQLSTATE - a constraint, a
// missing relation, a bad value - is the statement's own and meets it
// again, and so is an error that is no database error at all.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	if code := SQLState(err); code != "" {
		switch code[:2] {
		case "08", "40", "53", "57":
			return true
		}
		return code == "55P03"
	}
	var netErr net.Error
	var connectErr *pgconn.ConnectError
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) || errors.As(err, &connectErr) || pgconn.Timeout(err) || pgconn.SafeToRetry(err)
}

// SQLState is the SQLSTATE code of a PostgreSQL error in err's chain, ""
// when there is none.
func SQLState(err error) string { return pgError(err).Code }

// ConstraintName is the constraint a PostgreSQL error in err's chain names,
// "" when there is none.
func ConstraintName(err error) string { return pgError(err).ConstraintName }

// Hint is the HINT of a PostgreSQL error in err's chain, "" when there is
// none.
func Hint(err error) string { return pgError(err).Hint }

// pgError is the PostgreSQL error in err's chain, the zero one (never
// written) when there is none.
func pgError(err error) *pgconn.PgError {
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) {
		return pg
	}
	return &noPgError
}

var noPgError pgconn.PgError
