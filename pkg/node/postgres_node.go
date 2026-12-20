package node

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	databaseOutputRows         = "rows"
	databaseOutputRowsAffected = "rows_affected"
	defaultPostgresTimeoutMs   = 10000
	// maxPostgresRows is how many rows a result reports; the statement still
	// runs to its end and rows_truncated says rows were left out.
	maxPostgresRows = 100
	// postgresCloseTimeout bounds the goodbye to the server after a step.
	postgresCloseTimeout = 2 * time.Second
	postgresAppName      = "echopoint-runner"
	// PostgresTransactionRollback runs the statement in a transaction that is
	// always rolled back: a step run's preview keeps nothing.
	PostgresTransactionRollback = "rollback"
)

// PostgresData configures one SQL statement on a customer's PostgreSQL.
type PostgresData struct {
	// URL is the connection URL, a template that names a secret flow input.
	URL string `json:"url"`
	// Statement is one SQL statement with $1..$n placeholders. It is not a
	// template: values reach the server only as params.
	Statement string `json:"statement"`
	// Params are resolved from templates, then bound to the placeholders.
	Params []any `json:"params"`
	// WritesAllowed lets the statement write. Without it the session is
	// read-only.
	WritesAllowed bool `json:"writes_allowed"`
	TimeoutMs     int  `json:"timeout_ms"`
	// Transaction is set only by an Echopoint step run, to "rollback": the
	// statement runs in a transaction that is always rolled back, and the
	// result reports rolled_back. A flow launch never sets it.
	Transaction string `json:"transaction,omitempty"`
}

// PostgresNode runs one statement on a customer's private PostgreSQL, on a
// self-hosted runner. It never retries a statement it sent.
type PostgresNode struct {
	BaseNode

	Data PostgresData `json:"data"`
}

// AsPostgresNode safely casts an AnyNode to a PostgresNode.
func AsPostgresNode(n AnyNode) (*PostgresNode, bool) {
	typed, ok := n.(*PostgresNode)
	return typed, ok
}

func (n *PostgresNode) base() *BaseNode {
	return &n.BaseNode
}

func (n *PostgresNode) GetData() PostgresData {
	return n.Data
}

// Validate rejects a configuration the node could never run: a missing url or
// statement, a statement that interpolates a template, a timeout out of bounds.
func (n *PostgresNode) Validate() error {
	switch {
	case strings.TrimSpace(n.Data.URL) == "":
		return fmt.Errorf("postgres node %s: url is required", n.GetID())
	case strings.TrimSpace(n.Data.Statement) == "":
		return fmt.Errorf("postgres node %s: statement is required", n.GetID())
	case strings.Contains(n.Data.Statement, "{{"):
		return fmt.Errorf(
			"postgres node %s: statement must not contain {{ }} templates; pass values as params and use $1, $2",
			n.GetID(),
		)
	case n.Data.Transaction != "" && n.Data.Transaction != PostgresTransactionRollback:
		return fmt.Errorf("postgres node %s: transaction must be %q or absent", n.GetID(), PostgresTransactionRollback)
	}
	if err := validateDatabaseTimeout(fmt.Sprintf("postgres node %s", n.GetID()), n.Data.TimeoutMs); err != nil {
		return err
	}
	return nil
}

// InputSchema infers inputs from the template references in url and params.
func (n *PostgresNode) InputSchema() []string {
	si := &SchemaInference{}
	vars := map[string]bool{}
	for _, ref := range si.ExtractTemplateVariables(n.Data.URL) {
		vars[ref] = true
	}
	for _, ref := range si.ExtractTemplateVariables(n.Data.Params) {
		vars[ref] = true
	}
	refs := make([]string, 0, len(vars))
	for ref := range vars {
		refs = append(refs, ref)
	}
	return refs
}

// OutputSchema lists rows_affected and rows, and the outputs the node declares.
func (n *PostgresNode) OutputSchema() []string {
	schema := []string{databaseOutputRowsAffected, databaseOutputRows}
	for _, output := range n.GetOutputs() {
		schema = append(schema, output.Name)
	}
	return schema
}

