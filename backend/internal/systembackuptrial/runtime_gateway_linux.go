//go:build linux

package systembackuptrial

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"os"
	"path"
	"strconv"
	"syscall"

	"clawreef/internal/config"
	"clawreef/internal/services"
	"clawreef/internal/services/k8s"
	"clawreef/internal/systembackup"
	domain "clawreef/internal/systembackuptrial/records"
	"gopkg.in/yaml.v3"
)

// Older admitted Lite deployments generated a default system-namespace URL
// before the operator registered the actual gateway Service. Only repair a
// failed, stopped instance in this archive. Never infer ownership from a
// provider name or from the backup's credentials.
func (s *Service) repairTrialGateways(ctx context.Context, pool *sql.DB, root *os.Root, target trialPlacement, cfg config.RuntimePoolConfig, snapshot domain.Snapshot) {
	var plan restoredPoolPlan
	if json.Unmarshal([]byte(s.value("RUNTIME_POOLS")), &plan) != nil || !plan.valid(target, cfg) {
		return
	}
	current := "http://" + plan.Service + "." + target.Namespace + ".svc.cluster.local:9001/api/v1/gateway/llm"
	legacy := "http://clawmanager-gateway." + k8s.ResolveSystemNamespace(target.Namespace) + ".svc.cluster.local:9001/api/v1/gateway/llm"
	if current == legacy || s.env("CLAWMANAGER_LLM_GATEWAY_BASE_URL") != current {
		return
	}
	paths, err := liteWorkspacePaths(snapshot)
	if err != nil {
		return
	}
	allowed := make(map[string]bool, len(paths))
	for _, p := range paths {
		allowed[p] = true
	}
	rows, err := pool.QueryContext(ctx, `SELECT id,user_id,type FROM instances WHERE instance_mode='lite' AND runtime_type='gateway'
 AND status='stopped' AND ((type IN ('openclaw','opencode') AND runtime_error_message LIKE '%provider%clawmanager%')
 OR (type='hermes' AND runtime_error_message='gateway_start_failed'))`)
	if err != nil {
		log.Print("trial gateway: cannot inspect previous startup errors")
		return
	}
	type candidate struct {
		id, owner int
		kind      string
	}
	var candidates []candidate
	for rows.Next() {
		var a candidate
		if err := rows.Scan(&a.id, &a.owner, &a.kind); err != nil {
			rows.Close()
			return
		}
		candidates = append(candidates, a)
	}
	rows.Close()
	if rows.Err() != nil {
		return
	}
	for _, a := range candidates {
		if ctx.Err() != nil {
			return
		}
		location := services.RuntimeWorkspacePathWithRoot(".", a.kind, a.owner, a.id)
		if !allowed[location] {
			continue
		}
		if err := repairTrialGateway(ctx, pool, root, location, a.kind, a.id, a.owner, legacy, current, nil); err != nil {
			log.Printf("trial gateway: preserved unresolved configuration for instance %d", a.id)
		}
	}
}

func (r gatewayReuse) refresh(ctx context.Context, pool *sql.DB, root *os.Root, snapshot domain.Snapshot) {
	paths, err := liteWorkspacePaths(snapshot)
	if err != nil {
		return
	}
	allowed := make(map[string]bool, len(paths))
	for _, p := range paths {
		allowed[p] = true
	}
	for _, old := range r.previous {
		if ctx.Err() != nil {
			return
		}
		location := "openclaw/user-" + strconv.Itoa(old.owner) + "/instance-" + strconv.Itoa(old.id)
		if !allowed[location] {
			continue
		}
		if err := repairTrialGateway(ctx, pool, root, location, "openclaw", old.id, old.owner, "", r.endpoint, &old); err != nil {
			log.Printf("trial gateway: left prior configuration untouched for instance %d", old.id)
		}
	}
}

