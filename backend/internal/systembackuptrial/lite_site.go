package systembackuptrial

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"clawreef/internal/models"
	"clawreef/internal/services"
	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/systembackuptrial/workspace"
)

const (
	maxLiteMetadata   = 384 << 20
	maxLiteWorkspaces = int64(8) << 40
	maxLiteCiphertext = maxLiteWorkspaces + maxLiteWorkspaces/128
	liteSiteDeadline  = 48 * time.Hour
	liteRestoreProof  = "clawmanager-trial-lite-workspaces.admission"
)

var liteRecordLimits = domain.Limits{MaxRows: 1_000_000, MaxBytes: 256 << 20}
var liteWorkspaceLimits = workspace.Limits{MaxFiles: 1_000_000, MaxBytes: maxLiteWorkspaces}

func (p trialEnvironment) validLiteSite() bool {
	if p.Target.ScheduleWorkspaceClaim != "" || p.Target.ScheduleWorkspaceUID != "" ||
		((p.Source.ScheduleWorkspaceClaim != "" || p.Source.ScheduleWorkspaceUID != "") && !p.Source.validLiveWorkspace()) || p.Target.LiteSiteSnapshotUID != "" {
		return false
	}
	if p.Source.LiteSiteSnapshotUID == "" {
		return true
	}
	return trialJobUID.MatchString(p.Source.LiteSiteSnapshotUID) && p.Source.WorkspaceClaim != "" && p.Source.WorkspaceClaim != p.Source.ArtifactClaim &&
		(p.sourceOnly() || (p.Target.WorkspaceClaim != "" && p.Target.WorkspaceStorageClass == p.Target.InstanceStorageClass &&
			p.Target.RuntimeActivation != nil)) &&
		len(p.Contents) == 0 && p.Source.HermesHistory == nil &&
		p.Source.NativeHistory == nil && p.Source.WorkspaceFiles == nil
}

func liteBinding(id string) staging.Binding {
	b := binding(id)
	b.Path = id + ".lite"
	b.EnvelopeID = id + ".lite"
	return b
}

func validLiteReceipt(id string, receipt staging.Receipt) bool {
	return receipt.Name == liteBinding(id).Path && ciphertextDigest.MatchString(receipt.SHA256) &&
		receipt.Size > 0 && receipt.Size <= maxLiteCiphertext
}

func (s *Service) checkLiteWorkspacePart(receipt staging.Receipt) error {
	root, err := s.readerRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := openLitePart(root, receipt)
	if err != nil {
		return err
	}
	return f.Close()
}

