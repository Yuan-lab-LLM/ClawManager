package systembackuptrial

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"clawreef/internal/config"
	"clawreef/internal/systembackup"
	domain "clawreef/internal/systembackuptrial/records"
)

// The target runtime issues a fresh token on Start. Remove only a proven
// generated entry, preserving every other byte (including user numeric data).
func resetPreviousProvider(raw []byte, endpoint, digest string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if systembackup.DecodeStrictJSON(raw, &doc) != nil {
		return nil, errGatewayReuse
	}
	var models map[string]json.RawMessage
	if json.Unmarshal(doc["models"], &models) != nil {
		return nil, nil
	}
	providers := models["providers"]
	var entries map[string]json.RawMessage
	if json.Unmarshal(providers, &entries) != nil || entries["clawmanager"] == nil {
		return nil, nil
	}
	var p map[string]any
	if json.Unmarshal(entries["clawmanager"], &p) != nil {
		return nil, errGatewayReuse
	}
	key, _ := p["apiKey"].(string)
	sum := sha256.Sum256([]byte(key))
	list, _ := p["models"].([]any)
	if len(p) != 5 || p["auth"] != "api-key" || list == nil || key == "" || endpoint == "" || p["baseUrl"] != endpoint ||
		(p["api"] != "openai-completions" && p["api"] != "openai-responses") || hex.EncodeToString(sum[:]) != digest || bytes.Count(raw, providers) != 1 {
		return nil, errGatewayReuse
	}
	// Use token boundaries instead of replacing a repeated secret string.
	dec := json.NewDecoder(bytes.NewReader(providers))
	if _, err := dec.Token(); err != nil {
		return nil, errGatewayReuse
	}
	for dec.More() {
		start := dec.InputOffset()
		name, err := dec.Token()
		var value json.RawMessage
		if err != nil || dec.Decode(&value) != nil {
			return nil, errGatewayReuse
		}
		if name != "clawmanager" {
			continue
		}
		end := dec.InputOffset()
		if start == 1 && dec.More() {
			comma := bytes.IndexByte(providers[end:], ',')
			if comma < 0 {
				return nil, errGatewayReuse
			}
			end += int64(comma + 1)
		}
		trimmed := append(bytes.Clone(providers[:start]), providers[end:]...)
		out := bytes.Replace(raw, providers, trimmed, 1)
		if !json.Valid(out) {
			return nil, errGatewayReuse
		}
		return out, nil
	}
	return nil, errGatewayReuse
}

var errGatewayReuse = errors.New("trial gateway: verify approved backup, previous read account and model selection")

// Set by the target operator for a single activation. Never accept a DSN,
// model selector or gateway address from an artifact.
type gatewayReusePlan struct {
	Backup   string `json:"backup_id"`
	Previous string `json:"previous_database"`
	Target   string `json:"target_database"`
	Models   []int  `json:"model_ids"`
}

func (p gatewayReusePlan) valid(backup, target string) bool {
	if p.Backup != backup || !taskID.MatchString(backup) || p.Target != target ||
		strings.EqualFold(p.Previous, target) || len(p.Models) > 256 {
		return false
	}
	for _, db := range []string{p.Previous, target} {
		if !preparationDatabaseName.MatchString(db) || !strings.HasPrefix(db, "cm_drill_trial_") {
			return false
		}
	}
	seen := map[int]bool{}
	for _, id := range p.Models {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type priorGateway struct {
	id, owner              int
	name, username, digest string
}

type gatewayReuse struct {
	endpoint string
	previous []priorGateway
	models   int
}

// Without a target transaction the management process checks only metadata
// before switching deployments. Admission repeats the checks in its own snapshot.
func (s *Service) prepareGatewayReuse(ctx context.Context, tx *sql.Tx, target domain.DrillTarget, backup string, placement trialPlacement, cfg *config.RuntimePoolConfig, hasGateway bool) (gatewayReuse, error) {
	var reuse gatewayReuse
	raw := s.value("GATEWAY_REUSE")
	if raw == "" {
		return reuse, nil
	}
	var plan gatewayReusePlan
	var pools restoredPoolPlan
	if systembackup.DecodeStrictJSON([]byte(raw), &plan) != nil ||
		!plan.valid(backup, target.Database) ||
		(len(plan.Models) > 0 && hasGateway) ||
		systembackup.DecodeStrictJSON([]byte(s.value("RUNTIME_POOLS")), &pools) != nil ||
		(tx != nil && (cfg == nil || !pools.valid(placement, *cfg))) {
		return reuse, errGatewayReuse
	}
	reuse.endpoint = "http://" + pools.Service + "." + placement.Namespace + ".svc.cluster.local:9001/api/v1/gateway/llm"
	if s.env("CLAWMANAGER_LLM_GATEWAY_BASE_URL") != reuse.endpoint {
		return reuse, errGatewayReuse
	}
	db, name, err := s.database("GATEWAY_REUSE")
	if err != nil {
		return reuse, errGatewayReuse
	}
	defer db.Close()
	if name != plan.Previous {
		return reuse, errGatewayReuse
	}
	previous := target
	previous.Database = name
	if domain.CheckTrialTargetReader(ctx, db, previous) != nil {
		return reuse, errGatewayReuse
	}
	reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reuse, errGatewayReuse
	}
	defer reader.Rollback()
	var admitted bool
	if reader.QueryRowContext(ctx, `SELECT DATABASE()=? AND @@server_uuid=? AND CURRENT_ROLE()='NONE' AND EXISTS
 (SELECT 1 FROM trial_runtime_admission WHERE id=1 AND OCTET_LENGTH(proof)=32)`, name, target.ServerUUID).Scan(&admitted) != nil || !admitted {
		return reuse, errGatewayReuse
	}
	if tx == nil {
		if len(plan.Models) > 0 && domain.CheckTrialModelSelection(ctx, reader, plan.Models) != nil {
			return reuse, errGatewayReuse
		}
		return reuse, nil
	}
	if len(plan.Models) > 0 {
		if domain.CopyTrialModels(ctx, reader, tx, plan.Models) != nil {
			return reuse, errGatewayReuse
		}
		reuse.models = len(plan.Models)
	}
	// No old instance token is loaded into CM. The digest alone cannot establish
	// ownership without an exact match on both identities and the internal URL.
	rows, err := reader.QueryContext(ctx, `SELECT i.id,i.user_id,i.name,u.username,SHA2(i.access_token,256)
 FROM instances i JOIN users u ON u.id=i.user_id WHERE i.type='openclaw' AND i.instance_mode='lite'
 AND i.runtime_type='gateway' AND i.access_token<>'' AND i.owner IS NULL AND COALESCE(i.runtime_security_profile,'')=''`)
	if err != nil {
		return reuse, errGatewayReuse
	}
	defer rows.Close()
	for rows.Next() {
		var old priorGateway
		if rows.Scan(&old.id, &old.owner, &old.name, &old.username, &old.digest) != nil {
			return reuse, errGatewayReuse
		}
		reuse.previous = append(reuse.previous, old)
	}
	if rows.Err() != nil {
		return reuse, errGatewayReuse
	}
	return reuse, nil
}
