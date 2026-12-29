package systembackuptrial

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"
	"k8s.io/apimachinery/pkg/util/validation"
)

const maxSkillHubPackages = 128
const maxSkillHubPackage = 32 << 20
const maxSkillHubBytes = 64 << 20
const trialSkillHubRoot = "/var/run/clawmanager-trial/skill-hub"

var errSkillHubPackages = errors.New("trial Skill Hub package is missing, changed or unavailable")
var errSkillHubTarget = errors.New("trial Skill Hub target storage is unavailable")

type skillHubManifest struct {
	Packages int `json:"packages"`
	Bytes    int `json:"bytes"`
}

func (p trialEnvironment) validSkillHubBackup() bool {
	if p.Source.SkillHubClaim != "" || p.Target.SkillHubBackup {
		return false
	}
	claim := p.Target.SkillHubClaim
	if !p.Source.SkillHubBackup || p.sourceOnly() {
		return claim == ""
	}
	if claim == "" || len(validation.IsDNS1123Subdomain(claim)) != 0 || claim == p.Target.ArtifactClaim || claim == p.Target.WorkspaceClaim {
		return false
	}
	for _, entry := range p.Contents {
		if claim == entry.TargetClaim {
			return false
		}
	}
	return true
}

// Use the ordinary configured Skill Hub object store on the source side.
// The target runtime uses the dedicated volume admitted with its artifact.
func (s *Service) SetSkillHubSource(read func(context.Context, string, int64) ([]byte, error)) {
	s.readSkillHubObject = read
}

func (s *Service) RuntimeSkillHubPath() string { return s.runtimeSkillHubPath }

func skillHubBlobs(snapshot domain.Snapshot) []domain.Row {
	for _, table := range snapshot.Tables {
		if table.Name == "skill_blobs" {
			return table.Rows
		}
	}
	return nil
}

func trialSkillObjectKey(hash string) string { return "skillhub-" + hash + ".zip" }

func sourceSkillObjectKey(key, hash string) bool {
	if key == trialSkillObjectKey(hash) {
		return true
	}
	if !fs.ValidPath(key) || strings.ContainsAny(key, "\\:") {
		return false
	}
	parts := strings.Split(key, "/")
	if len(parts) == 4 && parts[0] == "discovered" {
		parts = parts[1:]
	}
	if len(parts) != 3 || !strings.HasSuffix(parts[2], ".zip") {
		return false
	}
	owner, err := strconv.Atoi(parts[0])
	return err == nil && owner > 0
}

func trialSkillObjectSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func skillObjectSize(row domain.Row) (int, error) {
	size, err := strconv.Atoi(row["size_bytes"].String())
	if err != nil || size <= 0 || size > maxSkillHubPackage || !ciphertextDigest.MatchString(row["archive_hash"].String()) {
		return 0, errSkillHubPackages
	}
	return size, nil
}

func (s *Service) captureSkillHubPackages(ctx context.Context, snapshot domain.Snapshot) ([]byte, *skillHubManifest, error) {
	blobs := skillHubBlobs(snapshot)
	if len(blobs) > maxSkillHubPackages {
		return nil, nil, domain.ErrCapacity
	}
	if s.readSkillHubObject == nil {
		return nil, nil, errSkillHubPackages
	}
	var packed []byte
	complete := false
	defer func() {
		if !complete {
			clear(packed)
		}
	}()
	for _, blob := range blobs {
		size, err := skillObjectSize(blob)
		hash, key := blob["archive_hash"].String(), blob["object_key"].String()
		if err != nil || !sourceSkillObjectKey(key, hash) {
			return nil, nil, errSkillHubPackages
		}
		if len(packed)+size > maxSkillHubBytes {
			return nil, nil, domain.ErrCapacity
		}
		content, err := s.readSkillHubObject(ctx, key, int64(size))
		if err != nil || len(content) != size || trialSkillObjectSHA(content) != hash {
			clear(content)
			return nil, nil, errSkillHubPackages
		}
		packed = append(packed, content...)
		clear(content)
		blob["object_key"] = domain.Text(trialSkillObjectKey(hash))
	}
	complete = true
	return packed, &skillHubManifest{Packages: len(blobs), Bytes: len(packed)}, nil
}

