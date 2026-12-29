package systembackuptrial

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

const trialEnvironmentRevision = "clawmanager.io/trial-environment-revision"

var trialImage = regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]{0,254}@sha256:[a-f0-9]{64}$`)
var trialJobUID = regexp.MustCompile(`^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

type trialEnvironment struct {
	DeferredTarget bool                     `json:"deferred_target,omitempty"`
	Revision       string                   `json:"revision"`
	Side           string                   `json:"side"`
	Source         trialPlacement           `json:"source"`
	Target         trialPlacement           `json:"target"`
	Job            *trialJob                `json:"prepare_job,omitempty"`
	Contents       []trialInstancePlacement `json:"instance_contents,omitempty"`
}

type trialPlacement struct {
	OffsiteEndpoint        string                  `json:"offsite_endpoint,omitempty"`
	OffsiteSecret          string                  `json:"offsite_secret,omitempty"`
	ScheduleWorkspaceClaim string                  `json:"schedule_workspace_claim,omitempty"`
	ScheduleWorkspaceUID   string                  `json:"schedule_workspace_uid,omitempty"`
	LiteSiteSnapshotUID    string                  `json:"lite_site_snapshot_uid,omitempty"`
	Cluster                string                  `json:"cluster"`
	Namespace              string                  `json:"namespace"`
	Image                  string                  `json:"image"`
	ServiceAccount         string                  `json:"service_account"`
	ArtifactClaim          string                  `json:"artifact_claim"`
	ArtifactStorageClass   string                  `json:"artifact_storage_class,omitempty"`
	WorkspaceClaim         string                  `json:"workspace_claim,omitempty"`
	WorkspaceStorageClass  string                  `json:"workspace_storage_class,omitempty"`
	InstanceStorageClass   string                  `json:"instance_storage_class,omitempty"`
	KeySecret              string                  `json:"key_secret"`
	SourceReadSecret       string                  `json:"source_read_secret,omitempty"`
	RestoreWriteSecret     string                  `json:"restore_write_secret,omitempty"`
	RestoreReadSecret      string                  `json:"restore_read_secret,omitempty"`
	RuntimeSecret          string                  `json:"runtime_secret,omitempty"`
	RuntimeActivation      *trialRuntimeDeployment `json:"runtime_activation,omitempty"`
	HermesHistory          *trialHermesPlacement   `json:"hermes_history,omitempty"`
	NativeHistory          *trialNativePlacement   `json:"native_history,omitempty"`
	WorkspaceFiles         *workspaceSource        `json:"workspace_files,omitempty"`
	TeamBackup             *teamBackupSource       `json:"team_backup,omitempty"`
	TeamBackups            []teamBackupSource      `json:"team_backups,omitempty"`
	AIGatewayBackup        bool                    `json:"ai_gateway_backup,omitempty"`
	SkillHubBackup         bool                    `json:"skill_hub_backup,omitempty"`
	ResourcesBackup        bool                    `json:"resources_backup,omitempty"`
	OpenClawConfigBackup   bool                    `json:"openclaw_config_backup,omitempty"`
	SiteSettingsBackup     bool                    `json:"site_settings_backup,omitempty"`
	SkillHubClaim          string                  `json:"skill_hub_claim,omitempty"`
	TeamRedisSecret        string                  `json:"team_redis_secret,omitempty"`
	TeamManagerService     string                  `json:"team_manager_service,omitempty"`
}

type trialHermesPlacement struct {
	historySourceBinding
	Image           string `json:"image"`
	ScriptConfigMap string `json:"script_configmap"`
	RunAsUser       int    `json:"run_as_user"`
	ProSourceClaim  string `json:"pro_source_claim,omitempty"`
}

type trialNativePlacement struct {
	Runtime           string `json:"runtime"`
	SourceProjectRoot string `json:"source_project_root"`
	TargetProjectRoot string `json:"target_project_root"`
	trialHermesPlacement
}

type trialJob struct {
	Name string    `json:"name"`
	UID  types.UID `json:"uid"`
}

type trialEnvironmentStatus struct {
	Profile *trialEnvironment `json:"profile,omitempty"`
	State   string            `json:"state"`
}

// A deferred source has no destination authority. A later recovery profile
// must still meet all the normal target and isolation requirements.
func (p trialEnvironment) sourceOnly() bool {
	return p.DeferredTarget && p.Side == "source"
}

func (p trialEnvironment) validDestination() bool {
	if p.sourceOnly() {
		return reflect.DeepEqual(p.Target, trialPlacement{})
	}
	return p.Target.valid() && strings.HasPrefix(p.Target.Namespace, "cm-drill-") &&
		(p.Source.Cluster != p.Target.Cluster || p.Source.Namespace != p.Target.Namespace) &&
		p.Target.validRuntimeActivation() && p.Target.SourceReadSecret == "" &&
		p.Target.RestoreReadSecret != "" && p.Target.RestoreWriteSecret != "" &&
		p.Target.RestoreReadSecret != p.Target.RestoreWriteSecret && p.Target.InstanceStorageClass != "" &&
		p.Target.RuntimeSecret != p.Target.RestoreWriteSecret && p.Target.RuntimeSecret != p.Target.RestoreReadSecret
}

