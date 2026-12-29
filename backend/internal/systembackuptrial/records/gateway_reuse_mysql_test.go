package records

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Both connections shadow the real tables with independent session-local
// temporary tables. Use a disposable trial schema with current migrations.
func TestTrialGatewayCopyMySQL(t *testing.T) {
	file := os.Getenv("TRIAL_GATEWAY_TEST_DSN_FILE")
	if file == "" {
		t.Skip("requires a MySQL trial fixture")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal("read test DSN")
	}
	defer clear(data)
	cfg, err := mysql.ParseDSN(strings.TrimSpace(string(data)))
	if err != nil || !strings.HasPrefix(cfg.DBName, "cm_drill_trial_") {
		t.Fatal("expected trial schema")
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("test database unavailable")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	connection := func() *sql.Conn {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal("fixture unavailable")
		}
		t.Cleanup(func() { conn.Close() })
		for _, table := range []string{"llm_models", "llm_runtime_model_aliases", "llm_runtime_provider_refs", "llm_model_user_grants"} {
			// MySQL rejects identical source and destination identifiers in LIKE.
			if _, err := conn.ExecContext(ctx, "CREATE TEMPORARY TABLE fixture_"+table+" LIKE "+table); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(ctx, "CREATE TEMPORARY TABLE "+table+" LIKE fixture_"+table); err != nil {
				t.Fatal(err)
			}
		}
		return conn
	}
	source, dest := connection(), connection()
	for _, statement := range []string{
		`INSERT INTO llm_models(id,display_name,provider_type,base_url,provider_model_name,api_key,runtime_model_id,is_active,visibility_scope) VALUES
  (1,'trial','local','https://example.invalid','m1','synthetic','id-1',1,'all'),
  (2,'inactive','local','https://example.invalid','m2',NULL,'id-2',0,'all'),
  (3,'private','local','https://example.invalid','m3',NULL,'id-3',1,'selected'),
  (4,'granted','local','https://example.invalid','m4',NULL,'id-4',1,'all')`,
		"INSERT INTO llm_runtime_model_aliases(alias,model_id) VALUES ('test',1),('omit',2)",
		"INSERT INTO llm_runtime_provider_refs(provider_id,model_ref,model_id) VALUES ('clawmanager','test',1),('clawmanager','omit',2)",
		"INSERT INTO llm_model_user_grants(model_id,user_id) VALUES (4,20)",
	} {
		if _, err := source.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	previous, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Rollback()
	if CheckTrialModelSelection(ctx, previous, []int{1}) != nil || CheckTrialModelSelection(ctx, previous, []int{1, 2}) == nil {
		t.Fatal("model precheck did not enforce availability")
	}
	copyModels := func(ids ...int) error {
		tx, err := dest.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := CopyTrialModels(ctx, previous, tx, ids); err != nil {
			return err
		}
		return tx.Commit()
	}
	for _, id := range []int{2, 3, 4, 5} {
		if copyModels(1, id) == nil {
			t.Fatal("copied ineligible model")
		}
	}
	if err := copyModels(1); err != nil {
		t.Fatal(err)
	}
	if copyModels(1) == nil {
		t.Fatal("overwrote existing catalog")
	}
	var ok bool
	if err := dest.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM llm_models WHERE id=1 AND api_key='synthetic' AND runtime_model_id='id-1' AND base_url='https://example.invalid')=1
 AND (SELECT COUNT(*) FROM llm_runtime_model_aliases WHERE model_id=1 AND alias='test')=1
 AND (SELECT COUNT(*) FROM llm_runtime_provider_refs WHERE model_id=1 AND model_ref='test')=1`).Scan(&ok); err != nil || !ok {
		t.Fatal("lost model identity, endpoint, credential or alias", err)
	}
}
