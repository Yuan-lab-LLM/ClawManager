package systembackuptrial

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"clawreef/internal/models"
	"clawreef/internal/services"
	"clawreef/internal/services/k8s"
	domain "clawreef/internal/systembackuptrial/records"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

var errTeamRedis = errors.New("trial target Team Redis unavailable or already contains data")
var errTeamResources = errors.New("trial target Team resources could not be verified")

type trialTeamTarget struct {
	db          *domain.TrialTeamPlacement
	team        models.Team
	members     []models.TeamMember
	roster      string
	secret      *core.Secret
	namespace   string
	root        string
	redis       string
	identityKey []byte
	lite        bool
}

func (s *Service) teamRestoreTarget(bundle restoredArtifact, key []byte, workspaceRoot string) (trialTeamTarget, error) {
	m := bundle.manifest.Team
	profile, err := s.environmentProfile()
	root := s.value("WORKSPACE_FILES_TARGET_ROOT")
	if err != nil || profile.Side != "target" || m == nil ||
		!slices.Contains(profile.Source.teamSources(), m.teamBackupSource) || !profile.validTeamBackup() ||
		!filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) == root ||
		(workspaceRoot != "" && root != workspaceRoot) || s.value("SOURCE_UUID") == s.value("RESTORE_UUID") {
		return trialTeamTarget{}, errTeamConfiguration
	}
	redisBytes, err := readSetting(s.value("TEAM_REDIS_URL_FILE"), 4096)
	if err != nil {
		return trialTeamTarget{}, errTeamRedis
	}
	defer clear(redisBytes)
	redisURL := strings.TrimSpace(string(redisBytes))
	if redisURL == "" {
		return trialTeamTarget{}, errTeamRedis
	}
	ns := profile.Target.Namespace
	gateway := profile.Target.TeamManagerService
	if gateway == "" {
		gateway = "clawmanager-gateway"
	}
	if len(validation.IsDNS1123Label(gateway)) != 0 {
		return trialTeamTarget{}, errTeamConfiguration
	}
	manager := fmt.Sprintf("http://%s.%s.svc.cluster.local:9001", gateway, ns)
	// Bind retry credentials to the delivery and the target-only Redis
	// credentials. The portable backup key alone cannot derive the Team token.
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "clawmanager.trial.team.v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		bundle.ciphertextSHA256, profile.Target.Cluster, ns, s.value("RESTORE_UUID"), manager, redisURL)
	if len(bundle.manifest.Teams) != 0 {
		fmt.Fprintf(mac, "\x00%d", m.ID)
	}
	identityKey := mac.Sum(nil)
	fail := func(err error) (trialTeamTarget, error) {
		clear(identityKey)
		return trialTeamTarget{}, err
	}
	mac = hmac.New(sha256.New, identityKey)
	mac.Write([]byte("team-token"))
	token := "team_" + hex.EncodeToString(mac.Sum(nil))
	clientNames := &k8s.Client{Namespace: ns}
	target := trialTeamTarget{
		namespace: ns, root: root, redis: redisURL, identityKey: identityKey,
		team: models.Team{ID: int(m.ID), UserID: int(m.UserID), ResourceScope: models.TeamScopeCM, SharedMountPath: "/team"},
		lite: bundle.manifest.Lite != nil,
	}
	for _, table := range bundle.snapshot.Tables {
		switch table.Name {
		case "teams":
			for _, row := range table.Rows {
				if row["id"].String() == strconv.FormatInt(m.ID, 10) {
					target.team.Name = row["name"].String()
					target.team.CommunicationMode = row["communication_mode"].String()
					break
				}
			}
		case "team_members":
			for _, row := range table.Rows {
				if row["team_id"].String() != strconv.FormatInt(m.ID, 10) || row["status"].String() == "deleted" {
					continue
				}
				instance, err := strconv.Atoi(row["instance_id"].String())
				if err != nil || instance <= 0 {
					return fail(domain.ErrTeamScope)
				}
				member := models.TeamMember{TeamID: int(m.ID), UserID: int(m.UserID), InstanceID: &instance,
					MemberKey: row["member_key"].String(), DisplayName: row["display_name"].String(),
					Role: row["role"].String(), RuntimeType: row["runtime_type"].String(), InstanceMode: "lite"}
				if description := row["description"]; !description.Null {
					text := description.String()
					member.Description = &text
				}
				target.members = append(target.members, member)
			}
		}
	}
	envs, roster, err := services.BuildTrialTeamRuntime(&target.team, target.members, root, manager, redisURL, token)
	if err != nil {
		return fail(errTeamResources)
	}
	target.roster = roster
	secretName := clientNames.GetTeamSecretName(target.team.ID)
	target.db = &domain.TrialTeamPlacement{
		Scope: m.TrialTeamScope, Combined: m.Combined, SharedClaim: profile.Target.WorkspaceClaim,
		SharedNamespace: ns, SharedClass: profile.Target.WorkspaceStorageClass, Secret: secretName,
		Instances: make(map[string]domain.TrialTeamInstancePlacement, len(envs)),
	}
	for _, member := range target.members {
		id := *member.InstanceID
		encoded, err := json.Marshal(envs[id])
		if err != nil {
			return fail(errTeamResources)
		}
		target.db.Instances[strconv.Itoa(id)] = domain.TrialTeamInstancePlacement{
			Workspace: services.RuntimeWorkspacePathWithRoot(root, member.RuntimeType, target.team.UserID, id), Environment: string(encoded),
		}
	}
	target.secret = &core.Secret{
		ObjectMeta: meta.ObjectMeta{Name: secretName, Namespace: clientNames.GetNamespace(target.team.UserID),
			Labels:      map[string]string{"app": "clawreef", "managed-by": "clawreef", "team-id": strconv.Itoa(target.team.ID)},
			Annotations: map[string]string{trialTeamRestoreDigest: bundle.ciphertextSHA256, trialMaterialOwner: ns}},
		Type: core.SecretTypeOpaque,
		Data: map[string][]byte{"CLAWMANAGER_TEAM_REDIS_URL": []byte(redisURL), "CLAWMANAGER_TEAM_TOKEN": []byte(token)},
	}
	return target, nil
}

