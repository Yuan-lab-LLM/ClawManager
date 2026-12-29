package systembackuptrial

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Only the platform selects the two single-use Jobs. The browser can confirm
// their identities, but cannot supply a job name, PVC or database.
type resumeRegistration struct {
	Revision string   `json:"revision"`
	Run      string   `json:"restore_run_id"`
	Backup   string   `json:"backup_id"`
	Digest   string   `json:"ciphertext_sha256"`
	Check    trialJob `json:"check"`
	Apply    trialJob `json:"apply"`
}

type resumeConfirmation struct {
	Check   string `json:"check_uid"`
	Apply   string `json:"apply_uid"`
	Confirm bool   `json:"confirm"`
}

func (s *Service) registeredResume(p trialEnvironment) (resumeRegistration, bool) {
	var reg resumeRegistration
	if json.Unmarshal([]byte(s.value("ARCHIVE_RESUME")), &reg) != nil || p.Side != "target" || p.Target.RuntimeActivation == nil ||
		p.Source.LiteSiteSnapshotUID == "" || p.Revision != reg.Revision || s.value("RESTORE_ISOLATED") != "true" || s.value("RUNTIME_BACKUP_ID") != "" ||
		!taskID.MatchString(reg.Backup) || !ciphertextDigest.MatchString(reg.Run) || !ciphertextDigest.MatchString(reg.Digest) ||
		reg.Check.Name == reg.Apply.Name || reg.Check.UID == reg.Apply.UID {
		return reg, false
	}
	for _, j := range []trialJob{reg.Check, reg.Apply} {
		if len(validation.IsDNS1123Label(j.Name)) > 0 || !trialJobUID.MatchString(string(j.UID)) ||
			p.Job != nil && (j.Name == p.Job.Name || j.UID == p.Job.UID) {
			return reg, false
		}
	}
	return reg, true
}

func (reg resumeRegistration) state(p trialEnvironment, job *batch.Job, binding trialJob, op string) string {
	if job == nil || job.Spec.Template.Annotations["clawmanager.io/trial-digest"] != reg.Digest {
		return "unavailable"
	}
	pod := job.Spec.Template.Spec
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 {
		return "unavailable"
	}
	mode, run, confirm := "", "", ""
	for _, e := range pod.Containers[0].Env {
		switch e.Name {
		case "ROTATION_MODE":
			mode = e.Value
		case "SYSTEM_BACKUP_TRIAL_ARCHIVE_RUN":
			run = e.Value
		case "SYSTEM_BACKUP_TRIAL_CONFIRM_ARCHIVE_RUN":
			confirm = e.Value
		}
	}
	if mode != op || run != reg.Run || op == "resume-apply" && confirm != reg.Run {
		return "unavailable"
	}
	return p.boundJobState(job, binding, reprepareStatus{Run: reg.Run, Backup: reg.Backup}, op)
}

func (s *Service) resumeJobs(namespace string) (environmentJobs, error) {
	open := s.environmentJobs
	if open == nil {
		open = inClusterEnvironmentJobs
	}
	return open(namespace)
}

// Serialize submission with other writes, including a request already inside
// an import handler. Read the live Job after restarts and lost responses.
func (s *Service) guardResume(c *gin.Context) {
	if c.Request.Method == http.MethodGet || s.value("ARCHIVE_RESUME") == "" && s.value("ARCHIVE_CLEANUP") == "" {
		return
	}
	if !s.resumeMu.TryRLock() {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	defer s.resumeMu.RUnlock()
	p, err := s.environmentProfile()
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if !s.cleanupIdle(c.Request.Context(), p) {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	if s.checkResumeIdle(c, p) {
		c.Next()
	}
}

func (s *Service) checkResumeIdle(c *gin.Context, p trialEnvironment) bool {
	reg, ok := s.registeredResume(p)
	if ok {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
		defer cancel()
		jobs, err := s.resumeJobs(p.Target.Namespace)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return false
		}
		for _, j := range []struct {
			binding trialJob
			op      string
		}{{reg.Apply, "resume-apply"}, {reg.Check, "resume-check"}} {
			job, err := jobs.Get(ctx, j.binding.Name, meta.GetOptions{})
			state := reg.state(p, job, j.binding, j.op)
			if err != nil || state == "unavailable" {
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return false
			}
			if state == "running" || j.op == "resume-apply" && state != "ready" {
				c.AbortWithStatus(http.StatusConflict)
				return false
			}
		}
	}
	return true
}

func (s *Service) archiveAction(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		p, err := s.environmentProfile()
		reg, ok := s.registeredResume(p)
		if err != nil || !ok || c.Param("id") != reg.Run {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		if event := requestAudit(c); event != nil {
			event.Object = reg.Backup
		}
		if action != "" {
			var confirm resumeConfirmation
			dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
			dec.DisallowUnknownFields()
			if dec.Decode(&confirm) != nil || dec.Decode(new(any)) != io.EOF || confirm.Confirm != (action == "resume-apply") ||
				confirm.Check != string(reg.Check.UID) || confirm.Apply != string(reg.Apply.UID) {
				c.AbortWithStatus(http.StatusBadRequest)
				return
			}
			if !s.resumeMu.TryLock() {
				c.AbortWithStatus(http.StatusConflict)
				return
			}
			defer s.resumeMu.Unlock()
			s.mu.Lock()
			busy := s.checking || s.task != nil && s.task.Status == "running"
			s.mu.Unlock()
			if busy || !s.cleanupIdle(c.Request.Context(), p) {
				c.AbortWithStatus(http.StatusConflict)
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
		defer cancel()
		jobs, err := s.resumeJobs(p.Target.Namespace)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		check, e1 := jobs.Get(ctx, reg.Check.Name, meta.GetOptions{})
		apply, e2 := jobs.Get(ctx, reg.Apply.Name, meta.GetOptions{})
		a, b := reg.state(p, check, reg.Check, "resume-check"), reg.state(p, apply, reg.Apply, "resume-apply")
		if e1 != nil || e2 != nil || a == "unavailable" || b == "unavailable" {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		state := "blocked"
		switch {
		case b == "failed":
			state = "failed"
		case b == "handoff":
			state = "complete"
		case b == "running":
			state = "switching"
		case a == "running":
			state = "checking"
		case a == "failed":
			state = "check_failed"
		default:
			index, err := s.readArchiveIndex(p)
			if err == nil {
				for _, item := range index.Items {
					if item.Run == reg.Run && item.Backup == reg.Backup && item.Digest == reg.Digest {
						state = "pending"
						if a == "handoff" {
							state = "ready"
						}
					}
				}
			}
		}
		code := http.StatusOK
		if action != "" {
			job, binding, next := check, reg.Check, "checking"
			if action == "resume-apply" {
				job, binding, next = apply, reg.Apply, "switching"
			}
			if action == "resume-check" && state != "pending" || action == "resume-apply" && state != "ready" {
				c.AbortWithStatus(http.StatusConflict)
				return
			}
			updated, err := resumeTrialJob(ctx, jobs, job)
			if err != nil {
				updated, err = jobs.Get(ctx, binding.Name, meta.GetOptions{})
			}
			if err != nil || reg.state(p, updated, binding, action) != "running" {
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return
			}
			state, code = next, http.StatusAccepted
		}
		stage := ""
		switch state {
		case "checking", "check_failed":
			stage = observedStage(check)
		case "switching", "failed":
			stage = observedStage(apply)
		}
		c.JSON(code, gin.H{"stage": stage, "state": state, "restore_run_id": reg.Run, "check_uid": reg.Check.UID, "apply_uid": reg.Apply.UID})
	}
}