// PostgresExecutionResult stores postgres node execution data.
type PostgresExecutionResult struct {
	spi.BaseExecutionResult

	Statement     string `json:"statement"`
	Params        []any  `json:"params"`
	RowsAffected  int64  `json:"rows_affected"`
	Rows          []any  `json:"rows"`
	RowsTruncated bool   `json:"rows_truncated"`
	// Columns lists the statement's result columns in the order it returned
	// them, duplicates included. A row is an object, which keeps neither.
	Columns    []PostgresColumn `json:"columns,omitempty"`
	Command    string           `json:"command"`
	DurationMs int64            `json:"duration_ms"`
	// RolledBack reports a preview: the statement ran in a transaction that
	// was rolled back, so nothing it wrote was kept.
	RolledBack bool `json:"rolled_back,omitempty"`

	// assertionCtx reads the body of the statement's outcome. It is never
	// serialized.
	assertionCtx extractors.ResponseContext
}

// AssertionContext exposes {rows_affected, rows, command, rows_truncated} to the
// engine's assertion and output pass, as a response body. It is nil on a
// failure.
func (r *PostgresExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// PostgresColumn is one result column: its name and its type's name, or the
// type's OID when the driver does not know the type.
type PostgresColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// postgresOutcome is what a statement returned.
type postgresOutcome struct {
	rowsAffected int64
	rows         []any
	columns      []PostgresColumn
	truncated    bool
	command      string
}

func (o postgresOutcome) body() map[string]any {
	return map[string]any{
		"rows_affected":  o.rowsAffected,
		"rows":           o.rows,
		"command":        o.command,
		"rows_truncated": o.truncated,
	}
}

func (n *PostgresNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startTime := time.Now()
	secrets := databaseURLSecrets(ctx, n.Data.URL)
	inputs := secrets.maskInputs(ctx.Inputs)
	if err := databaseCloudJobError(); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	if err := databaseNodeConfigError(n.Validate()); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	if err := missingDatabaseInputs(n.InputSchema(), ctx.Inputs); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	resolvedURL, params, err := n.resolve(ctx)
	if err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	secrets.learn(ctx.Context(), n.GetID(), resolvedURL)

	log.Debug().Str("nodeID", n.GetID()).Msg("Starting postgres node execution")
	timeout := databaseTimeout(n.Data.TimeoutMs, defaultPostgresTimeoutMs)
	outcome, runErr := n.run(ctx.Context(), resolvedURL, params, timeout, secrets)
	if runErr != nil {
		return n.errorResult(inputs, params, runErr, startTime), runErr
	}
	result := &PostgresExecutionResult{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    spi.KindPostgres,
		Inputs:      inputs,
		Outputs: map[string]any{
			databaseOutputRowsAffected: outcome.rowsAffected,
			databaseOutputRows:         outcome.rows,
		},
		ExecutedAt:    time.Now(),
		Statement:     n.Data.Statement,
		Params:        params,
		RowsAffected:  outcome.rowsAffected,
		Rows:          outcome.rows,
		RowsTruncated: outcome.truncated,
		Columns:       outcome.columns,
		Command:       outcome.command,
		DurationMs:    time.Since(startTime).Milliseconds(),
		RolledBack:    n.rollsBack(),
		assertionCtx:  extractors.NewValueResponseContext(outcome.body()),
	}
	log.Info().
		Str("nodeID", n.GetID()).
		Int64("rowsAffected", outcome.rowsAffected).
		Int64("durationMs", result.DurationMs).
		Msg("Postgres node statement completed; deferring assertions/outputs to engine pass")
	return result, nil
}

// resolve resolves the url and the params with the request node's template
// semantics, and prepares each param for binding.
func (n *PostgresNode) resolve(ctx spi.ExecutionContext) (string, []any, error) {
	resolvedURL, err := resolveDatabaseValue(ctx, n.Data.URL)
	if missing, ok := templateValueMissingIn(err); ok {
		return "", nil, missing
	}
	if err != nil {
		return "", nil, spi.NewUserError(databaseInputInvalidCode, "could not resolve the url template", nil)
	}
	text, isText := resolvedURL.(string)
	if !isText || !strings.HasPrefix(text, "postgres://") && !strings.HasPrefix(text, "postgresql://") {
		return "", nil, spi.NewUserError(
			databaseInputInvalidCode, "the database url must start with postgres:// or postgresql://", nil,
		)
	}
	params := make([]any, 0, len(n.Data.Params))
	for index, param := range n.Data.Params {
		resolved, resolveErr := resolveDatabaseValue(ctx, param)
		if missing, ok := templateValueMissingIn(resolveErr); ok {
			return "", nil, missing
		}
		if resolveErr != nil {
			return "", nil, spi.NewUserError(
				databaseInputInvalidCode, fmt.Sprintf("could not resolve params[%d]", index), nil,
			)
		}
		params = append(params, resolved)
	}
	return text, params, nil
}

// run connects once, runs the statement once and closes the connection. The
// timeout bounds both. Nothing here retries.
func (n *PostgresNode) run(
	parent context.Context, rawURL string, params []any, timeout time.Duration, secrets databaseSecrets,
) (postgresOutcome, *spi.UserError) {
	config, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return postgresOutcome{}, databaseError(databaseInputInvalidCode, "the database url is not valid", secrets)
	}
	if config.RuntimeParams == nil {
		config.RuntimeParams = map[string]string{}
	}
	config.RuntimeParams["application_name"] = postgresAppName
	if !n.Data.WritesAllowed {
		config.RuntimeParams["default_transaction_read_only"] = "on"
	}
	config.ConnectTimeout = timeout
	// Every dial goes through databaseDialer, the host name included: the
	// driver's own lookup would resolve it outside the seam.
	config.DialFunc = pgconn.DialFunc(databaseDialer(timeout))
	config.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }

	stepCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(stepCtx, config)
	if err != nil {
		return postgresOutcome{}, classifyPostgresConnectError(err, stepCtx.Err() != nil, secrets)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(parent), postgresCloseTimeout)
		defer closeCancel()
		_ = conn.Close(closeCtx)
	}()

	if begin, inTransaction := n.transactionStart(); inTransaction {
		// A read-only step runs inside an explicit read-only transaction that is
		// always rolled back. The session default alone can be switched off by
		// the statement itself (a DO block that sets it and commits); inside a
		// transaction block a DO block cannot commit, and the rollback undoes
		// anything the read-only mode missed. A rollback preview runs the same
		// way with writes allowed: the statement writes, and nothing is kept.
		if _, beginErr := conn.Exec(stepCtx, begin); beginErr != nil {
			phase := postgresPhase{timedOut: stepCtx.Err() != nil, connectionClosed: conn.IsClosed()}
			return postgresOutcome{}, classifyPostgresStatementError(beginErr, phase, secrets)
		}
		defer func() {
			rollbackCtx, rollbackCancel := context.WithTimeout(context.WithoutCancel(parent), postgresCloseTimeout)
			defer rollbackCancel()
			_, _ = conn.Exec(rollbackCtx, "ROLLBACK")
		}()
	}
	outcome, queryErr := n.query(stepCtx, conn, params)
	if queryErr != nil {
		phase := postgresPhase{timedOut: stepCtx.Err() != nil, connectionClosed: conn.IsClosed()}
		if readErr, isRead := errors.AsType[*postgresReadError](queryErr); isRead {
			return postgresOutcome{}, databaseError(
				databaseOutcomeUnknownCode,
				"the statement ran but its rows could not be read; it may have taken effect: "+readErr.Error(),
				secrets,
			)
		}
		return postgresOutcome{}, classifyPostgresStatementError(queryErr, phase, secrets)
	}
	return outcome, nil
}

