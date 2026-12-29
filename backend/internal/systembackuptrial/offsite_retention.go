package systembackuptrial

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/minio/minio-go/v7"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const offsiteRetentionKey = "clawmanager.io/trial-offsite-retention"

type remotePolicy struct {
	Keep      int  `json:"keep"`
	Days      int  `json:"days"`
	Automatic bool `json:"automatic"`
}

func (r remotePolicy) valid() bool {
	return r.Keep >= 1 && r.Keep <= 365 && r.Days >= 1 && r.Days <= 3650
}

func (st storageSettings) remotePolicy() (remotePolicy, error) {
	if st.secret == nil || st.config.Bucket == "" {
		return remotePolicy{}, errConfig
	}
	raw := st.secret.Annotations[offsiteRetentionKey]
	if raw == "" {
		return remotePolicy{Keep: 7, Days: 30}, nil
	}
	var policy remotePolicy
	if !decodeDeliveryJSON([]byte(raw), &policy) || !policy.valid() {
		return remotePolicy{}, errConfig
	}
	return policy, nil
}

// Never give the ordinary uploader or the recovery account delete privileges.
func (s *Service) remoteCleaner(st storageSettings) (offsiteStore, error) {
	raw, err := readSetting(s.value("OFFSITE_CLEANUP_CONFIG_FILE"), 16<<10)
	if err != nil {
		return offsiteStore{}, errConfig
	}
	defer clear(raw)
	var cfg offsiteConfig
	if !decodeDeliveryJSON(raw, &cfg) || cfg.AccessKey == st.config.AccessKey || cfg.Endpoint != st.config.Endpoint ||
		cfg.Bucket != st.config.Bucket || cfg.Region != st.config.Region {
		return offsiteStore{}, errConfig
	}
	return cfg.store(nil)
}

type remotePlan struct {
	Protected  []historyEntry
	Candidates []historyEntry
	Bytes      int64
}

func (plan *remotePlan) consider(p trialEnvironment, destination string, policy remotePolicy, now time.Time, e historyEntry) {
	c := e.Offsite
	if c == nil || !taskID.MatchString(e.ID) || !e.Verified || e.Kind != "backup" || e.Status != "succeeded" || e.Scheduled <= 0 ||
		e.Started <= 0 || e.Started > now.UnixMilli() || c.Binding != offsiteBinding(p) || c.Destination != destination {
		return
	}
	retry := c.Status == "expiring"
	copy := *c
	if retry {
		copy.Status = "verified"
	}
	if !copy.ready() {
		return
	}
	if len(plan.Protected) < policy.Keep {
		if !retry && e.Coverage != "partial" {
			plan.Protected = append(plan.Protected, e)
		}
		return
	}
	// Local cleanup has its own policy and never follows remote expiry.
	if e.LockedBy != 0 || e.Archive != "deleted" || e.DeletedAt <= 0 || e.DeletedAt > now.UnixMilli() ||
		e.Started > now.AddDate(0, 0, -policy.Days).UnixMilli() {
		return
	}
	if len(plan.Candidates) < 10 {
		plan.Candidates = append(plan.Candidates, e)
		plan.Bytes += c.Size
	}
}

func (s *Service) planRemote(ctx context.Context, p trialEnvironment, st storageSettings, policy remotePolicy) (remotePlan, error) {
	var plan remotePlan
	if s.db == nil || !policy.valid() {
		return plan, errConfig
	}
	store, err := st.config.store(nil)
	if err != nil {
		return plan, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,summary FROM trial_backup_history WHERE placement_id=?
 AND summary->>'$.offsite.status' IN ('verified','expiring') AND CAST(summary->>'$.scheduled_ms' AS UNSIGNED)>0
 ORDER BY started_ms DESC,task_id DESC`, profilePlacementID(p))
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	now := time.Now().UTC()
	for rows.Next() {
		var id string
		var raw []byte
		var e historyEntry
		if err := rows.Scan(&id, &raw); err != nil {
			return plan, err
		}
		if json.Unmarshal(raw, &e) != nil || id != e.ID {
			return plan, errReadback
		}
		plan.consider(p, store.destination, policy, now, e)
	}
	return plan, rows.Err()
}

func (s *Service) manageRemotePolicy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || p.Source.OffsiteEndpoint == "" || s.value("RUNTIME_BACKUP_ID") != "" {
		c.AbortWithStatus(404)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	st, err := s.loadOffsite(ctx, p)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	current, err := st.remotePolicy()
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	_, cleanErr := s.remoteCleaner(st)
	view := gin.H{"policy": current, "revision": st.secret.ResourceVersion, "can_expire": cleanErr == nil}
	if c.Request.Method == http.MethodGet {
		c.JSON(200, view)
		return
	}
	var in struct {
		Policy   remotePolicy `json:"policy"`
		Revision string       `json:"revision"`
		Preview  string       `json:"preview,omitempty"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 2048))
	if err != nil || c.ContentType() != "application/json" || !decodeDeliveryJSON(raw, &in) || !in.Policy.valid() {
		c.AbortWithStatus(400)
		return
	}
	if in.Revision != st.secret.ResourceVersion {
		c.AbortWithStatus(409)
		return
	}
	if c.Request.Method == http.MethodPost || in.Policy.Automatic {
		plan, err := s.planRemote(ctx, p, st, in.Policy)
		if err != nil {
			c.AbortWithStatus(503)
			return
		}
		ids := make([]string, 0, len(plan.Candidates))
		for _, e := range plan.Candidates {
			ids = append(ids, e.ID)
		}
		data, _ := json.Marshal([]any{in.Revision, in.Policy, plan.Candidates})
		token := sourceMaterialSHA256(data)
		if c.Request.Method == http.MethodPost {
			c.JSON(200, gin.H{"ids": ids, "bytes": plan.Bytes, "preview": token})
			return
		}
		if cleanErr != nil || in.Preview != token {
			c.AbortWithStatus(409)
			return
		}
	}
	content, _ := json.Marshal(in.Policy)
	patch, _ := json.Marshal([]gin.H{
		{"op": "test", "path": "/metadata/uid", "value": st.secret.UID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": in.Revision},
		{"op": "add", "path": "/metadata/annotations/clawmanager.io~1trial-offsite-retention", "value": string(content)},
	})
	updated, err := st.secrets.Patch(ctx, st.secret.Name, types.JSONPatchType, patch, meta.PatchOptions{})
	if err != nil || updated.UID != st.secret.UID || updated.Annotations[offsiteRetentionKey] != string(content) {
		c.AbortWithStatus(409)
		return
	}
	view["policy"] = in.Policy
	view["revision"] = updated.ResourceVersion
	c.JSON(200, view)
}

