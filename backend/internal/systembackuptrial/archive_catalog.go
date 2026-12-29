package systembackuptrial

import (
	"encoding/json"
	"time"
)

const additionsEnv = "SYSTEM_BACKUP_TRIAL_ARCHIVE_ADDITIONS"
const maxAdditions = 96 << 10 // Leave headroom below the Linux per-variable limit.

func (s *Service) hasArchiveCatalog() bool {
	return s.value("ARCHIVE_INDEX_FILE") != "" || s.value("ARCHIVE_ADDITIONS") != ""
}

// Publish the archive identity in the same resource-version guarded template
// change as the volume handoff. The worker needs no new write permissions.
func (r rotation) archiveAdditions(env map[string]string) (string, error) {
	p := r.next
	now := time.Now().UnixMilli()
	if p.Target.RuntimeActivation == nil {
		return "", errConfig
	}
	index := archiveInventory{Namespace: p.Target.Namespace, DeploymentUID: string(p.Target.RuntimeActivation.UID), ArtifactClaim: p.Target.ArtifactClaim, Captured: now, Items: []archiveSnapshot{}}
	item := archiveSnapshot{Revision: r.old.Revision, Run: r.plan.Run, Backup: r.plan.Backup, Digest: env["SYSTEM_BACKUP_TRIAL_"+runtimeActivationDigest], Archived: now, Pending: true}
	if previous := env[additionsEnv]; previous != "" {
		if len(previous) > maxAdditions || json.Unmarshal([]byte(previous), &index) != nil || !index.validFor(p) || index.Captured > now {
			return "", errConfig
		}
		index.Captured = now
		for i, old := range index.Items {
			if old.Run == item.Run {
				if !sameArchive(old, item) {
					return "", errConfig
				}
				if item.Digest == "" {
					item.Digest = old.Digest
				}
				index.Items = append(index.Items[:i], index.Items[i+1:]...)
				break
			}
		}
	}
	index.Items = append(index.Items, item)
	if !index.validFor(p) {
		return "", errConfig
	}
	data, err := json.Marshal(index)
	if err != nil || len(data) > maxAdditions {
		return "", errConfig
	}
	return string(data), nil
}

func sameArchive(a, b archiveSnapshot) bool {
	return a.Revision == b.Revision && a.Backup == b.Backup && (a.Digest == "" || b.Digest == "" || a.Digest == b.Digest)
}

// Merge by restore run, never by backup ID: one package can serve several
// environments. Only platform measurements taken after handoff are useful.
func (s *Service) archiveCatalog(p trialEnvironment) (archiveInventory, error) {
	var index archiveInventory
	if path := s.value("ARCHIVE_INDEX_FILE"); path != "" {
		data, err := readSetting(path, 1<<20)
		if err != nil || json.Unmarshal(data, &index) != nil || !index.validFor(p) {
			return index, errConfig
		}
	}
	return mergeArchiveAdditions(p, index, s.value("ARCHIVE_ADDITIONS"))
}

func mergeArchiveAdditions(p trialEnvironment, index archiveInventory, raw string) (archiveInventory, error) {
	var extra archiveInventory
	if raw == "" {
		return index, nil
	}
	if len(raw) > maxAdditions || json.Unmarshal([]byte(raw), &extra) != nil || !extra.validFor(p) {
		return index, errConfig
	}
	if index.Items == nil {
		index = extra
		index.Items = []archiveSnapshot{}
	}
	positions := make(map[string]int, len(index.Items))
	for i, a := range index.Items {
		positions[a.Run] = i
	}
	for _, a := range extra.Items {
		if !a.Pending {
			return index, errConfig
		}
		i, exists := positions[a.Run]
		if !exists {
			index.Items = append(index.Items, a)
			continue
		}
		old := index.Items[i]
		if !sameArchive(old, a) {
			return index, errConfig
		}
		if old.Archived >= a.Archived {
			if old.Digest == "" {
				index.Items[i].Digest = a.Digest
			}
		} else {
			if a.Digest == "" {
				a.Digest = old.Digest
			}
			index.Items[i] = a
		}
	}
	if len(index.Items) > 500 {
		return index, errConfig
	}
	return index, nil
}

func (s *Service) archiveReferences(p trialEnvironment) (map[string]int, error) {
	index, err := s.archiveCatalog(p)
	if err != nil {
		return nil, err
	}
	refs := map[string]int{}
	for _, a := range index.Items {
		refs[a.Backup]++
	}
	if s.value("ARCHIVE_RESUME") != "" {
		reg, ok := s.registeredResume(p)
		if !ok {
			return nil, errConfig
		}
		if refs[reg.Backup] == 0 {
			refs[reg.Backup] = 1
		}
	}
	if s.value("ARCHIVE_CLEANUP") != "" {
		reg, err := s.cleanupRegistration(p)
		if err != nil {
			return nil, err
		}
		if refs[reg.Backup] == 0 {
			refs[reg.Backup] = 1
		}
	}
	return refs, nil
}
