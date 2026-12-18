package systembackuptrial

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"clawreef/internal/services"
)

func TestTrialRuntimeAdoptsOnlyAdmittedWorkspace(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing file ownership requires root")
	}
	for _, externalLink := range []bool{false, true} {
		name := "owned workspace"
		if externalLink {
			name = "external hard link"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			const instancePath = "instance-7405"
			const workspace = "home/project"
			workspaceDir := filepath.Join(dir, instancePath, workspace)
			if err := os.MkdirAll(workspaceDir, 0o750); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(workspaceDir, "restored.txt")
			if err := os.WriteFile(file, []byte("restored"), 0o640); err != nil {
				t.Fatal(err)
			}
			for _, entry := range []string{filepath.Dir(workspaceDir), workspaceDir, file} {
				if err := os.Chown(entry, 1000, 1000); err != nil {
					t.Fatal(err)
				}
			}
			if externalLink {
				if err := os.Link(file, filepath.Join(dir, "outside.txt")); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			descriptor := instanceContentManifest{
				nativeHistorySourceBinding: nativeHistorySourceBinding{Runtime: "opencode", historySourceBinding: historySourceBinding{InstanceID: 7405}},
				Workspace:                  &workspaceManifest{workspaceSelection: workspaceSelection{RelativeDir: workspace}},
			}
			err = adoptTrialInstanceOwner(context.Background(), root, instancePath, descriptor, true)
			if (err != nil) != externalLink {
				t.Fatalf("unexpected ownership result: %v", err)
			}
			want := uint32(1000)
			if !externalLink {
				want = uint32(services.RuntimeLinuxID(descriptor.InstanceID))
				if err := adoptTrialInstanceOwner(context.Background(), root, instancePath, descriptor, false); err != nil {
					t.Fatalf("ownership retry after start failed: %v", err)
				}
			}
			for _, entry := range []string{filepath.Dir(workspaceDir), workspaceDir, file} {
				info, err := os.Stat(entry)
				if err != nil {
					t.Fatal(err)
				}
				stat := info.Sys().(*syscall.Stat_t)
				if stat.Uid != want || stat.Gid != want || (entry == file && info.Mode().Perm() != 0o640) {
					t.Fatalf("unexpected ownership or mode for %s: %d:%d %v", entry, stat.Uid, stat.Gid, info.Mode())
				}
			}
		})
	}
}
