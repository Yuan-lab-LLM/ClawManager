package systembackuptrial

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The platform pins one reviewed, suspended Job. CM cannot choose a database,
// volume, worker image or command. It can only release that exact Job once.
type cleanupRegistration struct {
	Revision string   `json:"revision"`
	Run      string   `json:"restore_run_id"`
	Backup   string   `json:"backup_id"`
	Digest   string   `json:"ciphertext_sha256"`
	Archived int64    `json:"archived_ms"`
	Job      trialJob `json:"job"`
}

type cleanupReview struct {
	archiveSnapshot
	Hold  string `json:"cleanup_hold,omitempty"`
	Token string `json:"cleanup_token,omitempty"`
}

type cleanupStatus struct {
	Run   string `json:"restore_run_id,omitempty"`
	UID   string `json:"job_uid,omitempty"`
	State string `json:"state"`
}

func (s *Service) cleanupRegistration(p trialEnvironment) (cleanupRegistration, error) {
	var r cleanupRegistration
	if p.Side != "target" || p.Target.RuntimeActivation == nil || s.value("RUNTIME_BACKUP_ID") != "" || s.value("RESTORE_ISOLATED") != "true" ||
		json.Unmarshal([]byte(s.value("ARCHIVE_CLEANUP")), &r) != nil || r.Revision != p.Revision || r.Archived <= 0 ||
		!ciphertextDigest.MatchString(r.Run) || !ciphertextDigest.MatchString(r.Digest) || !taskID.MatchString(r.Backup) ||
		!trialJobUID.MatchString(string(r.Job.UID)) || len(validation.IsDNS1123Label(r.Job.Name)) != 0 ||
		p.Job != nil && (p.Job.Name == r.Job.Name || p.Job.UID == r.Job.UID) {
		return r, errConfig
	}
	if s.value("ARCHIVE_RESUME") != "" {
		other, ok := s.registeredResume(p)
		if !ok || other.Run == r.Run || other.Apply.Name == r.Job.Name || other.Check.Name == r.Job.Name || other.Apply.UID == r.Job.UID || other.Check.UID == r.Job.UID {
			return r, errConfig
		}
	}
	return r, nil
}

func (r cleanupRegistration) state(p trialEnvironment, job *batch.Job) string {
	if job == nil {
		return "unavailable"
	}
	pod := job.Spec.Template.Spec
	annotations := job.Spec.Template.Annotations
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 || !trialImage.MatchString(pod.Containers[0].Image) ||
		job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds <= 0 ||
		annotations["clawmanager.io/trial-digest"] != r.Digest || annotations["clawmanager.io/trial-archived-ms"] != strconv.FormatInt(r.Archived, 10) {
		return "unavailable"
	}
	confirm := 0
	for _, v := range pod.Containers[0].Env {
		if v.Name == "SYSTEM_BACKUP_TRIAL_CONFIRM_CLEANUP_RUN" {
			if v.Value != r.Run || v.ValueFrom != nil {
				return "unavailable"
			}
			confirm++
		}
	}
	if confirm != 1 {
		return "unavailable"
	}
	state := p.boundJobState(job, r.Job, reprepareStatus{Run: r.Run, Backup: r.Backup}, "cleanup-archive")
	if state == "handoff" {
		return "complete"
	}
	return state
}

func (s *Service) cleanupJob(ctx context.Context, p trialEnvironment) (cleanupStatus, environmentJobs, *batch.Job) {
	if s.value("ARCHIVE_CLEANUP") == "" {
		return cleanupStatus{State: "unregistered"}, nil, nil
	}
	status := cleanupStatus{State: "unavailable"}
	r, err := s.cleanupRegistration(p)
	if err != nil {
		return status, nil, nil
	}
	status.Run, status.UID = r.Run, string(r.Job.UID)
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	jobs, err := s.resumeJobs(p.Target.Namespace)
	if err != nil {
		return status, nil, nil
	}
	job, err := jobs.Get(ctx, r.Job.Name, meta.GetOptions{})
	if err != nil {
		return status, nil, nil
	}
	status.State = r.state(p, job)
	return status, jobs, job
}

func (s *Service) cleanupIdle(ctx context.Context, p trialEnvironment) bool {
	status, _, _ := s.cleanupJob(ctx, p)
	return status.State == "ready" || status.State == "unregistered" || status.State == "complete"
}