type trialTeamRestore struct {
	trialTeamTarget
	artifact restoredArtifact
}

type trialTeamRestores []trialTeamRestore

func (teams trialTeamRestores) clear() {
	for _, team := range teams {
		team.clear()
	}
}

func (s *Service) teamRestoreTargets(bundle restoredArtifact, key []byte, root string, placement *domain.Placement) (trialTeamRestores, error) {
	var targets trialTeamRestores
	add := func(view restoredArtifact) error {
		target, err := s.teamRestoreTarget(view, key, root)
		if err != nil {
			return err
		}
		targets = append(targets, trialTeamRestore{target, view})
		return nil
	}
	if bundle.manifest.Team != nil {
		if err := add(bundle); err != nil {
			return nil, err
		}
		placement.Team = targets[0].db
	} else {
		for _, archive := range bundle.teamArchives {
			view := bundle
			view.manifest.Team = &archive.manifest
			view.workspace = archive.files
			if err := add(view); err != nil {
				targets.clear()
				return nil, err
			}
		}
		for _, target := range targets {
			placement.Teams = append(placement.Teams, target.db)
		}
	}
	if len(targets) == 0 {
		return nil, errTeamConfiguration
	}
	return targets, nil
}

const trialTeamRestoreDigest = "clawmanager.io/trial-team-restore-digest"
const trialTeamIdentityMarker = ".trial-team-identity"

func (target trialTeamTarget) clear() {
	clear(target.identityKey)
	for _, value := range target.secret.Data {
		clear(value)
	}
}

func (target trialTeamTarget) kubernetesSecret(ctx context.Context, write bool) error {
	config, err := inClusterEnvironmentConfig(target.namespace)
	if err != nil {
		return errTeamResources
	}
	client, err := coreclient.NewForConfig(config)
	if err != nil {
		return errTeamResources
	}
	secrets := client.Secrets(target.secret.Namespace)
	got, err := secrets.Get(ctx, target.secret.Name, meta.GetOptions{})
	if err != nil || got.DeletionTimestamp != nil || got.Type != core.SecretTypeOpaque ||
		got.Annotations[trialMaterialOwner] != target.namespace ||
		got.Labels["team-id"] != target.secret.Labels["team-id"] || got.Labels["managed-by"] != "clawreef" {
		return errTeamResources
	}
	if write && got.Annotations[trialTeamRestoreDigest] == "" && len(got.Data) == 0 {
		got.Annotations[trialTeamRestoreDigest] = target.secret.Annotations[trialTeamRestoreDigest]
		got.Data = target.secret.Data
		if _, err := secrets.Update(ctx, got, meta.UpdateOptions{}); err != nil {
			return errTeamResources
		}
		return target.kubernetesSecret(ctx, false)
	}
	if got.Annotations[trialTeamRestoreDigest] != target.secret.Annotations[trialTeamRestoreDigest] || len(got.Data) != len(target.secret.Data) {
		return errTeamResources
	}
	for key, value := range target.secret.Data {
		if !hmac.Equal(got.Data[key], value) {
			return errTeamResources
		}
	}
	return nil
}

