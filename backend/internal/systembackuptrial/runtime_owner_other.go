//go:build !linux

package systembackuptrial

import (
	"context"
	"database/sql"
	"os"
)

func adoptTrialRuntimeOwners(context.Context, *sql.DB, *os.Root, instanceRestoreContents, []byte) error {
	return errRuntimeAdmission
}