func repairTrialGateway(ctx context.Context, pool *sql.DB, root *os.Root, location, kind string, id, owner int, legacy, current string, previous *priorGateway) error {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Hold the lifecycle row through publication. Never edit a bound workspace.
	var digest string
	args := []any{id, owner, kind}
	identity := " AND access_token<>''"
	if previous != nil {
		identity = ` AND i.owner IS NULL AND i.access_token IS NULL AND i.runtime_generation=1
 AND BINARY i.name=BINARY ? AND EXISTS(SELECT 1 FROM users u WHERE u.id=i.user_id AND BINARY u.username=BINARY ?)`
		args = append(args, previous.name, previous.username)
	}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(SHA2(i.access_token,256),'') FROM instances i WHERE id=? AND user_id=? AND type=?
 AND instance_mode='lite' AND runtime_type='gateway' AND status='stopped'`+identity+`
 AND COALESCE(runtime_security_profile,'')=''
 AND NOT EXISTS(SELECT 1 FROM instance_model_activity WHERE instance_id=i.id
      AND (start_deadline_at IS NOT NULL OR stop_operation_id<>''))
 AND NOT EXISTS(SELECT 1 FROM instance_runtime_bindings WHERE instance_id=i.id) FOR UPDATE`, args...).Scan(&digest)
	if err != nil {
		return err
	}
	dir, err := openWorkspaceDirectory(root, path.Join(location, "home", "."+kind))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := kind + ".json"
	if kind == "hermes" {
		name = "config.yaml"
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	uid := services.RuntimeLinuxID(id)
	if !info.Mode().IsRegular() || info.Size() > 2<<20 || stat.Nlink != 1 || int(stat.Uid) != uid || int(stat.Gid) != uid || info.Mode().Perm()&0022 != 0 {
		return errRuntimeAdmission
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errRuntimeAdmission
	}
	raw, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return errRuntimeAdmission
	}
	var updated []byte
	if previous != nil {
		updated, err = resetPreviousProvider(raw, current, previous.digest)
	} else {
		updated, err = trialGatewayConfig(raw, kind, legacy, current, digest)
	}
	if err != nil || updated == nil {
		return err
	}
	tmp := ".cm-gateway-" + newID()
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	defer f.Close()
	if _, err = f.Write(updated); err != nil {
		return err
	}
	if err = f.Chown(uid, uid); err != nil {
		return err
	}
	if err = f.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	check, err := dir.Lstat(name)
	if err != nil || !os.SameFile(info, check) || check.Sys().(*syscall.Stat_t).Ctim != stat.Ctim || ctx.Err() != nil {
		return errRuntimeAdmission
	}
	if err = dir.Rename(tmp, name); err != nil {
		return err
	}
	log.Printf("trial gateway: refreshed managed configuration for stopped instance %d", id)
	return nil
}

func trialGatewayConfig(raw []byte, kind, legacy, current, digest string) ([]byte, error) {
	if kind == "hermes" {
		return trialHermesGateway(raw, legacy, current)
	}
	var doc map[string]any
	if err := systembackup.DecodeStrictJSON(raw, &doc); err != nil {
		return nil, errRuntimeAdmission
	}
	object := func(v any) map[string]any { m, _ := v.(map[string]any); return m }
	switch kind {
	case "openclaw":
		p := object(object(object(doc["models"])["providers"])["clawmanager"])
		if p["baseUrl"] != legacy {
			return nil, nil
		}
		key, _ := p["apiKey"].(string)
		sum := sha256.Sum256([]byte(key))
		if key == "" || hex.EncodeToString(sum[:]) != digest || p["api"] != "openai-completions" && p["api"] != "openai-responses" {
			return nil, errRuntimeAdmission
		}
	case "opencode":
		p := object(object(doc["provider"])["clawmanager"])
		opts := object(p["options"])
		if opts["baseURL"] != legacy {
			return nil, nil
		}
		if p["npm"] != "@ai-sdk/openai-compatible" || opts["apiKey"] != "{env:CLAWMANAGER_LLM_API_KEY}" {
			return nil, errRuntimeAdmission
		}
	default:
		return nil, errRuntimeAdmission
	}
	// Leave formatting, numeric precision, user fields and secrets byte-identical.
	oldURL, _ := json.Marshal(legacy)
	newURL, _ := json.Marshal(current)
	if bytes.Count(raw, oldURL) != 1 {
		return nil, errRuntimeAdmission
	}
	out := bytes.Replace(raw, oldURL, newURL, 1)
	var after map[string]any
	if json.Unmarshal(out, &after) != nil {
		return nil, errRuntimeAdmission
	}
	if kind == "openclaw" {
		if object(object(object(after["models"])["providers"])["clawmanager"])["baseUrl"] != current {
			return nil, errRuntimeAdmission
		}
	} else if object(object(object(after["provider"])["clawmanager"])["options"])["baseURL"] != current {
		return nil, errRuntimeAdmission
	}
	return out, nil
}

// Hermes validates the provider URL before refreshing its managed settings.
// Edit only the original scalar spans. A YAML round trip would change comments,
// formatting and potentially values belonging to the user.
func trialHermesGateway(raw []byte, legacy, current string) ([]byte, error) {
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(&extra) != io.EOF || !simpleTrialYAML(&doc, 0) {
		return nil, errRuntimeAdmission
	}
	get := func(m *yaml.Node, key string) *yaml.Node {
		if m != nil && m.Kind == yaml.MappingNode {
			for i := 0; i < len(m.Content); i += 2 {
				if m.Content[i].Value == key {
					return m.Content[i+1]
				}
			}
		}
		return nil
	}
	is := func(m *yaml.Node, key, value string) bool {
		n := get(m, key)
		return n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" && n.Value == value
	}
	root := doc.Content[0]
	model := get(root, "model")
	provider := get(get(root, "providers"), "clawmanager")
	if !is(provider, "base_url", legacy) {
		return nil, nil
	}
	if !is(model, "provider", "clawmanager") || !is(model, "base_url", legacy) ||
		!is(model, "key_env", "OPENAI_API_KEY") || !is(model, "api_key", "") ||
		!is(provider, "transport", "openai_chat") || !is(provider, "api_mode", "chat_completions") ||
		!is(provider, "key_env", "OPENAI_API_KEY") || !is(provider, "api_key_env", "OPENAI_API_KEY") ||
		!is(provider, "api_key", "") || !is(provider, "key_cmd", "") {
		return nil, errRuntimeAdmission
	}
	sections := []*yaml.Node{model, provider}
	vision := get(get(root, "auxiliary"), "vision")
	if is(vision, "base_url", legacy) && is(vision, "provider", "custom") && is(vision, "model", "auto") &&
		is(vision, "api_key", "") && is(vision, "api_mode", "chat_completions") {
		sections = append(sections, vision)
	}
	lines := bytes.Split(raw, []byte("\n"))
	for _, section := range sections {
		n := get(section, "base_url")
		line := lines[n.Line-1]
		start := n.Column - 1
		if n.Style == yaml.DoubleQuotedStyle || n.Style == yaml.SingleQuotedStyle {
			start++
		}
		if start < 0 || start+len(legacy) > len(line) || string(line[start:start+len(legacy)]) != legacy ||
			string(bytes.TrimSpace(line[:n.Column-1])) != "base_url:" {
			return nil, errRuntimeAdmission
		}
		lines[n.Line-1] = bytes.Replace(line, []byte(legacy), []byte(current), 1)
	}
	return bytes.Join(lines, []byte("\n")), nil
}

func simpleTrialYAML(n *yaml.Node, depth int) bool {
	if depth > 64 || n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || seen[key.Value] {
				return false
			}
			seen[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if !simpleTrialYAML(child, depth+1) {
			return false
		}
	}
	return true
}