func (s *Service) expireRemote(ctx context.Context, p trialEnvironment) error {
	st, err := s.loadOffsite(ctx, p)
	if err != nil {
		return err
	}
	if st.config.Bucket == "" {
		return nil
	}
	policy, err := st.remotePolicy()
	if err != nil || !policy.Automatic {
		return err
	}
	cleaner, err := s.remoteCleaner(st)
	if err != nil {
		return err
	}
	plan, err := s.planRemote(ctx, p, st, policy)
	if err != nil || len(plan.Candidates) == 0 {
		return err
	}
	reader, err := st.config.store(nil)
	if err != nil {
		return err
	}
	for _, e := range plan.Protected {
		if !reader.hasVersion(ctx, offsiteKey(p, e.ID), e.Offsite) {
			return errReadback
		}
	}
	for _, e := range plan.Candidates {
		check, err := s.loadOffsite(ctx, p)
		if err != nil || check.secret == nil || check.secret.UID != st.secret.UID || check.secret.ResourceVersion != st.secret.ResourceVersion {
			return errConfig
		}
		if err := s.expireVersion(ctx, p, cleaner, e); err != nil {
			return err
		}
	}
	return nil
}

// Persist intent before deleting. A crash can only replay an idempotent
// deletion of this exact version, never the latest version or a whole key.
func (s *Service) expireVersion(ctx context.Context, p trialEnvironment, store offsiteStore, e historyEntry) error {
	c := e.Offsite
	pick := recoveryPick{ID: e.ID, Version: c.Version, Size: c.Size}
	if !pick.valid() || c.Destination != store.destination || c.Binding != offsiteBinding(p) {
		return errConfig
	}
	change := func(from, to string) error {
		result, err := s.db.ExecContext(ctx, `UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.offsite.status',?)
 WHERE placement_id=? AND task_id=? AND summary->>'$.archive'='deleted'
 AND COALESCE(summary->>'$.locked_by','0')='0' AND summary->>'$.offsite.status'=?
 AND summary->>'$.offsite.version'=? AND summary->>'$.offsite.destination'=? AND summary->>'$.offsite.binding'=?`,
			to, profilePlacementID(p), e.ID, from, c.Version, c.Destination, c.Binding)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return errReadback
		}
		return nil
	}
	if c.Status != "expiring" {
		if err := change("verified", "expiring"); err != nil {
			return err
		}
	}
	if err := store.client.RemoveObject(ctx, store.bucket, offsiteKey(p, e.ID), minio.RemoveObjectOptions{VersionID: c.Version}); err != nil {
		return err
	}
	if err := change("expiring", "expired"); err != nil {
		return err
	}
	log.Printf("trial offsite retention expired task=%s", e.ID)
	return nil
}

func (s *Service) runRemoteRetention(ctx context.Context) {
	if s.value("OFFSITE_CLEANUP_CONFIG_FILE") == "" || s.value("RUNTIME_BACKUP_ID") != "" {
		return
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p, err := s.environmentProfile()
			if err != nil || p.Side != "source" || p.Source.OffsiteEndpoint == "" {
				continue
			}
			op, cancel := context.WithTimeout(ctx, 5*time.Minute)
			err = s.expireRemote(op, p)
			cancel()
			if err != nil {
				log.Print("trial offsite retention incomplete")
			}
		}
	}
}