func (p trialEnvironment) local() trialPlacement {
	if p.Side == "source" {
		return p.Source
	}
	return p.Target
}

func (p trialPlacement) valid() bool {
	if len(validation.IsDNS1123Subdomain(p.Cluster)) != 0 || len(validation.IsDNS1123Label(p.Namespace)) != 0 || !trialImage.MatchString(p.Image) {
		return false
	}
	for _, required := range []string{p.ServiceAccount, p.ArtifactClaim, p.KeySecret} {
		if len(validation.IsDNS1123Subdomain(required)) != 0 {
			return false
		}
	}
	for _, optional := range []string{p.ArtifactStorageClass, p.WorkspaceClaim, p.ScheduleWorkspaceClaim, p.WorkspaceStorageClass, p.InstanceStorageClass,
		p.OffsiteSecret, p.SourceReadSecret, p.RestoreWriteSecret, p.RestoreReadSecret, p.RuntimeSecret, p.TeamRedisSecret} {
		if optional != "" && len(validation.IsDNS1123Subdomain(optional)) != 0 {
			return false
		}
	}
	return p.WorkspaceClaim != "" || p.WorkspaceStorageClass == ""
}

func (p trialPlacement) validHermesSource() bool {
	return p.HermesHistory == nil || p.validHistorySource(*p.HermesHistory)
}

func (p trialPlacement) validNativeSource() bool {
	h := p.NativeHistory
	return h == nil || (p.HermesHistory == nil && supportedNativeHistory(h.Runtime) && p.validHistorySource(h.trialHermesPlacement) &&
		validNativeProjectRoot(h.SourceProjectRoot) && validNativeProjectRoot(h.TargetProjectRoot))
}

func (p trialPlacement) validHistorySource(h trialHermesPlacement) bool {
	return p.WorkspaceClaim != "" && p.WorkspaceClaim != p.ArtifactClaim && h.UserID > 0 && h.InstanceID > 0 &&
		h.RunAsUser > 0 && trialImage.MatchString(h.Image) && len(validation.IsDNS1123Subdomain(h.ScriptConfigMap)) == 0
}

func (s *Service) environmentProfile() (trialEnvironment, error) {
	if s.instanceProfile != nil {
		return *s.instanceProfile, nil
	}
	var p trialEnvironment
	raw, err := readSetting(s.value("ENVIRONMENT_PROFILE_FILE"), 1<<20)
	if err != nil {
		return p, err
	}
	defer clear(raw)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&p) != nil || decoder.Decode(new(any)) != io.EOF || !p.Source.valid() || !p.validDestination() ||
		(p.DeferredTarget && (len(p.Contents) != 0 || p.Source.NativeHistory != nil || p.Source.HermesHistory != nil || p.Source.WorkspaceFiles != nil)) ||
		!p.Source.validHermesSource() || !p.Source.validNativeSource() || p.Target.HermesHistory != nil || p.Target.NativeHistory != nil ||
		!p.validProWorkspace() || !p.validInstancePlacements() || !p.validTeamBackup() || !p.validLiteSite() || p.Target.AIGatewayBackup ||
		p.Target.ResourcesBackup || p.Target.OpenClawConfigBackup || p.Target.SiteSettingsBackup ||
		(p.Source.OpenClawConfigBackup && !p.Source.SkillHubBackup) ||
		(p.Source.SiteSettingsBackup && !p.Source.ResourcesBackup) || !p.validSkillHubBackup() ||
		(p.Source.NativeHistory != nil && (p.Target.WorkspaceClaim == "" || p.Target.WorkspaceClaim == p.Target.ArtifactClaim)) ||
		p.Target.WorkspaceFiles != nil || (p.Source.WorkspaceFiles != nil && !p.Source.WorkspaceFiles.valid(p.Source)) ||
		len(validation.IsDNS1123Label(p.Revision)) != 0 || (p.Side != "source" && p.Side != "target") ||
		p.Source.SourceReadSecret == "" || p.Source.RestoreReadSecret != "" || p.Source.RestoreWriteSecret != "" || p.Source.RuntimeSecret != "" ||
		p.Source.RuntimeActivation != nil || p.Target.OffsiteSecret != "" || p.Target.OffsiteEndpoint != "" ||
		(p.Source.OffsiteEndpoint != "" && (p.Source.ServiceAccount == "default" || p.Source.OffsiteSecret == "" || !validOffsiteEndpoint(p.Source.OffsiteEndpoint))) ||
		(p.Source.OffsiteSecret != "" && (p.Source.OffsiteSecret == p.Source.KeySecret || p.Source.OffsiteSecret == p.Source.SourceReadSecret)) {
		return trialEnvironment{}, errConfig
	}
	if p.Side == "target" && (p.Target.Namespace != s.value("RESTORE_NAMESPACE") ||
		p.Target.InstanceStorageClass != s.value("RESTORE_STORAGE_CLASS")) {
		return trialEnvironment{}, errConfig
	}
	if p.Job != nil && (len(validation.IsDNS1123Label(p.Job.Name)) != 0 || !trialJobUID.MatchString(string(p.Job.UID))) {
		return trialEnvironment{}, errConfig
	}
	return p, nil
}