func (target trialTeamTarget) sharedLocation() string {
	return k8s.TeamSharedWorkspaceRelativePath(target.team.UserID, target.team.ID)
}

func (target trialTeamTarget) identityProof(ctx context.Context, root *os.Root, relative string) ([]byte, error) {
	digest := hmac.New(sha256.New, target.identityKey)
	digest.Write([]byte(relative + "\x00"))
	var entries, size int64
	limits := workspaceFileLimits
	if target.lite {
		limits = liteWorkspaceLimits
	}
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || ctx.Err() != nil {
			return errTeamResources
		}
		if name == trialTeamIdentityMarker {
			if !entry.Type().IsRegular() {
				return errTeamResources
			}
			return nil
		}
		info, err := entry.Info()
		entries++
		if err != nil || entries > limits.MaxFiles {
			return errTeamResources
		}
		if target.lite && info.Mode()&fs.ModeSymlink != 0 {
			link, err := root.Readlink(name)
			if err != nil {
				return errTeamResources
			}
			fmt.Fprintf(digest, "%q %d %q\n", name, info.Mode(), link)
			return nil
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errTeamResources
		}
		if info.IsDir() {
			fmt.Fprintf(digest, "%q %d\n", name, info.Mode())
			return nil
		}
		size += info.Size()
		if size > limits.MaxBytes {
			return errTeamResources
		}
		fmt.Fprintf(digest, "%q %d %d\n", name, info.Mode(), info.Size())
		file, err := root.Open(name)
		if err != nil {
			return errTeamResources
		}
		defer file.Close()
		observed, err := file.Stat()
		if err != nil || !os.SameFile(info, observed) || observed.Size() != info.Size() {
			return errTeamResources
		}
		if _, err := io.CopyN(digest, file, info.Size()); err != nil {
			return errTeamResources
		}
		return nil
	})
	if err != nil {
		return nil, errTeamResources
	}
	return digest.Sum(nil), nil
}

func (target trialTeamTarget) verifyMemberWorkspace(ctx context.Context, root *os.Root, relative string) error {
	memberRoot, err := openWorkspaceDirectory(root, relative)
	if err != nil {
		return err
	}
	defer memberRoot.Close()
	file, err := memberRoot.Open(trialTeamIdentityMarker)
	if err != nil {
		return errTeamResources
	}
	defer file.Close()
	recorded := make([]byte, sha256.Size)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != sha256.Size {
		return errTeamResources
	}
	if n, err := file.ReadAt(recorded, 0); err != nil || n != len(recorded) {
		return errTeamResources
	}
	proof, err := target.identityProof(ctx, memberRoot, relative)
	if err != nil || !hmac.Equal(proof, recorded) {
		return errTeamResources
	}
	return nil
}

func (target trialTeamTarget) restoreMemberWorkspace(ctx context.Context, root *os.Root, relative string, member models.TeamMember) error {
	if err := target.verifyMemberWorkspace(ctx, root, relative); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	destination, err := workspaceDestinationAt(root, ".", relative)
	if err != nil {
		return errTeamResources
	}
	defer destination.parent.Close()
	stageName := ".trial-team-" + newID()
	if err := destination.parent.Mkdir(stageName, 0700); err != nil {
		return errTeamResources
	}
	defer destination.parent.RemoveAll(stageName)
	stage, err := destination.parent.OpenRoot(stageName)
	if err != nil {
		return errTeamResources
	}
	defer stage.Close()
	leaf, err := prepareWorkspaceLeaf(destination.parent, stage, destination.nested)
	if err != nil {
		return errTeamResources
	}
	defer leaf.Close()
	if err := leaf.Chmod(".", 0755); err != nil {
		return errTeamResources
	}
	if err := services.PrepareTrialTeamMemberWorkspace(&target.team, member, leaf.Name(), target.roster); err != nil {
		return errTeamResources
	}
	proof, err := target.identityProof(ctx, leaf, relative)
	if err != nil || leaf.WriteFile(trialTeamIdentityMarker, proof, 0600) != nil ||
		syncWorkspaceStage(ctx, stage) != nil || ctx.Err() != nil {
		return errTeamResources
	}
	if err := publishWorkspaceFiles(destination.parent, stageName, destination.name); err != nil && !errors.Is(err, fs.ErrExist) {
		return errTeamResources
	}
	return target.verifyMemberWorkspace(ctx, root, relative)
}

