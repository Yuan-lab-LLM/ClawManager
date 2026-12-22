package systembackuptrial

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"
)

const openCodeHistoryFormat = "clawmanager-trial-opencode-history.v1"
const openCodeLegacyStorage = "legacy-sqlite-v1"
const openClawHistoryFormat = "clawmanager-trial-openclaw-history.v1"
const deepSeekHistoryFormat = "clawmanager-trial-deepseek-harness-history.v1"
const maxNativeHistorySessions = 256

var errNativeHistory = errors.New("trial native history invalid or unavailable")
var openCodeSessionID = regexp.MustCompile(`^ses_[A-Za-z0-9_-]{1,252}$`)
var openCodeGitProjectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
var openClawSessionSelector = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}:[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
var deepSeekSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type nativeHistoryManifest struct {
	Runtime    string `json:"runtime"`
	SourceRoot string `json:"source_root"`
	historyManifest
}

type nativeHistoryReceipt struct {
	Runtime string `json:"runtime"`
	historyReceipt
}

func (m nativeHistoryManifest) receipt() *nativeHistoryReceipt {
	return &nativeHistoryReceipt{Runtime: m.Runtime, historyReceipt: m.historyReceipt}
}

func supportedNativeHistory(runtime string) bool {
	return runtime == "opencode" || runtime == "openclaw" || runtime == "deepseek-harness"
}

func validNativeHistorySelector(runtime, id string) bool {
	switch runtime {
	case "opencode":
		return openCodeSessionID.MatchString(id)
	case "openclaw":
		return openClawSessionSelector.MatchString(id)
	case "deepseek-harness":
		return deepSeekSessionID.MatchString(id)
	default:
		return false
	}
}

type openCodeHistoryPayload struct {
	historySourceBinding
	Format     string `json:"format"`
	Storage    string `json:"storage,omitempty"`
	SourceRoot string `json:"source_root"`
	Digest     string `json:"transcript_sha256"`
	Sessions   []struct {
		Info struct {
			ID            string                 `json:"id"`
			ParentID      string                 `json:"parentID"`
			LegacyProject *openCodeLegacyProject `json:"legacy_project,omitempty"`
			Location      struct {
				Directory string `json:"directory"`
			} `json:"location"`
		} `json:"info"`
		Messages []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"messages"`
	} `json:"sessions"`
}

type openCodeLegacyProject struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
}

func (p *openCodeLegacyProject) valid(root, directory string) bool {
	return p != nil && ((p.ID == "global" && p.Directory == "/") ||
		(openCodeGitProjectID.MatchString(p.ID) && validNativeHistoryPath(p.Directory) &&
			(p.Directory == root || strings.HasPrefix(p.Directory, root+"/")) &&
			(directory == p.Directory || strings.HasPrefix(directory, p.Directory+"/"))))
}

func validNativeHistoryPath(value string) bool {
	return path.IsAbs(value) && path.Clean(value) == value && strings.IndexFunc(value, func(r rune) bool {
		return r < 32 || r == 127 || r == '\\'
	}) == -1
}

func validNativeProjectRoot(value string) bool {
	return value != "/" && len(value) <= 480 && validNativeHistoryPath(value)
}

func describeNativeHistory(raw []byte, runtime string, snapshot domain.Snapshot, selection *historySessionSelection, pro *nativeHistorySourceBinding) (nativeHistoryManifest, error) {
	if len(raw) == 0 || len(raw) > maxHermesHistory {
		return nativeHistoryManifest{}, errNativeHistory
	}
	switch runtime {
	case "openclaw":
		return describeOpenClawHistory(raw, snapshot, selection, pro)
	case "deepseek-harness":
		return describeDeepSeekHistory(raw, snapshot, selection, pro)
	case "opencode":
		return describeOpenCodeHistory(raw, snapshot, selection, pro)
	default:
		return nativeHistoryManifest{}, errNativeHistory
	}
}

func describeOpenCodeHistory(raw []byte, snapshot domain.Snapshot, selection *historySessionSelection, pro *nativeHistorySourceBinding) (nativeHistoryManifest, error) {
	const runtime = "opencode"
	var payload openCodeHistoryPayload
	if json.Unmarshal(raw, &payload) != nil || payload.Format != openCodeHistoryFormat ||
		(payload.Storage != "" && payload.Storage != openCodeLegacyStorage) ||
		!validNativeProjectRoot(payload.SourceRoot) ||
		!ciphertextDigest.MatchString(payload.Digest) || len(payload.Sessions) == 0 || len(payload.Sessions) > maxNativeHistorySessions ||
		!nativeHistoryOwner(snapshot, payload.UserID, payload.InstanceID, runtime, pro) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	parents := make(map[string]string, len(payload.Sessions))
	var messages int
	for _, session := range payload.Sessions {
		id, parent, directory := session.Info.ID, session.Info.ParentID, session.Info.Location.Directory
		if _, exists := parents[id]; exists || !openCodeSessionID.MatchString(id) || session.Messages == nil ||
			!validNativeHistoryPath(directory) || (directory != payload.SourceRoot && !strings.HasPrefix(directory, payload.SourceRoot+"/")) ||
			(payload.Storage == openCodeLegacyStorage && !session.Info.LegacyProject.valid(payload.SourceRoot, directory)) ||
			(payload.Storage == "" && session.Info.LegacyProject != nil) {
			return nativeHistoryManifest{}, errNativeHistory
		}
		parents[id] = parent
		ids := make(map[string]bool, len(session.Messages))
		for _, message := range session.Messages {
			if !strings.HasPrefix(message.ID, "msg_") || !validHistorySessionID(message.ID) || message.Type == "" || ids[message.ID] {
				return nativeHistoryManifest{}, errNativeHistory
			}
			ids[message.ID] = true
		}
		messages += len(session.Messages)
	}
	// Accept only complete parent chains. For a new capture, every included row
	// must belong to one of the explicit selections or be required by its lineage.
	starts := make([]string, 0, len(parents))
	if selection == nil {
		for id := range parents {
			starts = append(starts, id)
		}
	} else {
		if selection.historySourceBinding != payload.historySourceBinding {
			return nativeHistoryManifest{}, errNativeHistory
		}
		starts = selection.SessionIDs
	}
	verified := make(map[string]bool, len(parents))
	for _, id := range starts {
		lineage := make(map[string]bool)
		for id != "" && !verified[id] {
			parent, exists := parents[id]
			if !exists || lineage[id] {
				return nativeHistoryManifest{}, errNativeHistory
			}
			lineage[id] = true
			id = parent
		}
		for id := range lineage {
			verified[id] = true
		}
	}
	if len(verified) != len(parents) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	return nativeManifest(raw, runtime, payload.SourceRoot, payload.historySourceBinding, historyReceipt{
		Sessions: len(parents), Messages: messages, Digest: payload.Digest,
	}), nil
}

func describeOpenClawHistory(raw []byte, snapshot domain.Snapshot, selection *historySessionSelection, pro *nativeHistorySourceBinding) (nativeHistoryManifest, error) {
	var payload struct {
		historySourceBinding
		Format     string `json:"format"`
		SourceRoot string `json:"source_root"`
		Digest     string `json:"transcript_sha256"`
		Sessions   []struct {
			ID      string   `json:"id"`
			Agent   string   `json:"agent"`
			Session string   `json:"session"`
			Keys    []string `json:"keys"`
			Events  []struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"events"`
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Format != openClawHistoryFormat ||
		!validNativeProjectRoot(payload.SourceRoot) || !ciphertextDigest.MatchString(payload.Digest) ||
		len(payload.Sessions) == 0 || len(payload.Sessions) > maxHistorySessionSelection ||
		!nativeHistoryOwner(snapshot, payload.UserID, payload.InstanceID, "openclaw", pro) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	if selection != nil && (selection.historySourceBinding != payload.historySourceBinding || len(selection.SessionIDs) != len(payload.Sessions)) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	last := ""
	ids := make(map[string]bool, len(payload.Sessions))
	var messages int
	for _, session := range payload.Sessions {
		agent, id, _ := strings.Cut(session.ID, ":")
		if !openClawSessionSelector.MatchString(session.ID) || session.ID <= last || session.Agent != agent || session.Session != id ||
			len(session.Keys) == 0 || len(session.Keys) > 64 || len(session.Events) == 0 || len(session.Events) > 10000 ||
			session.Events[0].Type != "session" || session.Events[0].ID != id {
			return nativeHistoryManifest{}, errNativeHistory
		}
		keys := make(map[string]bool, len(session.Keys))
		for _, key := range session.Keys {
			if !validHistorySessionID(key) || !strings.HasPrefix(key, "agent:"+agent+":") || keys[key] {
				return nativeHistoryManifest{}, errNativeHistory
			}
			keys[key] = true
		}
		for _, event := range session.Events[1:] {
			switch event.Type {
			case "", "session":
				return nativeHistoryManifest{}, errNativeHistory
			case "message":
				messages++
			}
		}
		ids[session.ID] = true
		last = session.ID
	}
	if selection != nil {
		for _, id := range selection.SessionIDs {
			if !ids[id] {
				return nativeHistoryManifest{}, errNativeHistory
			}
			delete(ids, id)
		}
	}
	return nativeManifest(raw, "openclaw", payload.SourceRoot, payload.historySourceBinding, historyReceipt{
		Sessions: len(payload.Sessions), Messages: messages, Digest: payload.Digest,
	}), nil
}

func nativeManifest(raw []byte, runtime, sourceRoot string, binding historySourceBinding, receipt historyReceipt) nativeHistoryManifest {
	digest := sha256.Sum256(raw)
	return nativeHistoryManifest{Runtime: runtime, SourceRoot: sourceRoot, historyManifest: historyManifest{
		UserID: binding.UserID, InstanceID: binding.InstanceID, Bytes: len(raw), SHA256: hex.EncodeToString(digest[:]), historyReceipt: receipt,
	}}
}