func verifySkillHubSection(snapshot domain.Snapshot, descriptor *skillHubManifest, packed []byte) error {
	if (descriptor != nil) != domain.HasTrialSkillHub(snapshot) {
		return errReadback
	}
	if descriptor == nil {
		return nil
	}
	blobs := skillHubBlobs(snapshot)
	if descriptor.Packages != len(blobs) || len(blobs) > maxSkillHubPackages ||
		descriptor.Bytes != len(packed) || len(packed) > maxSkillHubBytes {
		return errReadback
	}
	for _, blob := range blobs {
		size, err := skillObjectSize(blob)
		hash := blob["archive_hash"].String()
		if err != nil || size > len(packed) || blob["object_key"].String() != trialSkillObjectKey(hash) ||
			trialSkillObjectSHA(packed[:size]) != hash {
			return errReadback
		}
		packed = packed[size:]
	}
	if len(packed) != 0 {
		return errReadback
	}
	return nil
}

func (s *Service) openSkillHubTarget() (*os.Root, error) {
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "target" || !profile.Source.SkillHubBackup ||
		!profile.validSkillHubBackup() || s.value("SKILL_HUB_ROOT") != trialSkillHubRoot {
		return nil, errSkillHubTarget
	}
	root, err := os.OpenRoot(trialSkillHubRoot)
	if err != nil {
		return nil, errSkillHubTarget
	}
	if !writableWorkspaceMount(root) {
		root.Close()
		return nil, errSkillHubTarget
	}
	return root, nil
}

func verifySkillHubFile(root *os.Root, key, hash string, size int) error {
	info, err := root.Lstat(key)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(size) {
		return errSkillHubTarget
	}
	file, err := root.Open(key)
	if err != nil {
		return err
	}
	defer file.Close()
	observed, err := file.Stat()
	if err != nil || !os.SameFile(info, observed) {
		return errSkillHubTarget
	}
	digest := sha256.New()
	length, err := io.Copy(digest, io.LimitReader(file, int64(size)+1))
	if err != nil || length != int64(size) || hex.EncodeToString(digest.Sum(nil)) != hash {
		return errSkillHubTarget
	}
	return nil
}

func publishSkillHubFile(root *os.Root, key string, data []byte) error {
	temporary := ".skill-" + rand.Text()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	// Publish without replacing an existing object, including simultaneous restores.
	return root.Link(temporary, key)
}

func verifySkillHubRuntimeVolume(root *os.Root, admission []byte, initialize bool) error {
	const marker = ".clawmanager-trial-skill-hub"
	digest := trialSkillObjectSHA(admission)
	err := verifySkillHubFile(root, marker, digest, len(admission))
	if initialize && errors.Is(err, fs.ErrNotExist) {
		if err := publishSkillHubFile(root, marker, admission); err != nil && !errors.Is(err, fs.ErrExist) {
			return errSkillHubTarget
		}
		err = verifySkillHubFile(root, marker, digest, len(admission))
	}
	if err != nil {
		return errSkillHubTarget
	}
	if initialize {
		return syncSkillHubDirectory(root)
	}
	return nil
}

func syncSkillHubDirectory(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return errSkillHubTarget
	}
	defer directory.Close()
	if directory.Sync() != nil {
		return errSkillHubTarget
	}
	return nil
}

func restoreSkillHubFiles(ctx context.Context, root *os.Root, bundle restoredArtifact, publish bool) error {
	if err := verifySkillHubSection(bundle.snapshot, bundle.manifest.SkillHub, bundle.skillHub); err != nil {
		return err
	}
	packed := bundle.skillHub
	for _, blob := range skillHubBlobs(bundle.snapshot) {
		if err := ctx.Err(); err != nil {
			return err
		}
		size, _ := skillObjectSize(blob)
		key, hash := blob["object_key"].String(), blob["archive_hash"].String()
		err := verifySkillHubFile(root, key, hash, size)
		if publish && errors.Is(err, fs.ErrNotExist) {
			if err := publishSkillHubFile(root, key, packed[:size]); err != nil && !errors.Is(err, fs.ErrExist) {
				return errSkillHubTarget
			}
			err = verifySkillHubFile(root, key, hash, size)
		}
		if err != nil {
			return errSkillHubTarget
		}
		packed = packed[size:]
	}
	if publish {
		return syncSkillHubDirectory(root)
	}
	return nil
}
