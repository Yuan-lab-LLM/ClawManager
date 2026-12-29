package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	appdb "clawreef/internal/db"
)

type migrationReader struct {
	scheduleFixture
	files []string
	fail  bool
}

func (r *migrationReader) Connect(context.Context) (driver.Conn, error) { return r, nil }
func (r *migrationReader) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if r.fail || q != "SELECT filename FROM schema_migrations" || len(args) != 0 {
		return nil, errors.New("migration read unavailable")
	}
	rows := migrationRows(r.files)
	return &rows, nil
}

type migrationRows []string

func (*migrationRows) Columns() []string { return []string{"filename"} }
func (*migrationRows) Close() error      { return nil }
func (r *migrationRows) Next(dest []driver.Value) error {
	if len(*r) == 0 {
		return io.EOF
	}
	dest[0] = (*r)[0]
	*r = (*r)[1:]
	return nil
}

func TestRestoreRequiresRuntimeMigrations(t *testing.T) {
	catalog, err := appdb.EmbeddedMigrationCatalog()
	if err != nil {
		t.Fatal(err)
	}
	fixture := &migrationReader{}
	reader := sql.OpenDB(fixture)
	defer reader.Close()
	ctx := context.Background()
	target := trialPlacement{RuntimeActivation: &trialRuntimeDeployment{}}
	check := func(want string) {
		t.Helper()
		err := checkRuntimeMigrations(ctx, reader, target)
		if want == "" && err == nil {
			return
		}
		if err == nil || category(err) != want {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
	for _, file := range catalog.Filenames {
		if file != "127_trial_backup_schedules.sql" {
			fixture.files = append(fixture.files, file)
		}
	}
	// Same number of rows and latest revision, but an intermediate migration is absent.
	fixture.files = append(fixture.files, "unrelated.sql")
	check("restore_target_migrations")
	fixture.files = append(fixture.files, "127_trial_backup_schedules.sql")
	check("")
	fixture.fail = true
	check("restore_target_migrations_unavailable")
	if err := checkRuntimeMigrations(ctx, reader, trialPlacement{}); err != nil {
		t.Fatal("data-only target unexpectedly blocked", err)
	}
}
