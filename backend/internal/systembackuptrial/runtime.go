package systembackuptrial

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"clawreef/internal/config"
	"clawreef/internal/db"
	"clawreef/internal/middleware"
	"clawreef/internal/repository"
	domain "clawreef/internal/systembackuptrial/records"

	"github.com/gin-gonic/gin"
	upper "github.com/upper/db/v4"
)

// RegisterRuntimeIdentity is only called after InitializeRuntime admits the
// sample deployment. The site runner checks this identity before any start.
func RegisterRuntimeIdentity(api *gin.RouterGroup, users repository.UserRepository, backupID, namespace string) {
	api.GET("/trial-runtime", middleware.Auth(), middleware.SetUserInfo(users), func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		if user == nil || !user.IsActive {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"backup_id": backupID, "namespace": namespace})
	})
}

// InitializeRuntime verifies the first isolated start against the sealed trial.
// Later starts independently check the admission on the same target and volume.
// The deployment owner maintains namespace, credential and network isolation.
func (s *Service) InitializeRuntime(ctx context.Context, cfg *config.Config, backupID string) (upper.Session, error) {
	if cfg == nil || !taskID.MatchString(backupID) || !strings.HasPrefix(cfg.Database.Database, "cm_drill_trial_") ||
		cfg.Auth.Enterprise.Enabled || cfg.Northbound.Enabled || cfg.IEISystem.Enabled ||
		db.SQLGateScope() != "" ||
		s.value("RESTORE_ISOLATED") != "true" {
		return nil, domain.ErrIsolation
	}
	for _, flag := range []string{
		"SYSTEM_BACKUP_READ_SESSIONS_ENABLED", "SYSTEM_BACKUP_READ_LIVE_ENABLED",
		"SYSTEM_BACKUP_CONFIG_MUTATION_ENABLED", "SYSTEM_BACKUP_V2_EXECUTION_ENABLED",
	} {
		if value := strings.TrimSpace(s.env(flag)); value != "" && value != "false" {
			return nil, domain.ErrIsolation
		}
	}
	namespace := s.value("RESTORE_NAMESPACE")
	profile, profileErr := s.environmentProfile()
	if profileErr == nil && profile.Side == "target" {
		if pro := profile.Source.proWorkspace(); pro != nil {
			namespace = proNamespacePrefix(namespace, pro.UserID)
		}
	}
	placement, err := prepareRuntimePlacement(cfg, namespace, s.value("RESTORE_STORAGE_CLASS"))
	if err != nil {
		return nil, err
	}
	readerRoot, err := s.readerRoot()
	if err != nil {
		return nil, err
	}
	defer readerRoot.Close()
	if readOnly, err := restoreMountReadOnly(readerRoot); err != nil || !readOnly {
		return nil, errConfig
	}
	store := storage{reader: readerRoot}
	key, err := s.key()
	if err != nil {
		return nil, err
	}
	defer clear(key)
	a, err := store.metadata(backupID)
	if err != nil {
		return nil, errReadback
	}
	if expected := s.value(runtimeActivationDigest); expected != "" && a.Receipt.SHA256 != expected {
		return nil, errArtifactChanged
	}
	bundle, err := store.snapshot(ctx, backupID, a, key)
	if err != nil {
		return nil, err
	}
	defer bundle.clearContent()
	snapshot, m := bundle.snapshot, bundle.manifest
	uuid := s.value("RESTORE_UUID")
	if uuid == "" || uuid == m.SourceUUID {
		return nil, domain.ErrIsolation
	}
	placement.ProPVC, err = s.proRestorePVC(m)
	if err != nil {
		return nil, err
	}
	reader, readDatabase, err := s.database("RESTORE_READ")
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	if readDatabase != cfg.Database.Database {
		return nil, domain.ErrIsolation
	}
	target := domain.DrillTarget{Database: readDatabase, ServerUUID: uuid, CheckIsolation: func(ctx context.Context) error {
		return ctx.Err()
	}}
	if err := domain.CheckTrialTargetReader(ctx, reader, target); err != nil {
		return nil, err
	}
	workspace := cfg.Runtime.WorkspaceRoot
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || filepath.Dir(workspace) == workspace {
		return nil, errRuntimeAdmission
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, errRuntimeAdmission
	}
	defer root.Close()
	if profileErr == nil {
		if err := s.checkTrialTargetReset(profile); err != nil {
			return nil, err
		}
	}
	if m.Lite != nil {
		if profileErr != nil || profile.Side != "target" || profile.Source.LiteSiteSnapshotUID == "" ||
			s.value("WORKSPACE_FILES_TARGET_ROOT") != workspace {
			return nil, errRuntimeAdmission
		}
		present, err := readRuntimeProof(root, liteRestoreProof, s.liteSiteProof(profile, key, backupID, readDatabase, bundle))
		if err != nil || !present {
			return nil, errRuntimeAdmission
		}
	}
	items, err := s.instanceRestoreTargets(ctx, bundle, workspace)
	if err != nil {
		return nil, err
	}
	defer items.close()
	placement.ProPVCs = items.claims()
	instanceNamespace := namespace
	if len(placement.ProPVCs) != 0 {
		instanceNamespace = proNamespacePrefix(namespace, int(placement.ProPVCs[0].UserID))
		if instanceNamespace == "" {
			return nil, domain.ErrIsolation
		}
	}
	if m.Hermes != nil && s.value("HERMES_HISTORY_TARGET_ROOT") != workspace {
		return nil, errHistory
	}
	if m.NativeHistory != nil && s.value("NATIVE_HISTORY_TARGET_ROOT") != workspace {
		return nil, errNativeHistory
	}
	if m.Workspace != nil && s.value("WORKSPACE_FILES_TARGET_ROOT") != workspace {
		return nil, errWorkspaceFiles
	}
	pool, runtimeDatabase, err := s.database("RUNTIME")
	if err != nil {
		return nil, err
	}
	adopted := false
	defer func() {
		if !adopted {
			_ = pool.Close()
		}
	}()
	if runtimeDatabase != readDatabase {
		return nil, domain.ErrIsolation
	}
	if err := domain.CheckTrialRuntimeWriter(ctx, pool, target); err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	pool.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	pool.SetConnMaxLifetime(cfg.Database.ConnMaxLifetime)
	pool.SetConnMaxIdleTime(cfg.Database.ConnMaxIdleTime)
	proofRoot := workspace
	var teams trialTeamRestores
	if m.isTeamBackup() {
		teams, err = s.teamRestoreTargets(bundle, key, workspace, &placement)
		if err != nil {
			return nil, err
		}
		defer teams.clear()
		if m.Team != nil {
			proofRoot = teams[0].proofPath()
		} else {
			for _, team := range teams {
				proofRoot += "\x00" + team.proofPath()
			}
		}
	}
	if len(items) != 0 {
		proofRoot += instanceProofClaims(placement.ProPVCs)
	}
	proofVolume := root
	if placement.ProPVC != nil {
		if s.value("WORKSPACE_FILES_TARGET_ROOT") != workspace {
			return nil, errWorkspaceFiles
		}
		proofVolume, err = openWorkspaceDirectory(root, m.proWorkspace().workspaceHome())
		if err != nil {
			return nil, errWorkspaceFiles
		}
		defer proofVolume.Close()
		proofRoot += "\x00" + placement.ProPVC.Claim
	}
	var skillRoot *os.Root
	if m.SkillHub != nil {
		skillRoot, err = s.openSkillHubTarget()
		if err != nil {
			return nil, err
		}
		defer skillRoot.Close()
		proofRoot += "\x00skill-hub:" + profile.Target.SkillHubClaim
	}
	proof := runtimeAdmissionProof(key, backupID, a.Receipt.SHA256, runtimeDatabase, uuid, placement.Namespace, placement.StorageClass, proofRoot)
	firstAdmission := false
	var reuse gatewayReuse
	session, err := db.InitializeVerifiedTrialRuntime(ctx, pool, runtimeDatabase, uuid, func() error {
		return admitTrialRuntime(ctx, reader, pool, proofVolume, proof, func() error {
			if err := domain.VerifyRestoredTrial(ctx, reader, target, snapshot, placement); err != nil {
				return err
			}
			if skillRoot != nil {
				if err := restoreSkillHubFiles(ctx, skillRoot, bundle, false); err != nil {
					return err
				}
				if err := verifySkillHubRuntimeVolume(skillRoot, proof, true); err != nil {
					return err
				}
			}
			for _, team := range teams {
				if err := team.verifyInitial(ctx, root, team.artifact); err != nil {
					return err
				}
			}
			if runtime, section := m.historySection(); section != nil {
				history, err := s.artifactHistoryTarget(m)
				if err != nil {
					return err
				}
				if err := history.run(ctx, "verify", *section, bundle.history); err != nil {
					if runtime != "hermes" {
						return errNativeHistory
					}
					return err
				}
			}
			if m.Workspace != nil {
				return verifyWorkspaceFiles(ctx, root, *m.Workspace, bundle.workspace)
			}
			return items.apply(ctx, "verify")
		}, func(tx *sql.Tx) error {
			firstAdmission = true
			if s.value("GATEWAY_REUSE") == "" {
				return nil
			}
			if m.Lite == nil || profileErr != nil || profile.Side != "target" {
				return errGatewayReuse
			}
			var reuseErr error
			reuse, reuseErr = s.prepareGatewayReuse(ctx, tx, target, backupID, profile.Target, &cfg.Runtime, domain.HasTrialAIGateway(snapshot))
			return reuseErr
		})
	})
	if err != nil {
		return nil, err
	}
	if skillRoot != nil {
		if err := verifySkillHubRuntimeVolume(skillRoot, proof, false); err != nil {
			return nil, err
		}
	}
	if cfg.Runtime.ContainerSlots == 0 && len(items) != 0 {
		ownerProof := runtimeAdmissionProof(key, backupID, a.Receipt.SHA256, runtimeDatabase, uuid, placement.Namespace, placement.StorageClass, proofRoot+"\x00runtime-owners")
		if err := adoptTrialRuntimeOwners(ctx, reader, root, items, ownerProof); err != nil {
			return nil, err
		}
	}
	// The mixed archive is verified in the full target namespace, where Lite
	// pools also run. Per-user Pro workloads resolve from its namespace prefix.
	cfg.Kubernetes.Common.Namespace = instanceNamespace
	for _, team := range teams {
		result := runtimeRestoreTeam{ID: team.team.ID, UserID: team.team.UserID, Name: team.team.Name}
		if m.Team != nil {
			s.runtimeTeam = &result
		} else {
			s.runtimeTeams = append(s.runtimeTeams, result)
		}
	}
	if m.Team == nil || m.Team.Combined {
		s.runtimeResult = s.describeRuntimeResult(bundle, items)
	}
	s.runtimeCounts = m.Counts
	s.runtimeAIGateway = domain.HasTrialAIGateway(bundle.snapshot)
	s.runtimeResources = domain.HasTrialResources(bundle.snapshot)
	if skillRoot != nil {
		s.runtimeSkillHubPath = skillRoot.Name()
	}
	// Expose a separate, non-secret identifier for browser-side verification
	// records. A new activation of the same package gets its own identifier.
	s.runtimeResultID = runtimeResultID(proof, s.env(runtimeActivationHash))
	if !firstAdmission && m.Lite != nil && profileErr == nil && profile.Side == "target" {
		s.repairTrialGateways(ctx, pool, root, profile.Target, cfg.Runtime, snapshot)
	}
	if firstAdmission && profileErr == nil && profile.Side == "target" {
		if reuse.models > 0 {
			log.Printf("trial gateway: imported %d approved target models", reuse.models)
		}
		if len(reuse.previous) != 0 {
			reuse.refresh(ctx, pool, root, snapshot)
		}
		s.bootstrapRestoredPools(ctx, session, profile.Target, cfg.Runtime, snapshot)
	}
	adopted = true
	return session, nil
}

func runtimeResultID(proof []byte, activation string) string {
	resultHash := sha256.New()
	resultHash.Write([]byte("clawmanager.trial-result.v1\x00"))
	resultHash.Write(proof)
	resultHash.Write([]byte(activation))
	return hex.EncodeToString(resultHash.Sum(nil))
}

func prepareRuntimePlacement(cfg *config.Config, namespace, storageClass string) (domain.Placement, error) {
	if !strings.HasPrefix(namespace, "cm-drill-") || storageClass == "" ||
		cfg.Kubernetes.Common.Namespace != namespace || cfg.Runtime.Namespace != namespace ||
		cfg.GetStorageClass() != storageClass || cfg.GetInstanceStorageClass() != storageClass ||
		cfg.GetWorkspaceStorageClass() != storageClass {
		return domain.Placement{}, domain.ErrIsolation
	}
	// The control-plane leader starts the runtime scheduler. Its default
	// namespace is the ordinary installation, even when Runtime.Namespace
	// points at a drill. Keep both leases inside the admitted sample namespace.
	cfg.LeaderElection.Namespace = namespace
	return domain.Placement{Namespace: namespace, StorageClass: storageClass}, nil
}
