//go:build linux

package systembackuptrial

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"

	"clawreef/internal/services"
	staging "clawreef/internal/systembackuptrial/envelope"
)

const runtimeOwnershipFile = "clawmanager-trial-runtime.owners"

// The shared process pool uses per-instance UIDs. Adopt only the isolated,
// admitted directories from the archive before a restored gateway can start.
func adoptTrialRuntimeOwners(ctx context.Context, reader *sql.DB, root *os.Root, items instanceRestoreContents, proof []byte) error {
	present, err := readRuntimeProof(root, runtimeOwnershipFile, proof)
	if err != nil || present {
		return err
	}
	for _, item := range items {
		d := item.descriptor
		if d.Pro {
			continue
		}
		var status string
		if err := reader.QueryRowContext(ctx, "SELECT status FROM instances WHERE id=? AND user_id=? AND type=? AND instance_mode='lite' AND runtime_type='gateway'", d.InstanceID, d.UserID, d.Runtime).Scan(&status); err != nil {
			return err
		}
		location := services.RuntimeWorkspacePathWithRoot(".", d.Runtime, d.UserID, d.InstanceID)
		if err := adoptTrialInstanceOwner(ctx, root, location, d, status == "stopped"); err != nil {
			return fmt.Errorf("restore workspace owner for instance %d: %w", d.InstanceID, err)
		}
	}
	candidate := "trial-owners-" + newID()
	if _, err := staging.WriteUnpublishedFile(ctx, root, candidate, func(w io.Writer) error {
		_, err := w.Write(proof)
		return err
	}); err != nil {
		return err
	}
	defer root.Remove(candidate)
	if err := root.Link(candidate, runtimeOwnershipFile); err != nil && !os.IsExist(err) {
		return err
	}
	if present, err := readRuntimeProof(root, runtimeOwnershipFile, proof); err != nil || !present {
		return errRuntimeAdmission
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func adoptTrialInstanceOwner(ctx context.Context, root *os.Root, location string, d instanceContentManifest, stopped bool) error {
	instance, err := openWorkspaceDirectory(root, location)
	if err != nil {
		return err
	}
	defer instance.Close()
	anchorPath := "home"
	if d.Hermes == nil && d.Native == nil && d.Workspace != nil && !strings.HasPrefix(d.Workspace.RelativeDir, "home/") {
		anchorPath = strings.SplitN(d.Workspace.RelativeDir, "/", 2)[0]
	}
	anchor, err := instance.Lstat(anchorPath)
	if err != nil {
		return err
	}
	if !anchor.IsDir() {
		return errRuntimeAdmission
	}
	owner := anchor.Sys().(*syscall.Stat_t)
	runtimeID := services.RuntimeLinuxID(d.InstanceID)
	if owner.Uid == 0 || runtimeID <= services.RuntimeLinuxIDBase || uint64(runtimeID) >= 1<<32-1 {
		return errRuntimeAdmission
	}
	uid := uint32(runtimeID)
	entries := map[string]os.FileInfo{anchorPath: anchor}
	var trees []string
	if d.Hermes != nil || d.Native != nil {
		trees = append(trees, map[string]string{
			"hermes": "home/.hermes", "openclaw": "home/.openclaw/agents", "opencode": "home/.local/share/opencode", "deepseek-harness": "home/.dsh",
		}[d.Runtime])
	}
	if d.Workspace != nil {
		trees = append(trees, d.Workspace.RelativeDir)
	}
	for _, tree := range trees {
		if !fs.ValidPath(tree) || tree == "." {
			return errRuntimeAdmission
		}
		if info, err := instance.Lstat(tree); err != nil || !info.IsDir() {
			return errRuntimeAdmission
		}
		for dir := path.Dir(tree); dir != "."; dir = path.Dir(dir) {
			info, err := instance.Lstat(dir)
			if err != nil || !info.IsDir() {
				return errRuntimeAdmission
			}
			entries[dir] = info
		}
		if err := fs.WalkDir(instance.FS(), tree, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
				return errRuntimeAdmission
			}
			entries[name] = info
			return ctx.Err()
		}); err != nil {
			return err
		}
	}
	links := make(map[uint64]uint64)
	for _, info := range entries {
		identity := info.Sys().(*syscall.Stat_t)
		if identity.Dev != owner.Dev || (identity.Uid != owner.Uid && identity.Uid != uid) {
			return errRuntimeAdmission
		}
		if info.Mode().IsRegular() {
			links[identity.Ino]++
		}
	}
	changes := make([]string, 0, len(entries))
	for name, info := range entries {
		identity := info.Sys().(*syscall.Stat_t)
		if identity.Uid == uid && identity.Gid == uid {
			continue
		}
		if !stopped || (info.Mode().IsRegular() && links[identity.Ino] != uint64(identity.Nlink)) {
			return errRuntimeAdmission
		}
		changes = append(changes, name)
	}
	// Change the anchor last so a retry can still recognize the old owner.
	sort.Slice(changes, func(i, j int) bool {
		if changes[i] == anchorPath {
			return false
		}
		if changes[j] == anchorPath {
			return true
		}
		return changes[i] > changes[j]
	})
	for _, name := range changes {
		info := entries[name]
		file, err := instance.Open(name)
		if err != nil {
			return err
		}
		current, err := file.Stat()
		if err == nil && !os.SameFile(current, info) {
			err = errRuntimeAdmission
		}
		if err == nil {
			err = file.Chown(int(uid), int(uid))
		}
		if err == nil {
			err = file.Chmod(info.Mode())
		}
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