// Size and inode checks allow a transfer to emit its first bytes promptly.
// Full verification remains part of export/import and the decrypted readback.
func openLitePart(root *os.Root, receipt staging.Receipt) (*os.File, error) {
	info, err := root.Lstat(receipt.Name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != receipt.Size {
		return nil, errReadback
	}
	file, err := root.Open(receipt.Name)
	if err != nil {
		return nil, errReadback
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != receipt.Size {
		file.Close()
		return nil, errReadback
	}
	return file, nil
}

func liteWorkspacePaths(snapshot domain.Snapshot) ([]string, error) {
	for _, table := range snapshot.Tables {
		if table.Name != "instances" {
			continue
		}
		paths := make([]string, 0, len(table.Rows))
		for _, row := range table.Rows {
			instance, ie := strconv.ParseInt(row["id"].String(), 10, 32)
			owner, ue := strconv.ParseInt(row["user_id"].String(), 10, 32)
			kind := row["type"].String()
			if ie != nil || ue != nil || instance <= 0 || owner <= 0 || row["instance_mode"].String() != "lite" ||
				(!supportedWorkspaceRuntime(kind) && kind != "workbuddy") || !row["owner"].Null {
				return nil, domain.ErrTrialScope
			}
			paths = append(paths, fmt.Sprintf("%s/user-%d/instance-%d", kind, owner, instance))
		}
		return paths, nil
	}
	return nil, domain.ErrSchema
}

func liteWorkspaceLayout(location string) workspace.Layout {
	kind, _, _ := strings.Cut(location, "/")
	switch kind {
	case "openclaw":
		return workspace.OpenClawInstanceV1
	case "workbuddy":
		return workspace.WorkBuddyInstanceWineV1
	case "deepseek-harness":
		return workspace.DeepSeekHarnessInstanceV1
	}
	return ""
}

func portableLiteTeamPath(name string) bool {
	for _, part := range strings.Split(name, "/") {
		switch part {
		case trialTeamIdentityMarker, ".openclaw-redis-team", ".hermes-redis-team":
			return false
		}
	}
	return true
}

// Each canonical instance path is followed by a complete tar stream. This
// allows one root to be restored, verified, and released before the next.
func writeLiteWorkspaces(ctx context.Context, dst io.Writer, root *os.Root, paths []string, teamInstances map[string]bool) error {
	return archiveLiteWorkspaces(ctx, dst, root, paths, teamInstances, nil)
}

func (s *Service) workspaceProgress(task *Task, total int) func(string, *workspace.Report) {
	task.Progress = WorkspaceProgress{Total: total}
	var published time.Time
	return func(location string, report *workspace.Report) {
		if report == nil {
			task.Progress.Instance = strings.TrimPrefix(filepath.Base(location), "instance-")
			return
		}
		task.Progress.Completed++
		task.Progress.Bytes += report.Bytes
		task.Progress.Entries += report.Files
		task.Progress.Instance = ""
		if time.Since(published) >= 2*time.Second || task.Progress.Completed == total {
			s.publish(*task)
			published = time.Now()
		}
	}
}

func archiveLiteWorkspaces(ctx context.Context, dst io.Writer, root *os.Root, paths []string, teamInstances map[string]bool, progress func(string, *workspace.Report)) error {
	for _, location := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if progress != nil {
			progress(location, nil)
		}
		var report workspace.Report
		home, err := openWorkspaceDirectory(root, location)
		if err != nil {
			return fmt.Errorf("%w: open source %s", errWorkspaceFiles, location)
		}
		_, err = io.WriteString(dst, location+"\n")
		if err == nil {
			if id, ok := strings.CutPrefix(filepath.Base(location), "instance-"); ok && teamInstances[id] {
				report, err = workspace.ArchiveFiltered(ctx, home, dst, liteWorkspaceLimits, liteWorkspaceLayout(location), portableLiteTeamPath)
			} else {
				report, err = workspace.ArchiveWithLayout(ctx, home, dst, liteWorkspaceLimits, liteWorkspaceLayout(location))
			}
		}
		home.Close()
		if err != nil {
			return fmt.Errorf("%w: archive %s: %v", errWorkspaceFiles, location, err)
		}
		if progress != nil {
			progress(location, &report)
		}
	}
	return nil
}

func walkLiteWorkspaces(ctx context.Context, src io.Reader, paths []string, consume func(string, io.Reader) error) error {
	for _, location := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := make([]byte, len(location)+1)
		if _, err := io.ReadFull(src, name); err != nil || string(name) != location+"\n" {
			return errReadback
		}
		if err := consume(location, src); err != nil {
			return fmt.Errorf("%w: %s: %v", errWorkspaceFiles, location, err)
		}
	}
	var tail [1]byte
	if _, err := io.ReadFull(src, tail[:]); err != io.EOF {
		return errReadback
	}
	return nil
}

func checkLiteWorkspaceArchive(location string, src io.Reader) error {
	validator, err := workspace.NewCapturedArchiveValidator(liteWorkspaceLayout(location))
	if err != nil {
		return err
	}
	tr := tar.NewReader(src)
	var files, size int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if files == 0 {
				return errReadback
			}
			return validator.Finish()
		}
		if err != nil || validator.Observe(h) != nil || (files == 0 && (h.Name != "." || h.Typeflag != tar.TypeDir)) ||
			files >= liteWorkspaceLimits.MaxFiles || h.Size > liteWorkspaceLimits.MaxBytes-size {
			return errReadback
		}
		files++
		size += h.Size
		if _, err := io.CopyN(io.Discard, tr, h.Size); err != nil {
			return errReadback
		}
	}
}