// The list and the execution path use the same eligibility rules. A stale
// page cannot authorize a different archive, import, job or management site.
func (s *Service) cleanupReviews(p trialEnvironment, index archiveInventory, status cleanupStatus) []cleanupReview {
	resume, ok := s.registeredResume(p)
	binding, _ := s.cleanupRegistration(p)
	snapshot, _ := json.Marshal([]any{retryFingerprint(p), index, status, s.value("ARCHIVE_RESUME"), binding})
	version := sourceMaterialSHA256(snapshot)
	reviews := make([]cleanupReview, 0, len(index.Items))
	for _, a := range index.Items {
		item := cleanupReview{archiveSnapshot: a}
		switch {
		case s.value("ARCHIVE_RESUME") != "" && !ok:
			item.Hold = "registration"
		case ok && resume.Run == a.Run:
			item.Hold = "reserved"
		case a.Archived >= index.Items[0].Archived:
			item.Hold = "latest"
		case a.Digest == "":
			item.Hold = "missing"
		case a.Pending:
			item.Hold = "pending"
		case status.State == "unavailable":
			item.Hold = "registration"
		case status.Run == a.Run && (a.Archived != binding.Archived || a.Backup != binding.Backup || a.Digest != binding.Digest):
			item.Hold = "registration"
		case status.Run == a.Run && status.State != "ready":
			item.Hold = "submitted"
		default:
			item.Token = sourceMaterialSHA256([]byte(version + a.Run))
		}
		reviews = append(reviews, item)
	}
	return reviews
}

func (s *Service) submitCleanup(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, err := s.environmentProfile()
	reg, bindingErr := s.cleanupRegistration(p)
	if err != nil || bindingErr != nil || reg.Run != c.Param("id") {
		c.AbortWithStatus(404)
		return
	}
	if e := requestAudit(c); e != nil {
		e.Object = reg.Backup
	}
	var in struct {
		Confirm bool   `json:"confirm_deletion"`
		Token   string `json:"token"`
		UID     string `json:"job_uid"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !in.Confirm || !ciphertextDigest.MatchString(in.Token) || in.UID != string(reg.Job.UID) {
		c.AbortWithStatus(400)
		return
	}
	if !s.resumeMu.TryLock() {
		c.AbortWithStatus(409)
		return
	}
	defer s.resumeMu.Unlock()
	s.mu.Lock()
	busy := s.checking || s.task != nil && s.task.Status == "running"
	s.mu.Unlock()
	if busy || s.runtimeAdmitted(p) || s.checkTrialTargetReset(p) != nil {
		c.AbortWithStatus(409)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), p.deliveryDeadline())
	defer cancel()
	allowed := func(status cleanupStatus) bool {
		if status.State != "ready" || status.UID != in.UID || status.Run != reg.Run {
			return false
		}
		index, err := s.readArchiveIndex(p)
		if err != nil {
			return false
		}
		for _, a := range s.cleanupReviews(p, index, status) {
			if a.Run == reg.Run {
				return a.Token == in.Token
			}
		}
		return false
	}
	status, _, _ := s.cleanupJob(ctx, p)
	if !allowed(status) {
		c.AbortWithStatus(409)
		return
	}
	root, err := s.readerRoot()
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	defer root.Close()
	original := inspectImport(root, p, reg.Backup)
	if original.Digest != reg.Digest || original.check(ctx, root) != nil || inspectImport(root, p, reg.Backup).Revision != original.Revision {
		c.AbortWithStatusJSON(409, gin.H{"code": "archive_copy_changed"})
		return
	}
	if !s.checkResumeIdle(c, p) {
		return
	}
	status, jobs, job := s.cleanupJob(ctx, p)
	if !allowed(status) || ctx.Err() != nil {
		c.AbortWithStatus(409)
		return
	}
	updated, err := resumeTrialJob(ctx, jobs, job)
	if err != nil {
		updated, err = jobs.Get(ctx, reg.Job.Name, meta.GetOptions{})
	}
	status.State = reg.state(p, updated)
	if err != nil || (status.State != "running" && status.State != "complete") {
		c.AbortWithStatus(503)
		return
	}
	c.JSON(http.StatusAccepted, status)
}
