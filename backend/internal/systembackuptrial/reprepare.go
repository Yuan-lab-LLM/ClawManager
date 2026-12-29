package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

type reprepareStatus struct {
	Counts map[string]int `json:"counts,omitempty"`
	State  string         `json:"state"`
	Run    string         `json:"restore_run_id"`
	Backup string         `json:"backup_id"`
	JobUID string         `json:"job_uid,omitempty"`
}

type reprepareConfirmation struct {
	Run     string `json:"restore_run_id"`
	JobUID  string `json:"job_uid"`
	Archive bool   `json:"archive_current"`
}

// These routes are registered only in the already admitted business process.
// Never expose the ordinary (destructive) reset handler to that process.
func (s *Service) registerReprepare(admin *gin.RouterGroup, backup string, idle func(context.Context) error) {
	handle := func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var confirm *reprepareConfirmation
		if c.Request.Method == http.MethodPost {
			confirm = new(reprepareConfirmation)
			decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
			decoder.DisallowUnknownFields()
			if decoder.Decode(confirm) != nil || decoder.Decode(new(any)) != io.EOF || !confirm.Archive ||
				!ciphertextDigest.MatchString(confirm.Run) || !trialJobUID.MatchString(confirm.JobUID) {
				c.AbortWithStatus(http.StatusBadRequest)
				return
			}
			if confirm.Run != s.runtimeResultID || confirm.JobUID != s.value("REPREPARE_JOB_UID") {
				c.AbortWithStatus(http.StatusConflict)
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		defer cancel()
		result := s.reprepare(ctx, backup, confirm, idle)
		code := http.StatusOK
		if confirm != nil {
			code = http.StatusConflict
			if result.State == "running" || result.State == "handoff" {
				code = http.StatusAccepted
			}
		}
		c.JSON(code, gin.H{"runtime_admitted": true, "reprepare": result})
	}
	admin.GET("/readiness", handle)
	admin.POST("/environment/reprepare", handle)
}

func (s *Service) checkReprepareIdle(ctx context.Context) error {
	if s.db == nil {
		return errConfig
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return errConfig
	}
	defer tx.Rollback()
	var proof []byte
	var name, uuid string
	if tx.QueryRowContext(ctx, "SELECT DATABASE(), @@server_uuid, proof FROM trial_runtime_admission WHERE id=1").Scan(&name, &uuid, &proof) != nil ||
		!strings.HasPrefix(name, "cm_drill_trial_") || name != s.env("DB_NAME") || uuid != s.value("RESTORE_UUID") ||
		len(proof) != 32 || runtimeResultID(proof, s.env(runtimeActivationHash)) != s.runtimeResultID {
		return errRuntimeAdmission
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	if ok, err := readRuntimeAdmissionFile(root, proof); err != nil || !ok || checkTrialResetComplete(root) != nil {
		return errRuntimeAdmission
	}
	return domain.CheckReprepareIdle(ctx, tx)
}

// The platform provisions the archive Job independently of CM. Pin its UID and
// immutable pod template to one activation, never accept a Job name from HTTP.
func (s *Service) reprepare(ctx context.Context, backup string, confirm *reprepareConfirmation, idle func(context.Context) error) reprepareStatus {
	result := reprepareStatus{Run: s.runtimeResultID, Backup: backup, State: "unavailable"}
	// These are totals from the admitted snapshot, not live site counts.
	for _, name := range []string{"users", "instances"} {
		if count, ok := s.runtimeCounts[name]; ok {
			if result.Counts == nil {
				result.Counts = make(map[string]int)
			}
			result.Counts[name] = count
		}
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "target" || p.Target.RuntimeActivation == nil || p.Source.LiteSiteSnapshotUID == "" ||
		s.value("RESTORE_ISOLATED") != "true" || s.value("RUNTIME_BACKUP_ID") != backup ||
		!taskID.MatchString(backup) || !ciphertextDigest.MatchString(result.Run) {
		return result
	}
	name, uid := s.value("REPREPARE_JOB_NAME"), s.value("REPREPARE_JOB_UID")
	if name == "" && uid == "" {
		result.State = "unregistered"
		return result
	}
	if len(validation.IsDNS1123Label(name)) != 0 || !trialJobUID.MatchString(uid) ||
		(p.Job != nil && (name == p.Job.Name || uid == string(p.Job.UID))) {
		return result
	}
	open := s.environmentJobs
	if open == nil {
		open = inClusterEnvironmentJobs
	}
	jobs, err := open(p.Target.Namespace)
	if err != nil {
		return result
	}
	binding := trialJob{Name: name, UID: types.UID(uid)}
	job, err := jobs.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return result
	}
	result.State = p.reprepareState(job, binding, result)
	if result.State != "ready" {
		return result
	}
	if err := idle(ctx); err != nil {
		result.State = "unavailable"
		if errors.Is(err, domain.ErrLiteSiteNotStopped) {
			result.State = "busy"
		}
		return result
	}
	result.JobUID = uid
	if confirm == nil {
		return result
	}
	if confirm.Run != result.Run || confirm.JobUID != uid || !confirm.Archive {
		result.State = "unavailable"
		return result
	}
	updated, err := resumeTrialJob(ctx, jobs, job)
	if err != nil {
		// The API server may have applied the patch before the response was lost.
		updated, err = jobs.Get(ctx, name, meta.GetOptions{})
	}
	result.State = "unavailable"
	if err == nil {
		if state := p.reprepareState(updated, binding, result); state != "ready" {
			result.State = state
		}
	}
	return result
}

func (p trialEnvironment) reprepareState(job *batch.Job, binding trialJob, result reprepareStatus) string {
	return p.boundJobState(job, binding, result, "archive-and-reprepare")
}

func (p trialEnvironment) boundJobState(job *batch.Job, binding trialJob, result reprepareStatus, operation string) string {
	if job == nil || job.Name != binding.Name || job.UID != binding.UID || job.Namespace != p.Target.Namespace ||
		job.DeletionTimestamp != nil || job.ResourceVersion == "" || job.Spec.Suspend == nil ||
		job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 ||
		(job.Spec.Parallelism != nil && *job.Spec.Parallelism != 1) || (job.Spec.Completions != nil && *job.Spec.Completions != 1) ||
		job.Spec.Template.Spec.RestartPolicy != core.RestartPolicyNever {
		return "unavailable"
	}
	a := job.Spec.Template.Annotations
	if a[trialEnvironmentRevision] != p.Revision || a["clawmanager.io/trial-operation"] != operation ||
		a["clawmanager.io/trial-restore-run"] != result.Run || a["clawmanager.io/trial-backup"] != result.Backup ||
		a["clawmanager.io/trial-deployment-uid"] != string(p.Target.RuntimeActivation.UID) {
		return "unavailable"
	}
	for _, c := range job.Status.Conditions {
		if c.Status != core.ConditionTrue {
			continue
		}
		switch c.Type {
		case batch.JobFailed, batch.JobFailureTarget:
			return "failed"
		case batch.JobComplete:
			return "handoff"
		}
	}
	if !*job.Spec.Suspend {
		return "running"
	}
	if job.Status.StartTime != nil || job.Status.Active != 0 || job.Status.Succeeded != 0 || job.Status.Failed != 0 ||
		job.Status.Terminating != nil && *job.Status.Terminating != 0 {
		return "unavailable"
	}
	return "ready"
}