func consumeLiteWorkspaces(ctx context.Context, store storage, id string, receipt staging.Receipt, key []byte, paths []string, consume func(string, io.Reader) error) error {
	b := liteBinding(id)
	derived := taskKey(key, b.EnvelopeID)
	defer clear(derived)
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		f, err := openLitePart(store.reader, receipt)
		if err == nil {
			hash := sha256.New()
			err = staging.Open(ctx, io.TeeReader(f, hash), writer, derived, b, maxLiteWorkspaces)
			_ = f.Close()
			if err == nil && hex.EncodeToString(hash.Sum(nil)) != receipt.SHA256 {
				err = errReadback
			}
		}
		_ = writer.CloseWithError(err)
		done <- err
	}()
	err := walkLiteWorkspaces(ctx, reader, paths, consume)
	_ = reader.CloseWithError(err)
	producer := <-done
	if err != nil {
		return err
	}
	return producer
}

func (s *Service) backupLiteSite(ctx context.Context, task *Task, profile trialEnvironment, source *sql.DB, database, uuid string, key []byte, store storage, selected *domain.TrialScope, catalogs domain.TrialCatalogContent, teamIDs []int64) error {
	var root *os.Root
	var err error
	if task.LiveWorkspace {
		root, err = s.openLiveWorkspace(ctx, profile.Source)
	} else {
		name := s.value("LITE_SITE_SOURCE_ROOT")
		if !filepath.IsAbs(name) || filepath.Clean(name) != name || filepath.Dir(name) == name {
			return errConfig
		}
		if err := checkTeamSnapshotClaim(ctx, profile.Source, profile.Source.LiteSiteSnapshotUID); err != nil {
			return err
		}
		root, err = openRegisteredWorkspace(name)
	}
	if err != nil {
		return err
	}
	defer root.Close()
	teams, capture := liteCapture(ctx, source, database, uuid, profile, teamIDs, selected, catalogs)
	snapshot, proofs, err := capture()
	if err != nil {
		return err
	}
	sourceHash, err := domain.Digest(snapshot)
	if err != nil {
		return err
	}
	paths, err := liteWorkspacePaths(snapshot)
	if err != nil {
		return err
	}
	var archives []teamArchive
	if task.LiveWorkspace {
		archives, err = captureLiveTeams(ctx, root, profile.Source.ScheduleWorkspaceUID, teams, proofs)
	} else {
		archives, err = s.captureTeamArchives(ctx, profile.Source, teams, proofs, true)
	}
	if err != nil {
		return err
	}
	defer clearTeamArchives(archives)
	var skillData []byte
	var skills *skillHubManifest
	if catalogs.SkillHub {
		skillData, skills, err = s.captureSkillHubPackages(ctx, snapshot)
		if err != nil {
			return err
		}
		defer clear(skillData)
	}
	hash, err := domain.Digest(snapshot)
	if err != nil {
		return err
	}
	task.Counts = counts(snapshot)
	task.BackupMode = "lite_site"
	task.Stage = "encrypt"
	s.publish(*task)
	b := liteBinding(task.ID)
	derived := taskKey(key, b.EnvelopeID)
	defer clear(derived)
	files, err := staging.SealFile(ctx, store.writer, b.Path, derived, b, func(w io.Writer) error {
		limited := &liteBoundedWriter{writer: w, remaining: maxLiteWorkspaces}
		return archiveLiteWorkspaces(ctx, limited, root, paths, domain.TrialTeamInstanceIDs(snapshot), s.workspaceProgress(task, len(paths)))
	})
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = removeOwned(store.writer, files.Name)
		}
	}()
	if task.LiveWorkspace {
		task.Stage = "verify_workspace_files"
		progress := s.workspaceProgress(task, len(paths))
		s.publish(*task)
		members := domain.TrialTeamInstanceIDs(snapshot)
		compare := func(location string, src io.Reader) error {
			progress(location, nil)
			if err := verifyLiveInstance(ctx, root, location, src, members); err != nil {
				return err
			}
			progress(location, &workspace.Report{})
			return nil
		}
		if err := consumeLiteWorkspaces(ctx, store, task.ID, files, key, paths, compare); err != nil {
			return errLiveChanged
		}
		if err := verifyLiveTeams(ctx, root, archives); err != nil {
			return err
		}
		if !s.liveWorkspaceReady(ctx, profile.Source) {
			return errLiveWorkspace
		}
	} else if err := checkTeamSnapshotClaim(ctx, profile.Source, profile.Source.LiteSiteSnapshotUID); err != nil {
		return err
	}
	current, currentProofs, err := capture()
	if err != nil {
		return err
	}
	currentHash, err := domain.Digest(current)
	if err != nil || currentHash != sourceHash {
		if task.LiveWorkspace {
			return errLiveChanged
		}
		return domain.ErrTrialScope
	}
	if !maps.Equal(proofs, currentProofs) {
		return domain.ErrTeamNotStopped
	}
	m := manifest{SourceImage: profile.Source.Image, SourceStorage: profile.Source.WorkspaceStorageClass, SourceUUID: uuid, SHA256: hash, Counts: counts(snapshot), Lite: &files, SkillHub: skills}
	for _, team := range archives {
		m.Teams = append(m.Teams, team.manifest)
	}
	indexBinding := binding(task.ID)
	indexKey := taskKey(key, task.ID)
	defer clear(indexKey)
	index, err := staging.SealFile(ctx, store.writer, indexBinding.Path, indexKey, indexBinding, func(w io.Writer) error {
		if m.isTeamBackup() {
			if _, err := io.WriteString(w, teamBackupMagic); err != nil {
				return err
			}
		}
		if err := json.NewEncoder(w).Encode(m); err != nil {
			return err
		}
		for _, team := range archives {
			if _, err := w.Write(team.files); err != nil {
				return err
			}
		}
		if len(skillData) != 0 {
			if _, err := w.Write(skillData); err != nil {
				return err
			}
		}
		return domain.Encode(w, snapshot)
	})
	if err != nil {
		return err
	}
	defer func() {
		if !complete {
			_ = removeOwned(store.writer, index.Name)
		}
	}()
	task.ArchiveBytes = index.Size + files.Size
	task.liteDigest = files.SHA256
	task.Stage = "readback"
	s.publish(*task)
	a := artifact{Receipt: index, Lite: &files}
	verified, err := store.snapshot(ctx, task.ID, a, key)
	if err != nil || verified.manifest.SHA256 != hash {
		return errReadback
	}
	defer verified.clearContent()
	if err := consumeLiteWorkspaces(ctx, store, task.ID, files, key, paths, checkLiteWorkspaceArchive); err != nil {
		return err
	}
	if _, err := staging.WriteUnpublishedFile(ctx, store.writer, task.ID+".receipt", func(w io.Writer) error {
		return json.NewEncoder(w).Encode(a)
	}); err != nil {
		return err
	}
	complete = true
	task.BackupID, task.Counts, task.Readback = task.ID, m.Counts, true
	task.BackupMode, task.CiphertextSHA256 = "lite_site", index.SHA256
	task.Teams = m.Teams
	return nil
}

type liteBoundedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *liteBoundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, domain.ErrCapacity
	}
	n, err := w.writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}

type liteTeamMember struct {
	target trialTeamTarget
	member models.TeamMember
}

func (m *liteTeamMember) prepare(ctx context.Context, root *os.Root, location string) error {
	if err := fs.WalkDir(root.FS(), ".", func(name string, _ fs.DirEntry, err error) error {
		if err != nil || !portableLiteTeamPath(name) {
			return errTeamResources
		}
		return ctx.Err()
	}); err != nil {
		return err
	}
	// Team overlays may write or chown these paths. Do not let a portable
	// workspace redirect that work through a restored symbolic link.
	for _, dir := range []string{"home", "home/.openclaw", "home/.openclaw/workspace",
		"home/.hermes", "home/.clawmanager-team-worker", "home/.clawmanager-team-worker/.hermes"} {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return errTeamResources
		}
		for _, name := range []string{"AGENTS.md", "SOUL.md", "team.json"} {
			info, err := root.Lstat(dir + "/" + name)
			if !errors.Is(err, fs.ErrNotExist) && (err != nil || !info.Mode().IsRegular()) {
				return errTeamResources
			}
		}
	}
	if err := services.PrepareTrialTeamMemberWorkspace(&m.target.team, m.member, root.Name(), m.target.roster); err != nil {
		return errTeamResources
	}
	proof, err := m.target.identityProof(ctx, root, location)
	if err != nil {
		return err
	}
	return root.WriteFile(trialTeamIdentityMarker, proof, 0600)
}

