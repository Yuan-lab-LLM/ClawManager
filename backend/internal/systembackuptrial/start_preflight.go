package systembackuptrial

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

type restoreStartCheck struct {
	Code   string `json:"code"`
	Status string `json:"status"`
}

type restoreInstanceStart struct {
	ID      int64               `json:"instance_id"`
	Name    string              `json:"name"`
	Runtime string              `json:"runtime"`
	Mode    string              `json:"mode"`
	Checks  []restoreStartCheck `json:"checks"`
}

func (s *Service) checkInstanceStarts(ctx context.Context, bundle restoredArtifact) []restoreInstanceStart {
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "target" {
		return nil
	}
	var instances []domain.Row
	for _, table := range bundle.snapshot.Tables {
		if table.Name == "instances" {
			instances = table.Rows
			break
		}
	}
	if len(instances) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	target := profile.Target
	var deployments appsclient.DeploymentInterface
	var volumes coreclient.PersistentVolumeClaimInterface
	if cfg, err := inClusterEnvironmentConfig(target.Namespace); err == nil {
		if client, err := appsclient.NewForConfig(cfg); err == nil {
			deployments = client.Deployments(target.Namespace)
		}
		if client, err := coreclient.NewForConfig(cfg); err == nil {
			volumes = client.PersistentVolumeClaims(target.Namespace)
		}
	}
	claims := registeredStartClaims(profile)
	members := domain.TrialTeamInstanceIDs(bundle.snapshot)
	var ordinaryModels restoreStartCheck
	modelCount, archived := bundle.manifest.Counts["llm_models"]
	if archived {
		ordinaryModels = restoreStartCheck{"models_from_backup", "verify"}
		if modelCount == 0 {
			ordinaryModels = restoreStartCheck{"models_missing", "attention"}
		}
	} else if len(members) < len(instances) {
		ordinaryModels = s.checkTargetModelCatalog(ctx, 0)
	}
	teamModels := make(map[int64]restoreStartCheck)
	agents := archivedOpenClawAgents(bundle)
	pools := make(map[string]restorePoolObservation)
	storage := make(map[string]restoreStartCheck)
	var result []restoreInstanceStart
	for _, row := range instances {
		runtime, mode := row["type"].String(), row["instance_mode"].String()
		if (runtime != "hermes" && !supportedNativeHistory(runtime)) || (mode != "pro" && mode != "lite") {
			continue
		}
		id, err := strconv.ParseInt(row["id"].String(), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		pool, checked := pools[runtime]
		if !checked {
			pool = observeRestorePool(ctx, deployments, strings.TrimSpace(s.env("RUNTIME_SLOT_POOL_PREFIX")), runtime)
			pools[runtime] = pool
		}
		claim, expectedClass := target.WorkspaceClaim, target.WorkspaceStorageClass
		start := pool.check
		if mode == "pro" {
			start = checkRestoreProImage(row["image_registry"].String(), pool.image)
			claim, expectedClass = "", target.InstanceStorageClass
			if pro, ok := claims[id]; ok && pro.Runtime == runtime && row["user_id"].String() == strconv.FormatInt(pro.UserID, 10) {
				claim = pro.Claim
			}
		}
		key := claim + "\x00" + expectedClass + "\x00" + mode
		volume, checked := storage[key]
		if !checked {
			volume = checkRestoreStartVolume(ctx, volumes, claim, expectedClass, mode)
			storage[key] = volume
		}
		model := ordinaryModels
		if members[row["id"].String()] && !archived {
			owner, _ := strconv.ParseInt(row["user_id"].String(), 10, 64)
			var found bool
			model, found = teamModels[owner]
			if !found {
				// Team owners need their own model access on the target.
				model = s.checkTargetModelCatalog(ctx, owner)
				teamModels[owner] = model
			}
		}
		checks := []restoreStartCheck{start, volume, model}
		if mode == "lite" && target.RuntimeActivation != nil && !target.RuntimeActivation.EnableRuntimePools {
			checks = append(checks, restoreStartCheck{"pool_scheduler_disabled", "attention"})
		}
		if agents[id] {
			checks = append(checks, restoreStartCheck{"openclaw_agents", "verify"})
		}
		result = append(result, restoreInstanceStart{ID: id, Name: row["name"].String(), Runtime: runtime, Mode: mode, Checks: checks})
	}
	return result
}

func registeredStartClaims(profile trialEnvironment) map[int64]domain.TrialInstancePVC {
	claims := make(map[int64]domain.TrialInstancePVC)
	if pro := profile.Source.proWorkspace(); pro != nil {
		claim := pro.instancePVC(profile.Target.WorkspaceClaim)
		claims[claim.ID] = claim
	}
	for _, entry := range profile.Contents {
		view := profile.forInstance(entry)
		if pro := view.Source.proWorkspace(); pro != nil {
			claim := pro.instancePVC(entry.TargetClaim)
			claims[claim.ID] = claim
		}
	}
	return claims
}

type restorePoolObservation struct {
	check restoreStartCheck
	image string
}

func observeRestorePool(ctx context.Context, client appsclient.DeploymentInterface, prefix, runtime string) restorePoolObservation {
	name := prefix + runtime + "-runtime"
	unknown := restorePoolObservation{check: restoreStartCheck{"pool_unverified", "verify"}}
	if client == nil || len(validation.IsDNS1123Label(name)) != 0 {
		return unknown
	}
	deployment, err := client.Get(ctx, name, meta.GetOptions{})
	if apierrors.IsNotFound(err) {
		return restorePoolObservation{check: restoreStartCheck{"pool_missing", "attention"}}
	}
	if err != nil || deployment.Labels["clawmanager.io/runtime-type"] != runtime {
		return unknown
	}
	return restorePoolState(deployment)
}

func restorePoolState(deployment *apps.Deployment) restorePoolObservation {
	var pool restorePoolObservation
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == "runtime" {
			pool.image = container.Image
			break
		}
	}
	switch {
	case pool.image == "" || deployment.DeletionTimestamp != nil:
		pool.check = restoreStartCheck{"pool_unverified", "verify"}
	case deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0:
		pool.check = restoreStartCheck{"pool_stopped", "attention"}
	case deployment.Status.AvailableReplicas == 0 || deployment.Status.ObservedGeneration < deployment.Generation:
		pool.check = restoreStartCheck{"pool_not_ready", "attention"}
	default:
		pool.check = restoreStartCheck{"pool_available", "ready"}
	}
	return pool
}

