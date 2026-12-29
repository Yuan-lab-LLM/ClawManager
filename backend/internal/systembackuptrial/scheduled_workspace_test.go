package systembackuptrial

import (
	"bytes"
	domain "clawreef/internal/systembackuptrial/records"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFirstLiveWorkspaceTransition(t *testing.T) {
	s, _ := scheduleService(t)
	p := *s.instanceProfile
	old := retryFingerprint(p)
	prior := p.Source.Image
	p.Source.Image = strings.Split(prior, "@")[0] + "@sha256:" + strings.Repeat("c", 64)
	p.Source.ScheduleWorkspaceClaim = "scheduled-live"
	p.Source.ScheduleWorkspaceUID = "55555555-aaaa-4bbb-9999-222222222222"
	settings := map[string]string{"SYSTEM_BACKUP_TRIAL_SCHEDULE_IMAGE_TRANSITION": prior + "," + p.Source.Image}
	s.env = func(key string) string { return settings[key] }
	if s.backupScheduleMatches(p, old) {
		t.Fatal("implicit workspace transition")
	}
	const key = "SYSTEM_BACKUP_TRIAL_SCHEDULE_WORKSPACE_TRANSITION"
	settings[key] = old + "," + retryFingerprint(p)
	if !s.backupScheduleMatches(p, old) || s.scheduleMatches(p, old) {
		t.Fatal("expected only backup schedule to match")
	}
	before := retryFingerprint(p)
	p.Source.ScheduleWorkspaceUID = "66666666-aaaa-4bbb-9999-222222222222"
	if s.backupScheduleMatches(p, old) {
		t.Fatal("unapproved uid")
	}
	settings[key] = before + "," + retryFingerprint(p)
	if s.backupScheduleMatches(p, before) {
		t.Fatal("second workspace transition")
	}
	p.Target.Namespace += "-other"
	settings[key] = old + "," + retryFingerprint(p)
	if s.backupScheduleMatches(p, old) {
		t.Fatal("target drift")
	}
}

func TestFirstManagedDestinationTransition(t *testing.T) {
	s, _ := scheduleService(t)
	p := *s.instanceProfile
	saved := retryFingerprint(p)
	p.Source.ScheduleWorkspaceClaim = "first-live"
	p.Source.ScheduleWorkspaceUID = "55555555-aaaa-4bbb-9999-222222222222"
	local := retryFingerprint(p)
	const mounts = "SYSTEM_BACKUP_TRIAL_SCHEDULE_WORKSPACE_TRANSITION"
	const storage = "SYSTEM_BACKUP_TRIAL_SCHEDULE_OFFSITE_TRANSITION"
	settings := map[string]string{mounts: saved + "," + local}
	s.env = func(key string) string { return settings[key] }
	p.Source.OffsiteSecret, p.Source.OffsiteEndpoint = "cm-offsite", "store.site:9000"
	dest := retryFingerprint(p)
	if s.backupScheduleMatches(p, saved) {
		t.Fatal("implicit offsite transition")
	}
	settings[storage] = local + "," + dest
	if !s.backupScheduleMatches(p, saved) || !s.backupScheduleMatches(p, local) || s.scheduleMatches(p, local) {
		t.Fatal("expected an explicit transition for backup schedules only")
	}
	delete(settings, mounts)
	if s.backupScheduleMatches(p, saved) {
		t.Fatal("missing live mount authorization")
	}
	p.Source.OffsiteEndpoint = "different.site:9000"
	if s.backupScheduleMatches(p, local) {
		t.Fatal("destination drift")
	}
	settings[storage] = dest + "," + retryFingerprint(p)
	if s.backupScheduleMatches(p, dest) {
		t.Fatal("must not redirect an existing destination")
	}
}

func TestScheduleReportsSourceOfLastSuccessfulRun(t *testing.T) {
	s, f := scheduleService(t)
	f.b.LastTask = newID()
	f.b.Last = time.Now().UnixMilli()
	for _, live := range []bool{false, true} {
		task := Task{ID: f.b.LastTask, Kind: "backup", Status: "succeeded", Scheduled: f.b.Last, LiveWorkspace: live}
		f.summary, _ = json.Marshal(historySummary(task))
		result, err := s.readSchedule(t.Context(), s.placementID())
		if err != nil || result.LastStatus != "succeeded" || result.LastStaticSnapshot == live {
			t.Fatal(result, err)
		}
	}
}

func TestScheduledRegistrationNeverFallsBack(t *testing.T) {
	s, _ := scheduleService(t)
	p := s.instanceProfile.Source
	p.WorkspaceClaim = "manual"
	if p.validLiveWorkspace() || s.liveWorkspaceReady(t.Context(), p) {
		t.Fatal("accepted snapshot")
	}
	p.ScheduleWorkspaceUID = "55555555-aaaa-4bbb-9999-222222222222"
	p.ScheduleWorkspaceClaim = "live"
	if !p.validLiveWorkspace() || s.liveWorkspaceReady(t.Context(), p) {
		t.Fatal("missing live mount must fail closed")
	}
	for _, claim := range []string{"", p.WorkspaceClaim, p.ArtifactClaim} {
		bad := p
		bad.ScheduleWorkspaceClaim = claim
		if bad.validLiveWorkspace() {
			t.Fatal("accepted invalid live claim", claim)
		}
	}
	p.ScheduleWorkspaceUID = p.LiteSiteSnapshotUID
	if p.validLiveWorkspace() {
		t.Fatal("accepted snapshot uid")
	}
	if category(errLiveChanged) != "schedule_workspace_changed" || category(errLiveWorkspace) != "schedule_workspace_unavailable" {
		t.Fatal("missing user errors")
	}
}

func TestScheduledCaptureUsesCurrentBytesAndDetectsDrift(t *testing.T) {
	ctx := t.Context()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	paths := []string{"hermes/user-2/instance-3", "openclaw/user-2/instance-4"}
	members := map[string]bool{"4": true}
	for _, p := range paths {
		if err := root.MkdirAll(p+"/home", 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := root.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(paths[1]+"/home/.openclaw-redis-team", "private-data")
	name := paths[0] + "/home/file"
	capture := func() []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := archiveLiteWorkspaces(ctx, &buf, root, paths, members, nil); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	check := func(data []byte) error {
		return walkLiteWorkspaces(ctx, bytes.NewReader(data), paths, func(p string, src io.Reader) error {
			return verifyLiveInstance(ctx, root, p, src, members)
		})
	}
	write(name, "first-capture")
	old := capture()
	if err := check(old); err != nil {
		t.Fatal(err)
	}
	write(name, "newer-capture")
	if check(old) == nil {
		t.Fatal("stale snapshot verified")
	}
	current := capture()
	if err := check(current); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(current, []byte("newer-capture")) || bytes.Contains(current, []byte("private-data")) {
		t.Fatal("wrong content")
	}
	write(paths[1]+"/home/added", "added")
	if check(current) == nil {
		t.Fatal("missed a new file")
	}
}

func TestLiveTeamCaptureUsesCurrentStopProof(t *testing.T) {
	ctx := t.Context()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	team := teamBackupSource{TrialTeamScope: domain.TrialTeamScope{ID: 8, UserID: 2, SourceClaim: "team-original"}, SnapshotAt: "2020-01-01T00:00:00Z", StopOperation: "old"}
	path := teamLivePath(team)
	if err := root.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(path+"/shared", []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	uid := "55555555-aaaa-4bbb-9999-222222222222"
	proof := domain.TrialTeamProof{StoppedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), Operation: "aaaaaaaa-0000-4000-8000-000000000000"}
	capture := func() ([]teamArchive, error) {
		return captureLiveTeams(ctx, root, uid, []teamBackupSource{team}, map[int64]domain.TrialTeamProof{8: proof})
	}
	a, err := capture()
	if err != nil {
		t.Fatal(err)
	}
	defer clearTeamArchives(a)
	if a[0].manifest.SnapshotUID != uid || a[0].manifest.StopOperation != proof.Operation || a[0].manifest.SnapshotAt == team.SnapshotAt || verifyLiveTeams(ctx, root, a) != nil {
		t.Fatal("stale stop proof")
	}
	if err := root.WriteFile(path+"/shared", []byte(strings.Repeat("x", 6)), 0644); err != nil {
		t.Fatal(err)
	}
	if verifyLiveTeams(ctx, root, a) == nil {
		t.Fatal("missed shared file change")
	}
	proof.StoppedAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := capture(); err == nil {
		t.Fatal("accepted future stop")
	}
}