func (m *liteTeamMember) verify(ctx context.Context, root *os.Root, location string, src io.Reader) error {
	if err := m.target.verifyMemberWorkspace(ctx, root, location); err != nil {
		return err
	}
	return checkLiteWorkspaceArchive(location, src)
}

// Probe the same parent and directory inheritance used when publishing a
// missing instance. A writable volume alone does not imply chown is allowed.
// Existing instances are verified in place by the restore pass.
func (s *Service) checkLitePublication(ctx context.Context, snapshot domain.Snapshot) error {
	paths, err := liteWorkspacePaths(snapshot)
	if err != nil {
		return err
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	return probeLiteParents(ctx, root, paths)
}

func probeLiteParents(ctx context.Context, root *os.Root, paths []string) error {
	checked := make(map[string]bool)
	for _, location := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		existing, err := openWorkspaceDirectory(root, location)
		if err == nil {
			existing.Close()
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return errWorkspaceFiles
		}
		dst, err := workspaceDestinationAt(root, ".", location)
		if err != nil {
			return err
		}
		// Thousands of new instances can share one publication parent.
		parent := dst.parent.Name()
		if !checked[parent] {
			err = probeWorkspacePublish(dst.parent, dst.nested)
			checked[parent] = true
		}
		dst.parent.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeLiteWorkspace(ctx context.Context, root *os.Root, location string, src io.Reader, member *liteTeamMember) error {
	existing, err := openWorkspaceDirectory(root, location)
	if err == nil {
		defer existing.Close()
		if member != nil {
			return member.verify(ctx, root, location, src)
		}
		_, err = workspace.VerifyWithLayout(ctx, existing, src, liteWorkspaceLimits, true, liteWorkspaceLayout(location))
		return err
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	destination, err := workspaceDestinationAt(root, ".", location)
	if err != nil {
		return err
	}
	parent := destination.parent
	defer parent.Close()
	stage := ".trial-lite-" + newID()
	if err := parent.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer parent.RemoveAll(stage)
	staged, err := parent.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer staged.Close()
	leaf, err := prepareWorkspaceLeaf(parent, staged, destination.nested)
	if err != nil {
		return err
	}
	defer leaf.Close()
	if member != nil {
		if _, err := workspace.RestoreWithFileReadback(ctx, leaf, src, liteWorkspaceLimits, true, liteWorkspaceLayout(location)); err != nil {
			return err
		}
		if err := member.prepare(ctx, leaf, location); err != nil {
			return err
		}
	} else if _, err := workspace.RestoreWithLayout(ctx, leaf, src, liteWorkspaceLimits, true, liteWorkspaceLayout(location)); err != nil {
		return err
	}
	if err := syncWorkspaceStage(ctx, staged); err != nil {
		return err
	}
	return publishWorkspaceFiles(parent, stage, destination.name)
}

// A completed write pass does not imply that the restored files match.
// Publish a separate counter for each pass and keep the failing instance.
func (s *Service) restoreWorkspacePass(task *Task, stage string, total int, visit func(string, io.Reader) error) func(string, io.Reader) error {
	task.Stage = stage
	progress := s.workspaceProgress(task, total)
	s.publish(*task)
	return func(location string, r io.Reader) error {
		progress(location, nil)
		if err := visit(location, r); err != nil {
			return err
		}
		progress(location, &workspace.Report{})
		return nil
	}
}

func (s *Service) restoreLiteWorkspaces(ctx context.Context, task *Task, id, database string, bundle restoredArtifact, teams trialTeamRestores, beforeProof func() error) error {
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "target" || profile.Source.LiteSiteSnapshotUID == "" {
		return errConfig
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	mount, err := s.readerRoot()
	if err != nil {
		return err
	}
	defer mount.Close()
	key, err := s.key()
	if err != nil {
		return err
	}
	defer clear(key)
	paths, err := liteWorkspacePaths(bundle.snapshot)
	if err != nil {
		return err
	}
	members := make(map[string]*liteTeamMember)
	for _, team := range teams {
		for _, member := range team.members {
			location := fmt.Sprintf("%s/user-%d/instance-%d", member.RuntimeType, member.UserID, *member.InstanceID)
			members[location] = &liteTeamMember{target: team.trialTeamTarget, member: member}
		}
	}
	store := storage{reader: mount}
	write := s.restoreWorkspacePass(task, "restore_workspace_files", len(paths), func(location string, r io.Reader) error {
		return writeLiteWorkspace(ctx, root, location, r, members[location])
	})
	if err := consumeLiteWorkspaces(ctx, store, id, *bundle.manifest.Lite, key, paths, write); err != nil {
		return err
	}
	verify := s.restoreWorkspacePass(task, "verify_workspace_files", len(paths), func(location string, r io.Reader) error {
		if member := members[location]; member != nil {
			return member.verify(ctx, root, location, r)
		}
		home, err := openWorkspaceDirectory(root, location)
		if err != nil {
			return err
		}
		defer home.Close()
		_, err = workspace.VerifyWithLayout(ctx, home, r, liteWorkspaceLimits, true, liteWorkspaceLayout(location))
		return err
	})
	if err := s.verifyPart(task, "workspace_files", func() error {
		return consumeLiteWorkspaces(ctx, store, id, *bundle.manifest.Lite, key, paths, verify)
	}); err != nil {
		return err
	}
	if err := beforeProof(); err != nil {
		return err
	}
	task.Stage = "publish_restore_proof"
	s.publish(*task)
	return publishLiteRestoreProof(ctx, root, s.liteSiteProof(profile, key, id, database, bundle))
}

func publishLiteRestoreProof(ctx context.Context, root *os.Root, proof []byte) error {
	present, err := readRuntimeProof(root, liteRestoreProof, proof)
	if err != nil || present {
		return err
	}
	temp := "trial-lite-proof-" + newID()
	if _, err := staging.WriteUnpublishedFile(ctx, root, temp, func(w io.Writer) error {
		_, err := w.Write(proof)
		return err
	}); err != nil {
		return fmt.Errorf("%w: stage Lite workspace proof: %v", errWorkspaceFiles, err)
	}
	defer root.Remove(temp)
	if err := publishWorkspaceFiles(root, temp, liteRestoreProof); err != nil {
		return fmt.Errorf("%w: publish Lite workspace proof: %v", errWorkspaceFiles, err)
	}
	return nil
}

func (s *Service) liteSiteProof(profile trialEnvironment, key []byte, id, database string, bundle restoredArtifact) []byte {
	return runtimeAdmissionProof(key, id, bundle.ciphertextSHA256, database, s.value("RESTORE_UUID"),
		profile.Target.Namespace, profile.Target.WorkspaceStorageClass,
		"lite\x00"+profile.Target.WorkspaceClaim+"\x00"+bundle.manifest.Lite.SHA256)
}

func liteCapture(ctx context.Context, source *sql.DB, database, uuid string, profile trialEnvironment, teamIDs []int64, selected *domain.TrialScope, catalogs domain.TrialCatalogContent) ([]teamBackupSource, func() (domain.Snapshot, map[int64]domain.TrialTeamProof, error)) {
	var teams []teamBackupSource
	var scopes []domain.TrialTeamScope
	for _, team := range profile.Source.teamSources() {
		if selected == nil || slices.Contains(teamIDs, team.ID) {
			teams = append(teams, team)
			scopes = append(scopes, team.TrialTeamScope)
		}
	}
	capture := func() (domain.Snapshot, map[int64]domain.TrialTeamProof, error) {
		if len(scopes) != 0 {
			return domain.CaptureTrialLiteTeams(ctx, source, liteRecordLimits, database, uuid, scopes, selected, catalogs)
		}
		snapshot, err := domain.CaptureTrialLite(ctx, source, liteRecordLimits, database, uuid, selected, catalogs)
		return snapshot, nil, err
	}

	return teams, capture
}
