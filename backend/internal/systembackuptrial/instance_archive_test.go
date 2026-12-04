package systembackuptrial

import (
	"bytes"
	"errors"
	"testing"
)

func TestInstanceSectionsKeepTheirBindings(t *testing.T) {
	hermes := instanceArchiveContent{
		descriptor: instanceContentManifest{
			nativeHistorySourceBinding: nativeHistorySourceBinding{
				Runtime: "hermes", historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 11},
			},
			Hermes: &historyManifest{UserID: 1, InstanceID: 11, Bytes: len("chat")},
		},
		history: []byte("chat"),
	}
	pro := instanceArchiveContent{
		descriptor: instanceContentManifest{
			nativeHistorySourceBinding: nativeHistorySourceBinding{
				Runtime: "opencode", historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 12},
			},
			Pro: true,
			Workspace: &workspaceManifest{
				workspaceSelection: workspaceSelection{UserID: 1, InstanceID: 12, RelativeDir: "home/workspace"},
				Runtime:            "opencode", ArchiveBytes: len("files"),
			},
		},
		workspace: []byte("files"),
	}
	var raw bytes.Buffer
	for _, item := range []instanceArchiveContent{hermes, pro} {
		if err := item.write(&raw); err != nil {
			t.Fatal(err)
		}
	}
	raw.WriteString("sql")
	reader := bytes.NewReader(raw.Bytes())
	items, err := readInstanceContents(reader, []instanceContentManifest{hermes.descriptor, pro.descriptor})
	if err != nil || len(items) != 2 {
		t.Fatalf("unexpected section readback: %v", err)
	}
	if !bytes.Equal(items[0].history, hermes.history) || !bytes.Equal(items[1].workspace, pro.workspace) ||
		items[1].descriptor.single().proWorkspace().InstanceID != 12 || reader.Len() != len("sql") {
		t.Fatal("sections lost their instance binding or consumed SQL bytes")
	}
	if _, err := readInstanceContents(bytes.NewReader(raw.Bytes()), []instanceContentManifest{hermes.descriptor, hermes.descriptor}); !errors.Is(err, errReadback) {
		t.Fatalf("duplicate ID not rejected: %v", err)
	}
	pro.descriptor.Workspace.InstanceID = 11
	if _, err := readInstanceContents(bytes.NewReader(raw.Bytes()), []instanceContentManifest{hermes.descriptor, pro.descriptor}); !errors.Is(err, errReadback) {
		t.Fatalf("misbound workspace not rejected: %v", err)
	}
}
