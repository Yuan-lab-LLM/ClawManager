package systembackuptrial

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"
)

func describeDeepSeekHistory(raw []byte, snapshot domain.Snapshot, selection *historySessionSelection, pro *nativeHistorySourceBinding) (nativeHistoryManifest, error) {
	const runtime = "deepseek-harness"
	var payload struct {
		historySourceBinding
		Format     string `json:"format"`
		SourceRoot string `json:"source_root"`
		Digest     string `json:"transcript_sha256"`
		Sessions   []struct {
			Header struct {
				ID              string  `json:"id"`
				Parent          *string `json:"parentSession"`
				CWD             *string `json:"cwd"`
				CreatedAt       *int64  `json:"createdAt"`
				Version         int     `json:"version"`
				Seeded          *bool   `json:"isSeeded"`
				Origin          string  `json:"origin"`
				DelegationDepth int     `json:"delegationDepth"`
			} `json:"header"`
			Inherited *int `json:"inheritedEventCount"`
			Events    []struct {
				Sequence *int   `json:"seq"`
				Type     string `json:"type"`
			} `json:"events"`
		} `json:"sessions"`
		Attachments []struct {
			Digest string  `json:"sha256"`
			Data   *string `json:"data"`
		} `json:"attachments"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Format != deepSeekHistoryFormat ||
		!validNativeProjectRoot(payload.SourceRoot) || !ciphertextDigest.MatchString(payload.Digest) ||
		len(payload.Sessions) == 0 || len(payload.Sessions) > maxNativeHistorySessions ||
		payload.Attachments == nil || len(payload.Attachments) > 256 ||
		!nativeHistoryOwner(snapshot, payload.UserID, payload.InstanceID, runtime, pro) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	parents := make(map[string]string, len(payload.Sessions))
	subagents := make(map[string][]string)
	last := ""
	var messages int
	for _, session := range payload.Sessions {
		header := session.Header
		if !deepSeekSessionID.MatchString(header.ID) || header.ID <= last || header.Version != 4 ||
			header.CreatedAt == nil || *header.CreatedAt < 0 || *header.CreatedAt > (1<<53)-1 ||
			header.Seeded == nil || session.Inherited == nil || *session.Inherited < 0 ||
			session.Events == nil || len(session.Events) > 100000 || *session.Inherited > len(session.Events) ||
			(*header.Seeded && header.Parent == nil) || (!*header.Seeded && *session.Inherited != 0) {
			return nativeHistoryManifest{}, errNativeHistory
		}
		if header.CWD != nil && (!validNativeHistoryPath(*header.CWD) ||
			(*header.CWD != payload.SourceRoot && !strings.HasPrefix(*header.CWD, payload.SourceRoot+"/"))) {
			return nativeHistoryManifest{}, errNativeHistory
		}
		parent := ""
		if header.Parent != nil {
			parent = *header.Parent
			if !deepSeekSessionID.MatchString(parent) {
				return nativeHistoryManifest{}, errNativeHistory
			}
			if header.Origin == "subagent" || header.DelegationDepth > 0 {
				subagents[parent] = append(subagents[parent], header.ID)
			}
		}
		parents[header.ID] = parent
		last = header.ID
		for index, event := range session.Events {
			if event.Sequence == nil || *event.Sequence != index || event.Type == "" {
				return nativeHistoryManifest{}, errNativeHistory
			}
			if event.Type == "user/message" || event.Type == "assistant/message" {
				messages++
			}
		}
	}
	starts := make([]string, 0, len(parents))
	if selection == nil {
		for id := range parents {
			starts = append(starts, id)
		}
	} else {
		if selection.historySourceBinding != payload.historySourceBinding {
			return nativeHistoryManifest{}, errNativeHistory
		}
		starts = append(starts, selection.SessionIDs...)
	}
	checked := make(map[string]bool, len(parents))
	included := make(map[string]bool, len(parents))
	for len(starts) != 0 {
		id := starts[len(starts)-1]
		starts = starts[:len(starts)-1]
		if checked[id] {
			continue
		}
		checked[id] = true
		starts = append(starts, subagents[id]...)
		lineage := make(map[string]bool)
		for id != "" && !included[id] {
			parent, exists := parents[id]
			if !exists || lineage[id] {
				return nativeHistoryManifest{}, errNativeHistory
			}
			lineage[id] = true
			id = parent
		}
		for id := range lineage {
			included[id] = true
		}
	}
	if len(included) != len(parents) {
		return nativeHistoryManifest{}, errNativeHistory
	}
	digests := make(map[string]bool, len(payload.Attachments))
	for _, attachment := range payload.Attachments {
		if attachment.Data == nil || !ciphertextDigest.MatchString(attachment.Digest) || digests[attachment.Digest] {
			return nativeHistoryManifest{}, errNativeHistory
		}
		data, err := base64.StdEncoding.Strict().DecodeString(*attachment.Data)
		digest := sha256.Sum256(data)
		if err != nil || len(data) > 16<<20 || hex.EncodeToString(digest[:]) != attachment.Digest {
			return nativeHistoryManifest{}, errNativeHistory
		}
		digests[attachment.Digest] = true
	}
	return nativeManifest(raw, runtime, payload.SourceRoot, payload.historySourceBinding, historyReceipt{
		Sessions: len(parents), Messages: messages, Digest: payload.Digest,
	}), nil
}