// rollsBack reports whether the statement runs in a transaction that is always
// rolled back: every read-only step, and a rollback preview.
func (n *PostgresNode) rollsBack() bool {
	return n.Data.Transaction == PostgresTransactionRollback
}

// transactionStart is the statement that opens the step's transaction, if the
// step runs in one. A read-only step opens a read-only one; a rollback preview
// with writes allowed opens a read-write one; a writing step runs in
// autocommit.
func (n *PostgresNode) transactionStart() (string, bool) {
	switch {
	case !n.Data.WritesAllowed:
		return "BEGIN READ ONLY", true
	case n.rollsBack():
		return "BEGIN", true
	default:
		return "", false
	}
}

// postgresReadError marks a row the runner could not convert after the
// statement ran.
type postgresReadError struct{ err error }

func (e *postgresReadError) Error() string { return e.err.Error() }

func (e *postgresReadError) Unwrap() error { return e.err }

// query sends the statement with the extended protocol, described first: the
// server rejects a string of several statements, and params are bound, never
// written into the SQL.
func (n *PostgresNode) query(ctx context.Context, conn *pgx.Conn, params []any) (postgresOutcome, error) {
	args := make([]any, 0, len(params)+1)
	args = append(args, pgx.QueryExecModeDescribeExec)
	for _, param := range params {
		args = append(args, postgresParam(param))
	}
	rows, err := conn.Query(ctx, n.Data.Statement, args...)
	if err != nil {
		return postgresOutcome{}, err
	}
	columns := rows.FieldDescriptions()
	outcome := postgresOutcome{rows: []any{}, columns: postgresColumns(conn, columns)}
	for rows.Next() {
		if len(outcome.rows) >= maxPostgresRows {
			outcome.truncated = true
			continue
		}
		values, valuesErr := rows.Values()
		if valuesErr != nil {
			rows.Close()
			return postgresOutcome{}, &postgresReadError{err: valuesErr}
		}
		row := make(map[string]any, len(values))
		for i, value := range values {
			value = charText(columns[i].DataTypeOID, value)
			row[columns[i].Name] = postgresValue(n.nested(conn, rows, columns[i], i, value))
		}
		outcome.rows = append(outcome.rows, row)
	}
	rows.Close()
	if rowsErr := rows.Err(); rowsErr != nil {
		return postgresOutcome{}, rowsErr
	}
	tag := rows.CommandTag()
	outcome.command = tag.String()
	outcome.rowsAffected = tag.RowsAffected()
	return outcome, nil
}

