package records

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Restricted grants cannot be carried by numeric user IDs across restores.
const eligibleModel = " AND is_active=1 AND BINARY visibility_scope='all' AND NOT EXISTS (SELECT 1 FROM llm_model_user_grants g WHERE g.model_id=llm_models.id)"

func modelSelection(ids []int) (string, []any, error) {
	if len(ids) == 0 || len(ids) > 256 {
		return "", nil, ErrTrialScope
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		if id <= 0 {
			return "", nil, ErrTrialScope
		}
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(args)), ","), args, nil
}

func CheckTrialModelSelection(ctx context.Context, previous *sql.Tx, ids []int) error {
	placeholders, args, err := modelSelection(ids)
	if err != nil {
		return err
	}
	var count int
	if err := previous.QueryRowContext(ctx, "SELECT COUNT(*) FROM llm_models WHERE id IN ("+placeholders+")"+eligibleModel, args...).Scan(&count); err != nil || count != len(ids) {
		return ErrTrialScope
	}
	return nil
}

// CopyTrialModels is a target-local operation. The backup projection must never
// include api_key. Keep the approved endpoint, policy and key together, including
// the original runtime aliases. Never attach a key to an imported endpoint.
func CopyTrialModels(ctx context.Context, previous, target *sql.Tx, ids []int) error {
	placeholders, args, err := modelSelection(ids)
	if err != nil {
		return err
	}
	for _, table := range []string{"llm_models", "llm_runtime_model_aliases", "llm_runtime_provider_refs", "llm_model_user_grants"} {
		var exists int
		if err := target.QueryRowContext(ctx, "SELECT 1 FROM "+table+" LIMIT 1 FOR UPDATE").Scan(&exists); !errors.Is(err, sql.ErrNoRows) {
			return ErrTrialScope
		}
	}
	for _, table := range []string{"llm_models", "llm_runtime_model_aliases", "llm_runtime_provider_refs"} {
		columns := strings.Fields(trialGatewayColumns[table])
		filter := "model_id IN (" + placeholders + ")"
		if table == "llm_models" {
			columns = append(columns, "api_key")
			filter = "id IN (" + placeholders + ")" + eligibleModel
		}
		names := "`" + strings.Join(columns, "`,`") + "`"
		rows, err := previous.QueryContext(ctx, "SELECT "+names+" FROM "+table+" WHERE "+filter, args...)
		if err != nil {
			return ErrDatabase
		}
		count, err := insertModelRows(ctx, target, rows, table, names, len(columns))
		if closeErr := rows.Close(); err != nil || closeErr != nil {
			return ErrDatabase
		}
		if table == "llm_models" && count != len(ids) {
			return ErrTrialScope
		}
	}
	return nil
}

func insertModelRows(ctx context.Context, tx *sql.Tx, rows *sql.Rows, table, names string, n int) (int, error) {
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO "+table+" ("+names+") VALUES ("+strings.TrimSuffix(strings.Repeat("?,", n), ",")+")")
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	values := make([]any, n)
	dest := make([]any, n)
	for i := range values {
		dest[i] = &values[i]
	}
	count := 0
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return 0, err
		}
		_, err := stmt.ExecContext(ctx, values...)
		if table == "llm_models" {
			if key, ok := values[n-1].([]byte); ok {
				clear(key)
			}
		}
		if err != nil {
			return 0, err
		}
		count++
	}
	return count, rows.Err()
}
