//go:build !linux

package systembackuptrial

import (
	"context"
	"database/sql"
	"os"

	"clawreef/internal/config"
	domain "clawreef/internal/systembackuptrial/records"
)

func (*Service) repairTrialGateways(context.Context, *sql.DB, *os.Root, trialPlacement, config.RuntimePoolConfig, domain.Snapshot) {
}

func (gatewayReuse) refresh(context.Context, *sql.DB, *os.Root, domain.Snapshot) {}

func adoptTrialRuntimeOwners(context.Context, *sql.DB, *os.Root, instanceRestoreContents, []byte) error {
	return errRuntimeAdmission
}
