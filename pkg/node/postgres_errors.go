package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// readOnlySQLState is "read_only_sql_transaction": a write in a transaction the
// server holds read-only, which is what writes_allowed false asks for.
const readOnlySQLState = "25006"

// postgresPhase says how far a step got before it failed.
type postgresPhase struct {
	// timedOut reports that the step's deadline or its context ended.
	timedOut bool
	// connectionClosed reports that the connection died or was closed.
	connectionClosed bool
}

// classifyPostgresConnectError reports a failure before the statement was sent:
// whatever the cause, including an authentication error the server answered.
func classifyPostgresConnectError(err error, timedOut bool, secrets databaseSecrets) *spi.UserError {
	if timedOut {
		return databaseError(databaseUnreachableCode, "could not connect to the database before the timeout", secrets)
	}
	return databaseError(
		databaseUnreachableCode, "could not connect to the database: "+err.Error(), secrets,
	)
}

// classifyPostgresStatementError classifies a failure after the statement was
// sent. The deadline comes first: a statement the runner stopped waiting for
// may still be running. A server error answers whether it ran, so it follows.
func classifyPostgresStatementError(err error, phase postgresPhase, secrets databaseSecrets) *spi.UserError {
	if phase.timedOut {
		return databaseError(
			databaseOutcomeUnknownCode,
			"the statement did not finish before the timeout; it may or may not have run", secrets,
		)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		if pgErr.Code == readOnlySQLState {
			return databaseError(
				databaseWritesNotAllowedCode,
				"this database step is read-only: "+pgErr.Message+" (enable writes on the connection to allow it)",
				secrets,
			)
		}
		message := fmt.Sprintf("SQLSTATE %s: %s", pgErr.Code, pgErr.Message)
		if pgErr.Detail != "" {
			message += " (" + pgErr.Detail + ")"
		}
		return databaseError(databaseStatementFailedCode, message, secrets)
	}
	if phase.connectionClosed || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return databaseError(
			databaseOutcomeUnknownCode,
			"the connection was lost after the statement was sent; it may or may not have run", secrets,
		)
	}
	return databaseError(databaseStatementFailedCode, err.Error(), secrets)
}