func (target trialTeamTarget) memberWorkspaces(ctx context.Context, root *os.Root, restore bool) error {
	for _, member := range target.members {
		ws := target.db.Instances[strconv.Itoa(*member.InstanceID)].Workspace
		relative, err := filepath.Rel(target.root, ws)
		if err != nil || !validWorkspaceSelection(filepath.ToSlash(relative)) {
			return errTeamResources
		}
		relative = filepath.ToSlash(relative)
		if restore {
			err = target.restoreMemberWorkspace(ctx, root, relative, member)
		} else {
			err = target.verifyMemberWorkspace(ctx, root, relative)
		}
		if err != nil {
			return errTeamResources
		}
	}
	return nil
}

func (s *Service) restoreTeam(ctx context.Context, task *Task, bundle restoredArtifact, writer, reader *sql.DB, drill domain.DrillTarget, placement domain.Placement) error {
	key, err := s.key()
	if err != nil {
		return err
	}
	defer clear(key)
	targets, err := s.teamRestoreTargets(bundle, key, "", &placement)
	if err != nil {
		return err
	}
	defer targets.clear()
	if services.CheckTrialTeamRedis(ctx, targets[0].redis, targets[0].namespace, true) != nil {
		return errTeamRedis
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	plan, err := domain.RestoreTrial(ctx, writer, drill, bundle.snapshot, placement)
	if err == nil {
		err = domain.VerifyDrill(ctx, reader, drill, plan)
	} else if errors.Is(err, domain.ErrNotEmpty) {
		err = checkTrialRestoreResume(ctx, reader, drill, bundle.snapshot, placement)
	}
	if err != nil {
		return err
	}
	task.Stage = "restore_workspace_files"
	s.publish(*task)
	for _, target := range targets {
		if err := restoreWorkspaceAt(ctx, root, ".", target.sharedLocation(), target.artifact.manifest.Team.workspaceFileReceipt, target.artifact.workspace); err != nil {
			return err
		}
		if !target.lite {
			if err := target.memberWorkspaces(ctx, root, true); err != nil {
				return err
			}
		}
		if err := target.kubernetesSecret(ctx, true); err != nil {
			return err
		}
	}
	task.Team, task.Teams = bundle.manifest.Team, bundle.manifest.Teams
	if bundle.manifest.Lite != nil {
		task.BackupMode = "lite_site"
		return s.restoreLiteWorkspaces(ctx, task, task.BackupID, drill.Database, bundle, targets)
	}
	return nil
}

func (s *Service) checkTeamRestore(ctx context.Context, bundle restoredArtifact) error {
	key, err := s.key()
	if err != nil {
		return err
	}
	defer clear(key)
	var placement domain.Placement
	targets, err := s.teamRestoreTargets(bundle, key, "", &placement)
	if err != nil {
		return err
	}
	defer targets.clear()
	if services.CheckTrialTeamRedis(ctx, targets[0].redis, targets[0].namespace, true) != nil {
		return errTeamRedis
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	for _, target := range targets {
		if err := target.checkWorkspace(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

func (target trialTeamRestore) checkWorkspace(ctx context.Context, root *os.Root) error {
	location := target.sharedLocation()
	bundle := target.artifact
	if err := verifyWorkspaceAt(ctx, root, location, bundle.manifest.Team.workspaceFileReceipt, bundle.workspace); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dst, err := workspaceDestinationAt(root, ".", location)
	if err != nil {
		return err
	}
	defer dst.parent.Close()
	return probeWorkspacePublish(dst.parent, dst.nested)
}

func (target trialTeamTarget) verifyInitial(ctx context.Context, root *os.Root, bundle restoredArtifact) error {
	if services.CheckTrialTeamRedis(ctx, target.redis, target.namespace, true) != nil {
		return errTeamRedis
	}
	if err := target.kubernetesSecret(ctx, false); err != nil {
		return err
	}
	if err := verifyWorkspaceAt(ctx, root, target.sharedLocation(), bundle.manifest.Team.workspaceFileReceipt, bundle.workspace); err != nil {
		return err
	}
	return target.memberWorkspaces(ctx, root, false)
}

// Distinct from instance packages, the Team proof names the whole shared root.
func (target trialTeamTarget) proofPath() string {
	return target.root + "\x00team:" + path.Clean(target.sharedLocation()) + "\x00" + target.db.SharedClaim + "\x00" + hex.EncodeToString(target.identityKey)
}