// postgresColumns names the result columns and their types, in order.
func postgresColumns(conn *pgx.Conn, fields []pgconn.FieldDescription) []PostgresColumn {
	columns := make([]PostgresColumn, len(fields))
	for i, field := range fields {
		typeName := strconv.FormatUint(uint64(field.DataTypeOID), 10)
		if known, ok := conn.TypeMap().TypeForOID(field.DataTypeOID); ok {
			typeName = known.Name
		}
		columns[i] = PostgresColumn{Name: field.Name, Type: typeName}
	}
	return columns
}

// nested restores the dimensions of a multi-dimensional array column; every
// other value is returned as it is.
func (n *PostgresNode) nested(
	conn *pgx.Conn, rows pgx.Rows, column pgconn.FieldDescription, index int, value any,
) any {
	flat, isArray := value.([]any)
	if !isArray {
		return value
	}
	var array pgtype.Array[any]
	if err := conn.TypeMap().Scan(column.DataTypeOID, column.Format, rows.RawValues()[index], &array); err != nil {
		return value
	}
	return reshapeArray(flat, array.Dims)
}

func (n *PostgresNode) errorResult(
	inputs map[string]any, params []any, err error, startedAt time.Time,
) spi.AnyResult {
	message := spi.SafeErrorMessage(err)
	code := spi.ErrorCode(err)
	return &PostgresExecutionResult{
		BaseExecutionResult: failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindPostgres, Code: code, Message: message,
		}),
		Statement:  n.Data.Statement,
		Params:     params,
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
}