func checkRestoreProImage(image, liteImage string) restoreStartCheck {
	repo, digest, pinned := strings.Cut(strings.TrimSpace(image), "@")
	_, liteDigest, poolPinned := strings.Cut(liteImage, "@")
	base := repo[strings.LastIndexByte(repo, '/')+1:]
	name, _, _ := strings.Cut(base, ":")
	if strings.HasSuffix(strings.ToLower(name), "-lite") ||
		(pinned && poolPinned && digest == liteDigest && strings.HasPrefix(digest, "sha256:") && ciphertextDigest.MatchString(strings.TrimPrefix(digest, "sha256:"))) {
		return restoreStartCheck{"pro_lite_image", "attention"}
	}
	return restoreStartCheck{"pro_image_unverified", "verify"}
}

func checkRestoreStartVolume(ctx context.Context, client coreclient.PersistentVolumeClaimInterface, claim, storageClass, mode string) restoreStartCheck {
	if claim == "" {
		if mode == "lite" {
			return restoreStartCheck{"shared_workspace_unregistered", "attention"}
		}
		return restoreStartCheck{"pro_workspace_unregistered", "verify"}
	}
	if client == nil {
		return restoreStartCheck{"workspace_unverified", "verify"}
	}
	pvc, err := client.Get(ctx, claim, meta.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return restoreStartCheck{"workspace_missing", "attention"}
	case err != nil:
		return restoreStartCheck{"workspace_unverified", "verify"}
	case pvc.DeletionTimestamp != nil || pvc.Status.Phase != core.ClaimBound:
		return restoreStartCheck{"workspace_unbound", "attention"}
	case storageClass != "" && (pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != storageClass):
		return restoreStartCheck{"workspace_class_mismatch", "attention"}
	default:
		return restoreStartCheck{"workspace_bound", "ready"}
	}
}

func (s *Service) checkTargetModelCatalog(ctx context.Context, teamOwner int64) restoreStartCheck {
	unknown := restoreStartCheck{"models_unverified", "verify"}
	pool, database, err := s.database("RESTORE_READ")
	if err != nil {
		return unknown
	}
	defer pool.Close()
	if !strings.HasPrefix(database, "cm_drill_") {
		return unknown
	}
	var uuid, actual string
	var active bool
	// Only the registered restore reader is used. The management instance's
	// active models and the archived source account's current catalog can differ.
	err = pool.QueryRowContext(ctx, `SELECT DATABASE(), @@server_uuid,
		EXISTS(SELECT 1 FROM llm_models m WHERE m.is_active=1 AND (?=0 OR m.visibility_scope='all'
			OR (m.visibility_scope='selected_users' AND EXISTS(SELECT 1 FROM llm_model_user_grants g WHERE g.model_id=m.id AND g.user_id=?))))`,
		teamOwner, teamOwner).Scan(&actual, &uuid, &active)
	if err != nil || actual != database || uuid != s.value("RESTORE_UUID") {
		return unknown
	}
	if !active {
		return restoreStartCheck{"models_missing", "attention"}
	}
	if teamOwner > 0 {
		return restoreStartCheck{"team_model_available", "ready"}
	}
	return restoreStartCheck{"model_access_unverified", "verify"}
}

func archivedOpenClawAgents(bundle restoredArtifact) map[int64]bool {
	result := map[int64]bool{}
	check := func(m manifest, history []byte) {
		if m.NativeHistory == nil || m.NativeHistory.Runtime != "openclaw" {
			return
		}
		var decoded struct {
			Sessions []struct {
				Agent string `json:"agent"`
			} `json:"sessions"`
		}
		if json.Unmarshal(history, &decoded) != nil {
			return
		}
		for _, session := range decoded.Sessions {
			if session.Agent != "" && session.Agent != "main" {
				result[int64(m.NativeHistory.InstanceID)] = true
				return
			}
		}
	}
	check(bundle.manifest, bundle.history)
	for _, item := range bundle.contents {
		check(item.descriptor.single(), item.history)
	}
	return result
}
