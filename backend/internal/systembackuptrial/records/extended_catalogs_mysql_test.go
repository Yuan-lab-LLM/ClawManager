package records

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	appdb "clawreef/internal/db"
	"github.com/go-sql-driver/mysql"
)

// The two servers must be disposable. The test migrates and writes both.
func TestTrialExtendedCatalogsMySQL(t *testing.T) {
	if os.Getenv("CLAWMANAGER_TRIAL_CATALOG_MYSQL") != "1" {
		t.Skip("requires two disposable MySQL servers")
	}
	raw, err := os.ReadFile(os.Getenv("TRIAL_CATALOG_MYSQL_PASSWORD_FILE"))
	if _, decodeErr := hex.DecodeString(string(raw)); err != nil || decodeErr != nil || len(raw) != 32 {
		t.Fatal("missing disposable fixture credential")
	}
	password := string(raw)
	clear(raw)
	const database = "cm_drill_trial_catalog_test"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	connectDatabase := func(endpoint, user, name string) *sql.DB {
		t.Helper()
		cfg := mysql.NewConfig()
		cfg.User, cfg.Passwd, cfg.Net, cfg.Addr, cfg.DBName = user, password, "tcp", endpoint, name
		pool, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pool.Close() })
		return pool
	}
	connect := func(endpoint, user string) *sql.DB { return connectDatabase(endpoint, user, database) }
	migrate := func(t *testing.T, pool *sql.DB, name string) string {
		t.Helper()
		for {
			if ctx.Err() != nil {
				t.Fatal("disposable database did not start")
			}
			if pool.PingContext(ctx) == nil {
				break
			}
			time.Sleep(time.Second)
		}
		var uuid string
		if err := pool.QueryRowContext(ctx, "SELECT @@server_uuid").Scan(&uuid); err != nil {
			t.Fatal(err)
		}
		catalog, err := appdb.EmbeddedMigrationCatalog()
		if err != nil {
			t.Fatal(err)
		}
		if err := appdb.ApplyPinnedMigrations(ctx, pool, appdb.MigrationTarget{
			Database: name, ServerUUID: uuid, CatalogSHA256: catalog.Hash, PrepareTrialRuntime: true,
		}); err != nil {
			t.Fatal(err)
		}
		return uuid
	}
	srcAddr, dstAddr := os.Getenv("TRIAL_CATALOG_MYSQL_SOURCE"), os.Getenv("TRIAL_CATALOG_MYSQL_TARGET")
	source, target := connect(srcAddr, "root"), connect(dstAddr, "root")
	sourceUUID := migrate(t, source, database)
	exec := func(pool *sql.DB, query string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatalf("SQL fixture step failed: %v", err)
		}
	}
	for _, insert := range []string{
		`INSERT IGNORE INTO users (id,username,email,password_hash,role,is_active,auth_provider)
		  VALUES (1,'admin','admin@example.invalid','fixture','admin',1,'local')`,
		`INSERT IGNORE INTO users (id, username, email, password_hash) VALUES (91,'excluded','excluded@example.invalid','fixture')`,
		`INSERT INTO skills (id, user_id, skill_key, name) VALUES (20,1,'fixture','Fixture')`,
		`INSERT INTO skill_blobs (id, content_hash, archive_hash,object_key,file_name) VALUES (21,'fixture','archive','1/fixture/skill.zip','skill.zip')`,
		`INSERT INTO skill_versions (id,skill_id,blob_id,version_no) VALUES (22,20,21,1)`,
		`UPDATE skills SET current_version_id=22 WHERE id=20`,
		`INSERT INTO openclaw_config_resources(id,user_id,resource_type,resource_key,name,tags_json,content_json)
		  VALUES (12,1,'channel','channel-one','Test channel','[]','{"config":{"appSecret":"fixture-secret"}}')`,
		`INSERT INTO openclaw_config_bundles(id,user_id,name) VALUES (13,1,'Test bundle'),(19,91,'Excluded bundle')`,
		`INSERT INTO openclaw_config_bundle_items(bundle_id,resource_id) VALUES (13,12)`,
		`INSERT INTO openclaw_config_bundle_skills(bundle_id,skill_id) VALUES (13,20)`,
		`INSERT INTO custom_team_templates(user_id,name,intent,resolved_member_count,spec_json)
		  VALUES (1,'Test template','Review',1,'{}'),(91,'Excluded template','Review',1,'{}')`,
		`INSERT INTO enterprise_auth_settings(provider,enabled,ldap_bind_password_ciphertext,updated_by)
		  VALUES ('ldap',1,'fixture-ciphertext',91)`,
		`INSERT INTO northbound_admin_settings(id,api_enabled,external_node_port,allowed_lite_types,allowed_pro_types,created_at,updated_at)
		  VALUES (1,1,32443,'["openclaw"]','["hermes"]',NOW(6),NOW(6))
		  ON DUPLICATE KEY UPDATE external_node_port=32443, api_enabled=1`,
		`INSERT INTO northbound_caller_policies(user_id,enabled,scopes_json,created_at,updated_at)
		  VALUES (1,1,'["query"]',NOW(6),NOW(6)),(91,1,'["query"]',NOW(6),NOW(6))`,
		`INSERT INTO risk_rules(rule_id,display_name,pattern,severity,action)
		  VALUES ('fixture-custom','Custom rule','fixture-pattern','low','block')`,
	} {
		exec(source, insert)
	}
	content := TrialCatalogContent{SkillHub: true, Resources: true, OpenClawConfig: true, SiteSettings: true}
	exec(source, "CREATE USER 'trial_reader'@'%' IDENTIFIED BY '"+password+"'")
	for _, table := range TrialRegisteredSourceTables(false, content) {
		exec(source, "GRANT SELECT ON `"+database+"`.`"+table+"` TO 'trial_reader'@'%'")
	}
	srcReader := connect(srcAddr, "trial_reader")
	t.Run("catalog-only restore", func(t *testing.T) {
		targetUUID := migrate(t, target, database)
		if sourceUUID == targetUUID {
			t.Fatal("fixture requires independent MySQL servers")
		}
		exec(target, "CREATE USER 'trial_reader'@'%' IDENTIFIED BY '"+password+"'")
		conn, err := target.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := QuotedGrantDatabase(ctx, conn, database)
		_ = conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		exec(target, "GRANT SELECT ON "+grant+".* TO 'trial_reader'@'%'")

		snapshot, err := CaptureTrialCatalogs(ctx, srcReader, Limits{MaxRows: 1000, MaxBytes: 1 << 20},
			database, sourceUUID, &TrialScope{UserIDs: []int64{1}}, nil, content)
		if err != nil {
			t.Fatal(err)
		}
		dst := DrillTarget{Database: database, ServerUUID: targetUUID, CheckIsolation: func(context.Context) error { return nil }}
		placement := Placement{Namespace: "cm-drill-test", StorageClass: "test"}
		plan, err := RestoreTrial(ctx, target, dst, snapshot, placement)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyDrill(ctx, connect(dstAddr, "trial_reader"), dst, plan); err != nil {
			t.Fatalf("independent target readback: %v", err)
		}
		var bundles, links, templates, callerPolicies, activeLDAP, activeNorthbound int
		if err := target.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM openclaw_config_bundles),
			(SELECT COUNT(*) FROM openclaw_config_bundle_skills),
			(SELECT COUNT(*) FROM custom_team_templates),
			(SELECT COUNT(*) FROM northbound_caller_policies),
			(SELECT COUNT(*) FROM enterprise_auth_settings WHERE enabled OR ldap_bind_password_ciphertext IS NOT NULL),
			(SELECT COUNT(*) FROM northbound_admin_settings WHERE api_enabled OR external_node_port <> 0)`).
			Scan(&bundles, &links, &templates, &callerPolicies, &activeLDAP, &activeNorthbound); err != nil {
			t.Fatal(err)
		}
		if bundles != 1 || links != 1 || templates != 1 || callerPolicies != 1 || activeLDAP != 0 || activeNorthbound != 0 {
			t.Fatal("scope, relationships or disabled site integrations were not preserved")
		}
		exec(target, "CREATE USER 'trial_runtime'@'%' IDENTIFIED BY '"+password+"'")
		exec(target, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+grant+".* TO 'trial_runtime'@'%'")
		runtime := connect(dstAddr, "trial_runtime")
		if err := CheckTrialRuntimeWriter(ctx, runtime, dst); err != nil {
			t.Fatal(err)
		}
		if result, err := runtime.ExecContext(ctx, "UPDATE openclaw_config_bundles SET name='Edited after restore' WHERE id=13"); err != nil {
			t.Fatal(err)
		} else if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatal("restored bundle could not be edited as the runtime account")
		}
	})

	for _, table := range TrialTeamSourceTables() {
		exec(source, "GRANT SELECT ON `"+database+"`.`"+table+"` TO 'trial_reader'@'%'")
	}
	exec(source, `INSERT INTO instances
		(id,user_id,name,type,status,instance_mode,cpu_cores,memory_gb,disk_gb,os_type,os_version)
		VALUES (202,91,'selected Lite','hermes','stopped','lite',1,2,4,'ubuntu','24.04'),
		       (203,91,'busy Lite','hermes','running','lite',1,2,4,'ubuntu','24.04'),
		       (204,91,'unselected Pro','hermes','stopped','pro',1,2,4,'ubuntu','24.04'),
		       (205,91,'team member','hermes','stopped','lite',1,2,4,'ubuntu','24.04')`)
	exec(source, `INSERT INTO teams (id,user_id,name,status,resource_scope) VALUES (7,91,'Test Team','running','cm')`)
	exec(source, `INSERT INTO team_members (id,team_id,user_id,instance_id,member_key,display_name,role,status)
		VALUES (8,7,91,205,'member','Member','leader','idle')`)

	t.Run("Lite selection ignores unrelated busy and Team instances", func(t *testing.T) {
		options, err := ListTrialOptions(ctx, srcReader, database, sourceUUID, 0, 201, true)
		if err != nil {
			t.Fatal(err)
		}
		var choices []int64
		for _, instance := range options.Instances {
			choices = append(choices, instance.ID)
		}
		if !slices.Equal(choices, []int64{202, 203}) {
			t.Fatalf("selectable instances: %v", choices)
		}

		selection := TrialScope{UserIDs: []int64{1}, Instances: []TrialInstanceChoice{{ID: 202, UserID: 91}}}
		limits := Limits{MaxRows: 1000, MaxBytes: 1 << 20}
		capture := func() (Snapshot, error) {
			return CaptureTrialLite(ctx, srcReader, limits, database, sourceUUID, &selection, TrialCatalogContent{})
		}
		lite, err := capture()
		if err != nil {
			t.Fatal(err)
		}
		liteTables := make(map[string][]string)
		for _, table := range lite.Tables {
			for _, row := range table.Rows {
				liteTables[table.Name] = append(liteTables[table.Name], row["id"].String())
			}
		}
		if !slices.Equal(liteTables["instances"], []string{"202"}) || !slices.Equal(liteTables["users"], []string{"1", "91"}) {
			t.Fatalf("captured instances or owners differ: %v", liteTables)
		}
		for _, trial := range []struct {
			choice TrialInstanceChoice
			err    error
		}{
			{TrialInstanceChoice{ID: 203, UserID: 91}, ErrLiteSiteNotStopped},
			{TrialInstanceChoice{ID: 204, UserID: 91}, ErrTrialScope},
			{TrialInstanceChoice{ID: 205, UserID: 91}, ErrLiteSiteTeamMembers},
			{TrialInstanceChoice{ID: 202, UserID: 1}, ErrTrialScope},
		} {
			selection.Instances[0] = trial.choice
			if _, err := capture(); !errors.Is(err, trial.err) {
				t.Fatalf("selection %+v: got %v, want %v", trial.choice, err, trial.err)
			}
		}
	})

	t.Run("one site snapshot restores Lite, Teams and catalogs", func(t *testing.T) {
		exec(source, "UPDATE instances SET status='stopped' WHERE id=203")
		exec(source, "UPDATE instances SET runtime_type='gateway' WHERE id=205")
		exec(source, "UPDATE teams SET shared_pvc_name='fixture-team-shared',shared_mount_path='/team' WHERE id=7")
		exec(source, "UPDATE team_members SET runtime_type='hermes',instance_mode='lite' WHERE id=8")
		exec(source, `INSERT INTO team_runtime_lifecycle(team_id,state,operation_id,desired_state,members_json,progress,stopped_at)
			SELECT 7,'stopped','stop-fixture','stopped',
			JSON_ARRAY(JSON_OBJECT('member_id',8,'instance_id',205,'generation',runtime_generation)),1,UTC_TIMESTAMP(6)
			FROM instances WHERE id=205`)
		scope := TrialTeamScope{ID: 7, UserID: 91, SourceClaim: "fixture-team-shared"}
		capture := func() (Snapshot, map[int64]TrialTeamProof, error) {
			return CaptureTrialLiteTeams(ctx, srcReader, Limits{MaxRows: 1000, MaxBytes: 1 << 20},
				database, sourceUUID, []TrialTeamScope{scope}, nil, content)
		}
		snapshot, proofs, err := capture()
		if err != nil || proofs[7].Operation != "stop-fixture" {
			t.Fatalf("site capture: %v", err)
		}
		exec(source, "INSERT INTO teams (id,user_id,name,status,resource_scope) VALUES (8,91,'Unregistered empty Team','creating','cm')")
		if _, _, err := capture(); !errors.Is(err, ErrUnregisteredTeam) {
			t.Fatalf("unregistered Team without any instances was omitted: %v", err)
		}
		exec(source, "DELETE FROM teams WHERE id=8")

		const siteDB = "cm_drill_trial_catalog_unified"
		exec(target, "CREATE DATABASE "+siteDB)
		site := connectDatabase(dstAddr, "root", siteDB)
		targetUUID := migrate(t, site, siteDB)
		if targetUUID == sourceUUID {
			t.Fatal("fixture requires independent MySQL servers")
		}
		exec(target, "CREATE USER 'trial_site_reader'@'%' IDENTIFIED BY '"+password+"'")
		siteConn, err := site.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := QuotedGrantDatabase(ctx, siteConn, siteDB)
		siteConn.Close()
		if err != nil {
			t.Fatal(err)
		}
		exec(target, "GRANT SELECT ON "+grant+".* TO 'trial_site_reader'@'%'")
		reader := connectDatabase(dstAddr, "trial_site_reader", siteDB)
		siteTarget := DrillTarget{Database: siteDB, ServerUUID: targetUUID, CheckIsolation: func(context.Context) error { return nil }}
		sitePlacement := Placement{Namespace: "cm-drill-test", StorageClass: "test", Teams: []*TrialTeamPlacement{{
			Scope: scope, Combined: true, Secret: "team-7", SharedClaim: "workspace", SharedNamespace: "cm-drill-test",
			SharedClass: "test", Instances: map[string]TrialTeamInstancePlacement{
				"205": {Workspace: "/workspaces/hermes/user-91/instance-205", Environment: `{"CLAWMANAGER_TEAM_ID":"7"}`},
			},
		}}}
		plan, err := RestoreTrial(ctx, site, siteTarget, snapshot, sitePlacement)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyDrill(ctx, reader, siteTarget, plan); err != nil {
			t.Fatal(err)
		}
		var users, instances, teams, skills, bundles int
		if err := reader.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM users),(SELECT COUNT(*) FROM instances),
			(SELECT COUNT(*) FROM teams),(SELECT COUNT(*) FROM skills),
			(SELECT COUNT(*) FROM openclaw_config_bundles)`).Scan(&users, &instances, &teams, &skills, &bundles); err != nil {
			t.Fatal(err)
		}
		if users != 2 || instances != 3 || teams != 1 || skills != 1 || bundles != 2 {
			t.Fatalf("site restore lost data: users=%d instances=%d teams=%d skills=%d bundles=%d", users, instances, teams, skills, bundles)
		}

		checkOwners := func(instances []TrialResetInstance, teams []TrialResetTeam) {
			if len(instances) != 3 || !slices.Equal(teams, []TrialResetTeam{{ID: 7, UserID: 91}}) {
				t.Fatalf("reset lost ownership: %+v %+v", instances, teams)
			}
		}
		cleanupFailure := errors.New("workspace unavailable")
		err = ResetTrialLite(ctx, site, siteTarget, func(instances []TrialResetInstance, teams []TrialResetTeam) error {
			checkOwners(instances, teams)
			return cleanupFailure
		})
		if !errors.Is(err, cleanupFailure) || VerifyRestoredTrial(ctx, reader, siteTarget, snapshot, sitePlacement) != nil {
			t.Fatalf("failed reset committed SQL: %v", err)
		}
		exec(site, "INSERT INTO trial_runtime_admission (id, proof) VALUES (1, REPEAT('1',32))")
		err = ResetTrialLite(ctx, site, siteTarget, func([]TrialResetInstance, []TrialResetTeam) error {
			t.Fatal("admitted runtime reached storage cleanup")
			return nil
		})
		if !errors.Is(err, ErrTrialResetActive) {
			t.Fatalf("reset admitted runtime: %v", err)
		}
		exec(site, "DELETE FROM trial_runtime_admission")
		if err := ResetTrialLite(ctx, site, siteTarget, func(instances []TrialResetInstance, teams []TrialResetTeam) error {
			checkOwners(instances, teams)
			return nil
		}); err != nil {
			t.Fatalf("clear restored site: %v", err)
		}
		exec(source, "UPDATE instances SET name='From the next backup' WHERE id=202")
		next, _, err := capture()
		if err != nil {
			t.Fatal(err)
		}
		nextPlan, err := RestoreTrial(ctx, site, siteTarget, next, sitePlacement)
		if err != nil {
			t.Fatalf("restore next backup into reset target: %v", err)
		}
		if err := VerifyDrill(ctx, reader, siteTarget, nextPlan); err != nil {
			t.Fatal(err)
		}
	})
}