type environmentJobs interface {
	Get(context.Context, string, meta.GetOptions) (*batch.Job, error)
	Patch(context.Context, string, types.PatchType, []byte, meta.PatchOptions, ...string) (*batch.Job, error)
}

func inClusterEnvironmentJobs(namespace string) (environmentJobs, error) {
	config, err := inClusterEnvironmentConfig(namespace)
	if err != nil {
		return nil, err
	}
	client, err := batchclient.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return client.Jobs(namespace), nil
}

func inClusterEnvironmentConfig(namespace string) (*rest.Config, error) {
	local, err := readSetting("/var/run/secrets/kubernetes.io/serviceaccount/namespace", 128)
	if err != nil || strings.TrimSpace(string(local)) != namespace {
		return nil, errConfig
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	config.Timeout = 5 * time.Second
	return config, nil
}

func (p trialEnvironment) jobState(job *batch.Job) string {
	if job == nil || job.Name != p.Job.Name || job.UID != p.Job.UID || job.Namespace != p.local().Namespace ||
		job.ResourceVersion == "" || job.Annotations[trialEnvironmentRevision] != p.Revision || job.DeletionTimestamp != nil {
		return "unavailable"
	}
	for _, condition := range job.Status.Conditions {
		if condition.Status != "True" {
			continue
		}
		switch condition.Type {
		case batch.JobFailed:
			return "failed"
		case batch.JobComplete:
			return "prepared"
		}
	}
	if job.Spec.Suspend != nil && *job.Spec.Suspend {
		return "waiting"
	}
	return "running"
}

func (s *Service) environment(ctx context.Context, prepare bool) trialEnvironmentStatus {
	if s.value("ENVIRONMENT_PROFILE_FILE") == "" {
		return trialEnvironmentStatus{State: "unregistered"}
	}
	p, err := s.environmentProfile()
	if err != nil {
		return trialEnvironmentStatus{State: "invalid"}
	}
	result := trialEnvironmentStatus{Profile: &p, State: "registered"}
	if p.Job == nil {
		return result
	}
	result.State = "unavailable"
	openJobs := s.environmentJobs
	if openJobs == nil {
		openJobs = inClusterEnvironmentJobs
	}
	jobs, err := openJobs(p.local().Namespace)
	if err != nil {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	job, err := jobs.Get(ctx, p.Job.Name, meta.GetOptions{})
	if err != nil {
		return result
	}
	result.State = p.jobState(job)
	if !prepare || result.State != "waiting" {
		return result
	}
	updated, err := resumeTrialJob(ctx, jobs, job)
	if err != nil {
		// An overlapping click or a lost response may have already started the Job.
		updated, err = jobs.Get(ctx, p.Job.Name, meta.GetOptions{})
		if err != nil || p.jobState(updated) == "waiting" {
			return trialEnvironmentStatus{Profile: &p, State: "unavailable"}
		}
	}
	result.State = p.jobState(updated)
	return result
}

func (e trialEnvironmentStatus) missing(side string) string {
	if e.State == "unregistered" {
		return ""
	}
	if e.Profile != nil && e.Profile.Side != side {
		return "trial_environment_" + side
	}
	if e.State != "registered" && e.State != "prepared" {
		return "trial_environment_preparation"
	}
	return ""
}

func (s *Service) handlePrepareEnvironment(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if c.Request.ContentLength != 0 || len(c.Request.URL.RawQuery) != 0 {
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_trial_preparation"})
		return
	}
	s.mu.Lock()
	if s.checking || (s.task != nil && s.task.Status == "running") {
		s.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"code": "trial_task_running"})
		return
	}
	s.checking = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.checking = false
		s.mu.Unlock()
	}()
	result := s.environment(c.Request.Context(), true)
	c.JSON(http.StatusOK, result)
}

func resumeTrialJob(ctx context.Context, jobs environmentJobs, job *batch.Job) (*batch.Job, error) {
	patch, _ := json.Marshal([]struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}{
		{"test", "/metadata/uid", job.UID},
		{"test", "/metadata/resourceVersion", job.ResourceVersion},
		{"test", "/spec/suspend", true},
		{"replace", "/spec/suspend", false},
	})
	return jobs.Patch(ctx, job.Name, types.JSONPatchType, patch, meta.PatchOptions{})
}
